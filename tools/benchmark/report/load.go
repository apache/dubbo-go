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
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// resultSchemaVersion is the schema_version of the client's result JSON this
// report reads.
const resultSchemaVersion = 1

// result holds the fields of the client's result JSON that the report reads.
type result struct {
	SchemaVersion int    `json:"schema_version"`
	Name          string `json:"name"`
	Timestamp     string `json:"timestamp"`
	Params        struct {
		Framework     string `json:"framework"`
		CallMode      string `json:"call_mode"`
		Load          string `json:"load"`
		Serialization string `json:"serialization"`
		Compression   string `json:"compression"`
		PayloadSize   int    `json:"payload_size"`
		Concurrency   int    `json:"concurrency"`
		Warmup        string `json:"warmup"`
		Duration      string `json:"duration"`
		Generate      *struct {
			FirstChunkDelay string `json:"first_chunk_delay"`
			Chunks          int    `json:"chunks"`
			ChunkSize       int    `json:"chunk_size"`
			ChunkInterval   string `json:"chunk_interval"`
		} `json:"generate"`
	} `json:"params"`
	Env struct {
		GoVersion string `json:"go_version"`
		CPUModel  string `json:"cpu_model"`
		HostCPUs  int    `json:"host_cpus"`
		GitSHA    string `json:"git_sha"`
		// ClientTuning and ServerTuning are nil when the GC settings and the
		// build keep the Go defaults.
		ClientTuning *tuning `json:"client_tuning"`
		ServerTuning *tuning `json:"server_tuning"`
	} `json:"env"`
	Result         *step           `json:"result"`
	TimelineStart  string          `json:"timeline_start"`
	ServerTimeline []timelinePoint `json:"server_timeline"`
}

// tuning is the GC settings and the PGO profile of a Go process.
type tuning struct {
	GOGC       string `json:"gogc"`
	GOMEMLIMIT string `json:"gomemlimit"`
	PGO        string `json:"pgo"`
}

func (t *tuning) String() string {
	if t == nil {
		return ""
	}
	var parts []string
	if t.GOGC != "" {
		parts = append(parts, "GOGC="+t.GOGC)
	}
	if t.GOMEMLIMIT != "" {
		parts = append(parts, "GOMEMLIMIT="+t.GOMEMLIMIT)
	}
	if t.PGO != "" {
		parts = append(parts, "PGO "+t.PGO)
	}
	return strings.Join(parts, " ")
}

// tuning describes the settings of both sides, e.g. "client GOGC=400,
// server GOGC=400"; it is empty when both keep the defaults.
func (res *result) tuning() string {
	var sides []string
	if c := res.Env.ClientTuning.String(); c != "" {
		sides = append(sides, "client "+c)
	}
	if s := res.Env.ServerTuning.String(); s != "" {
		sides = append(sides, "server "+s)
	}
	return strings.Join(sides, ", ")
}

type step struct {
	QPS           float64 `json:"qps"`
	WindowStart   string  `json:"window_start"`
	WindowSeconds float64 `json:"window_seconds"`
	Interrupted   bool    `json:"interrupted"`
	Success       int64   `json:"success"`
	Failure       int64   `json:"failure"`
	Dropped       int64   `json:"dropped"`
	SuccessRate   float64 `json:"success_rate"`
	LatencyMs     *struct {
		P99 float64 `json:"p99"`
	} `json:"latency_ms"`
	Server *struct {
		CPUCores float64 `json:"cpu_cores"`
		RSSMB    float64 `json:"rss_mb"`
	} `json:"server"`
	Bottleneck *struct {
		Bottleneck string `json:"bottleneck"`
	} `json:"bottleneck"`
	Stream *struct {
		StreamsPerSec  float64 `json:"streams_per_sec"`
		TTFTOverheadMs *dist   `json:"ttft_overhead_ms"`
		ChunkGapMs     *dist   `json:"chunk_gap_ms"`
	} `json:"stream"`
}

// degraded reports whether some calls failed or a signal cut the window short.
func (s *step) degraded() bool {
	return s.SuccessRate < 100 || s.Interrupted
}

// outcome describes a degraded step, e.g. "99.50% succeeded, interrupted".
func (s *step) outcome() string {
	out := fmt.Sprintf("%.2f%% succeeded", s.SuccessRate)
	if s.Interrupted {
		out += ", interrupted"
	}
	return out
}

type dist struct {
	P50 float64 `json:"p50"`
	P99 float64 `json:"p99"`
}

