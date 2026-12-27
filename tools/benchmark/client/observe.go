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
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"
)

import (
	"github.com/dubbogo/gost/log/logger"

	"github.com/shirou/gopsutil/v3/cpu"
	"github.com/shirou/gopsutil/v3/process"
)

import (
	"dubbo.apache.org/dubbo-go/v3/tools/benchmark/internal/rtstats"
)

// SideResult describes one process over a measurement window.
type SideResult struct {
	// CPUCores is the average number of cores the process kept busy.
	CPUCores float64 `json:"cpu_cores"`
	// CPUUtil is CPUCores / GOMAXPROCS; zero when GOMAXPROCS is unknown.
	CPUUtil    float64 `json:"cpu_util,omitempty"`
	GOMAXPROCS int     `json:"gomaxprocs,omitempty"`
	// SchedLatencyP99Ms is how long runnable goroutines waited for a CPU, at
	// the bucket resolution of runtime/metrics. It is reported for reading
	// next to the verdict and does not decide it.
	SchedLatencyP99Ms float64 `json:"sched_latency_p99_ms,omitempty"`
	Goroutines        uint64  `json:"goroutines,omitempty"`
	RSSMB             float64 `json:"rss_mb,omitempty"`
}

// Verdict names the side that limits a step.
type Verdict struct {
	// Bottleneck is "client", "server", "both", "host" or "neither".
	Bottleneck string `json:"bottleneck"`
	Reason     string `json:"reason"`
}

type procReading struct {
	at      time.Time
	cpu     float64 // user + system seconds
	rss     uint64
	runtime *rtstats.Snapshot
	ok      bool
}

// observer reads the client and the server at the start and the end of a
// measurement window.
type observer struct {
	client      *process.Process
	server      *process.Process
	serverPprof string
	serverCPUs  int
}

func newObserver(serverPID int, serverPprof string, serverCPUs int) *observer {
	o := &observer{serverPprof: serverPprof, serverCPUs: serverCPUs}
	if p, err := process.NewProcess(int32(os.Getpid())); err == nil {
		o.client = p
	}
	if serverPID != 0 {
		if p, err := process.NewProcess(int32(serverPID)); err == nil {
			o.server = p
		} else {
			logger.Warnf("[WARN] Cannot watch server PID %d: %v", serverPID, err)
		}
	}
	return o
}

func readProc(p *process.Process) procReading {
	r := procReading{at: time.Now()}
	if p == nil {
		return r
	}
	t, err := p.Times()
	if err != nil {
		return r
	}
	r.cpu = t.User + t.System
	r.ok = true
	if m, err := p.MemoryInfo(); err == nil {
		r.rss = m.RSS
	}
	return r
}

type windowReading struct {
	client, server procReading
}

func (o *observer) read(ctx context.Context) windowReading {
	w := windowReading{client: readProc(o.client), server: readProc(o.server)}
	snap := rtstats.Take()
	w.client.runtime = &snap
	if o.serverPprof != "" {
		fetchCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		s, err := rtstats.Fetch(fetchCtx, o.serverPprof)
		cancel()
		if err == nil {
			w.server.runtime = &s
		} else {
			logger.Warnf("[WARN] Cannot read server runtime stats: %v", err)
		}
	}
	return w
}

// watch reads both processes when the window opens (after warmup) and just
// before it closes, while the workers still run. Both readings are scheduled
// from the moment watch is called, so a slow first reading does not shift the
// second; CPU is divided by the real time between them. The returned function
// waits for the second reading.
func (o *observer) watch(ctx context.Context, warmup, window time.Duration) func() (client, server *SideResult) {
	start := time.Now()
	opens := start.Add(warmup)
	closes := opens.Add(window - min(100*time.Millisecond, window/20))
	done := make(chan [2]windowReading, 1)
	go func() {
		var r [2]windowReading
		if !sleepCtx(ctx, time.Until(opens)) {
			done <- r
			return
		}
		r[0] = o.read(ctx)
		sleepCtx(ctx, time.Until(closes))
		r[1] = o.read(ctx)
		done <- r
	}()
	return func() (*SideResult, *SideResult) {
		r := <-done
		return side(r[0].client, r[1].client, 0), side(r[0].server, r[1].server, o.serverCPUs)
	}
}

func side(begin, end procReading, cpus int) *SideResult {
	if !begin.ok || !end.ok {
		return nil
	}
	s := &SideResult{RSSMB: float64(end.rss) / 1024 / 1024}
	if elapsed := end.at.Sub(begin.at).Seconds(); elapsed > 0 {
		s.CPUCores = (end.cpu - begin.cpu) / elapsed
	}
	s.GOMAXPROCS = cpus
	if end.runtime != nil {
		s.GOMAXPROCS = end.runtime.GOMAXPROCS
		s.Goroutines = end.runtime.Goroutines
		if begin.runtime != nil {
			lat := end.runtime.SchedLatency.Sub(begin.runtime.SchedLatency)
			s.SchedLatencyP99Ms = lat.Quantile(0.99) * 1000
		}
	}
	if s.GOMAXPROCS > 0 {
		s.CPUUtil = s.CPUCores / float64(s.GOMAXPROCS)
	}
	return s
}

