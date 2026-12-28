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
	"errors"
	"math"
	"sync/atomic"
	"testing"
	"time"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func openConfig(rate float64, d time.Duration) OpenLoopConfig {
	return OpenLoopConfig{
		Rate:    rate,
		Arrival: ArrivalConstant,
		// Enough workers that a stall of a slow, race-instrumented CI
		// machine does not drop calls.
		MaxInFlight:    1024,
		Duration:       d,
		RequestTimeout: time.Second,
		Seed:           1,
	}
}

func TestRunOpenLoopKeepsTheTargetRate(t *testing.T) {
	for _, arrival := range []string{ArrivalConstant, ArrivalPoisson} {
		t.Run(arrival, func(t *testing.T) {
			cfg := openConfig(2000, 500*time.Millisecond)
			cfg.Arrival = arrival
			stats, err := RunOpenLoop(context.Background(), cfg, func(context.Context) error { return nil })
			require.NoError(t, err)

			// 2000/s for 0.5s schedules about 1000 calls.
			assert.InDelta(t, 1000, stats.Total, 250)
			assert.LessOrEqual(t, stats.Dropped, stats.Total/100)
			assert.Equal(t, stats.Total, stats.Success+stats.Dropped)
			assert.InDelta(t, 2000, stats.QPS, 500)
			assert.InDelta(t, 2000.0, stats.TargetQPS, 1e-9)
			assert.InDelta(t, float64(stats.Total)/0.5, stats.OfferedQPS, 1e-6)
			assert.False(t, stats.Interrupted)
		})
	}
}

func TestRunOpenLoopCountsQueueingAndDrops(t *testing.T) {
	// One worker serving 10ms calls handles 100/s; 400/s is offered. The
	// queue (one slot) fills, later calls drop, and queued calls wait.
	cfg := openConfig(400, 400*time.Millisecond)
	cfg.MaxInFlight = 1
	stats, err := RunOpenLoop(context.Background(), cfg, func(context.Context) error {
		time.Sleep(10 * time.Millisecond)
		return nil
	})
	require.NoError(t, err)

	assert.Positive(t, stats.Dropped)
	assert.Less(t, stats.QPS, 200.0)
	// Latency starts at the scheduled send time, so it exceeds the service
	// time once calls wait in the queue.
	assert.Greater(t, stats.Max, 15*time.Millisecond)
	assert.Equal(t, stats.Total, stats.Success+stats.Failure+stats.Dropped)
}

func TestRunOpenLoopSeparatesFailures(t *testing.T) {
	var n atomic.Int64
	stats, err := RunOpenLoop(context.Background(), openConfig(1000, 300*time.Millisecond), func(context.Context) error {
		if n.Add(1)%2 == 0 {
			// An immediate error can finish in the same clock tick. Give
			// failed calls measurable latency for the FailureMax assertion.
			time.Sleep(time.Millisecond)
			return errors.New("boom")
		}
		return nil
	})
	require.NoError(t, err)

	assert.Positive(t, stats.Failure)
	assert.Positive(t, stats.Success)
	assert.InDelta(t, stats.Success, stats.Failure, 2)
	completed := float64(stats.Success + stats.Failure)
	assert.InDelta(t, 0.5, float64(stats.Success)/completed, 0.02)
	assert.Positive(t, stats.FailureMax)
	assert.GreaterOrEqual(t, stats.FailureMax, stats.FailureP99)
}

func TestRunOpenLoopExcludesWarmup(t *testing.T) {
	cfg := openConfig(1000, 200*time.Millisecond)
	cfg.Warmup = 200 * time.Millisecond
	var calls atomic.Int64
	stats, err := RunOpenLoop(context.Background(), cfg, func(context.Context) error {
		calls.Add(1)
		return nil
	})
	require.NoError(t, err)

	assert.InDelta(t, 400, calls.Load(), 100)
	assert.InDelta(t, 200, stats.Total, 60)
	assert.Equal(t, 200*time.Millisecond, stats.Window)
}

func TestRunOpenLoopStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	stats, err := RunOpenLoop(ctx, openConfig(500, 10*time.Second), func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	})
	require.NoError(t, err)

	assert.Less(t, time.Since(start), 2*time.Second)
	assert.Less(t, stats.Window, time.Second)
	assert.True(t, stats.Interrupted)
	// Calls aborted by the cancellation say nothing about the service.
	assert.Zero(t, stats.Failure)
}

func TestRunOpenLoopCountsQPSInsideTheWindow(t *testing.T) {
	// Every call takes 100ms, so the calls scheduled in the last 100ms of
	// the window complete after it: they count as offered, not as QPS.
	cfg := openConfig(1000, 300*time.Millisecond)
	stats, err := RunOpenLoop(context.Background(), cfg, func(context.Context) error {
		time.Sleep(100 * time.Millisecond)
		return nil
	})
	require.NoError(t, err)

	assert.InDelta(t, 1000, stats.OfferedQPS, 150)
	assert.Less(t, stats.QPS, stats.OfferedQPS*0.85)
	assert.Equal(t, stats.Total, stats.Success+stats.Dropped)
}

