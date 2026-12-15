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
	"math/rand/v2"
	"sync"
	"time"
)

import (
	"github.com/dubbogo/gost/log/logger"
)

// BenchmarkFunc performs one call. The engine measures its latency.
type BenchmarkFunc func(ctx context.Context) error

// Engine runs a closed-loop benchmark: each worker sends its next call as
// soon as the previous one returns, so the offered load follows the
// service's speed. Use RunOpenLoop to offer a fixed arrival rate instead.
// An Engine runs once.
type Engine struct {
	concurrency    int
	warmupDuration time.Duration
	testDuration   time.Duration
	requestTimeout time.Duration
	startJitter    time.Duration

	ctx      context.Context
	cancel   context.CancelFunc
	stopChan chan struct{}
	stopOnce sync.Once
}

func NewEngine(concurrency int, warmupDuration, testDuration, requestTimeout time.Duration) *Engine {
	ctx, cancel := context.WithCancel(context.Background())
	return &Engine{
		concurrency:    concurrency,
		warmupDuration: warmupDuration,
		testDuration:   testDuration,
		requestTimeout: requestTimeout,
		ctx:            ctx,
		cancel:         cancel,
		stopChan:       make(chan struct{}),
	}
}

// SetStartJitter delays the first call of each worker by a random part of
// jitter, so workers that start together do not run in lockstep. The delay
// sits outside the call's timeout and latency. Call it before Run.
func (e *Engine) SetStartJitter(jitter time.Duration) {
	e.startJitter = jitter
}

// Run warms up, measures for the test duration and returns the statistics of
// the calls that completed inside the measurement window. Stop ends the run
// early; the window then ends at the moment Stop was called.
func (e *Engine) Run(benchmarkFunc BenchmarkFunc) *Statistics {
	start := time.Now()
	measureStart := start.Add(e.warmupDuration)
	measureEnd := measureStart.Add(e.testDuration)

	logger.Info("[INFO] Starting warmup...")
	shards := make([]*shard, e.concurrency)
	var wg sync.WaitGroup
	for i := range shards {
		sh := &shard{}
		shards[i] = sh
		wg.Go(func() {
			e.worker(benchmarkFunc, sh, measureStart, measureEnd)
		})
	}

	warmup := time.NewTimer(e.warmupDuration)
	select {
	case <-warmup.C:
		logger.Info("[INFO] Warmup completed, starting benchmark...")
	case <-e.stopChan:
	}
	warmup.Stop()

	timer := time.NewTimer(time.Until(measureEnd))
	select {
	case <-timer.C:
	case <-e.stopChan:
	}
	timer.Stop()
	end := time.Now()
	if end.After(measureEnd) {
		end = measureEnd
	}

	e.Stop()
	wg.Wait()
	logger.Info("[INFO] Benchmark completed")

	window := max(end.Sub(measureStart), 0)
	stats := computeStatistics(shards, 0, nil, window, 0)
	stats.Interrupted = end.Before(measureEnd)
	stats.MeasureStart = measureStart
	return stats
}

func (e *Engine) worker(benchmarkFunc BenchmarkFunc, sh *shard, measureStart, measureEnd time.Time) {
	if e.startJitter > 0 && !e.wait(rand.N(e.startJitter)) {
		return
	}
	for {
		select {
		case <-e.stopChan:
			return
		default:
		}
		ctx, cancel := context.WithTimeout(e.ctx, e.requestTimeout)
		begin := time.Now()
		err := benchmarkFunc(ctx)
		done := time.Now()
		cancel()

		select {
		case <-e.stopChan:
			// Stop aborts calls in flight; they say nothing about the service.
			return
		default:
		}
		if !done.Before(measureStart) && done.Before(measureEnd) {
			sh.record(done.Sub(begin), err, true)
		}
	}
}

// wait sleeps for d and reports false when Stop came first.
func (e *Engine) wait(d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-e.stopChan:
		return false
	}
}

// Stop ends the run and aborts calls still in flight. It is safe to call more
// than once and from another goroutine.
func (e *Engine) Stop() {
	e.stopOnce.Do(func() {
		close(e.stopChan)
		e.cancel()
	})
}
