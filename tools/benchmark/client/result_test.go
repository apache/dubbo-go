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
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/tools/benchmark/client/engine"
	"dubbo.apache.org/dubbo-go/v3/tools/benchmark/internal/rtstats"
)

func TestNewStep(t *testing.T) {
	st := newStep(&engine.Statistics{
		TargetQPS: 1000, OfferedQPS: 990, QPS: 980, Window: 2 * time.Second,
		Success: 1960, Failure: 20, Total: 1980, SuccessRate: 99,
		P50: time.Millisecond, P99: 3 * time.Millisecond, Max: 9 * time.Millisecond,
		FailureP99: 30 * time.Second, FailureMax: 30 * time.Second,
		DispatchLagP50: 50 * time.Microsecond,
	})
	assert.InDelta(t, 2.0, st.WindowSeconds, 1e-9)
	require.NotNil(t, st.LatencyMs)
	assert.InDelta(t, 3.0, st.LatencyMs.P99, 1e-9)
	require.NotNil(t, st.FailureLatencyMs)
	assert.InDelta(t, 30000.0, st.FailureLatencyMs.Max, 1e-9)
	require.NotNil(t, st.DispatchLagMs, "open-loop steps report the dispatch lag")
	assert.InDelta(t, 0.05, st.DispatchLagMs.P50, 1e-9)

	closed := newStep(&engine.Statistics{Failure: 3, Total: 3})
	assert.Nil(t, closed.LatencyMs, "no success: latency is null, not zero")
	assert.Nil(t, closed.DispatchLagMs, "closed-loop steps have no dispatch lag")
}

func TestWriteResult(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	r := &Result{Name: "run", Env: currentEnv("abc", 0), Result: &Step{QPS: 1}}
	path, err := writeResult(dir, r)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, "run.json"), path)

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, json.Unmarshal(data, &got))
	assert.InDelta(t, float64(SchemaVersion), got["schema_version"], 0)
	assert.NotEmpty(t, got["timestamp"])
	assert.Equal(t, "abc", got["env"].(map[string]any)["git_sha"])
	assert.Contains(t, got["result"], "latency_ms", "a null latency stays in the file")
}

func TestCurrentEnvFallsBackToGitHubSHA(t *testing.T) {
	t.Setenv("GITHUB_SHA", "deadbeef")
	env := currentEnv("", 0)
	assert.Equal(t, "deadbeef", env.GitSHA)
	assert.NotEmpty(t, env.CPUModel)
	assert.Positive(t, env.NumCPU)
}

func TestServerProfile(t *testing.T) {
	srv := httptest.NewServer(rtstats.Mux())
	defer srv.Close()
	dir := t.TempDir()

	path := filepath.Join(dir, "mutex.pprof")
	require.NoError(t, serverProfile(context.Background(), srv.URL, "mutex", path, time.Second))
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Positive(t, info.Size())

	err = serverProfile(context.Background(), srv.URL, "nonexistent", filepath.Join(dir, "x.pprof"), time.Second)
	assert.ErrorContains(t, err, "status 404")
}

func TestCaptureProfilesWritesTheClientProfile(t *testing.T) {
	dir := t.TempDir()
	profiles := captureProfiles(context.Background(), dir, "run", 0, 200*time.Millisecond, "", nil, 100)()
	require.Len(t, profiles, 1)
	assert.Equal(t, Profile{Kind: "client-cpu", Rate: 100, Path: "run_client.cpu.pprof"}, profiles[0])
	info, err := os.Stat(filepath.Join(dir, profiles[0].Path))
	require.NoError(t, err)
	assert.Positive(t, info.Size())
}

func TestCaptureProfilesStopsWithTheContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	assert.Empty(t, captureProfiles(ctx, t.TempDir(), "run", time.Hour, time.Second, "", nil, 0)())
}

func TestServerProfileKinds(t *testing.T) {
	assert.Nil(t, serverProfileKinds(context.Background(), ""))

	// An unreachable server still gets its CPU profile asked for.
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	assert.Equal(t, []string{"profile"}, serverProfileKinds(context.Background(), srv.URL))

	// The test process stands in for the server.
	live := httptest.NewServer(rtstats.Mux())
	defer live.Close()
	prev := runtime.SetMutexProfileFraction(1)
	defer runtime.SetMutexProfileFraction(prev)
	assert.Equal(t, []string{"profile", "mutex"}, serverProfileKinds(context.Background(), live.URL))
}

func TestObserverWatchReadsBothSides(t *testing.T) {
	srv := httptest.NewServer(rtstats.Mux())
	defer srv.Close()
	// The test process stands in for the server too.
	obs := newObserver(os.Getpid(), srv.URL, 0)
	client, server := obs.watch(context.Background(), 0, 300*time.Millisecond)()
	require.NotNil(t, client)
	require.NotNil(t, server)
	assert.Positive(t, server.GOMAXPROCS, "taken from the server's runtime stats")
	assert.Positive(t, server.Goroutines)
	assert.Positive(t, server.RSSMB)
}
