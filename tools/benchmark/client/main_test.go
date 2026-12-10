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
	"github.com/stretchr/testify/require"
)

func TestJudge(t *testing.T) {
	pinned := host{CPUs: 4}
	idle := &SideResult{CPUCores: 0.5, CPUUtil: 0.25, GOMAXPROCS: 2}
	busy := &SideResult{CPUCores: 1.9, CPUUtil: 0.95, GOMAXPROCS: 2}
	lag := time.Millisecond

	assert.Equal(t, "server", judge(idle, busy, 0, lag, pinned).Bottleneck)
	assert.Equal(t, "client", judge(busy, idle, 0, lag, pinned).Bottleneck)
	assert.Equal(t, "both", judge(busy, busy, 0, lag, pinned).Bottleneck)

	lagged := judge(idle, idle, 5*time.Millisecond, lag, pinned)
	assert.Equal(t, "client", lagged.Bottleneck)
	assert.Contains(t, lagged.Reason, "dispatch lag")

	neither := judge(idle, idle, 0, lag, pinned)
	assert.Equal(t, "neither", neither.Bottleneck)
	assert.Contains(t, neither.Reason, "--mutex-profile-fraction")

	unknown := judge(idle, &SideResult{CPUCores: 3}, 0, lag, pinned)
	assert.Equal(t, "neither", unknown.Bottleneck)
	assert.Contains(t, unknown.Reason, "unknown")
	assert.Equal(t, "neither", judge(idle, nil, 0, lag, pinned).Bottleneck)
}

func TestJudgeNamesTheProbableSide(t *testing.T) {
	pinned := host{CPUs: 4}
	idle := &SideResult{CPUCores: 1.2, CPUUtil: 0.6, GOMAXPROCS: 2}
	high := &SideResult{CPUCores: 1.68, CPUUtil: 0.84, GOMAXPROCS: 2}

	v := judge(high, idle, 0, time.Millisecond, pinned)
	assert.Equal(t, "client", v.Bottleneck)
	assert.Contains(t, v.Reason, "probably")

	v = judge(idle, high, 0, time.Millisecond, pinned)
	assert.Equal(t, "server", v.Bottleneck)
	assert.Contains(t, v.Reason, "probably")
}

func TestJudgeSharedHost(t *testing.T) {
	shared := host{CPUs: 8, Shared: true}
	// Each side has GOMAXPROCS 8 and uses half of it; together they use the
	// whole machine.
	half := &SideResult{CPUCores: 3.9, CPUUtil: 0.49, GOMAXPROCS: 8}
	v := judge(half, half, 0, time.Millisecond, shared)
	assert.Equal(t, "host", v.Bottleneck)
	assert.Contains(t, v.Reason, "share 8 CPUs")

	light := &SideResult{CPUCores: 1, CPUUtil: 0.125, GOMAXPROCS: 8}
	assert.Equal(t, "neither", judge(light, light, 0, time.Millisecond, shared).Bottleneck)
}

func TestSideComputesCPUFromTheWindow(t *testing.T) {
	now := time.Now()
	begin := procReading{at: now, cpu: 10, ok: true}
	end := procReading{at: now.Add(2 * time.Second), cpu: 13, rss: 64 << 20, ok: true}

	s := side(begin, end, 2)
	require.NotNil(t, s)
	assert.InDelta(t, 1.5, s.CPUCores, 1e-9)
	assert.InDelta(t, 0.75, s.CPUUtil, 1e-9)
	assert.InDelta(t, 64, s.RSSMB, 1e-9)

	assert.Nil(t, side(procReading{}, end, 2))
}

func TestWorkload(t *testing.T) {
	fixed, err := newWorkload(1024, "", "")
	require.NoError(t, err)
	p, resp := fixed.next()
	assert.Len(t, p, 1024)
	assert.Zero(t, resp)
	assert.Equal(t, "1024", fixed.label())

	dist, err := newWorkload(1024, "google-rpc-2023", "google-rpc-2023")
	require.NoError(t, err)
	assert.Equal(t, "google-rpc-2023-resp-google-rpc-2023", dist.label())
	for range 1000 {
		p, resp := dist.next()
		assert.GreaterOrEqual(t, len(p), 64)
		assert.LessOrEqual(t, len(p), 1<<20)
		assert.GreaterOrEqual(t, resp, int32(64))
		assert.LessOrEqual(t, resp, int32(1<<20))
	}

	custom, err := newWorkload(1024, "0:10,1:20", "")
	require.NoError(t, err)
	assert.Equal(t, "dist", custom.label())

	echoed, err := newWorkload(1024, "", "0:64,1:128")
	require.NoError(t, err)
	assert.Equal(t, "1024-resp-dist", echoed.label())

	_, err = newWorkload(1024, "0:10,1:99999999", "")
	require.Error(t, err)
	_, err = newWorkload(1024, "", "nope")
	require.Error(t, err)
}
