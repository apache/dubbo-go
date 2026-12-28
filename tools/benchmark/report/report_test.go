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
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	amd   = "AMD EPYC 9V74 80-Core Processor"
	intel = "INTEL(R) XEON(R) PLATINUM 8573C"
	third = "Intel(R) Xeon(R) 6975P-C"
)

func writeJSON(t *testing.T, path string, v any) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	data, err := json.Marshal(v)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, data, 0o644))
}

type unaryCase struct {
	fw         string
	size, conc int
	qps, p99   float64
	// successRate 0 means 100; none means no call succeeded.
	successRate float64
	none        bool
	interrupted bool
	warmup      string
	load        string
	// bottleneck is the verdict; empty means client.
	bottleneck string
}

func (c unaryCase) name() string {
	return c.fw + "_" + strconv.Itoa(c.size) + "_protobuf_none_" + strconv.Itoa(c.conc) + "_unary"
}

func (c unaryCase) json(cpu string) map[string]any {
	rate, success := cmpOr(c.successRate, 100), 1000
	res := map[string]any{
		"qps": c.qps, "window_seconds": 30, "success": success, "success_rate": rate, "interrupted": c.interrupted,
		"latency_ms": map[string]any{"p99": c.p99},
		"server":     map[string]any{"cpu_cores": 1.2, "rss_mb": 50},
		"bottleneck": map[string]any{"bottleneck": cmpOr(c.bottleneck, "client")},
	}
	if c.none {
		res = map[string]any{"qps": 0, "window_seconds": 30, "success": 0, "failure": 500, "success_rate": 0}
	}
	return map[string]any{
		"schema_version": 1, "name": c.name(), "timestamp": "2026-12-16T08:00:00Z",
		"params": map[string]any{
			"framework": c.fw, "call_mode": "unary", "load": cmpOr(c.load, "closed"), "serialization": "protobuf",
			"compression": "none", "payload_size": c.size, "concurrency": c.conc, "warmup": cmpOr(c.warmup, "15s"), "duration": "30s",
		},
		"env":    map[string]any{"go_version": "go1.25.0", "cpu_model": cpu, "host_cpus": 4},
		"result": res,
	}
}

func cmpOr[T comparable](v, def T) T {
	var zero T
	if v == zero {
		return def
	}
	return v
}

// unaryJob writes one unary job's directory and returns it.
func unaryJob(t *testing.T, id, cpu string, cases ...unaryCase) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "bench-unary-"+id)
	writeJSON(t, filepath.Join(dir, "machine.json"), map[string]any{
		"job": "unary", "run": id, "cpu_model": cpu, "nproc": 4, "go_version": "go1.25.0",
		"java_version": `openjdk version "17.0.13"`, "dubbo_java_version": "3.2.0", "pinned": true, "commit": "0123456789abcdef",
	})
	for _, c := range cases {
		writeJSON(t, filepath.Join(dir, "data", c.name()+".json"), c.json(cpu))
	}
	return dir
}

func loadAll(t *testing.T, kind string, dirs ...string) []*run {
	t.Helper()
	var runs []*run
	for _, d := range dirs {
		r, err := loadRun(d, kind, func(msg string) { t.Log(msg) })
		require.NoError(t, err)
		runs = append(runs, r)
	}
	return runs
}

func cand(s *summary) candidate {
	return candidate{S: s, Commit: s.Commit, URL: s.RunURL}
}

func cands(ss ...*summary) []candidate {
	var out []candidate
	for _, s := range ss {
		out = append(out, cand(s))
	}
	return out
}

func render(t *testing.T, unary, stream []*run, prevs ...candidate) (*report, string) {
	t.Helper()
	cur := buildSummary(unary, "0123456789abcdef", "2026-12-16", "")
	r := &report{Unary: unary, Stream: stream, Commit: "0123456789abcdef", Date: "2026-12-16", Compare: compare(cur, prevs)}
	return r, r.Render()
}

func msgs(list []annotation, title string) []string {
	var out []string
	for _, a := range list {
		if a.Title == title {
			out = append(out, a.Msg)
		}
	}
	return out
}

var grpc128 = unaryKey{Framework: "grpc", Size: 128, Concurrency: 50}

func TestUnaryMeanAndSpread(t *testing.T) {
	runs := loadAll(t, "unary",
		unaryJob(t, "1", amd,
			unaryCase{fw: "grpc", size: 128, conc: 50, qps: 60000, p99: 2},
			unaryCase{fw: "dubbo-go", size: 128, conc: 50, qps: 15000, p99: 8}),
		unaryJob(t, "2", amd,
			unaryCase{fw: "grpc", size: 128, conc: 50, qps: 62000, p99: 3},
			unaryCase{fw: "dubbo-go", size: 128, conc: 50, qps: 16000, p99: 8.4}))
	r, md := render(t, runs, nil)

	assert.Contains(t, md, "| 50 | dubbo-go | 15,500 | 8.20 |")
	// P99 2 and 3 differ by 50%.
	assert.Contains(t, md, "| 50 | grpc | 61,000 | 2.50 ⚠ |")
	assert.Less(t, strings.Index(md, "| 50 | dubbo-go"), strings.Index(md, "| 50 | grpc"), "dubbo-go comes first")
	assert.Contains(t, md, "- Every call succeeded.")
	assert.Contains(t, md, "- ⚠ marks a value whose runs differ by more than 15%.")
	assert.NotContains(t, md, "different CPU models")
	assert.Contains(t, md, "- No earlier run to compare with.")
	assert.Contains(t, md, "| Payload Size | 128B |")
	assert.Contains(t, md, "| Warmup / Duration | 15s / 30s per case |")
	assert.Contains(t, md, "| Job | CPU model | vCPUs | Go | Java | Dubbo-Java |")
	assert.Contains(t, md, "| unary 1 | "+amd+" | 4 | go1.25.0 | openjdk version \"17.0.13\" | 3.2.0 |")
	assert.Contains(t, md, "In every job `scripts/common.sh` pinned the server and the client")
	assert.Contains(t, md, "### Resource Usage (128B Payload, 50 Concurrency)")
	assert.Contains(t, md, "| dubbo-go | 1.20 | 50 | client |")
	assert.Contains(t, md, "Commit `0123456`")
	assert.Empty(t, r.Annotations)

	s := buildSummary(runs, "c", "d", "")
	assert.True(t, s.Complete)
	assert.Equal(t, cellConfig{Load: "closed", Serialization: "protobuf", Compression: "none", Warmup: "15s", Duration: "30s", ResultSchemaVersion: 1},
		s.Unary[0].Config)
}

// fourFrameworks returns the unary cases of the four frameworks at one size
// and concurrency, grpc-server last unless skipped.
func fourFrameworks(size, conc int, withGrpcServer bool) []unaryCase {
	cases := []unaryCase{
		{fw: "dubbo-go", size: size, conc: conc, qps: 15000, p99: 8},
		{fw: "dubbo-java", size: size, conc: conc, qps: 18000, p99: 6},
		{fw: "grpc", size: size, conc: conc, qps: 60000, p99: 2},
	}
	if withGrpcServer {
		cases = append(cases, unaryCase{fw: "grpc-server", size: size, conc: conc, qps: 20000, p99: 6})
	}
	return cases
}

const costIntro = "`grpc-server` drives the gRPC-Go server of `grpc` with the Dubbo-Go client that drives `dubbo-go` and `dubbo-java`."