const (
	// saturationUtil is the CPU utilization at which a process counts as
	// saturated.
	saturationUtil = 0.9
	// likelyUtil is the utilization above which the busier side is named as
	// the probable limit when neither side reaches saturationUtil: GC and
	// network syscalls keep a saturated Go process a little below 100%.
	likelyUtil = 0.75
)

// host describes the CPUs the client and the server run on.
type host struct {
	// CPUs is the number of logical CPUs of the machine.
	CPUs int
	// Shared is set when the client may run on every CPU of the machine, so
	// it is not pinned apart from the server.
	Shared bool
}

func currentHost() host {
	h := host{CPUs: runtime.NumCPU()}
	if n, err := cpu.Counts(true); err == nil && n > 0 {
		h.CPUs = n
	}
	h.Shared = runtime.NumCPU() >= h.CPUs
	return h
}

// judge names the saturated side of a step. A client that cannot keep the
// schedule (dispatch lag) or burns its CPU allotment limits the measurement;
// a server at its CPU allotment limits the service. When the two share the
// machine's CPUs and use them all, the host is the limit. When no side is
// saturated, the busier one above likelyUtil is named as the probable limit;
// otherwise the limit is contention or blocking.
func judge(client, server *SideResult, dispatchLagP50, maxLag time.Duration, h host) *Verdict {
	var clientReasons, serverReasons []string
	if dispatchLagP50 > maxLag {
		clientReasons = append(clientReasons, fmt.Sprintf("dispatch lag P50 %.3fms", ms(dispatchLagP50)))
	}
	if client != nil && client.CPUUtil >= saturationUtil {
		clientReasons = append(clientReasons, fmt.Sprintf("client CPU %.2f of %d cores", client.CPUCores, client.GOMAXPROCS))
	}
	if server != nil && server.CPUUtil >= saturationUtil {
		serverReasons = append(serverReasons, fmt.Sprintf("server CPU %.2f of %d cores", server.CPUCores, server.GOMAXPROCS))
	}

	switch {
	case len(clientReasons) > 0 && len(serverReasons) > 0:
		return &Verdict{Bottleneck: "both", Reason: strings.Join(append(clientReasons, serverReasons...), "; ")}
	case len(clientReasons) > 0:
		return &Verdict{Bottleneck: "client", Reason: strings.Join(clientReasons, "; ")}
	case len(serverReasons) > 0:
		return &Verdict{Bottleneck: "server", Reason: strings.Join(serverReasons, "; ")}
	}

	if h.Shared && client != nil && server != nil && h.CPUs > 0 &&
		client.CPUCores+server.CPUCores >= saturationUtil*float64(h.CPUs) {
		return &Verdict{Bottleneck: "host", Reason: fmt.Sprintf(
			"client %.2f and server %.2f cores share %d CPUs and use them all; pin them apart (taskset) to tell which side limits",
			client.CPUCores, server.CPUCores, h.CPUs)}
	}
	if server == nil || server.GOMAXPROCS == 0 {
		return &Verdict{Bottleneck: "neither", Reason: "server CPU allotment unknown; pass --pid with --server-pprof or --server-cpus"}
	}
	cu, su := utilPct(client), utilPct(server)
	switch {
	case cu >= likelyUtil*100 && cu > su:
		return &Verdict{Bottleneck: "client", Reason: fmt.Sprintf("probably: client CPU %.0f%% of its allotment (server %.0f%%), below the %.0f%% saturation mark", cu, su, saturationUtil*100)}
	case su >= likelyUtil*100 && su >= cu:
		return &Verdict{Bottleneck: "server", Reason: fmt.Sprintf("probably: server CPU %.0f%% of its allotment (client %.0f%%), below the %.0f%% saturation mark", su, cu, saturationUtil*100)}
	}
	return &Verdict{Bottleneck: "neither", Reason: fmt.Sprintf(
		"client %.0f%% and server %.0f%% of their CPU allotment; look for contention or blocking: start the server with --mutex-profile-fraction and --block-profile-rate and rerun with --profile-dir",
		cu, su)}
}

func utilPct(s *SideResult) float64 {
	if s == nil {
		return 0
	}
	return s.CPUUtil * 100
}

func ms(d time.Duration) float64 {
	return float64(d) / float64(time.Millisecond)
}
