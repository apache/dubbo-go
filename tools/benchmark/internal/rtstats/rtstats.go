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

// Package rtstats exposes the Go runtime figures the benchmark reads next to
// CPU usage: GOMAXPROCS, goroutines, the scheduler latency histogram (how
// long runnable goroutines wait for a CPU) and whether the mutex and block
// profiles are on.
package rtstats

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/pprof"
	"os"
	"runtime"
	"runtime/metrics"
	"strings"
	"sync/atomic"
	"time"
)

// Path is where Handler is mounted by Serve.
const Path = "/debug/runtime"

const (
	metricGoroutines   = "/sched/goroutines:goroutines"
	metricSchedLatency = "/sched/latencies:seconds"
)

// Histogram is a cumulative runtime/metrics histogram. Buckets has one more
// entry than Counts; infinite bounds are replaced by finite ones so the value
// survives JSON.
type Histogram struct {
	Counts  []uint64  `json:"counts"`
	Buckets []float64 `json:"buckets"`
}

// Snapshot is a point-in-time reading of one process.
type Snapshot struct {
	PID          int       `json:"pid"`
	GOMAXPROCS   int       `json:"gomaxprocs"`
	NumCPU       int       `json:"num_cpu"`
	Goroutines   uint64    `json:"goroutines"`
	SchedLatency Histogram `json:"sched_latency_seconds"`
	// MutexProfileFraction and BlockProfileRate are the settings of
	// EnableContentionProfiles; zero means the profile is off.
	MutexProfileFraction int `json:"mutex_profile_fraction"`
	BlockProfileRate     int `json:"block_profile_rate"`
}

var blockProfileRate atomic.Int64

// EnableContentionProfiles turns on the mutex profile (sampling one in
// mutexFraction contention events) and the block profile (one sample per
// blockRate nanoseconds blocked). They add work to every contended lock and
// blocking operation, so they stay off unless asked for.
func EnableContentionProfiles(mutexFraction, blockRate int) {
	if mutexFraction > 0 {
		runtime.SetMutexProfileFraction(mutexFraction)
	}
	if blockRate > 0 {
		runtime.SetBlockProfileRate(blockRate)
		blockProfileRate.Store(int64(blockRate))
	}
}

// Take reads the current process.
func Take() Snapshot {
	samples := []metrics.Sample{{Name: metricGoroutines}, {Name: metricSchedLatency}}
	metrics.Read(samples)

	s := Snapshot{
		PID:                  os.Getpid(),
		GOMAXPROCS:           runtime.GOMAXPROCS(0),
		NumCPU:               runtime.NumCPU(),
		MutexProfileFraction: runtime.SetMutexProfileFraction(-1),
		BlockProfileRate:     int(blockProfileRate.Load()),
	}
	if samples[0].Value.Kind() == metrics.KindUint64 {
		s.Goroutines = samples[0].Value.Uint64()
	}
	if samples[1].Value.Kind() == metrics.KindFloat64Histogram {
		h := samples[1].Value.Float64Histogram()
		s.SchedLatency.Counts = append([]uint64(nil), h.Counts...)
		s.SchedLatency.Buckets = make([]float64, len(h.Buckets))
		for i, b := range h.Buckets {
			switch {
			case math.IsInf(b, -1):
				b = 0
			case math.IsInf(b, 1):
				b = math.MaxFloat64
			}
			s.SchedLatency.Buckets[i] = b
		}
	}
	return s
}

// Sub returns the counts accumulated between earlier and h. Both must come
// from the same process.
func (h Histogram) Sub(earlier Histogram) Histogram {
	if len(earlier.Counts) != len(h.Counts) {
		return h
	}
	out := Histogram{Counts: make([]uint64, len(h.Counts)), Buckets: h.Buckets}
	for i := range h.Counts {
		if h.Counts[i] >= earlier.Counts[i] {
			out.Counts[i] = h.Counts[i] - earlier.Counts[i]
		}
	}
	return out
}

// Quantile returns the upper bound of the bucket holding quantile q, or the
// lower bound for the open-ended last bucket. It returns 0 for an empty
// histogram.
func (h Histogram) Quantile(q float64) float64 {
	var total uint64
	for _, c := range h.Counts {
		total += c
	}
	if total == 0 {
		return 0
	}
	rank := uint64(math.Ceil(q * float64(total)))
	var seen uint64
	for i, c := range h.Counts {
		seen += c
		if seen >= rank {
			upper := h.Buckets[i+1]
			if upper == math.MaxFloat64 {
				return h.Buckets[i]
			}
			return upper
		}
	}
	return h.Buckets[len(h.Buckets)-2]
}

// Handler serves Take as JSON.
func Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(Take())
	})
}

// Serve exposes Mux on addr until the process exits. Bind it to a loopback
// address: pprof shows the command line and stacks.
func Serve(addr string) error {
	srv := &http.Server{Addr: addr, Handler: Mux(), ReadHeaderTimeout: 5 * time.Second}
	return srv.ListenAndServe()
}

// Mux serves net/http/pprof under /debug/pprof/ and Handler on Path.
func Mux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	mux.Handle(Path, Handler())
	return mux
}

// Fetch reads a Snapshot from a process started with Serve. base is
// "host:port" or a URL prefix such as "http://host:port".
func Fetch(ctx context.Context, base string) (Snapshot, error) {
	var s Snapshot
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, URL(base, Path), nil)
	if err != nil {
		return s, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return s, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return s, fmt.Errorf("GET %s: status %d", req.URL, resp.StatusCode)
	}
	err = json.NewDecoder(resp.Body).Decode(&s)
	return s, err
}

// URL joins a "host:port" or "http://host:port" base with path.
func URL(base, path string) string {
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		base = "http://" + base // nosonar
	}
	return strings.TrimRight(base, "/") + path
}