func TestClientServerCost(t *testing.T) {
	cases := append(fourFrameworks(128, 50, true), fourFrameworks(1024, 50, true)...)
	// grpc-server did not run at 16 KiB: no ratio, so no row.
	cases = append(cases, unaryCase{fw: "dubbo-go", size: 16384, conc: 50, qps: 9000, p99: 11},
		unaryCase{fw: "grpc", size: 16384, conc: 50, qps: 30000, p99: 4})
	runs := loadAll(t, "unary", unaryJob(t, "1", amd, cases...), unaryJob(t, "2", amd, cases...))
	r, md := render(t, runs, nil)

	assert.Contains(t, md, "| 50 | grpc-server | 20,000 | 6.00 |")
	assert.Less(t, strings.Index(md, "| 50 | grpc |"), strings.Index(md, "| 50 | grpc-server |"), "grpc-server follows grpc")
	assert.Contains(t, md, "| grpc-server | 1.20 | 50 | client |")
	assert.Contains(t, md, "### Client and Server Cost\n\n"+costIntro+
		" Client is Dubbo-Go / gRPC-Go on the client side (grpc-server / grpc), Server is Dubbo-Go / gRPC-Go on the server side (dubbo-go / grpc-server)"+
		" and Both is Dubbo-Go / gRPC-Go on both sides (dubbo-go / grpc).")
	assert.Contains(t, md, "so Client × Server = Both; below 1 the Dubbo-Go side is slower. "+
		"When the Dubbo-Go client is the bottleneck of `grpc-server`, the Server column still includes client cost and is an upper bound.")
	assert.Contains(t, md, "| Payload | Concurrency | Client | Server | Both | grpc-server bottleneck |")
	// The client verdict of grpc-server marks the Server value.
	assert.Contains(t, md, "| 128B | 50 | 0.33 | 0.75 * | 0.25 | client |")
	assert.Contains(t, md, "| 1KiB | 50 | 0.33 | 0.75 * | 0.25 | client |")
	assert.Contains(t, md, "`*`: the Dubbo-Go client was a bottleneck of `grpc-server`, alone or with the server, in a run behind the Server value.")
	assert.NotContains(t, md, "| 16KiB |")
	assert.NotContains(t, md, spreadMark)
	assert.Less(t, strings.Index(md, "### 16384 bytes Payload"), strings.Index(md, "### Client and Server Cost"))
	assert.Less(t, strings.Index(md, "### Client and Server Cost"), strings.Index(md, "### Resource Usage"))
	assert.Empty(t, r.Annotations)

	s := buildSummary(runs, "c", "d", "")
	assert.True(t, s.Complete)
	var frameworks []string
	for _, cell := range s.Unary {
		frameworks = append(frameworks, cell.Framework)
	}
	assert.Equal(t, []string{"dubbo-go", "dubbo-java", "grpc", "grpc-server", "dubbo-go", "dubbo-java", "grpc", "grpc-server", "dubbo-go", "grpc"}, frameworks)

	// A run without grpc-server, like the runs before it, has no cost table.
	_, md = render(t, loadAll(t, "unary", unaryJob(t, "1", amd, fourFrameworks(128, 50, false)...)), nil)
	assert.NotContains(t, md, "Client and Server Cost")
	assert.NotContains(t, md, "grpc-server")

	// Without dubbo-go no row has a ratio, so there is no table.
	_, md = render(t, loadAll(t, "unary", unaryJob(t, "1", amd, fourFrameworks(128, 50, true)[2:]...)), nil)
	assert.Contains(t, md, "| 50 | grpc-server | 20,000 | 6.00 |")
	assert.NotContains(t, md, "Client and Server Cost")
}

// costRow renders two jobs, on different machines, and returns the cost
// table row of 128 B at concurrency 50.
func costRow(t *testing.T, job1, job2 []unaryCase) (string, string) {
	t.Helper()
	_, md := render(t, loadAll(t, "unary", unaryJob(t, "1", amd, job1...), unaryJob(t, "2", intel, job2...)), nil)
	for line := range strings.Lines(md) {
		if strings.HasPrefix(line, "| 128B | 50 |") {
			return strings.TrimSpace(line), md
		}
	}
	return "", md
}

// scaled returns the four cases at 128 B and concurrency 50 with every QPS
// multiplied by f, like a faster machine.
func scaled(f float64, withGrpcServer bool) []unaryCase {
	cases := fourFrameworks(128, 50, withGrpcServer)
	for i := range cases {
		cases[i].qps *= f
	}
	return cases
}

func TestClientServerCostPerRun(t *testing.T) {
	// Job 2 lacks grpc-server: its dubbo-go and grpc, on a machine twice as
	// fast, stay out of the ratios.
	row, md := costRow(t, scaled(1, true), scaled(2, false))
	assert.Equal(t, "| 128B | 50 | 0.33 | 0.75 * | 0.25 | client |", row)
	assert.NotContains(t, md, "| 128B | 50 | 0.33 ⚠")

	// Job 2 ran grpc-server, but no call succeeded: only job 1 counts.
	failed := scaled(2, true)
	failed[3] = unaryCase{fw: "grpc-server", size: 128, conc: 50, none: true}
	row, md = costRow(t, scaled(1, true), failed)
	assert.Equal(t, "| 128B | 50 | 0.33 | 0.75 * | 0.25 | client |", row)
	assert.Contains(t, md, "| 50 | grpc-server | 10,000 ⚠ | 6.00 |", "the payload table still averages both jobs")

	// Every grpc-server call failed in both jobs: Client is 0, Server and
	// Both have no run with all three cases.
	failed1 := scaled(1, true)
	failed1[3] = failed[3]
	row, _ = costRow(t, failed1, failed)
	assert.Equal(t, "| 128B | 50 | 0.00 | – | – | – |", row)

	// The star follows a client bottleneck, alone or with the server.
	for verdict, star := range map[string]bool{"both": true, "server": false} {
		cases := scaled(1, true)
		cases[3].bottleneck = verdict
		row, _ = costRow(t, cases, cases)
		want := "| 128B | 50 | 0.33 | 0.75 | 0.25 | " + verdict + " |"
		if star {
			want = "| 128B | 50 | 0.33 | 0.75 * | 0.25 | " + verdict + " |"
		}
		assert.Equal(t, want, row, verdict)
	}

	// The jobs disagree on grpc-server: Client 1/3 and 1/2, Server 3/4 and
	// 1/2. The geometric means keep Client × Server = Both.
	faster := scaled(1, true)
	faster[3].qps = 30000
	faster[3].bottleneck = "server"
	row, md = costRow(t, scaled(1, true), faster)
	assert.Equal(t, "| 128B | 50 | 0.41 ⚠ | 0.61 ⚠ * | 0.25 | client / server |", row)
	assert.Contains(t, md, "- ⚠ marks a value whose runs differ by more than 15%.")

	// No run had the client as the bottleneck of grpc-server: no mark.
	neither := scaled(1, true)
	neither[3].bottleneck = "neither"
	row, md = costRow(t, neither, neither)
	assert.Equal(t, "| 128B | 50 | 0.33 | 0.75 | 0.25 | neither |", row)
	assert.NotContains(t, md, "`*`")
}

func TestCompareWithAndWithoutGrpcServer(t *testing.T) {
	without := buildSummary(loadAll(t, "unary",
		unaryJob(t, "1", amd, fourFrameworks(128, 50, false)...),
		unaryJob(t, "2", amd, fourFrameworks(128, 50, false)...)), "fedcba9876543210", "2026-12-15", "")
	require.True(t, without.Complete)
	with := loadAll(t, "unary",
		unaryJob(t, "1", amd, fourFrameworks(128, 50, true)...),
		unaryJob(t, "2", amd, fourFrameworks(128, 50, true)...))

	// The earlier run lacks grpc-server: its cell has no change, and the
	// other cells compare as before.
	r, md := render(t, with, nil, cand(without))
	assert.Contains(t, md, "| 50 | grpc-server | 20,000 | – | 6.00 | – |")
	assert.Contains(t, md, "| 50 | grpc | 60,000 | +0.0% | 2.00 | +0.0% |")
	assert.Contains(t, md, "| 128B | 50 | 0.33 | 0.75 * | 0.25 | client |")
	assert.Empty(t, r.Annotations)

	// This run lacks grpc-server, which the earlier run measured.
	prev := buildSummary(with, "fedcba9876543210", "2026-12-15", "")
	r, md = render(t, loadAll(t, "unary", unaryJob(t, "1", amd, fourFrameworks(128, 50, false)...)), nil, cand(prev))
	assert.Contains(t, md, "- `fedcba9` measured grpc-server 128B c50 on EPYC 9V74; this run has no result for them on that model.")
	assert.NotContains(t, md, "Client and Server Cost")
	assert.Equal(t, []string{"grpc-server 128B c50: measured on " + amd + " in fedcba9, missing from this run"}, msgs(r.Annotations, failureTitle))
}

