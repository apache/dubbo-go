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

package rtstats

import (
	"context"
	"encoding/json"
	"math"
	"net/http/httptest"
	"os"
	"runtime"
	"testing"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTakeReadsTheRuntime(t *testing.T) {
	s := Take()
	assert.Equal(t, os.Getpid(), s.PID)
	assert.Equal(t, runtime.GOMAXPROCS(0), s.GOMAXPROCS)
	assert.Positive(t, s.Goroutines)
	require.NotEmpty(t, s.SchedLatency.Counts)
	assert.Len(t, s.SchedLatency.Buckets, len(s.SchedLatency.Counts)+1)

	// Infinite bounds are replaced so the snapshot survives JSON.
	_, err := json.Marshal(s)
	require.NoError(t, err)
}

func TestEnableContentionProfiles(t *testing.T) {
	defer func() {
		runtime.SetMutexProfileFraction(0)
		runtime.SetBlockProfileRate(0)
		blockProfileRate.Store(0)
	}()
	assert.Zero(t, Take().BlockProfileRate)

	EnableContentionProfiles(5, 10000)
	s := Take()
	assert.Equal(t, 5, s.MutexProfileFraction)
	assert.Equal(t, 10000, s.BlockProfileRate)
}

func TestHistogramSubAndQuantile(t *testing.T) {
	buckets := []float64{0, 0.001, 0.002, 0.004, math.MaxFloat64}
	before := Histogram{Counts: []uint64{5, 5, 0, 0}, Buckets: buckets}
	after := Histogram{Counts: []uint64{95, 10, 4, 1}, Buckets: buckets}

	d := after.Sub(before)
	assert.Equal(t, []uint64{90, 5, 4, 1}, d.Counts)
	assert.InDelta(t, 0.001, d.Quantile(0.5), 1e-12)
	assert.InDelta(t, 0.002, d.Quantile(0.95), 1e-12)
	assert.InDelta(t, 0.004, d.Quantile(0.99), 1e-12)
	// The open-ended last bucket reports its lower bound.
	assert.InDelta(t, 0.004, d.Quantile(1), 1e-12)

	assert.Zero(t, Histogram{Counts: []uint64{0, 0}, Buckets: []float64{0, 1, 2}}.Quantile(0.99))
	// Histograms of different shapes cannot be subtracted.
	assert.Equal(t, after, after.Sub(Histogram{Counts: []uint64{1}}))
}

func TestFetchReadsTheHandler(t *testing.T) {
	srv := httptest.NewServer(Handler())
	defer srv.Close()

	s, err := Fetch(context.Background(), srv.URL)
	require.NoError(t, err)
	assert.Equal(t, os.Getpid(), s.PID)
	assert.Equal(t, runtime.GOMAXPROCS(0), s.GOMAXPROCS)
}

func TestURL(t *testing.T) {
	assert.Equal(t, "http://127.0.0.1:6060/debug/runtime", URL("127.0.0.1:6060", Path))
	assert.Equal(t, "http://h:1/x", URL("http://h:1/", "/x"))
	assert.Equal(t, "https://h:1/x", URL("https://h:1", "/x"))
}
