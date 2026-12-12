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
	"strconv"
	"strings"
	"time"
)

// MaxRampSteps bounds the number of rates a ramp may have.
const MaxRampSteps = 1000

// ParseRates parses a ramp: either a comma-separated list ("1000,2000,4000")
// or start:stop:step ("1000:10000:1000", stop included). Rates must be
// positive, finite and increasing, and at most MaxRampSteps.
func ParseRates(spec string) ([]float64, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil, fmt.Errorf("empty rate list")
	}
	var (
		rates []float64
		err   error
	)
	if parts := strings.Split(spec, ":"); len(parts) == 3 {
		rates, err = parseRange(spec, parts)
	} else {
		rates, err = parseList(spec)
	}
	if err != nil {
		return nil, err
	}
	if len(rates) > MaxRampSteps {
		return nil, fmt.Errorf("invalid ramp %q: more than %d steps", spec, MaxRampSteps)
	}
	return rates, checkIncreasing(rates)
}

// parseRange expands start:stop:step, stop included.
func parseRange(spec string, parts []string) ([]float64, error) {
	var nums [3]float64
	for i, p := range parts {
		v, err := parseFinite(p)
		if err != nil {
			return nil, fmt.Errorf("invalid ramp %q: %w", spec, err)
		}
		nums[i] = v
	}
	startRate, stopRate, step := nums[0], nums[1], nums[2]
	if step <= 0 || stopRate < startRate {
		return nil, fmt.Errorf("invalid ramp %q: want start:stop:step with stop >= start and step > 0", spec)
	}
	if (stopRate-startRate)/step >= MaxRampSteps {
		return nil, fmt.Errorf("invalid ramp %q: more than %d steps", spec, MaxRampSteps)
	}
	var rates []float64
	for i := 0; ; i++ {
		r := startRate + float64(i)*step
		if r > stopRate+step*1e-9 {
			return rates, nil
		}
		rates = append(rates, r)
	}
}

// parseList parses comma-separated rates.
func parseList(spec string) ([]float64, error) {
	var rates []float64
	for p := range strings.SplitSeq(spec, ",") {
		v, err := parseFinite(p)
		if err != nil {
			return nil, fmt.Errorf("invalid rate %q: %w", p, err)
		}
		rates = append(rates, v)
	}
	return rates, nil
}

func checkIncreasing(rates []float64) error {
	for i, r := range rates {
		if r <= 0 {
			return fmt.Errorf("rate must be positive, got %v", r)
		}
		if i > 0 && r <= rates[i-1] {
			return fmt.Errorf("rates must increase, got %v after %v", r, rates[i-1])
		}
	}
	return nil
}

func parseFinite(s string) (float64, error) {
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return 0, err
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, fmt.Errorf("%q is not a finite number", s)
	}
	return v, nil
}

// KneeCriteria decides when a ramp step stops keeping up with its target
// (the capacity knee) and when its latency degrades (the latency knee).
type KneeCriteria struct {
	// MinAchievedRatio is the lowest QPS / OfferedQPS a healthy step reaches.
	MinAchievedRatio float64
	// MaxErrorRate is the highest (failures + drops) / total of a healthy step.
	MaxErrorRate float64
	// MaxDispatchLagP50 marks a step whose schedule the client itself could
	// not keep. Such a step measures the client, not the service. The median
	// is used because timer wake-up jitter alone inflates the tail.
	MaxDispatchLagP50 time.Duration
	// MaxP99Growth is how many times the first step's P99 a step may reach
	// before its latency counts as degraded. P99GrowthFloor keeps
	// sub-millisecond jitter from tripping it: a step also has to exceed the
	// first step's P99 by this much.
	MaxP99Growth   float64
	P99GrowthFloor time.Duration
}

// DefaultKneeCriteria returns the thresholds documented in the README.
func DefaultKneeCriteria() KneeCriteria {
	return KneeCriteria{
		MinAchievedRatio:  0.95,
		MaxErrorRate:      0.01,
		MaxDispatchLagP50: time.Millisecond,
		MaxP99Growth:      2,
		P99GrowthFloor:    time.Millisecond,
	}
}

// Saturated reports whether step no longer delivers its target rate, and
// why: throughput falls short, calls fail or drop, or the client cannot keep
// the schedule.
func (c KneeCriteria) Saturated(step *Statistics) (bool, string) {
	var reasons []string
	if step.DispatchLagP50 > c.MaxDispatchLagP50 {
		reasons = append(reasons, fmt.Sprintf("client dispatch lag P50 %.3fms exceeds %.3fms",
			ms(step.DispatchLagP50), ms(c.MaxDispatchLagP50)))
	}
	offered := step.OfferedQPS
	if offered == 0 {
		offered = step.TargetQPS
	}
	if offered > 0 && step.QPS < offered*c.MinAchievedRatio {
		reasons = append(reasons, fmt.Sprintf("achieved %.0f of %.0f offered QPS (below %.0f%%)",
			step.QPS, offered, c.MinAchievedRatio*100))
	}
	if rate := step.ErrorRate(); rate > c.MaxErrorRate {
		reasons = append(reasons, fmt.Sprintf("error rate %.2f%% exceeds %.2f%%", rate*100, c.MaxErrorRate*100))
	}
	return len(reasons) > 0, strings.Join(reasons, "; ")
}

// LatencyDegraded reports whether step's P99 has grown past the limit set by
// baseline, the first step of the ramp. P99 rises with utilization well
// before throughput saturates, so this marks the latency knee only.
func (c KneeCriteria) LatencyDegraded(baseline, step *Statistics) (bool, string) {
	if baseline == nil || baseline == step {
		return false, ""
	}
	limit := max(time.Duration(float64(baseline.P99)*c.MaxP99Growth), baseline.P99+c.P99GrowthFloor)
	if step.P99 <= limit {
		return false, ""
	}
	return true, fmt.Sprintf("P99 %.2fms exceeds %.2fms (first step %.2fms)",
		ms(step.P99), ms(limit), ms(baseline.P99))
}