func TestPinnedSentence(t *testing.T) {
	dir := unaryJob(t, "1", amd, unaryCase{fw: "grpc", size: 128, conc: 50, qps: 1, p99: 1})
	writeJSON(t, filepath.Join(dir, "machine.json"), map[string]any{"job": "unary", "run": "1", "cpu_model": amd, "pinned": false})
	_, md := render(t, loadAll(t, "unary", dir), nil)
	assert.NotContains(t, md, "pinned")
	assert.Contains(t, md, "| unary 1 | "+amd+" | 4 | go1.25.0 | – | – |")
}

func TestTuningSentenceAndConfig(t *testing.T) {
	c := unaryCase{fw: "dubbo-go", size: 128, conc: 50, qps: 1, p99: 1}
	plain := unaryJob(t, "1", amd, c)
	tuned := unaryJob(t, "2", amd, c)
	doc := c.json(amd)
	doc["env"].(map[string]any)["client_tuning"] = map[string]any{"gogc": "400"}
	doc["env"].(map[string]any)["server_tuning"] = map[string]any{"gogc": "off", "gomemlimit": "1GiB", "pgo": "server.pgo"}
	writeJSON(t, filepath.Join(tuned, "data", c.name()+".json"), doc)

	_, md := render(t, loadAll(t, "unary", plain), nil)
	assert.NotContains(t, md, "Go runtime settings")
	_, md = render(t, loadAll(t, "unary", plain, tuned), nil)
	assert.Contains(t, md, "Go runtime settings of unary 2: client GOGC=400, server GOGC=off GOMEMLIMIT=1GiB PGO server.pgo.")

	base := buildSummary(loadAll(t, "unary", plain, plain), "0000000000000000", "2026-12-15", "")
	assert.Empty(t, base.Unary[0].Config.Tuning)
	cur := buildSummary(loadAll(t, "unary", tuned, tuned), "0123456789abcdef", "2026-12-16", "")
	assert.Equal(t, "client GOGC=400, server GOGC=off GOMEMLIMIT=1GiB PGO server.pgo", cur.Unary[0].Config.Tuning)
	got := compare(cur, cands(base))
	require.Len(t, got.Baselines, 1)
	assert.Equal(t, 1, got.Baselines[0].ConfigChanged, "tuned cells are not compared with default ones")

	same := compare(cur, cands(cur))
	require.Len(t, same.Baselines, 1)
	assert.Equal(t, 0, same.Baselines[0].ConfigChanged, "identically tuned cells compare cleanly")

	other := unaryJob(t, "3", amd, c)
	otherDoc := c.json(amd)
	otherDoc["env"].(map[string]any)["client_tuning"] = map[string]any{"gogc": "200"}
	writeJSON(t, filepath.Join(other, "data", c.name()+".json"), otherDoc)
	otherSum := buildSummary(loadAll(t, "unary", other, other), "fedcba9876543210", "2026-12-17", "")
	diff := compare(otherSum, cands(cur))
	require.Len(t, diff.Baselines, 1)
	assert.Equal(t, 1, diff.Baselines[0].ConfigChanged, "differently tuned cells are not compared")
}

func TestTuningMixedAcrossRuns(t *testing.T) {
	c := unaryCase{fw: "dubbo-go", size: 128, conc: 50, qps: 1, p99: 1}
	plain := unaryJob(t, "1", amd, c)
	tuned := unaryJob(t, "2", amd, c)
	doc := c.json(amd)
	doc["env"].(map[string]any)["server_tuning"] = map[string]any{"gogc": "400"}
	writeJSON(t, filepath.Join(tuned, "data", c.name()+".json"), doc)

	base := buildSummary(loadAll(t, "unary", plain, plain), "0000000000000000", "2026-12-15", "")
	require.True(t, base.Complete)
	cur := buildSummary(loadAll(t, "unary", plain, tuned), "0123456789abcdef", "2026-12-16", "")
	assert.False(t, cur.Complete, "a cell whose runs disagree on tuning makes the run incomplete")
	assert.Equal(t, mixedTuning, cur.Unary[0].Config.Tuning)

	got := compare(cur, cands(base))
	require.Len(t, got.Baselines, 1)
	assert.Equal(t, 1, got.Baselines[0].ConfigChanged, "a mixed cell is not compared with a default one")
	assert.Empty(t, got.Baselines[0].QPS)
	again := compare(cur, cands(cur))
	require.Len(t, again.Baselines, 1)
	assert.Equal(t, 1, again.Baselines[0].ConfigChanged, "a mixed cell is not compared with another mixed one")

	_, md := render(t, loadAll(t, "unary", plain, tuned), nil)
	assert.Contains(t, md, "- The runs of "+mdText(unaryKey{Framework: "dubbo-go", Size: 128, Concurrency: 50}.String())+
		" used different Go runtime settings")
	_, md = render(t, loadAll(t, "unary", tuned, tuned), nil)
	assert.NotContains(t, md, "different Go runtime settings")
}

func TestTuningSentenceScopesFrameworks(t *testing.T) {
	goCase := unaryCase{fw: "dubbo-go", size: 128, conc: 50, qps: 1, p99: 1}
	grpcCase := unaryCase{fw: "grpc", size: 128, conc: 50, qps: 1, p99: 1}
	javaCase := unaryCase{fw: "dubbo-java", size: 128, conc: 50, qps: 1, p99: 1}

	makeJob := func(runID string) string {
		dir := unaryJob(t, runID, amd, goCase, grpcCase, javaCase)
		goDoc := goCase.json(amd)
		goDoc["env"].(map[string]any)["client_tuning"] = map[string]any{"gogc": "400"}
		goDoc["env"].(map[string]any)["server_tuning"] = map[string]any{"gogc": "400", "pgo": "server_v1.pgo"}
		writeJSON(t, filepath.Join(dir, "data", goCase.name()+".json"), goDoc)

		grpcDoc := grpcCase.json(amd)
		grpcDoc["env"].(map[string]any)["client_tuning"] = map[string]any{"gogc": "400"}
		grpcDoc["env"].(map[string]any)["server_tuning"] = map[string]any{"gogc": "400"}
		writeJSON(t, filepath.Join(dir, "data", grpcCase.name()+".json"), grpcDoc)

		javaDoc := javaCase.json(amd)
		javaDoc["env"].(map[string]any)["client_tuning"] = map[string]any{"gogc": "400"}
		writeJSON(t, filepath.Join(dir, "data", javaCase.name()+".json"), javaDoc)
		return dir
	}

	_, md := render(t, loadAll(t, "unary", makeJob("1"), makeJob("2")), nil)
	assert.Contains(t, md, "Go runtime settings of unary 1, unary 2 (dubbo-go): client GOGC=400, server GOGC=400 PGO server\\_v1.pgo.")
	assert.Contains(t, md, "Go runtime settings of unary 1, unary 2 (grpc): client GOGC=400, server GOGC=400.")
	assert.Contains(t, md, "Go runtime settings of unary 1, unary 2 (dubbo-java): client GOGC=400.")
}

func TestUnaryFailures(t *testing.T) {
	runs := loadAll(t, "unary",
		unaryJob(t, "1", amd,
			unaryCase{fw: "dubbo-go", size: 1024, conc: 50, qps: 1000, p99: 1},
			unaryCase{fw: "dubbo-go", size: 1024, conc: 100, qps: 1000, p99: 2, successRate: 99.5},
			unaryCase{fw: "grpc", size: 1024, conc: 50, none: true}),
		unaryJob(t, "2", intel,
			unaryCase{fw: "dubbo-go", size: 1024, conc: 50, qps: 1000, p99: 1, interrupted: true},
			unaryCase{fw: "grpc", size: 1024, conc: 50, none: true}))
	r, md := render(t, runs, nil)

	assert.Contains(t, md, "| 50 | dubbo-go | 1,000 | 1.00 |")
	assert.Contains(t, md, "| 100 | dubbo-go | 1,000 | 2.00 |")
	// No call succeeded: QPS 0 and no P99.
	assert.Contains(t, md, "| 50 | grpc | 0 | – |")
	assert.Contains(t, md, "- unary 2 has no result for dubbo-go 1KiB c100.")
	assert.Contains(t, md, "- Calls failed or windows were cut short in grpc 1KiB c50 in unary 1 (0.00% succeeded), "+
		"dubbo-go 1KiB c100 in unary 1 (99.50% succeeded), dubbo-go 1KiB c50 in unary 2 (100.00% succeeded, interrupted), "+
		"grpc 1KiB c50 in unary 2 (0.00% succeeded).")
	assert.NotContains(t, md, "Every call succeeded")
	assert.Contains(t, md, "- The runs ran on different CPU models ("+amd+", "+intel+"); the means mix them.")
	assert.Equal(t, []string{
		"grpc 1KiB c50 in unary 1: 0.00% succeeded",
		"dubbo-go 1KiB c100 in unary 1: 99.50% succeeded",
		"dubbo-go 1KiB c50 in unary 2: 100.00% succeeded, interrupted",
		"grpc 1KiB c50 in unary 2: 0.00% succeeded",
		"unary 2 has no result for dubbo-go 1KiB c100",
	}, msgs(r.Annotations, failureTitle))

	s := buildSummary(runs, "c", "d", "")
	assert.False(t, s.Complete)
	for _, cell := range s.Unary {
		if cell.Framework == "grpc" {
			assert.Equal(t, []summaryRun{
				{Run: "unary 1", CPUModel: amd},
				{Run: "unary 2", CPUModel: intel},
			}, cell.Runs)
		}
		if cell.Framework == "dubbo-go" && cell.Concurrency == 50 {
			assert.True(t, cell.Runs[1].Interrupted)
		}
	}
}

