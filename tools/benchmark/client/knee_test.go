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
	"testing"
	"time"
)

import (
	"github.com/stretchr/testify/assert"
)

import (
	"dubbo.apache.org/dubbo-go/v3/tools/benchmark/client/engine"
)

func msDur(v float64) time.Duration {
	return time.Duration(v * float64(time.Millisecond))
}

// rampStep builds a step at rate whose achieved QPS is ok or 80% of it.
func rampStep(rate float64, ok bool) (*Step, *engine.Statistics) {
	qps := rate
	if !ok {
		qps = rate * 0.8
	}
	st := &engine.Statistics{TargetQPS: rate, OfferedQPS: rate, QPS: qps, Success: 1000, Total: 1000}
	return &Step{TargetQPS: rate, QPS: qps}, st
}

func runSearch(confirm int, healthy ...bool) (*Knee, int) {
	k := newKneeSearch(engine.DefaultKneeCriteria(), confirm)
	for i, ok := range healthy {
		step, st := rampStep(float64(1000*(i+1)), ok)
		if k.add(step, st) {
			knee, _ := k.result()
			return knee, i + 1
		}
	}
	knee, _ := k.result()
	return knee, len(healthy)
}

func TestKneeSearchConfirmsTheKnee(t *testing.T) {
	knee, ran := runSearch(1, true, true, false, false, false)
	assert.Equal(t, 4, ran, "stops once the step after the knee is saturated too")
	assert.True(t, knee.Found)
	assert.True(t, knee.Confirmed)
	assert.Equal(t, 2, knee.Step)
	assert.InDelta(t, 3000, knee.Rate, 1e-9)
	assert.InDelta(t, 2000, knee.LastHealthyRate, 1e-9)
	assert.Contains(t, knee.Reason, "achieved")
}

func TestKneeSearchResetsOnAHealthyStep(t *testing.T) {
	knee, ran := runSearch(1, true, false, true, true, false, false)
	assert.Equal(t, 6, ran)
	assert.True(t, knee.Found)
	assert.Equal(t, 4, knee.Step, "the saturated step followed by a healthy one was noise")
}

func TestKneeSearchUnconfirmedAtTheEnd(t *testing.T) {
	knee, _ := runSearch(1, true, true, false)
	assert.True(t, knee.Found)
	assert.False(t, knee.Confirmed)
	assert.Equal(t, 2, knee.Step)
}

func TestKneeSearchKneeAtTheFirstStep(t *testing.T) {
	knee, ran := runSearch(0, false, false)
	assert.Equal(t, 1, ran, "confirm 0 stops at the first saturated step")
	assert.True(t, knee.Found)
	assert.True(t, knee.Confirmed)
	assert.Equal(t, 0, knee.Step)
	assert.Zero(t, knee.LastHealthyRate)
}

func TestKneeSearchNoKnee(t *testing.T) {
	knee, _ := runSearch(1, true, true, true)
	assert.False(t, knee.Found)
}

func TestKneeSearchLatencyKnee(t *testing.T) {
	k := newKneeSearch(engine.DefaultKneeCriteria(), 1)
	for i, p99 := range []float64{2, 3, 6, 8} {
		rate := float64(1000 * (i + 1))
		st := &engine.Statistics{TargetQPS: rate, OfferedQPS: rate, QPS: rate, Success: 1, Total: 1, P99: msDur(p99)}
		k.add(&Step{TargetQPS: rate}, st)
	}
	knee, latency := k.result()
	assert.False(t, knee.Found, "latency alone does not make a capacity knee")
	if assert.NotNil(t, latency) {
		assert.Equal(t, 2, latency.Step)
		assert.InDelta(t, 3000, latency.Rate, 1e-9)
	}
}
