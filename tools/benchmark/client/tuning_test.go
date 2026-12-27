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
	"encoding/json"
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	"testing"
	"time"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTuningOf(t *testing.T) {
	assert.Nil(t, tuningOf([]string{"HOME=/root", "GOGC="}, nil), "defaults leave no tuning")
	assert.Nil(t, tuningOf(nil, []debug.BuildSetting{{Key: "-pgo", Value: "off"}}))
	assert.Nil(t, tuningOf(nil, []debug.BuildSetting{{Key: "-pgo", Value: ""}}))

	got := tuningOf(
		[]string{"PATH=/bin", "GOGC=400", "GOMEMLIMIT=1GiB"},
		[]debug.BuildSetting{{Key: "-trimpath", Value: "true"}, {Key: "-pgo", Value: "/work/profiles/server.pgo"}},
	)
	assert.Equal(t, &Tuning{GOGC: "400", GOMEMLIMIT: "1GiB", PGO: "server.pgo"}, got)
}

func TestEnvTuningJSONOmitEmpty(t *testing.T) {
	rawDefault, err := json.Marshal(Env{GoVersion: "go1.25.0"})
	require.NoError(t, err)
	assert.NotContains(t, string(rawDefault), "client_tuning")
	assert.NotContains(t, string(rawDefault), "server_tuning")

	rawTuned, err := json.Marshal(Env{
		GoVersion:    "go1.25.0",
		ClientTuning: &Tuning{GOGC: "400"},
		ServerTuning: &Tuning{GOGC: "off", GOMEMLIMIT: "512MiB", PGO: "server.pgo"},
	})
	require.NoError(t, err)
	var m map[string]any
	require.NoError(t, json.Unmarshal(rawTuned, &m))
	assert.Equal(t, map[string]any{"gogc": "400"}, m["client_tuning"])
	assert.Equal(t, map[string]any{"gogc": "off", "gomemlimit": "512MiB", "pgo": "server.pgo"}, m["server_tuning"])
}

func TestClientTuningReadsItsEnvironment(t *testing.T) {
	t.Setenv("GOGC", "off")
	t.Setenv("GOMEMLIMIT", "512MiB")
	got := clientTuning()
	require.NotNil(t, got)
	assert.Equal(t, "off", got.GOGC)
	assert.Equal(t, "512MiB", got.GOMEMLIMIT)
}

// TestTuningHelperProcess is the server of TestServerTuning: it waits to be
// killed.
func TestTuningHelperProcess(t *testing.T) {
	if os.Getenv("BENCHMARK_TUNING_HELPER") == "" {
		t.Skip("helper process of TestServerTuning")
	}
	time.Sleep(time.Minute)
}

func TestServerTuning(t *testing.T) {
	assert.Nil(t, serverTuning(0))
	if runtime.GOOS != "linux" {
		t.Skip("the environment of another process is read from /proc")
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestTuningHelperProcess$")
	cmd.Env = append(os.Environ(), "BENCHMARK_TUNING_HELPER=1", "GOGC=400", "GOMEMLIMIT=1GiB")
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	assert.Eventually(t, func() bool {
		got := serverTuning(cmd.Process.Pid)
		return got != nil && got.GOGC == "400" && got.GOMEMLIMIT == "1GiB"
	}, 5*time.Second, 50*time.Millisecond)

	sleep, err := exec.LookPath("sleep")
	require.NoError(t, err)
	other := exec.Command(sleep, "60")
	other.Env = []string{"GOGC=400"}
	require.NoError(t, other.Start())
	t.Cleanup(func() {
		_ = other.Process.Kill()
		_ = other.Wait()
	})
	time.Sleep(100 * time.Millisecond)
	assert.Nil(t, serverTuning(other.Process.Pid), "a process that is not a Go binary has no tuning")
}