func TestUnaryRunWithoutResults(t *testing.T) {
	empty := filepath.Join(t.TempDir(), "bench-unary-2")
	writeJSON(t, filepath.Join(empty, "machine.json"), map[string]any{"job": "unary", "run": "2", "cpu_model": intel})
	runs := loadAll(t, "unary",
		unaryJob(t, "1", amd, unaryCase{fw: "grpc", size: 128, conc: 50, qps: 100, p99: 1}),
		empty)
	r, md := render(t, runs, nil)
	assert.Contains(t, md, "- unary 2 produced no unary results.")
	// The empty job's CPU model does not count as mixing.
	assert.NotContains(t, md, "different CPU models")
	assert.Contains(t, md, "| 50 | grpc | 100 | 1.00 |")
	assert.Equal(t, []string{"unary 2 produced no unary results"}, msgs(r.Annotations, failureTitle))
	assert.False(t, buildSummary(runs, "c", "d", "").Complete)

	r, md = render(t, loadAll(t, "unary", empty), nil)
	assert.Contains(t, md, "No unary results.")
	assert.Equal(t, []string{"unary 2 produced no unary results"}, msgs(r.Annotations, failureTitle))
}

func TestUnaryIndexFiltersAndDuplicates(t *testing.T) {
	dir := unaryJob(t, "1", amd,
		unaryCase{fw: "grpc", size: 128, conc: 50, qps: 100, p99: 1},
		unaryCase{fw: "dubbo-go", size: 128, conc: 50, qps: 7, p99: 1, load: "open"})
	dup := unaryCase{fw: "grpc", size: 128, conc: 50, qps: 300, p99: 1}.json(amd)
	dup["name"] = "zz_grpc_again"
	writeJSON(t, filepath.Join(dir, "data", "zz_grpc_again.json"), dup)
	_, md := render(t, loadAll(t, "unary", dir), nil)

	assert.NotContains(t, md, "| dubbo-go |", "open-loop results stay out")
	assert.Contains(t, md, "| 50 | grpc | 300 | 1.00 |")
	assert.Contains(t, md, `- unary 1 has two results for grpc 128B c50, grpc\_128\_protobuf\_none\_50\_unary and zz\_grpc\_again; the report uses zz\_grpc\_again.`)
}

// prevSummary builds the summary of an earlier run with one job per CPU
// model, each measuring grpc 128 B c50 at qps.
func prevSummary(t *testing.T, sha, date string, qps float64, models ...string) *summary {
	t.Helper()
	var jobs []string
	for i, m := range models {
		jobs = append(jobs, unaryJob(t, strconv.Itoa(i+1), m, unaryCase{fw: "grpc", size: 128, conc: 50, qps: qps, p99: 2}))
	}
	return buildSummary(loadAll(t, "unary", jobs...), sha, date, "https://example.invalid/runs/"+sha[:3])
}

func TestCompareSameModel(t *testing.T) {
	prevRuns := loadAll(t, "unary",
		unaryJob(t, "1", amd,
			unaryCase{fw: "dubbo-go", size: 128, conc: 50, qps: 20000, p99: 5},
			unaryCase{fw: "grpc", size: 128, conc: 50, qps: 60000, p99: 2}),
		unaryJob(t, "2", intel,
			unaryCase{fw: "dubbo-go", size: 128, conc: 50, qps: 99999, p99: 99},
			unaryCase{fw: "grpc", size: 128, conc: 50, qps: 99999, p99: 99}))
	prev := buildSummary(prevRuns, "fedcba9876543210", "2026-12-15", "https://example.invalid/runs/7")
	require.True(t, prev.Complete)

	cur := loadAll(t, "unary",
		unaryJob(t, "1", amd,
			unaryCase{fw: "dubbo-go", size: 128, conc: 50, qps: 15000, p99: 7},
			unaryCase{fw: "grpc", size: 128, conc: 50, qps: 61200, p99: 2.1}),
		unaryJob(t, "2", amd,
			unaryCase{fw: "dubbo-go", size: 128, conc: 50, qps: 15000, p99: 7},
			unaryCase{fw: "grpc", size: 128, conc: 50, qps: 61200, p99: 2.1}))
	r, md := render(t, cur, nil, cand(prev))

	require.NotNil(t, r.Compare)
	require.Len(t, r.Compare.Baselines, 1)
	b := r.Compare.Baselines[0]
	assert.Equal(t, amd, b.CPUModel)
	assert.Equal(t, 2, b.CurrentRuns)
	assert.Equal(t, 1, b.PreviousRuns)
	assert.Empty(t, r.Compare.Unmatched)
	assert.Contains(t, md, "| Concurrency | Framework | QPS | Change vs fedcba9 on EPYC 9V74 | P99 ms | Change vs fedcba9 on EPYC 9V74 |")
	// The Intel run of the previous report is left out of the comparison.
	assert.Contains(t, md, "| 50 | dubbo-go | 15,000 | **-25.0%** | 7.00 | **+40.0%** |")
	assert.Contains(t, md, "| 50 | grpc | 61,200 | +2.0% | 2.10 | +5.0% |")
	assert.Contains(t, md, "- Change vs [fedcba9](https://example.invalid/runs/7) on EPYC 9V74: the newest earlier run with a clean job on "+
		amd+", from 2026-12-15 (2 jobs here, 1 job there).")
	assert.Contains(t, md, "- A bold change is a regression of more than 20%.")
	assert.Equal(t, []string{
		"dubbo-go 128B c50 QPS -25.0% vs fedcba9 on " + amd,
		"dubbo-go 128B c50 P99 +40.0% vs fedcba9 on " + amd,
	}, msgs(r.Annotations, regressionTitle))
	assert.Empty(t, msgs(r.Annotations, failureTitle))
}

func TestCompareModelTwoRunsBack(t *testing.T) {
	newer := prevSummary(t, "aaaaaaa111", "2026-12-16", 100, intel)
	older := prevSummary(t, "bbbbbbb222", "2026-12-14", 80, amd)
	cur := buildSummary(loadAll(t, "unary",
		unaryJob(t, "1", amd, unaryCase{fw: "grpc", size: 128, conc: 50, qps: 100, p99: 2})), "c", "", "")

	c := compare(cur, cands(newer, older))
	require.Len(t, c.Baselines, 1)
	assert.Equal(t, "bbbbbbb222", c.Baselines[0].Commit)
	assert.Equal(t, "2026-12-14", c.Baselines[0].Date)
	assert.InDelta(t, 0.25, c.Baselines[0].QPS[grpc128], 1e-9)
	assert.Empty(t, c.Unmatched)
	assert.Nil(t, compare(cur, nil))
}

