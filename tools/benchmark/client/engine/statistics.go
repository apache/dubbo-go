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
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

const separator = "========================================"

// shard holds the samples recorded by one goroutine, so recording takes no
// lock. Shards are merged after their goroutine has stopped.
type shard struct {
	latencies        []time.Duration // successful calls
	failureLatencies []time.Duration
	// windowSuccess counts successes that completed inside the window.
	windowSuccess int64
}

func (s *shard) record(latency time.Duration, err error, completedInWindow bool) {
	if err != nil {
		s.failureLatencies = append(s.failureLatencies, latency)
		return
	}
	s.latencies = append(s.latencies, latency)
	if completedInWindow {
		s.windowSuccess++
	}
}

// Statistics summarizes one measurement window.
//
// Latency percentiles cover successful calls only. In open-loop runs the
// latency of a call starts when the scheduler queues it, so time spent
// waiting for a free worker is included.
type Statistics struct {
	// TargetQPS is the scheduled arrival rate; zero in closed-loop runs.
	TargetQPS float64
	// OfferedQPS is the rate of the calls actually scheduled inside the
	// window, which differs from TargetQPS by the noise of Poisson arrivals.
	// Zero in closed-loop runs.
	OfferedQPS float64
	// QPS is the number of successful calls completed per second of the
	// window.
	QPS float64
	// MeasureStart is when the window opened; it closes Window later.
	MeasureStart time.Time
	Window       time.Duration
	// Interrupted is set when the run was canceled before its window ended.
	Interrupted bool

	Success int64
	Failure int64
	// Dropped counts scheduled calls that found every worker busy and the
	// queue full. Only open-loop runs drop calls.
	Dropped int64
	// Total is Success + Failure + Dropped. In open-loop runs it counts the
	// calls scheduled inside the window; in closed-loop runs, the calls
	// completed inside it.
	Total int64
	// SuccessRate is Success / Total in percent.
	SuccessRate float64

	Min  time.Duration
	Avg  time.Duration
	P50  time.Duration
	P90  time.Duration
	P95  time.Duration
	P99  time.Duration
	P999 time.Duration
	Max  time.Duration

	// DispatchLag is how late the open-loop scheduler queued calls against
	// their scheduled time. A growing median means the client itself cannot
	// keep up with the target rate; a long tail alone is timer jitter.
	DispatchLagP50 time.Duration
	DispatchLagP99 time.Duration
	DispatchLagMax time.Duration

	// FailureP99 and FailureMax describe how long failed calls took, so a
	// tail of timeouts stays visible next to the success percentiles.
	FailureP99 time.Duration
	FailureMax time.Duration
}

// ErrorRate returns (Failure + Dropped) / Total as a fraction.
func (s *Statistics) ErrorRate() float64 {
	if s.Total == 0 {
		return 0
	}
	return float64(s.Failure+s.Dropped) / float64(s.Total)
}

func computeStatistics(shards []*shard, dropped int64, lags []time.Duration, window time.Duration, target float64) *Statistics {
	s := &Statistics{TargetQPS: target, Window: window, Dropped: dropped}

	var latencies, failures []time.Duration
	var windowSuccess int64
	for _, sh := range shards {
		latencies = append(latencies, sh.latencies...)
		failures = append(failures, sh.failureLatencies...)
		windowSuccess += sh.windowSuccess
	}

	s.Success = int64(len(latencies))
	s.Failure = int64(len(failures))
	s.Total = s.Success + s.Failure + s.Dropped
	if s.Total > 0 {
		s.SuccessRate = float64(s.Success) / float64(s.Total) * 100
	}
	if window > 0 {
		s.QPS = float64(windowSuccess) / window.Seconds()
		if target > 0 {
			s.OfferedQPS = float64(s.Total) / window.Seconds()
		}
	}
	if len(failures) > 0 {
		slices.Sort(failures)
		s.FailureP99 = percentile(failures, 0.99)
		s.FailureMax = failures[len(failures)-1]
	}

	if len(latencies) > 0 {
		slices.Sort(latencies)
		var sum time.Duration
		for _, l := range latencies {
			sum += l
		}
		s.Min = latencies[0]
		s.Max = latencies[len(latencies)-1]
		s.Avg = sum / time.Duration(len(latencies))
		s.P50 = percentile(latencies, 0.50)
		s.P90 = percentile(latencies, 0.90)
		s.P95 = percentile(latencies, 0.95)
		s.P99 = percentile(latencies, 0.99)
		s.P999 = percentile(latencies, 0.999)
	}

	if len(lags) > 0 {
		slices.Sort(lags)
		s.DispatchLagP50 = percentile(lags, 0.50)
		s.DispatchLagP99 = percentile(lags, 0.99)
		s.DispatchLagMax = lags[len(lags)-1]
	}
	return s
}

// Percentile returns the nearest-rank p quantile (0 < p <= 1) of sorted,
// which must be non-empty and in ascending order.
func Percentile(sorted []time.Duration, p float64) time.Duration {
	return percentile(sorted, p)
}

// percentile returns the nearest-rank percentile of sorted values.
func percentile(sorted []time.Duration, p float64) time.Duration {
	index := int(math.Ceil(float64(len(sorted))*p)) - 1
	return sorted[min(max(index, 0), len(sorted)-1)]
}

func ms(d time.Duration) float64 {
	return float64(d) / float64(time.Millisecond)
}

func (s *Statistics) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "\n%s\n          Benchmark Report\n%s\n", separator, separator)
	if s.TargetQPS > 0 {
		fmt.Fprintf(&b, "Target QPS:      %.2f\n", s.TargetQPS)
		fmt.Fprintf(&b, "Offered QPS:     %.2f\n", s.OfferedQPS)
	}
	fmt.Fprintf(&b, "QPS:             %.2f\n", s.QPS)
	fmt.Fprintf(&b, "Success Rate:    %.2f%%\n", s.SuccessRate)
	fmt.Fprintf(&b, "Total Requests:  %d\n", s.Total)
	fmt.Fprintf(&b, "Success:         %d\n", s.Success)
	fmt.Fprintf(&b, "Failure:         %d\n", s.Failure)
	if s.TargetQPS > 0 {
		fmt.Fprintf(&b, "Dropped:         %d\n", s.Dropped)
	}
	fmt.Fprintf(&b, "----------------------------------------\nLatency(ms):\n")
	fmt.Fprintf(&b, "  Min:           %.2f\n", ms(s.Min))
	fmt.Fprintf(&b, "  Avg:           %.2f\n", ms(s.Avg))
	fmt.Fprintf(&b, "  P50:           %.2f\n", ms(s.P50))
	fmt.Fprintf(&b, "  P90:           %.2f\n", ms(s.P90))
	fmt.Fprintf(&b, "  P95:           %.2f\n", ms(s.P95))
	fmt.Fprintf(&b, "  P99:           %.2f\n", ms(s.P99))
	fmt.Fprintf(&b, "  P99.9:         %.2f\n", ms(s.P999))
	fmt.Fprintf(&b, "  Max:           %.2f\n", ms(s.Max))
	if s.Failure > 0 {
		fmt.Fprintf(&b, "Failed calls(ms): P99 %.2f  Max %.2f\n", ms(s.FailureP99), ms(s.FailureMax))
	}
	if s.TargetQPS > 0 {
		fmt.Fprintf(&b, "Dispatch lag(ms): P50 %.3f  P99 %.3f  Max %.3f\n",
			ms(s.DispatchLagP50), ms(s.DispatchLagP99), ms(s.DispatchLagMax))
	}
	b.WriteString(separator)
	return b.String()
}
