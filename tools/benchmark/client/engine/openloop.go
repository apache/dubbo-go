/*
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements.  See the NOTICE file distributed with
 * this work for additional information regarding copyright ownership.
 * The ASF licenses this file to You under the Apache License, Version 2.0
 * (the "License"); you may not use this file except in compliance with
 * the License.  You may obtain a copy of the License at
 *
 *       http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package engine

import (
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"sync"
	"time"
)

const (
	// ArrivalConstant spaces calls evenly at 1/rate.
	ArrivalConstant = "constant"
	// ArrivalPoisson draws exponential gaps with mean 1/rate.
	ArrivalPoisson = "poisson"
)

// OpenLoopConfig describes one fixed-rate run.
type OpenLoopConfig struct {
	// Rate is the target arrival rate in calls per second.
	Rate float64
	// Arrival is ArrivalConstant or ArrivalPoisson.
	Arrival string
	// MaxInFlight is the number of workers. The dispatch queue holds as many
	// calls again; a call that finds the queue full is dropped.
	MaxInFlight    int
	Warmup         time.Duration
	Duration       time.Duration
	RequestTimeout time.Duration
	// Seed makes Poisson gaps reproducible. Zero picks a random seed.
	Seed uint64
}

func (c OpenLoopConfig) validate() error {
	if math.IsNaN(c.Rate) || c.Rate <= 0 || math.IsInf(c.Rate, 0) {
		return fmt.Errorf("rate must be a positive finite number, got %v", c.Rate)
	}
	if c.Arrival != ArrivalConstant && c.Arrival != ArrivalPoisson {
		return fmt.Errorf("arrival must be %q or %q, got %q", ArrivalConstant, ArrivalPoisson, c.Arrival)
	}
	if c.MaxInFlight < 1 {
		return fmt.Errorf("max in-flight must be at least 1, got %d", c.MaxInFlight)
	}
	if c.Duration <= 0 {
		return fmt.Errorf("duration must be positive, got %v", c.Duration)
	}
	if c.Warmup < 0 {
		return fmt.Errorf("warmup must not be negative, got %v", c.Warmup)
	}
	if c.RequestTimeout <= 0 {
		return fmt.Errorf("request timeout must be positive, got %v", c.RequestTimeout)
	}
	return nil
}

type job struct {
	queued   time.Time
	measured bool
}

// RunOpenLoop sends calls on a fixed schedule, independent of how fast the
// service answers, so queueing shows up as latency instead of slowing the
// load down (no coordinated omission). Latency starts when the scheduler
// queues a call: time spent waiting for a busy worker counts, the wake-up
// jitter of the scheduler's timer does not. Statistics.DispatchLag reports
// how late calls were queued; a growing median means the client cannot keep
// the schedule, and a long tail is timer jitter or a client stall.
//
// Calls scheduled inside the measurement window are counted, including those
// that complete after it ends; QPS counts every success completed inside the
// window, warmup calls included, so calls crossing either edge of the window
// balance out. Canceling ctx ends the run early and sets
// Statistics.Interrupted.
func RunOpenLoop(ctx context.Context, cfg OpenLoopConfig, fn BenchmarkFunc) (*Statistics, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	start := time.Now()
	measureStart := start.Add(cfg.Warmup)
	measureEnd := measureStart.Add(cfg.Duration)

	jobs := make(chan job, cfg.MaxInFlight)
	shards, wg := startWorkers(runCtx, cfg, fn, jobs, measureStart, measureEnd)

	seed := cfg.Seed
	if seed == 0 {
		seed = rand.Uint64()
	}
	rng := rand.New(rand.NewPCG(seed, seed>>1|1))
	interval := float64(time.Second) / cfg.Rate
	d := &dispatcher{
		start:        start,
		measureStart: measureStart,
		measureEnd:   measureEnd,
		jobs:         jobs,
		gap: func() float64 {
			if cfg.Arrival == ArrivalPoisson {
				return rng.ExpFloat64() * interval
			}
			return interval
		},
	}
	end := d.run(ctx)
	// Once ctx is canceled, runCtx aborts the calls in flight and the
	// workers discard their results.
	close(jobs)
	wg.Wait()
	lags, dropped := d.lags, d.dropped

	window := max(end.Sub(measureStart), 0)
	stats := computeStatistics(shards, dropped, lags, window, cfg.Rate)
	stats.Interrupted = ctx.Err() != nil
	stats.MeasureStart = measureStart
	return stats, nil
}

// startWorkers starts MaxInFlight workers that take calls from jobs until it
// is closed, each recording into its own shard.
func startWorkers(runCtx context.Context, cfg OpenLoopConfig, fn BenchmarkFunc, jobs <-chan job, measureStart, measureEnd time.Time) ([]*shard, *sync.WaitGroup) {
	shards := make([]*shard, cfg.MaxInFlight)
	wg := &sync.WaitGroup{}
	for i := range shards {
		sh := &shard{}
		shards[i] = sh
		wg.Go(func() {
			for j := range jobs {
				callCtx, callCancel := context.WithTimeout(runCtx, cfg.RequestTimeout)
				err := fn(callCtx)
				done := time.Now()
				callCancel()
				inWindow := !done.Before(measureStart) && done.Before(measureEnd)
				switch {
				case runCtx.Err() != nil:
				case j.measured:
					sh.record(done.Sub(j.queued), err, inWindow)
				case inWindow && err == nil:
					// A warmup call that ends inside the window adds to QPS
					// only: its latency and outcome belong to the warmup.
					sh.windowSuccess++
				}
			}
		})
	}
	return shards, wg
}

// dispatcher queues calls on the arrival schedule.
type dispatcher struct {
	start, measureStart, measureEnd time.Time
	jobs                            chan<- job
	gap                             func() float64
	// offset is the next arrival in nanoseconds from start, kept in float to
	// avoid drift.
	offset  float64
	lags    []time.Duration
	dropped int64
}

// run queues calls until the schedule leaves the window, then waits for the
// window to end; it returns when the window ended, or when ctx was canceled.
func (d *dispatcher) run(ctx context.Context) time.Time {
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	for {
		next, ok := d.enqueueDue(time.Now())
		if !ok {
			next = d.measureEnd
		}
		timer.Reset(time.Until(next))
		select {
		case <-timer.C:
			if !ok {
				return d.measureEnd
			}
		case <-ctx.Done():
			if now := time.Now(); now.Before(d.measureEnd) {
				return now
			}
			return d.measureEnd
		}
	}
}

// enqueueDue queues every call due by now and returns the next arrival; ok
// is false once that arrival falls outside the window.
func (d *dispatcher) enqueueDue(now time.Time) (next time.Time, ok bool) {
	next = d.start.Add(time.Duration(d.offset))
	for !next.After(now) {
		if !next.Before(d.measureEnd) {
			return next, false
		}
		d.enqueue(next)
		d.offset += d.gap()
		next = d.start.Add(time.Duration(d.offset))
	}
	return next, next.Before(d.measureEnd)
}

// enqueue hands a call due at due to a worker, or drops it when every worker
// is busy and the queue is full. Only calls inside the window are counted.
func (d *dispatcher) enqueue(due time.Time) {
	measuring := !due.Before(d.measureStart)
	queued := time.Now()
	select {
	case d.jobs <- job{queued: queued, measured: measuring}:
		if measuring {
			d.lags = append(d.lags, queued.Sub(due))
		}
	default:
		if measuring {
			d.dropped++
		}
	}
}