func TestCompareModelsInDifferentRuns(t *testing.T) {
	prevs := cands(
		prevSummary(t, "aaaaaaa111", "2026-12-16", 100, third),
		prevSummary(t, "bbbbbbb222", "2026-12-15", 50, amd),
		// Older than the runs above: neither model is compared with it.
		prevSummary(t, "ccccccc333", "2026-12-14", 1, amd, third),
	)
	cur := loadAll(t, "unary",
		unaryJob(t, "1", third, unaryCase{fw: "grpc", size: 128, conc: 50, qps: 110, p99: 2}),
		unaryJob(t, "2", amd, unaryCase{fw: "grpc", size: 128, conc: 50, qps: 39, p99: 2}))
	// The complete older run would win; give it another payload so it has no
	// job the current run can use.
	prevs[2].S.Complete = false
	r, md := render(t, cur, nil, prevs...)

	require.Len(t, r.Compare.Baselines, 2)
	assert.Equal(t, third, r.Compare.Baselines[0].CPUModel)
	assert.Equal(t, "aaaaaaa111", r.Compare.Baselines[0].Commit)
	assert.Equal(t, amd, r.Compare.Baselines[1].CPUModel)
	assert.Equal(t, "bbbbbbb222", r.Compare.Baselines[1].Commit)
	assert.Contains(t, md, "| Concurrency | Framework | QPS | Change vs aaaaaaa on Xeon 6975P-C | Change vs bbbbbbb on EPYC 9V74 | "+
		"P99 ms | Change vs aaaaaaa on Xeon 6975P-C | Change vs bbbbbbb on EPYC 9V74 |")
	assert.Contains(t, md, "| 50 | grpc | 75 ⚠ | +10.0% | **-22.0%** | 2.00 | +0.0% | +0.0% |")
	assert.Contains(t, md, "- Change vs [aaaaaaa](https://example.invalid/runs/aaa) on Xeon 6975P-C: the newest earlier run (an incomplete one) with a clean job on "+third+", from 2026-12-16")
	assert.Contains(t, md, "- Change vs [bbbbbbb](https://example.invalid/runs/bbb) on EPYC 9V74: the newest earlier run (an incomplete one) with a clean job on "+amd+", from 2026-12-15")
	assert.Equal(t, []string{"grpc 128B c50 QPS -22.0% vs bbbbbbb on " + amd}, msgs(r.Annotations, regressionTitle))
}

func TestComparePrefersComplete(t *testing.T) {
	newer := prevSummary(t, "aaaaaaa111", "2026-12-16", 100, amd)
	older := prevSummary(t, "bbbbbbb222", "2026-12-14", 80, amd, amd)
	require.False(t, newer.Complete)
	require.True(t, older.Complete)
	cur := buildSummary(loadAll(t, "unary",
		unaryJob(t, "1", amd, unaryCase{fw: "grpc", size: 128, conc: 50, qps: 100, p99: 2})), "c", "", "")

	c := compare(cur, cands(newer, older))
	require.Len(t, c.Baselines, 1)
	assert.Equal(t, "bbbbbbb222", c.Baselines[0].Commit)
	assert.False(t, c.Baselines[0].Incomplete)

	c = compare(cur, cands(newer))
	require.Len(t, c.Baselines, 1)
	assert.True(t, c.Baselines[0].Incomplete)
}

func TestCompareSkipsDegradedBaseline(t *testing.T) {
	// The newer run's only job on amd lost calls in its one cell: the model
	// falls back to the older run.
	newer := buildSummary(loadAll(t, "unary",
		unaryJob(t, "1", amd, unaryCase{fw: "grpc", size: 128, conc: 50, qps: 999, p99: 9, successRate: 99}),
		unaryJob(t, "2", amd, unaryCase{fw: "grpc", size: 128, conc: 50, qps: 999, p99: 9, interrupted: true})),
		"aaaaaaa111", "2026-12-16", "")
	older := prevSummary(t, "bbbbbbb222", "2026-12-14", 80, amd)
	cur := buildSummary(loadAll(t, "unary",
		unaryJob(t, "1", amd, unaryCase{fw: "grpc", size: 128, conc: 50, qps: 100, p99: 2})), "c", "", "")

	c := compare(cur, cands(newer, older))
	require.Len(t, c.Baselines, 1)
	assert.Equal(t, "bbbbbbb222", c.Baselines[0].Commit)
	assert.InDelta(t, 0.25, c.Baselines[0].QPS[grpc128], 1e-9)

	// A degraded cell in a run that is otherwise clean on the model has no
	// change; the clean cells still compare.
	mixed := buildSummary(loadAll(t, "unary",
		unaryJob(t, "1", amd,
			unaryCase{fw: "grpc", size: 128, conc: 50, qps: 999, p99: 9, successRate: 50},
			unaryCase{fw: "dubbo-go", size: 128, conc: 50, qps: 50, p99: 1})),
		"ddddddd444", "2026-12-16", "")
	cur = buildSummary(loadAll(t, "unary",
		unaryJob(t, "1", amd,
			unaryCase{fw: "grpc", size: 128, conc: 50, qps: 100, p99: 2},
			unaryCase{fw: "dubbo-go", size: 128, conc: 50, qps: 100, p99: 1})), "c", "", "")
	c = compare(cur, cands(mixed))
	require.Len(t, c.Baselines, 1)
	assert.NotContains(t, c.Baselines[0].QPS, grpc128)
	assert.InDelta(t, 1.0, c.Baselines[0].QPS[unaryKey{Framework: "dubbo-go", Size: 128, Concurrency: 50}], 1e-9)
}

func TestCompareBaselineCellMissing(t *testing.T) {
	prev := buildSummary(loadAll(t, "unary",
		unaryJob(t, "1", amd,
			unaryCase{fw: "grpc", size: 128, conc: 50, qps: 100, p99: 2},
			unaryCase{fw: "dubbo-go", size: 128, conc: 50, qps: 100, p99: 2})),
		"bbbbbbb222", "2026-12-15", "https://example.invalid/runs/b")
	cur := loadAll(t, "unary", unaryJob(t, "1", amd, unaryCase{fw: "grpc", size: 128, conc: 50, qps: 100, p99: 2}))
	r, md := render(t, cur, nil, cand(prev))

	assert.Contains(t, md, "- [bbbbbbb](https://example.invalid/runs/b) measured dubbo-go 128B c50 on EPYC 9V74; this run has no result for them on that model.")
	assert.Equal(t, []string{"dubbo-go 128B c50: measured on " + amd + " in bbbbbbb, missing from this run"}, msgs(r.Annotations, failureTitle))
}

func TestCompareConfigChanged(t *testing.T) {
	prev := buildSummary(loadAll(t, "unary",
		unaryJob(t, "1", amd, unaryCase{fw: "grpc", size: 128, conc: 50, qps: 100, p99: 2, warmup: "5s"})),
		"bbbbbbb222", "2026-12-15", "")
	cur := loadAll(t, "unary", unaryJob(t, "1", amd, unaryCase{fw: "grpc", size: 128, conc: 50, qps: 10, p99: 2}))
	r, md := render(t, cur, nil, cand(prev))

	require.Len(t, r.Compare.Baselines, 1)
	assert.Equal(t, 1, r.Compare.Baselines[0].ConfigChanged)
	assert.Contains(t, md, "- 1 cells were measured with another configuration in `bbbbbbb` and have no change on EPYC 9V74.")
	assert.Contains(t, md, "| 50 | grpc | 10 | – | 2.00 | – |")
	assert.Empty(t, msgs(r.Annotations, regressionTitle))
}

func TestCompareNoMatch(t *testing.T) {
	prevs := cands(
		prevSummary(t, "aaaaaaa111", "2026-12-16", 100, third),
		prevSummary(t, "bbbbbbb222", "2026-12-15", 100, third),
	)
	cur := loadAll(t, "unary", unaryJob(t, "1", amd, unaryCase{fw: "grpc", size: 128, conc: 50, qps: 100, p99: 1}))
	r, md := render(t, cur, nil, prevs...)

	assert.Empty(t, r.Compare.Baselines)
	assert.Equal(t, []string{amd}, r.Compare.Unmatched)
	assert.Contains(t, md, "- None of the 2 usable earlier runs had a clean job on "+amd+", so it has no change column.")
	assert.Contains(t, md, "| Concurrency | Framework | QPS | P99 ms |")
	assert.NotContains(t, md, "Change vs")
	assert.NotContains(t, md, "bold change")
	assert.Empty(t, r.Annotations)

	_, md = render(t, cur, nil)
	assert.Contains(t, md, "- No earlier run to compare with.")
}

