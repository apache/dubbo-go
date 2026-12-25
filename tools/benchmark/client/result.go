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
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

import (
	"github.com/shirou/gopsutil/v3/cpu"
)

import (
	"dubbo.apache.org/dubbo-go/v3/tools/benchmark/client/engine"
)

// SchemaVersion is bumped when a field of Result changes meaning.
const SchemaVersion = 1

// Result is the JSON file a run writes.
type Result struct {
	SchemaVersion int    `json:"schema_version"`
	Name          string `json:"name"`
	// Timestamp is when the run started.
	Timestamp string `json:"timestamp"`
	Params    Params `json:"params"`
	Env       Env    `json:"env"`
	// Result holds the measurement of a closed-loop or fixed-rate run.
	Result *Step `json:"result,omitempty"`
	// Steps holds one measurement per rate of a ramp.
	Steps []*Step `json:"steps,omitempty"`
	Knee  *Knee   `json:"knee,omitempty"`
	// LatencyKnee is the first step whose P99 degraded; it usually comes
	// before the capacity knee.
	LatencyKnee *LatencyKnee `json:"latency_knee,omitempty"`
	Profiles    []Profile    `json:"profiles,omitempty"`
	// ServerTimeline samples the server over the whole run (--timeline);
	// its t counts seconds from TimelineStart.
	TimelineStart  string          `json:"timeline_start,omitempty"`
	ServerTimeline []TimelinePoint `json:"server_timeline,omitempty"`
}

type Params struct {
	Framework     string    `json:"framework"`
	CallMode      string    `json:"call_mode"`
	Load          string    `json:"load"`
	Serialization string    `json:"serialization"`
	Compression   string    `json:"compression"`
	PayloadSize   int       `json:"payload_size,omitempty"`
	PayloadDist   string    `json:"payload_dist,omitempty"`
	ResponseDist  string    `json:"response_dist,omitempty"`
	Concurrency   int       `json:"concurrency,omitempty"`
	Rate          float64   `json:"rate,omitempty"`
	Ramp          []float64 `json:"ramp,omitempty"`
	Arrival       string    `json:"arrival,omitempty"`
	MaxInFlight   int       `json:"max_inflight,omitempty"`
	Warmup        string    `json:"warmup"`
	Duration      string    `json:"duration"`
	Timeout       string    `json:"timeout"`
	// Generate describes the stream of the generate call mode.
	Generate *GenerateParams `json:"generate,omitempty"`
}

type GenerateParams struct {
	FirstChunkDelay string `json:"first_chunk_delay"`
	Chunks          int    `json:"chunks"`
	ChunkSize       int    `json:"chunk_size"`
	ChunkInterval   string `json:"chunk_interval"`
}

type Env struct {
	GoVersion string `json:"go_version"`
	GOOS      string `json:"goos"`
	GOARCH    string `json:"goarch"`
	CPUModel  string `json:"cpu_model"`
	// HostCPUs is the number of logical CPUs of the machine; NumCPU is how
	// many of them the client may use.
	HostCPUs   int    `json:"host_cpus"`
	NumCPU     int    `json:"num_cpu"`
	GOMAXPROCS int    `json:"gomaxprocs"`
	GitSHA     string `json:"git_sha,omitempty"`
	Runner     string `json:"runner,omitempty"`
	// ClientTuning and ServerTuning hold the GC settings and the PGO profile
	// of the client and of a Go server; nil when they keep the defaults.
	ClientTuning *Tuning `json:"client_tuning,omitempty"`
	ServerTuning *Tuning `json:"server_tuning,omitempty"`
}

type Latency struct {
	Min  float64 `json:"min"`
	Avg  float64 `json:"avg"`
	P50  float64 `json:"p50"`
	P90  float64 `json:"p90"`
	P95  float64 `json:"p95"`
	P99  float64 `json:"p99"`
	P999 float64 `json:"p999"`
	Max  float64 `json:"max"`
}

type FailureLatency struct {
	P99 float64 `json:"p99"`
	Max float64 `json:"max"`
}

type Lag struct {
	P50 float64 `json:"p50"`
	P99 float64 `json:"p99"`
	Max float64 `json:"max"`
}

// Step is one measurement window.
type Step struct {
	TargetQPS  float64 `json:"target_qps,omitempty"`
	OfferedQPS float64 `json:"offered_qps,omitempty"`
	// QPS counts the successes completed per second of the window.
	QPS float64 `json:"qps"`
	// WindowStart is when the measurement window opened.
	WindowStart   string  `json:"window_start,omitempty"`
	WindowSeconds float64 `json:"window_seconds"`
	// Interrupted is set when a signal cut the window short.
	Interrupted bool    `json:"interrupted,omitempty"`
	Success     int64   `json:"success"`
	Failure     int64   `json:"failure"`
	Dropped     int64   `json:"dropped"`
	Total       int64   `json:"total"`
	SuccessRate float64 `json:"success_rate"`
	// LatencyMs covers successful calls; null when no call succeeded.
	LatencyMs        *Latency        `json:"latency_ms"`
	FailureLatencyMs *FailureLatency `json:"failure_latency_ms,omitempty"`
	DispatchLagMs    *Lag            `json:"dispatch_lag_ms,omitempty"`
	Client           *SideResult     `json:"client,omitempty"`
	Server           *SideResult     `json:"server,omitempty"`
	Bottleneck       *Verdict        `json:"bottleneck,omitempty"`
	// Saturated is set on ramp steps that miss their target rate.
	Saturated       bool   `json:"saturated,omitempty"`
	SaturatedReason string `json:"saturated_reason,omitempty"`
	// LatencyDegraded is set on ramp steps whose P99 grew past the limit.
	LatencyDegraded bool   `json:"latency_degraded,omitempty"`
	LatencyReason   string `json:"latency_reason,omitempty"`
	// Stream describes the Generate streams of the step.
	Stream *StreamResult `json:"stream,omitempty"`
}