func TestRunOpenLoopCountsWarmupCallsEndingInTheWindow(t *testing.T) {
	// With a warmup longer than a call, the calls crossing the start of the
	// window make up for those crossing its end, so QPS meets the offered
	// rate. Counting only the calls scheduled in the window would lose the
	// last 100ms of it, a quarter.
	cfg := openConfig(1000, 400*time.Millisecond)
	cfg.Warmup = 200 * time.Millisecond
	stats, err := RunOpenLoop(context.Background(), cfg, func(context.Context) error {
		time.Sleep(100 * time.Millisecond)
		return nil
	})
	require.NoError(t, err)

	assert.GreaterOrEqual(t, stats.QPS, stats.OfferedQPS*0.9)
	// Latency and outcomes still cover the calls scheduled in the window.
	assert.Equal(t, stats.Total, stats.Success+stats.Dropped)
}

func TestRunOpenLoopWaitsOutTheWindow(t *testing.T) {
	// At 1/s the only arrival of a 300ms window comes at its start; the run
	// still lasts the whole window.
	start := time.Now()
	stats, err := RunOpenLoop(context.Background(), openConfig(1, 300*time.Millisecond), func(context.Context) error { return nil })
	require.NoError(t, err)

	assert.GreaterOrEqual(t, time.Since(start), 300*time.Millisecond)
	assert.Equal(t, int64(1), stats.Total)
	assert.False(t, stats.Interrupted)

	// A cancellation after the last arrival ends the window early.
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	stats, err = RunOpenLoop(ctx, openConfig(1, 10*time.Second), func(context.Context) error { return nil })
	require.NoError(t, err)
	assert.True(t, stats.Interrupted)
	assert.Less(t, stats.Window, time.Second)
}

func TestRunOpenLoopRejectsInvalidConfig(t *testing.T) {
	ok := func(context.Context) error { return nil }
	for name, mutate := range map[string]func(*OpenLoopConfig){
		"rate":      func(c *OpenLoopConfig) { c.Rate = 0 },
		"NaN rate":  func(c *OpenLoopConfig) { c.Rate = math.NaN() },
		"Inf rate":  func(c *OpenLoopConfig) { c.Rate = math.Inf(1) },
		"warmup":    func(c *OpenLoopConfig) { c.Warmup = -time.Second },
		"arrival":   func(c *OpenLoopConfig) { c.Arrival = "bursty" },
		"in-flight": func(c *OpenLoopConfig) { c.MaxInFlight = 0 },
		"duration":  func(c *OpenLoopConfig) { c.Duration = 0 },
		"timeout":   func(c *OpenLoopConfig) { c.RequestTimeout = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			cfg := openConfig(100, time.Second)
			mutate(&cfg)
			_, err := RunOpenLoop(context.Background(), cfg, ok)
			assert.Error(t, err)
		})
	}
}

func TestEngineMeasuresOnlyTheWindow(t *testing.T) {
	var calls atomic.Int64
	e := NewEngine(4, 100*time.Millisecond, 200*time.Millisecond, time.Second)
	stats := e.Run(func(context.Context) error {
		calls.Add(1)
		time.Sleep(time.Millisecond)
		return nil
	})

	assert.Equal(t, 200*time.Millisecond, stats.Window)
	assert.Positive(t, stats.Success)
	assert.Less(t, stats.Success, calls.Load())
	assert.InDelta(t, float64(stats.Success)/0.2, stats.QPS, 1)
	assert.GreaterOrEqual(t, stats.Min, time.Millisecond)
}

func TestEngineStopEndsTheWindowEarly(t *testing.T) {
	e := NewEngine(2, 0, 10*time.Second, time.Second)
	go func() {
		time.Sleep(100 * time.Millisecond)
		e.Stop()
	}()
	start := time.Now()
	stats := e.Run(func(ctx context.Context) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Millisecond):
			return nil
		}
	})

	assert.Less(t, time.Since(start), 2*time.Second)
	assert.Less(t, stats.Window, time.Second)
	assert.True(t, stats.Interrupted)
	assert.Zero(t, stats.Failure)
}

func TestPercentileIsNearestRank(t *testing.T) {
	values := make([]time.Duration, 100)
	for i := range values {
		values[i] = time.Duration(i + 1)
	}
	assert.Equal(t, time.Duration(50), percentile(values, 0.50))
	assert.Equal(t, time.Duration(99), percentile(values, 0.99))
	assert.Equal(t, time.Duration(100), percentile(values, 1))
	assert.Equal(t, time.Duration(1), percentile(values, 0))
	assert.Equal(t, time.Duration(7), percentile([]time.Duration{7}, 0.99))
}

func TestEngineStartJitterSitsOutsideTheCall(t *testing.T) {
	// Each worker first waits up to 1s while the call timeout is 100ms: a
	// delay inside the call would fail most first calls.
	e := NewEngine(8, 0, 1200*time.Millisecond, 100*time.Millisecond)
	e.SetStartJitter(time.Second)
	stats := e.Run(func(ctx context.Context) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Millisecond):
			return nil
		}
	})

	assert.Positive(t, stats.Success)
	assert.Zero(t, stats.Failure)
}

func TestEngineStopEndsTheStartJitter(t *testing.T) {
	var calls atomic.Int64
	e := NewEngine(4, 0, 10*time.Second, time.Second)
	e.SetStartJitter(time.Hour)
	go func() {
		time.Sleep(50 * time.Millisecond)
		e.Stop()
	}()
	start := time.Now()
	e.Run(func(context.Context) error {
		calls.Add(1)
		return nil
	})

	assert.Less(t, time.Since(start), 2*time.Second)
	assert.Zero(t, calls.Load())
}