func TestCompareUnknownModel(t *testing.T) {
	dir := unaryJob(t, "1", "", unaryCase{fw: "grpc", size: 128, conc: 50, qps: 100, p99: 1})
	require.NoError(t, os.Remove(filepath.Join(dir, "machine.json")))
	prev := buildSummary(loadAll(t, "unary", dir), "aaaaaaa111", "2026-12-16", "")
	r, md := render(t, loadAll(t, "unary", dir), nil, cand(prev))
	assert.Empty(t, r.Compare.Baselines)
	assert.Empty(t, r.Compare.Unmatched)
	assert.Contains(t, md, "| unary bench-unary-1 | unknown |")
}

func TestCompareUnusable(t *testing.T) {
	cur := loadAll(t, "unary", unaryJob(t, "1", amd, unaryCase{fw: "grpc", size: 128, conc: 50, qps: 100, p99: 1}))
	old := candidate{Commit: "abcdef0123", URL: "https://example.invalid/runs/1", Reason: "its summary.json has schema 1, this report reads 2"}
	r, md := render(t, cur, nil, old)

	assert.Contains(t, md, "- Could not compare with [abcdef0](https://example.invalid/runs/1): its summary.json has schema 1, this report reads 2.")
	assert.NotContains(t, md, "No earlier run")
	assert.NotContains(t, md, "None of the")
	assert.Empty(t, r.Compare.Baselines)

	// A usable run next to it still gives a column.
	_, md = render(t, cur, nil, old, cand(prevSummary(t, "bbbbbbb222", "2026-12-15", 100, amd)))
	assert.Contains(t, md, "Change vs bbbbbbb on EPYC 9V74")
	assert.Contains(t, md, "- Could not compare with [abcdef0]")
}

func TestReadCandidate(t *testing.T) {
	dir := t.TempDir()
	_, err := readCandidate(filepath.Join(dir, "absent.json"))
	require.Error(t, err)

	other := filepath.Join(dir, "other.json")
	writeJSON(t, other, map[string]any{"schema_version": 1, "commit": "abc", "run_url": "https://example.invalid/runs/1"})
	c, err := readCandidate(other)
	require.NoError(t, err)
	assert.Nil(t, c.S)
	assert.Equal(t, "abc", c.Commit)
	assert.Equal(t, "its summary.json has schema 1, this report reads 2", c.Reason)

	bad := filepath.Join(dir, "bad.json")
	require.NoError(t, os.WriteFile(bad, []byte("{"), 0o644))
	c, err = readCandidate(bad)
	require.NoError(t, err)
	assert.Nil(t, c.S)
	assert.Contains(t, c.Reason, "unreadable summary.json")

	good := filepath.Join(dir, "good.json")
	writeJSON(t, good, prevSummary(t, "aaaaaaa111", "2026-12-16", 100, amd))
	c, err = readCandidate(good)
	require.NoError(t, err)
	require.NotNil(t, c.S)
	assert.Empty(t, c.Reason)
	assert.Equal(t, "aaaaaaa111", c.S.Commit)
}

func TestEscaping(t *testing.T) {
	evil := "Evil | *CPU* [x](javascript:alert(1)) <b>"
	cur := loadAll(t, "unary", unaryJob(t, "1", evil, unaryCase{fw: "grpc", size: 128, conc: 50, qps: 100, p99: 1}))
	prev := prevSummary(t, "aaaaaaa111", "2026-12-16", 100, evil)
	prev.Commit = "not a sha](x)"
	prev.RunURL = "javascript:alert(1)"
	prev.Date = "2026 | `x`"
	unusable := candidate{Path: "previous/1/summary.json", Commit: "zzz", URL: "https://example.invalid/a b", Reason: "it | broke"}
	_, md := render(t, cur, nil, cand(prev), unusable)

	assert.Contains(t, md, `Evil \| \*CPU\* \[x\](javascript:alert(1)) &lt;b&gt;`)
	assert.NotContains(t, md, "[x](javascript")
	assert.Contains(t, md, "Change vs `unknown` on ")
	assert.Contains(t, md, "from 2026 \\| \\`x\\`")
	assert.Contains(t, md, "- Could not compare with `unknown`: it \\| broke.")
}

func TestLoadRunWarnings(t *testing.T) {
	dir := unaryJob(t, "1", amd, unaryCase{fw: "grpc", size: 128, conc: 50, qps: 1, p99: 1})
	require.NoError(t, os.WriteFile(filepath.Join(dir, "data", "truncated.json"), []byte(`{"name":`), 0o644))
	newer := unaryCase{fw: "dubbo-go", size: 128, conc: 50, qps: 1, p99: 1}.json(amd)
	newer["schema_version"] = 2
	writeJSON(t, filepath.Join(dir, "data", "newer.json"), newer)
	noLatency := unaryCase{fw: "grpc", size: 1024, conc: 50, qps: 1, p99: 1}.json(amd)
	delete(noLatency["result"].(map[string]any), "latency_ms")
	writeJSON(t, filepath.Join(dir, "data", "nolatency.json"), noLatency)

	var warnings []string
	r, err := loadRun(dir, "unary", func(msg string) { warnings = append(warnings, msg) })
	require.NoError(t, err)
	assert.Len(t, r.Results, 3)
	require.Len(t, warnings, 3)
	assert.Contains(t, warnings[0], "newer.json: result schema_version 2, the report reads 1")
	assert.Contains(t, warnings[1], "nolatency.json: 1000 successes but no latency_ms")
	assert.Contains(t, warnings[2], "truncated.json")
	assert.Equal(t, "unary 1", r.Label)
	assert.Equal(t, amd, r.CPUModel())

	// Without machine.json the label comes from the directory and the CPU
	// model from the results.
	require.NoError(t, os.Remove(filepath.Join(dir, "machine.json")))
	r, err = loadRun(dir, "unary", func(string) {})
	require.NoError(t, err)
	assert.Equal(t, "unary bench-unary-1", r.Label)
	assert.Equal(t, amd, r.CPUModel())
}

func TestShortModel(t *testing.T) {
	assert.Equal(t, "EPYC 9V74", shortModel(amd))
	assert.Equal(t, "XEON PLATINUM 8573C", shortModel(intel))
	assert.Equal(t, "Xeon 6975P-C", shortModel(third))
	assert.Equal(t, "Neoverse-V2", shortModel("Neoverse-V2"))
}

// streamJob writes one streaming job with a sweep step and a slow-client
// pair per framework.
func streamJob(t *testing.T, id string, sps, gor float64) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "bench-streaming-"+id)
	writeJSON(t, filepath.Join(dir, "machine.json"), map[string]any{"job": "streaming", "run": id, "cpu_model": amd, "nproc": 4})
	gen := map[string]any{"first_chunk_delay": "100ms", "chunks": 100, "chunk_size": 64, "chunk_interval": "20ms"}
	write := func(name, fw string, conc int, timeline []map[string]any) {
		writeJSON(t, filepath.Join(dir, "data", name+".json"), map[string]any{
			"schema_version": 1, "name": name, "timestamp": "2026-12-16T09:00:00Z",
			"params": map[string]any{"framework": fw, "call_mode": "generate", "load": "closed", "concurrency": conc, "generate": gen},
			"env":    map[string]any{"cpu_model": amd},
			"result": map[string]any{
				"qps": sps, "window_start": "2026-12-16T09:00:05Z", "window_seconds": 4, "success": 100, "success_rate": 100,
				"server": map[string]any{"cpu_cores": 0.5},
				"stream": map[string]any{
					"streams_per_sec":  sps,
					"ttft_overhead_ms": map[string]any{"p50": 0.8, "p99": 1.5},
					"chunk_gap_ms":     map[string]any{"p50": 20, "p99": 21},
				},
			},
			"timeline_start":  "2026-12-16T09:00:00Z",
			"server_timeline": timeline,
		})
	}
	// Points before the window (t < 5) and after it (t > 9) are left out.
	timeline := []map[string]any{
		{"t": 0, "goroutines": 5, "rss_mb": 10},
		{"t": 5, "goroutines": gor, "rss_mb": 70},
		{"t": 6, "goroutines": gor, "rss_mb": 80},
		{"t": 7, "goroutines": gor + 100, "rss_mb": 75},
		{"t": 20, "goroutines": 1000, "rss_mb": 500},
	}
	for _, fw := range []string{"grpc", "dubbo-go"} {
		write(fw+"_generate_c200", fw, 200, nil)
		write(fw+"_generate_c50_slow0_timeout0", fw, 50, timeline)
		write(fw+"_generate_c50_slow200_timeout0", fw, 50, timeline)
		writeJSON(t, filepath.Join(dir, "data", fw+"_generate_c50_slow200_timeout0"+slowSuffix), map[string]any{
			"hold": "20s", "opened": 590, "reset_by_server": 0, "held_to_end": 380, "stalled": 10,
		})
	}
	write("dubbo-go_generate_c50_slow200_timeout5s", "dubbo-go", 50, timeline)
	writeJSON(t, filepath.Join(dir, "data", "dubbo-go_generate_c50_slow200_timeout5s"+slowSuffix), map[string]any{
		"hold": "20s", "opened": 590, "reset_by_server": 340, "held_to_end": 50,
	})
	return dir
}