// Knee is the capacity knee: where a ramp stopped delivering its target rate.
type Knee struct {
	Found bool `json:"found"`
	// Confirmed is set when the steps after the knee stayed saturated; an
	// unconfirmed knee is the last step of the ramp.
	Confirmed bool `json:"confirmed"`
	// Step is the index of the first saturated step.
	Step int     `json:"step"`
	Rate float64 `json:"rate,omitempty"`
	// LastHealthyRate and LastHealthyQPS describe the step before the knee.
	LastHealthyRate float64  `json:"last_healthy_rate,omitempty"`
	LastHealthyQPS  float64  `json:"last_healthy_qps,omitempty"`
	Reason          string   `json:"reason,omitempty"`
	Bottleneck      *Verdict `json:"bottleneck,omitempty"`
}

// LatencyKnee is the first ramp step whose P99 degraded.
type LatencyKnee struct {
	Step   int     `json:"step"`
	Rate   float64 `json:"rate"`
	Reason string  `json:"reason"`
}

// Profile is a profile written next to the result.
type Profile struct {
	// Kind is client-cpu, server-cpu, server-mutex or server-block.
	Kind string  `json:"kind"`
	Rate float64 `json:"rate,omitempty"`
	Path string  `json:"path"`
}

func newStep(s *engine.Statistics) *Step {
	st := &Step{
		TargetQPS:     s.TargetQPS,
		OfferedQPS:    s.OfferedQPS,
		QPS:           s.QPS,
		WindowSeconds: s.Window.Seconds(),
		Interrupted:   s.Interrupted,
		Success:       s.Success,
		Failure:       s.Failure,
		Dropped:       s.Dropped,
		Total:         s.Total,
		SuccessRate:   s.SuccessRate,
	}
	if !s.MeasureStart.IsZero() {
		st.WindowStart = s.MeasureStart.UTC().Format(time.RFC3339Nano)
	}
	if s.Success > 0 {
		st.LatencyMs = &Latency{
			Min: ms(s.Min), Avg: ms(s.Avg), P50: ms(s.P50), P90: ms(s.P90),
			P95: ms(s.P95), P99: ms(s.P99), P999: ms(s.P999), Max: ms(s.Max),
		}
	}
	if s.Failure > 0 {
		st.FailureLatencyMs = &FailureLatency{P99: ms(s.FailureP99), Max: ms(s.FailureMax)}
	}
	if s.TargetQPS > 0 {
		st.DispatchLagMs = &Lag{P50: ms(s.DispatchLagP50), P99: ms(s.DispatchLagP99), Max: ms(s.DispatchLagMax)}
	}
	return st
}

func currentEnv(gitSHA string, serverPID int) Env {
	env := Env{
		GoVersion:    runtime.Version(),
		GOOS:         runtime.GOOS,
		GOARCH:       runtime.GOARCH,
		CPUModel:     cpuModel(),
		HostCPUs:     currentHost().CPUs,
		NumCPU:       runtime.NumCPU(),
		GOMAXPROCS:   runtime.GOMAXPROCS(0),
		GitSHA:       gitSHA,
		ClientTuning: clientTuning(),
		ServerTuning: serverTuning(serverPID),
	}
	if env.GitSHA == "" {
		env.GitSHA = os.Getenv("GITHUB_SHA")
	}
	var runner []string
	for _, k := range []string{"RUNNER_NAME", "ImageOS", "ImageVersion"} {
		if v := os.Getenv(k); v != "" {
			runner = append(runner, v)
		}
	}
	env.Runner = strings.Join(runner, " ")
	return env
}

// armParts names the Arm Neoverse cores found on cloud machines by their
// /proc/cpuinfo part number (implementer 0x41).
var armParts = map[string]string{
	"0xd0c": "Neoverse-N1",
	"0xd40": "Neoverse-V1",
	"0xd49": "Neoverse-N2",
	"0xd4f": "Neoverse-V2",
	"0xd84": "Neoverse-V3",
	"0xd8e": "Neoverse-N3",
}

// cpuModel returns the CPU model name. arm64 Linux reports no model name, so
// it falls back to the implementer and part numbers of /proc/cpuinfo.
func cpuModel() string {
	if infos, err := cpu.Info(); err == nil && len(infos) > 0 && infos[0].ModelName != "" {
		return infos[0].ModelName
	}
	data, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		return "unknown"
	}
	var implementer, part string
	for line := range strings.Lines(string(data)) {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		switch strings.TrimSpace(k) {
		case "CPU implementer":
			implementer = strings.TrimSpace(v)
		case "CPU part":
			part = strings.TrimSpace(v)
		}
	}
	if part == "" {
		return "unknown"
	}
	if name, ok := armParts[part]; ok && implementer == "0x41" {
		return name
	}
	return fmt.Sprintf("%s implementer %s part %s", runtime.GOARCH, implementer, part)
}

func writeResult(dir string, r *Result) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	r.SchemaVersion = SchemaVersion
	if r.Timestamp == "" {
		r.Timestamp = time.Now().UTC().Format(time.RFC3339)
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, r.Name+".json")
	return path, os.WriteFile(path, data, 0o644)
}
