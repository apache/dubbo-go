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

package main

import (
	"dubbo.apache.org/dubbo-go/v3/tools/benchmark/client/engine"
)

// kneeSearch follows a ramp step by step and finds its capacity knee (the
// first saturated step, confirmed by the steps after it) and its latency knee
// (the first step whose P99 degraded).
type kneeSearch struct {
	criteria engine.KneeCriteria
	// confirm is how many saturated steps must follow the first one.
	confirm int

	steps   []*Step
	first   *engine.Statistics
	latency *LatencyKnee
	// candidate is the first step of the current run of saturated steps; a
	// healthy step after it means the saturation was noise.
	candidate int
}

func newKneeSearch(criteria engine.KneeCriteria, confirm int) *kneeSearch {
	return &kneeSearch{criteria: criteria, confirm: confirm, candidate: -1}
}

// add judges a completed step and reports whether the ramp can stop because
// the knee is confirmed. Interrupted steps must not be added.
func (k *kneeSearch) add(step *Step, stats *engine.Statistics) (stop bool) {
	i := len(k.steps)
	k.steps = append(k.steps, step)
	if k.first == nil {
		k.first = stats
	}

	if degraded, reason := k.criteria.LatencyDegraded(k.first, stats); degraded {
		step.LatencyDegraded = true
		step.LatencyReason = reason
		if k.latency == nil {
			k.latency = &LatencyKnee{Step: i, Rate: step.TargetQPS, Reason: reason}
		}
	}

	if saturated, reason := k.criteria.Saturated(stats); saturated {
		step.Saturated = true
		step.SaturatedReason = reason
		if k.candidate < 0 {
			k.candidate = i
		}
	} else {
		k.candidate = -1
	}
	return k.candidate >= 0 && i-k.candidate >= k.confirm
}

// result returns the capacity knee and the latency knee (nil when no step
// degraded).
func (k *kneeSearch) result() (*Knee, *LatencyKnee) {
	knee := &Knee{}
	if k.candidate < 0 {
		return knee, k.latency
	}
	s := k.steps[k.candidate]
	knee.Found = true
	knee.Confirmed = len(k.steps)-1-k.candidate >= k.confirm
	knee.Step = k.candidate
	knee.Rate = s.TargetQPS
	knee.Reason = s.SaturatedReason
	knee.Bottleneck = s.Bottleneck
	if k.candidate > 0 {
		prev := k.steps[k.candidate-1]
		knee.LastHealthyRate = prev.TargetQPS
		knee.LastHealthyQPS = prev.QPS
	}
	return knee, k.latency
}