func TestStreamTables(t *testing.T) {
	stream := loadAll(t, "streaming", streamJob(t, "1", 96, 60), streamJob(t, "2", 98, 80))
	r, md := render(t, nil, stream)

	assert.Contains(t, md, "No unary results.")
	assert.Contains(t, md, "`scripts/run_stream.sh` with dubbo-go and grpc in each job; 2 jobs (streaming 1, streaming 2), the tables show their mean. "+
		"Each stream sends 100 chunks of 64 B every 20ms after a 100ms prefill.")
	assert.Contains(t, md, "- Every stream completed.")
	assert.Contains(t, md, "| Concurrent streams | Streams/s (dubbo-go / grpc) | Server CPU cores (dubbo-go / grpc) |")
	assert.Contains(t, md, "| 200 | 97 / 97 | 0.50 / 0.50 | 0.8 / 1.5 · 0.8 / 1.5 | 21.0 / 21.0 |")
	assert.Contains(t, md, "50 normal streams next to slow streams held for 20s:")
	// The window covers t 5 to 9: goroutines median 60 and 80 (mean 70,
	// spread 33%), RSS peak 80.
	assert.Contains(t, md, "| dubbo-go | 0 | none | 1.5 | 21.0 | 70 ⚠ | 80 |  |")
	assert.Contains(t, md, "| dubbo-go | 200 | none | 1.5 | 21.0 | 70 ⚠ | 80 | 0 of 390 |")
	assert.Contains(t, md, "| dubbo-go | 200 | 5s | 1.5 | 21.0 | 70 ⚠ | 80 | 340 of 390 |")
	assert.Contains(t, md, "| grpc | 200 | none |")
	assert.Less(t, strings.Index(md, "| dubbo-go | 200 | 5s"), strings.Index(md, "| grpc | 0 | none"))
	assert.Contains(t, md, "- ⚠ marks a value whose jobs differ by more than 15%.")
	assert.Contains(t, md, "| streaming 1 | "+amd+" | 4 |")
	assert.NotContains(t, md, "different CPU models")
	assert.Empty(t, r.Annotations)

	second := streamJob(t, "2", 98, 80)
	writeJSON(t, filepath.Join(second, "machine.json"), map[string]any{"job": "streaming", "run": "2", "cpu_model": intel})
	_, md = render(t, nil, loadAll(t, "streaming", streamJob(t, "1", 96, 60), second))
	assert.Contains(t, md, "- The jobs ran on different CPU models ("+amd+", "+intel+"); the means mix them.")
}

func TestStreamNotes(t *testing.T) {
	first := streamJob(t, "1", 96, 60)
	second := streamJob(t, "2", 96, 60)
	data := filepath.Join(second, "data")
	// No stream completed in the 200-stream sweep of grpc.
	writeJSON(t, filepath.Join(data, "grpc_generate_c200.json"), map[string]any{
		"schema_version": 1, "name": "grpc_generate_c200",
		"params": map[string]any{"framework": "grpc", "call_mode": "generate", "concurrency": 200},
		"result": map[string]any{"qps": 0, "success": 0, "failure": 200, "success_rate": 0},
	})
	// A signal cut the dubbo-go sweep short.
	var res map[string]any
	raw, err := os.ReadFile(filepath.Join(data, "dubbo-go_generate_c200.json"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &res))
	res["result"].(map[string]any)["interrupted"] = true
	writeJSON(t, filepath.Join(data, "dubbo-go_generate_c200.json"), res)
	// One case is gone, one slow report is gone, one shows open failures.
	require.NoError(t, os.Remove(filepath.Join(data, "grpc_generate_c50_slow0_timeout0.json")))
	require.NoError(t, os.Remove(filepath.Join(data, "grpc_generate_c50_slow200_timeout0"+slowSuffix)))
	writeJSON(t, filepath.Join(data, "dubbo-go_generate_c50_slow200_timeout5s"+slowSuffix), map[string]any{
		"hold": "20s", "opened": 150, "open_failures": 50, "reset_by_server": 100, "held_to_end": 30,
	})

	r, md := render(t, nil, loadAll(t, "streaming", first, second))
	assert.NotContains(t, md, "Every stream completed")
	assert.Contains(t, md, "- streaming 2 has no slow client report for grpc 50 streams next to 200 slow, send timeout none.")
	assert.Contains(t, md, "- In streaming 2, 50 slow streams of dubbo-go 50 streams next to 200 slow, send timeout 5s failed to open (150 opened).")
	assert.Contains(t, md, "- streaming 2 has no result for grpc 50 streams next to 0 slow, send timeout none.")
	assert.Contains(t, md, "- Streams failed or windows were cut short in dubbo-go 200 streams in streaming 2 (100.00% succeeded, interrupted); "+
		"grpc 200 streams in streaming 2 (0.00% succeeded).")
	// The failed sweep counts 0 streams/s and has no latency.
	assert.Contains(t, md, "| 200 | 96 / 48 ⚠ | 0.50 / 0.50 | 0.8 / 1.5 · 0.8 / 1.5 | 21.0 / 21.0 |")
	assert.Equal(t, []string{
		"dubbo-go 200 streams in streaming 2: 100.00% succeeded, interrupted",
		"dubbo-go 50 streams next to 200 slow, send timeout 5s in streaming 2: 50 slow streams failed to open",
		"grpc 200 streams in streaming 2: 0.00% succeeded",
		"streaming 2 has no slow client report for grpc 50 streams next to 200 slow, send timeout none",
		"streaming 2 has no result for grpc 50 streams next to 0 slow, send timeout none",
	}, msgs(r.Annotations, failureTitle))
}

func TestParseStreamCase(t *testing.T) {
	c, ok := parseStreamCase("dubbo-go_generate_c2000")
	require.True(t, ok)
	assert.Equal(t, streamCase{Framework: "dubbo-go", Concurrency: 2000, Slow: -1}, c)

	c, ok = parseStreamCase("grpc_generate_c50_slow200_timeout5s")
	require.True(t, ok)
	assert.Equal(t, streamCase{Framework: "grpc", Concurrency: 50, Slow: 200, Timeout: "5s"}, c)

	_, ok = parseStreamCase("dubbo-go_1024_protobuf_none_100_unary")
	assert.False(t, ok)
}

