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
	"testing"
	"time"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseRates(t *testing.T) {
	rates, err := ParseRates("1000:4000:1000")
	require.NoError(t, err)
	assert.Equal(t, []float64{1000, 2000, 3000, 4000}, rates)

	rates, err = ParseRates("500, 1000,4000")
	require.NoError(t, err)
	assert.Equal(t, []float64{500, 1000, 4000}, rates)

	rates, err = ParseRates("0.5:1.5:0.5")
	require.NoError(t, err)
	assert.Equal(t, []float64{0.5, 1, 1.5}, rates)

	for _, bad := range []string{"", "a,b", "1000,500", "0,100", "1000:500:100", "100:1000:0", "1:2:x",
		"1000:inf:1000", "1000:NaN:1000", "NaN", "1,Inf", "1:100000:1"} {
		_, err := ParseRates(bad)
		assert.Error(t, err, bad)
	}
}

func TestKneeCriteriaSaturated(t *testing.T) {
	c := DefaultKneeCriteria()

	healthy := &Statistics{TargetQPS: 2000, QPS: 1990, Total: 2000, Success: 2000, P99: 30 * time.Millisecond}
	sat, reason := c.Saturated(healthy)
	assert.False(t, sat, reason)

	cases := map[string]*Statistics{
		"achieved": {TargetQPS: 2000, OfferedQPS: 2000, QPS: 1800, Total: 2000, Success: 2000},
		"error":    {TargetQPS: 2000, QPS: 2000, Total: 2000, Success: 1960, Failure: 20, Dropped: 20},
		"lag":      {TargetQPS: 2000, QPS: 2000, Total: 2000, Success: 2000, DispatchLagP50: 3 * time.Millisecond},
	}
	for want, step := range cases {
		sat, reason := c.Saturated(step)
		assert.True(t, sat, want)
		assert.Contains(t, reason, want)
	}
}

func TestKneeCriteriaComparesWithOfferedRate(t *testing.T) {
	c := DefaultKneeCriteria()
	// Poisson arrivals offered 1880 instead of 2000; all of them completed.
	step := &Statistics{TargetQPS: 2000, OfferedQPS: 1880, QPS: 1875, Total: 1880, Success: 1880}
	sat, reason := c.Saturated(step)
	assert.False(t, sat, reason)
}

func TestKneeCriteriaLatencyDegraded(t *testing.T) {
	c := DefaultKneeCriteria()
	base := &Statistics{P99: 2 * time.Millisecond}

	degraded, reason := c.LatencyDegraded(base, &Statistics{P99: 5 * time.Millisecond})
	assert.True(t, degraded)
	assert.Contains(t, reason, "P99")

	degraded, _ = c.LatencyDegraded(base, &Statistics{P99: 3 * time.Millisecond})
	assert.False(t, degraded)
	degraded, _ = c.LatencyDegraded(base, base)
	assert.False(t, degraded)
	degraded, _ = c.LatencyDegraded(nil, base)
	assert.False(t, degraded)

	// Three times a 200us baseline, yet within the 1ms floor.
	small := &Statistics{P99: 200 * time.Microsecond}
	degraded, _ = c.LatencyDegraded(small, &Statistics{P99: 600 * time.Microsecond})
	assert.False(t, degraded)
}