type timelinePoint struct {
	T          float64 `json:"t"`
	Goroutines uint64  `json:"goroutines"`
	RSSMB      float64 `json:"rss_mb"`
}

// slowReport holds the fields of the slow client's report that the report
// reads.
type slowReport struct {
	Hold          string `json:"hold"`
	Opened        int64  `json:"opened"`
	OpenFailures  int64  `json:"open_failures"`
	ResetByServer int64  `json:"reset_by_server"`
	HeldToEnd     int64  `json:"held_to_end"`
	Stalled       int64  `json:"stalled"`
}

// holdsEnded counts the slow streams whose hold ended inside the run.
func (s *slowReport) holdsEnded() int64 {
	return s.ResetByServer + s.HeldToEnd + s.Stalled
}

// machine describes the runner of one job. The workflow writes it next to
// the results; every field may be missing.
type machine struct {
	Job         string `json:"job"`
	Run         string `json:"run"`
	CPUModel    string `json:"cpu_model"`
	NProc       int    `json:"nproc"`
	GoVersion   string `json:"go_version"`
	JavaVersion string `json:"java_version"`
	// DubboJavaVersion is the Dubbo version of the Dubbo-Java server.
	DubboJavaVersion string `json:"dubbo_java_version"`
	// Pinned is set when scripts/common.sh could pin the server and the
	// client apart (taskset was there).
	Pinned *bool  `json:"pinned"`
	Commit string `json:"commit"`
}

// run is the output of one benchmark job.
type run struct {
	Label   string
	Machine machine
	Results []*result
	// Slow holds the slow client reports by the name of their result.
	Slow map[string]*slowReport
}

// CPUModel returns the CPU model of the job's runner.
func (r *run) CPUModel() string {
	if r.Machine.CPUModel != "" {
		return r.Machine.CPUModel
	}
	for _, res := range r.Results {
		if res.Env.CPUModel != "" {
			return res.Env.CPUModel
		}
	}
	return unknownModel
}

// unknownModel stands for a job whose CPU model nothing reported. Two such
// jobs are not taken for the same hardware.
const unknownModel = "unknown"

const slowSuffix = ".slowclient.json"

// loadRun reads a job's directory: machine.json and the result files under
// data/ (or the directory itself when it has no data/). kind names the job in
// the report when machine.json does not. Files that do not parse are reported
// to warn and skipped, so a job cut short still contributes what it wrote.
func loadRun(dir, kind string, warn func(string)) (*run, error) {
	r := &run{Slow: map[string]*slowReport{}}
	data, err := os.ReadFile(filepath.Join(dir, "machine.json"))
	switch {
	case err == nil:
		if jerr := json.Unmarshal(data, &r.Machine); jerr != nil {
			warn(fmt.Sprintf("%s: machine.json: %v", dir, jerr))
		}
	case !errors.Is(err, fs.ErrNotExist):
		return nil, err
	}
	job := r.Machine.Job
	if job == "" {
		job = kind
	}
	id := r.Machine.Run
	if id == "" {
		id = filepath.Base(dir)
	}
	r.Label = job + " " + id

	dataDir := filepath.Join(dir, "data")
	if _, serr := os.Stat(dataDir); serr != nil {
		dataDir = dir
	}
	paths, err := filepath.Glob(filepath.Join(dataDir, "*.json"))
	if err != nil {
		return nil, err
	}
	slices.Sort(paths)
	for _, path := range paths {
		base := filepath.Base(path)
		if base == "machine.json" {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if name, ok := strings.CutSuffix(base, slowSuffix); ok {
			var s slowReport
			if err := json.Unmarshal(data, &s); err != nil {
				warn(fmt.Sprintf("%s: %v", path, err))
				continue
			}
			r.Slow[name] = &s
			continue
		}
		var res result
		if err := json.Unmarshal(data, &res); err != nil {
			warn(fmt.Sprintf("%s: %v", path, err))
			continue
		}
		if res.SchemaVersion != resultSchemaVersion {
			warn(fmt.Sprintf("%s: result schema_version %d, the report reads %d", path, res.SchemaVersion, resultSchemaVersion))
		}
		if res.Result == nil {
			continue
		}
		if res.Params.CallMode == "unary" && res.Result.Success > 0 && res.Result.LatencyMs == nil {
			warn(fmt.Sprintf("%s: %d successes but no latency_ms; the client's result format may have changed", path, res.Result.Success))
		}
		r.Results = append(r.Results, &res)
	}
	return r, nil
}