// TestTestdata renders the output of real benchmark jobs: the client and the
// slow client run with short windows, trimmed to a few cases.
func TestTestdata(t *testing.T) {
	out := t.TempDir()
	var stdout, stderr bytes.Buffer
	err := generate(options{
		unary:  dirs{"testdata/jobs/bench-unary-1", "testdata/jobs/bench-unary-2"},
		stream: dirs{"testdata/jobs/bench-streaming-1", "testdata/jobs/bench-streaming-2"},
		out:    out,
	}, &stdout, &stderr)
	require.NoError(t, err)
	assert.Empty(t, stderr.String())
	data, err := os.ReadFile(filepath.Join(out, "report.md"))
	require.NoError(t, err)
	md := string(data)

	assert.Contains(t, md, "Commit `0123456`, measured on 2026-12-16.")
	assert.Contains(t, md, "| unary 1 | AMD EPYC 7763 64-Core Processor | 4 | go1.25.0 | openjdk version \"17.0.13\" 2024-10-15 | 3.2.0 |")
	assert.Contains(t, md, "| streaming 2 | AMD EPYC 7763 64-Core Processor | 4 | go1.25.0 | – | – |")
	assert.Contains(t, md, "| Warmup / Duration | 1s / 3s per case |")
	// dubbo-go: QPS 31,875.3 and 15,937.7, P99 1.426 and 2.852 ms.
	assert.Contains(t, md, "| 20 | dubbo-go | 23,907 ⚠ | 2.14 ⚠ |")
	assert.Contains(t, md, "| 20 | grpc | 98,924 | 0.50 |")
	assert.Contains(t, md, "| dubbo-go | 2.54 | 47 | neither |")
	assert.Contains(t, md, "| grpc | 2.50 | 34 | neither |")
	assert.Contains(t, md, "| 20 | 7 / 7 | 0.10 / 0.11 | 1.1 / 3.7 · 0.7 / 6.1 | 20.8 / 21.0 |")
	// The window starts 1 s into the timeline: goroutines 51, 56, 56, 55, 56
	// and RSS up to 41.9 MB; 54 resets of 54 + 13 holds that ended.
	assert.Contains(t, md, "| dubbo-go | 20 | 2s | 2.1 | 20.7 | 56 | 42 | 54 of 67 |")
	assert.Contains(t, md, "5 normal streams next to slow streams held for 3s:")
	assert.Contains(t, md, "- Every call succeeded.")
	assert.Contains(t, md, "- Every stream completed.")
	assert.NotContains(t, md, "Client and Server Cost", "the jobs ran without grpc-server")
	assert.Empty(t, stdout.String())

	raw, err := os.ReadFile(filepath.Join(out, "summary.json"))
	require.NoError(t, err)
	var s summary
	require.NoError(t, json.Unmarshal(raw, &s))
	assert.True(t, s.Complete)
	assert.Equal(t, summarySchemaVersion, s.SchemaVersion)
	require.Len(t, s.Unary, 2)
	assert.Equal(t, "dubbo-go", s.Unary[0].Framework)
	assert.Equal(t, cellConfig{Load: "closed", Serialization: "protobuf", Compression: "none", Warmup: "1s", Duration: "3s", ResultSchemaVersion: 1},
		s.Unary[0].Config)
	assert.InDelta(t, 31875.333, s.Unary[0].Runs[0].QPS, 1e-3)
	assert.InDelta(t, 2.852332, s.Unary[0].Runs[1].P99Ms, 1e-9)
}

func TestGenerate(t *testing.T) {
	out := t.TempDir()
	prevDir := t.TempDir()
	// Newest first: a run on another model, a run whose artifact expired
	// (no file), a run of the old schema, then the run to compare with.
	writeJSON(t, filepath.Join(prevDir, "4", "summary.json"), prevSummary(t, "aaaaaaa111", "2026-12-16", 100, intel))
	writeJSON(t, filepath.Join(prevDir, "2", "summary.json"), map[string]any{"schema_version": 1, "commit": "ccccccc333"})
	older := buildSummary(loadAll(t, "unary",
		unaryJob(t, "1", amd, unaryCase{fw: "grpc", size: 128, conc: 50, qps: 100, p99: 1})), "fedcba9876543210", "2026-12-15", "")
	writeJSON(t, filepath.Join(prevDir, "1", "summary.json"), older)

	var stdout, stderr bytes.Buffer
	opts := options{
		unary: dirs{unaryJob(t, "1", amd, unaryCase{fw: "grpc", size: 128, conc: 50, qps: 50, p99: 1})},
		previous: dirs{
			filepath.Join(prevDir, "4", "summary.json"),
			filepath.Join(prevDir, "3", "summary.json"),
			filepath.Join(prevDir, "2", "summary.json"),
			filepath.Join(prevDir, "1", "summary.json"),
		},
		runURL: "https://example.invalid/runs/8",
		out:    out,
	}
	err := generate(opts, &stdout, &stderr)
	require.NoError(t, err)
	assert.Contains(t, stderr.String(), "previous summary "+filepath.Join(prevDir, "3", "summary.json")+" skipped")

	md, err := os.ReadFile(filepath.Join(out, "report.md"))
	require.NoError(t, err)
	assert.Contains(t, string(md), "| 50 | grpc | 50 | **-50.0%** | 1.00 | +0.0% |")
	assert.Contains(t, string(md), "- Change vs `fedcba9` on EPYC 9V74: the newest earlier run (an incomplete one) with a clean job on "+amd+", from 2026-12-15")
	assert.Contains(t, string(md), "- Could not compare with `ccccccc`: its summary.json has schema 1, this report reads 2.")
	assert.Contains(t, string(md), "Commit `0123456`, measured on 2026-12-16.")

	c, err := readCandidate(filepath.Join(out, "summary.json"))
	require.NoError(t, err)
	require.NotNil(t, c.S)
	s := c.S
	assert.Equal(t, "https://example.invalid/runs/8", s.RunURL)
	assert.Equal(t, "0123456789abcdef", s.Commit)
	assert.False(t, s.Complete, "one unary job")
	require.Len(t, s.Unary, 1)
	assert.Equal(t, []summaryRun{{Run: "unary 1", CPUModel: amd, QPS: 50, P99Ms: 1, SuccessRate: 100}}, s.Unary[0].Runs)
	assert.Contains(t, stdout.String(), "Benchmark regression: grpc 128B c50 QPS -50.0% vs fedcba9")

	// In GitHub Actions the same warning is an annotation with % escaped.
	opts.actions = true
	stdout.Reset()
	require.NoError(t, generate(opts, &stdout, &stderr))
	assert.Contains(t, stdout.String(), "::warning title=Benchmark regression::grpc 128B c50 QPS -50.0%25 vs fedcba9")

	err = generate(options{unary: dirs{t.TempDir()}, out: out}, &stdout, &stderr)
	require.EqualError(t, err, "no results found")
}

func TestPrintAnnotations(t *testing.T) {
	var many []annotation
	for range 6 {
		many = append(many, annotation{Title: regressionTitle, Msg: "r"})
	}
	for range 6 {
		many = append(many, annotation{Title: failureTitle, Msg: "f 50%\nnext"})
	}
	many = append(many, annotation{Title: inputTitle, Msg: "i"})
	var b bytes.Buffer
	printAnnotations(&b, many, true)
	lines := strings.Split(strings.TrimSpace(b.String()), "\n")
	require.Len(t, lines, maxAnnotations)
	assert.Equal(t, "::warning title=Benchmark failure::f 50%25%0Anext", lines[0])
	assert.Equal(t, "::warning title=Benchmark input::i", lines[6])
	assert.Equal(t, "::warning title=Benchmark regression::r", lines[7])
	assert.Equal(t, "::warning title=Benchmark report::4 more warnings, see the report and the log", lines[maxAnnotations-1])

	b.Reset()
	printAnnotations(&b, []annotation{{Title: regressionTitle, Msg: "y"}}, false)
	assert.Equal(t, "Benchmark regression: y\n", b.String())
}

func TestFormat(t *testing.T) {
	assert.Equal(t, "1,234,567", thousands(1234566.6))
	assert.Equal(t, "594", thousands(594))
	assert.Equal(t, "-1,000", thousands(-1000))
	assert.Equal(t, "128B", sizeLabel(128))
	assert.Equal(t, "16KiB", sizeLabel(16384))
	assert.Equal(t, "1MiB", sizeLabel(1048576))
	assert.Equal(t, "1500B", sizeLabel(1500))
	assert.Equal(t, "182", ms(181.97))
	assert.Equal(t, "25.9", ms(25.87))
	assert.Equal(t, "+2.0%", percent(0.02))
	assert.Equal(t, "+0.0%", percent(-0.0004))
	assert.Equal(t, "-0.1%", percent(-0.0006))
	assert.Equal(t, "0123456", shortSHA("0123456789"))
	assert.Equal(t, "unknown", shortSHA(""))
	assert.Equal(t, "unknown", shortSHA("main"))
	assert.Empty(t, safeURL("http://example.invalid/x"))
	assert.Empty(t, safeURL("https://example.invalid/x)"))
	assert.Equal(t, "https://github.com/o/r/actions/runs/1", safeURL("https://github.com/o/r/actions/runs/1"))
}
