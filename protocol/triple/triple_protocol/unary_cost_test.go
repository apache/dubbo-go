//go:build unary_cost && !race

/*
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements.  See the NOTICE file distributed with
 * this work for additional information regarding copyright ownership.
 * The ASF licenses this file to You under the Apache License, Version 2.0
 * (the "License"); you may not use this file except in compliance with
 * the License.  You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

// TestUnaryCallCost checks that a Triple unary call costs no more than the
// counts in testdata/unary_cost_baseline.txt: the profiled heap allocations
// of the client and the server, the reads, writes and flushes of the server,
// and the shape of the HTTP/2 response. It builds only with the unary_cost
// tag and without the race detector, which changes allocation counts. Run it
// alone, since it counts the allocations of the whole process:
//
//	go test -tags unary_cost ./protocol/triple/triple_protocol -run '^TestUnaryCallCost$' -count=1 -v
//
// A change that adds cost on purpose updates the baseline in the same change.
// The "Triple Unary Cost" CI job prints the updated baseline whenever a count
// moved beyond its margin; paste that output into the baseline file. -update
// writes the counts of the local machine instead, which differ from CI's.
//
// Allocation counts depend on the Go release; the baseline records the one it
// was measured with, which must match the Go version in go.mod that CI uses.
//
// Not covered: calls without the unary fast path, client socket counts, TLS,
// and the HTTP/3 and dual-protocol servers.
package triple_protocol_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"runtime"
	"runtime/debug"
	"runtime/pprof"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

import (
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
)

import (
	"dubbo.apache.org/dubbo-go/v3/client"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	_ "dubbo.apache.org/dubbo-go/v3/imports"
	"dubbo.apache.org/dubbo-go/v3/protocol"
	tripleopts "dubbo.apache.org/dubbo-go/v3/protocol/triple"
	triple "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol"
	"dubbo.apache.org/dubbo-go/v3/server"
	benchmark "dubbo.apache.org/dubbo-go/v3/tools/benchmark/proto"
)

var update = flag.Bool("update", false, "write the measured counts to "+baselineFile)

const (
	baselineFile = "testdata/unary_cost_baseline.txt"
	ciJob        = `the "Triple Unary Cost" job of the CI workflow`

	// Calls are made one at a time, so the counts do not depend on how many
	// calls the server batches together. Each size is measured in several
	// rounds and every count keeps its lowest round, since background work
	// adds to the allocation counts.
	warmupCalls = 500
	roundCalls  = 1000
	rounds      = 3
	maxProcs    = 2
)

var sizes = []int{128, 1024, 16 << 10}

// A metric is one count per call. A run fails when a guarded count exceeds
// its baseline by more than margin, in a measurement and in a second one of
// the same size. The margins come from ten runs on GitHub ubuntu-latest
// runners, in two workflow runs, and from runs on a laptop:
//   - the client and server allocations moved by up to 0.41 between runs
//     and by up to 0.46 on a loaded laptop. With a margin of 0.75, one more
//     allocation per call measured +0.74 at 16 KiB in one run; 0.6 catches
//     it, and a second measurement keeps one noisy run from failing.
//   - dubbo_other_allocs, on dubbo-go goroutines of neither side, stay near
//     zero; a new goroutine per call that allocates once fails.
//   - background_allocs come from other background goroutines and grow with
//     the time a call takes on a loaded machine, by up to 0.7.
//   - server_reads depend on whether the request HEADERS and DATA, written
//     separately by the client, reach the server in one read or two; they
//     ranged from 1.17 to 1.88 per call at 128 B and are reported only.
//     server_small_reads counts the reads into less than 4 KiB, which
//     only an unbuffered connection makes.
//   - the small reads, writes, flushes, fields and frames were the same in
//     every run. When one of them drops, the baseline is stale; on CI the
//     test then emits a warning annotation.
//
// Go 1.25 has no runtime/metrics count of created goroutines
// (/sched/goroutines-created arrived in Go 1.26), so goroutines per call
// are not counted; a new goroutine shows up through its allocations.
type metric struct {
	name   string
	margin float64 // a negative margin reports the count without checking it
	exact  bool    // the count did not vary between runs
	about  string
}

var metrics = []metric{
	{"client_allocs", 0.6, false, "profiled heap allocations on the client goroutines"},
	{"server_allocs", 0.6, false, "profiled heap allocations on the server goroutines"},
	{"dubbo_other_allocs", 0.25, false, "profiled heap allocations on other dubbo-go goroutines"},
	{"background_allocs", 1, false, "profiled heap allocations on other background goroutines"},
	{"server_reads", -1, false, "reads of the server's socket, not checked"},
	{"server_small_reads", 0.1, true, "reads of the server's socket into less than 4 KiB"},
	{"server_writes", 0.25, true, "writes to the server's socket"},
	{"server_flushes", 0.1, true, "flushes of the response by the server handler"},
	{"response_header_fields", 0.1, true, "fields in the response HEADERS, pseudo-headers included"},
	{"response_trailer_fields", 0.1, true, "fields in the response trailers"},
	{"response_data_frames", 0.1, true, "DATA frames in the response"},
}

func (m metric) checked() bool { return m.margin >= 0 }

// counts maps a metric name and a message size to a count per call.
type counts map[string]map[int]float64

func (c counts) set(name string, size int, v float64) {
	if c[name] == nil {
		c[name] = map[int]float64{}
	}
	c[name][size] = v
}

func TestUnaryCallCost(t *testing.T) {
	release := goRelease(runtime.Version())
	var baseline counts
	if *update {
		modRelease, err := goModRelease()
		if err != nil {
			t.Fatal(err)
		}
		if release != modRelease {
			t.Fatalf("go.mod asks for %s and this run uses %s; CI measures with go.mod's release. Run with GOTOOLCHAIN.",
				modRelease, runtime.Version())
		}
		if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
			t.Logf("warning: CI runs on linux/amd64 and this run on %s/%s; prefer the baseline printed by %s",
				runtime.GOOS, runtime.GOARCH, ciJob)
		}
	} else {
		raw, err := os.ReadFile(baselineFile)
		if err != nil {
			t.Fatalf("read baseline: %v", err)
		}
		var goVersion string
		goVersion, baseline, err = parseBaseline(string(raw))
		if err != nil {
			t.Fatalf("parse %s: %v", baselineFile, err)
		}
		if goRelease(goVersion) != release {
			t.Fatalf("%s was measured with %s and this run uses %s; allocation counts depend on the Go release.\n"+
				"Run with GOTOOLCHAIN=%s. When go.mod moves to a new Go release, update the baseline with the one printed by %s.",
				baselineFile, goVersion, runtime.Version(), goVersion, ciJob)
		}
	}

	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(maxProcs))
	// Record every allocation with its stack, so each can be attributed to
	// the client or the server by the goroutine that made it.
	defer func(rate int) { runtime.MemProfileRate = rate }(runtime.MemProfileRate)
	runtime.MemProfileRate = 1

	sock, svc := startPair(t)

	measured := counts{}
	for _, size := range sizes {
		if err := measureSize(sock, svc, size, measured); err != nil {
			t.Fatalf("%s: %v", sizeName(size), err)
		}
	}

	if *update {
		if err := os.WriteFile(baselineFile, []byte(formatBaseline(measured)), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %s:\n%s", baselineFile, formatReport(measured, nil))
		return
	}

	// A noisy run can push one size over a margin; measure each such size
	// again and keep the lower counts, so only a repeated excess fails.
	for _, size := range sizes {
		if regressedAt(measured, baseline, size) {
			t.Logf("%s exceeds the baseline; measuring it again", sizeName(size))
			if err := measureSize(sock, svc, size, measured); err != nil {
				t.Fatalf("%s: %v", sizeName(size), err)
			}
		}
	}

	report := formatReport(measured, baseline)
	annotateDrops(measured, baseline)
	if slices.ContainsFunc(sizes, func(size int) bool { return regressedAt(measured, baseline, size) }) {
		t.Fatalf("a Triple unary call costs more than %s allows.\n%s\n"+
			"If the extra cost is intended, replace %s with the counts below, as printed by %s:\n%s",
			baselineFile, report, baselineFile, ciJob, formatBaseline(measured))
	}
	if belowBaseline(measured, baseline) {
		t.Logf("within %s, with counts below it:\n%s\n"+
			"To keep the lower counts, replace %s with the counts below, as printed by %s:\n%s",
			baselineFile, report, baselineFile, ciJob, formatBaseline(measured))
		return
	}
	t.Logf("within %s:\n%s", baselineFile, report)
}

// measureSize measures calls with messages of size bytes and keeps, for each
// count, the lowest of its rounds and of what measured already holds.
func measureSize(sock *socketCounters, svc benchmark.TripleBenchmarkService, size int, measured counts) error {
	req := &benchmark.BenchmarkRequest{Payload: bytes.Repeat([]byte{'x'}, size)}
	if err := runCalls(svc, req, warmupCalls); err != nil {
		return fmt.Errorf("warm-up: %w", err)
	}
	for range rounds {
		round, err := measureRound(sock, svc, req)
		if err != nil {
			return err
		}
		for name, v := range round {
			if old, ok := measured[name][size]; !ok || v < old {
				measured.set(name, size, v)
			}
		}
	}
	return nil
}

// startPair starts a Triple server and a client connected to it in this
// process, and returns the counters of the server's socket and the client.
func startPair(t *testing.T) (*socketCounters, benchmark.TripleBenchmarkService) {
	t.Helper()
	port := freePort(t)
	sock := &socketCounters{}
	ready := make(chan struct{})
	var once sync.Once
	t.Cleanup(triple.SetNetListen(func(network, address string) (net.Listener, error) {
		ln, err := net.Listen(network, address)
		if err != nil {
			return nil, err
		}
		// The server also listens for its internal services; count only the
		// listener of the benchmark service.
		if a, ok := ln.Addr().(*net.TCPAddr); !ok || a.Port != port {
			return ln, nil
		}
		once.Do(func() { close(ready) })
		return &countingListener{Listener: ln, sock: sock}, nil
	}))
	// Over HTTP/2 the socket writes do not show flushes: with one call at a
	// time, net/http writes every frame as soon as it is queued. Count them
	// at the handler instead.
	t.Cleanup(triple.SetWrapHandler(func(h http.Handler) http.Handler {
		return &flushCounter{next: h, port: port, flushes: &sock.flushes}
	}))

	srv, err := server.NewServer(server.WithServerProtocol(
		protocol.WithTriple(
			tripleopts.WithMaxServerRecvMsgSize("16MiB"),
			tripleopts.WithMaxServerSendMsgSize("16MiB"),
			tripleopts.WithServerCompressMinBytes(math.MaxInt32),
		),
		protocol.WithPort(port),
		protocol.WithParams(map[string]string{"serialization": constant.ProtobufSerialization, "compression": "none"}),
	))
	if err != nil {
		t.Fatal(err)
	}
	if err = benchmark.RegisterTripleBenchmarkServiceHandler(srv, &EchoService{}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go serve(ctx, srv, served)
	t.Cleanup(func() {
		cancel()
		select {
		case <-served:
		case <-time.After(10 * time.Second):
		}
	})
	select {
	case <-ready:
	case serveErr := <-served:
		t.Fatalf("server stopped: %v", serveErr)
	case <-time.After(30 * time.Second):
		t.Fatal("server did not listen")
	}

	cli, err := client.NewClient(
		client.WithClientNoCheck(),
		client.WithClientSerialization(constant.ProtobufSerialization),
		client.WithClientParam("compression", "none"),
	)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := benchmark.NewTripleBenchmarkService(cli,
		client.WithURL(fmt.Sprintf("tri://127.0.0.1:%d/%s", port, benchmark.BenchmarkServiceName)),
		client.WithSerialization(constant.ProtobufSerialization),
		client.WithParam(constant.MaxCallRecvMsgSize, "16MiB"),
		client.WithParam(constant.MaxCallSendMsgSize, "16MiB"),
		client.WithParam("compression", "none"),
	)
	if err != nil {
		t.Fatal(err)
	}
	return sock, svc
}

// serve runs the server on a goroutine of its own, the root by which the
// allocation profile counts its work for the server.
func serve(ctx context.Context, srv *server.Server, served chan<- error) {
	served <- srv.ServeContext(ctx)
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

// EchoService is exported: the server registers only exported service types.
type EchoService struct {
	benchmark.TripleBenchmarkServiceHandler
}

func (*EchoService) UnaryCall(_ context.Context, req *benchmark.BenchmarkRequest) (*benchmark.BenchmarkResponse, error) {
	return &benchmark.BenchmarkResponse{Payload: req.GetPayload()}, nil
}

// runCalls makes n calls one after another on a goroutine of its own, the
// root by which the allocation profile tells the client's calls apart.
func runCalls(svc benchmark.TripleBenchmarkService, req *benchmark.BenchmarkRequest, n int) error {
	done := make(chan error, 1)
	go callLoop(svc, req, n, done)
	return <-done
}

func callLoop(svc benchmark.TripleBenchmarkService, req *benchmark.BenchmarkRequest, n int, done chan<- error) {
	for range n {
		resp, err := svc.UnaryCall(context.Background(), req)
		if err != nil {
			done <- err
			return
		}
		if len(resp.GetPayload()) != len(req.GetPayload()) {
			done <- fmt.Errorf("response payload is %d bytes, want %d", len(resp.GetPayload()), len(req.GetPayload()))
			return
		}
	}
	done <- nil
}

// measureRound makes roundCalls calls with the collector off and returns the
// counts per call.
func measureRound(sock *socketCounters, svc benchmark.TripleBenchmarkService, req *benchmark.BenchmarkRequest) (map[string]float64, error) {
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	// runtime.GC publishes the allocation profile up to this point.
	runtime.GC()
	before, err := readAllocs()
	if err != nil {
		return nil, err
	}
	s0 := sock.snapshot()
	if err = runCalls(svc, req, roundCalls); err != nil {
		return nil, err
	}
	// The server writes the trailers to its socket before the copy reaches
	// the frame decoder; wait for the decoder to see every response.
	s1 := sock.snapshot()
	for deadline := time.Now().Add(10 * time.Second); s1.trailerBlocks-s0.trailerBlocks < roundCalls; s1 = sock.snapshot() {
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("decoded %d responses, want %d; decoder error: %v",
				s1.trailerBlocks-s0.trailerBlocks, roundCalls, sock.decodeError())
		}
		time.Sleep(time.Millisecond)
	}
	runtime.GC()
	after, err := readAllocs()
	if err != nil {
		return nil, err
	}

	byRoot := map[string]int64{}
	var truncated int64
	for stack, rec := range after {
		if d := rec.objects - before[stack].objects; d > 0 {
			byRoot[rec.root] += d
			if rec.truncated {
				truncated += d
			}
		}
	}
	// A call path deeper than the profile keeps would be attributed to a
	// frame in its middle; fail rather than count it on the wrong side.
	if truncated > roundCalls/10 {
		return nil, fmt.Errorf("%d allocations have stacks of 128 frames or more, cut off before their root", truncated)
	}
	bySide := map[goroutineSide]int64{}
	for root, n := range byRoot {
		bySide[side(root)] += n
	}

	n := float64(roundCalls)
	responses := float64(s1.headerBlocks - s0.headerBlocks)
	trailers := float64(s1.trailerBlocks - s0.trailerBlocks)
	return map[string]float64{
		"client_allocs":           float64(bySide[sideClient]) / n,
		"server_allocs":           float64(bySide[sideServer]) / n,
		"dubbo_other_allocs":      float64(bySide[sideDubboOther]) / n,
		"background_allocs":       float64(bySide[sideBackground]) / n,
		"server_reads":            float64(s1.reads-s0.reads) / n,
		"server_small_reads":      float64(s1.smallReads-s0.smallReads) / n,
		"server_writes":           float64(s1.writes-s0.writes) / n,
		"server_flushes":          float64(s1.flushes-s0.flushes) / n,
		"response_header_fields":  float64(s1.headerFields-s0.headerFields) / max(responses, 1),
		"response_trailer_fields": float64(s1.trailerFields-s0.trailerFields) / max(trailers, 1),
		"response_data_frames":    float64(s1.dataFrames-s0.dataFrames) / n,
	}, nil
}

type goroutineSide int

const (
	sideProbe goroutineSide = iota // this test: the harness and the frame decoder
	sideClient
	sideServer
	sideDubboOther // dubbo-go goroutines that are not known background work
	sideBackground
)

const (
	thisPackage = "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol_test."
	dubboGo     = "dubbo.apache.org/dubbo-go/v3/"
)

// clientRoots and serverRoots are the functions the goroutines of each side
// start with, matched as prefixes. The Triple client sends HTTP/2 through
// golang.org/x/net/http2, on its own goroutine when the unary fast path is
// off, and the cluster invoker starts a blacklist refresh for every call.
// The server receives HTTP/2 through net/http.
var (
	clientRoots = []string{
		thisPackage + "callLoop",
		"golang.org/x/net/http2.",
		dubboGo + "protocol/triple/triple_protocol.(*duplexHTTPCall).makeRequest",
		dubboGo + "protocol/base.TryRefreshBlackList",
	}
	serverRoots = []string{
		thisPackage + "serve",
		"net/http.",
	}
	probeRoots = []string{
		thisPackage + "decodeFrames",
		"testing.tRunner",
	}
	// dubboBackgroundRoots are dubbo-go goroutines that run apart from the
	// calls: health checks, the server's start, and the access log writer.
	dubboBackgroundRoots = []string{
		dubboGo + "protocol/triple.(*TripleInvoker).startHealthWatch",
		dubboGo + "protocol/triple/triple_protocol.(*Server).Start",
		dubboGo + "filter/accesslog.(*Filter).processLogs",
	}
)

// side tells which side a goroutine works for from the function it started
// with.
func side(root string) goroutineSide {
	has := func(prefixes []string) bool {
		return slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(root, p) })
	}
	switch {
	case has(clientRoots):
		return sideClient
	case has(serverRoots):
		return sideServer
	case has(probeRoots):
		return sideProbe
	case strings.HasPrefix(root, dubboGo) && !has(dubboBackgroundRoots):
		return sideDubboOther
	default:
		return sideBackground
	}
}

type allocRecord struct {
	objects   int64
	root      string
	truncated bool // the stack lost its root frames
}

// readAllocs reads the allocation profile, keyed by stack. Each record keeps
// the number of objects allocated with that stack so far and the function
// the goroutine started with.
func readAllocs() (map[string]allocRecord, error) {
	var buf bytes.Buffer
	if err := pprof.Lookup("allocs").WriteTo(&buf, 1); err != nil {
		return nil, err
	}
	records := map[string]allocRecord{}
	var stack string
	var cur allocRecord
	flush := func() {
		if stack != "" {
			prev := records[stack]
			cur.objects += prev.objects
			records[stack] = cur
		}
		stack, cur = "", allocRecord{}
	}
	sc := bufio.NewScanner(&buf)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "#\t"):
			// #	0x4a5b6c	pkg.fn+0x2c	/path/file.go:12
			if f := strings.Split(line, "\t"); len(f) >= 3 && stack != "" {
				fn, _, _ := strings.Cut(f[2], "+0x")
				cur.root = fn
			}
		case strings.HasPrefix(line, "heap profile:"):
			// The totals of all records.
		case strings.Contains(line, " @ ") && strings.Contains(line, "["):
			// 1: 16 [5: 80] @ 0x1 0x2 0x3
			flush()
			head, addrs, _ := strings.Cut(line, " @ ")
			_, rest, _ := strings.Cut(head, "[")
			objs, _, _ := strings.Cut(rest, ":")
			n, err := strconv.ParseInt(strings.TrimSpace(objs), 10, 64)
			if err != nil {
				return nil, fmt.Errorf("allocation profile line %q: %w", line, err)
			}
			// The runtime keeps at most 128 frames of a stack, those nearest
			// the allocation; the last one is then not the root.
			stack, cur.objects = addrs, n
			cur.truncated = strings.Count(addrs, " ")+1 >= 128
		case line == "" || strings.HasPrefix(line, "# runtime.MemStats"):
			flush()
		}
	}
	flush()
	return records, sc.Err()
}

// socketCounters count the reads and writes on the server's sockets, and
// decode a copy of what the server writes to count the response frames.
type socketCounters struct {
	reads, smallReads, writes, flushes atomic.Int64

	mu        sync.Mutex
	decodeErr error // the first error of a frame decoder
	frameCounts
}

func (s *socketCounters) decodeError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.decodeErr
}

type frameCounts struct {
	reads, smallReads int64
	writes, flushes   int64
	headerBlocks      int64 // HEADERS without END_STREAM: response headers
	headerFields      int64
	trailerBlocks     int64 // HEADERS with END_STREAM: response trailers
	trailerFields     int64
	dataFrames        int64
}

func (s *socketCounters) snapshot() frameCounts {
	s.mu.Lock()
	c := s.frameCounts
	s.mu.Unlock()
	c.reads, c.smallReads = s.reads.Load(), s.smallReads.Load()
	c.writes, c.flushes = s.writes.Load(), s.flushes.Load()
	return c
}

type countingListener struct {
	net.Listener
	sock *socketCounters
}

func (l *countingListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	pr, pw := io.Pipe()
	go decodeFrames(l.sock, pr)
	return &countingConn{Conn: conn, sock: l.sock, copy: pw}, nil
}

type countingConn struct {
	net.Conn
	sock *socketCounters
	copy *io.PipeWriter
}

func (c *countingConn) Read(p []byte) (int, error) {
	c.sock.reads.Add(1)
	// The server's read buffer reads 32 KiB at a time. Unbuffered, net/http
	// reads every 9-byte frame header on its own.
	if len(p) < 4096 {
		c.sock.smallReads.Add(1)
	}
	return c.Conn.Read(p)
}

// Write hands the written bytes to the frame decoder through a pipe, which
// copies nothing and allocates nothing on the server's goroutine.
func (c *countingConn) Write(p []byte) (int, error) {
	c.sock.writes.Add(1)
	n, err := c.Conn.Write(p)
	if n > 0 {
		_, _ = c.copy.Write(p[:n])
	}
	return n, err
}

func (c *countingConn) Close() error {
	_ = c.copy.Close()
	return c.Conn.Close()
}

// flushCounter counts the flushes of the responses of next. Its response
// writers come from a pool, so the server allocates nothing for them once the
// pool is warm.
type flushCounter struct {
	next    http.Handler
	port    int // only the responses of the benchmark service's listener count
	flushes *atomic.Int64
	pool    sync.Pool
}

func (f *flushCounter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if a, ok := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr); !ok || a.Port != f.port {
		f.next.ServeHTTP(w, r)
		return
	}
	fw, _ := f.pool.Get().(*flushWriter)
	if fw == nil {
		fw = &flushWriter{flushes: f.flushes}
	}
	fw.ResponseWriter = w
	f.next.ServeHTTP(fw, r)
	fw.ResponseWriter = nil
	f.pool.Put(fw)
}

type flushWriter struct {
	http.ResponseWriter
	flushes *atomic.Int64
}

func (w *flushWriter) Flush() {
	w.flushes.Add(1)
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the server's response writer.
func (w *flushWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// decodeFrames counts the frames the server writes on one connection.
func decodeFrames(sock *socketCounters, r *io.PipeReader) {
	defer func() { _, _ = io.Copy(io.Discard, r) }()
	fr := http2.NewFramer(io.Discard, r)
	fr.SetMaxReadFrameSize(16 << 20)
	dec := hpack.NewDecoder(4096, nil)
	// Accept a server that grows its HPACK table for a client allowing it.
	dec.SetAllowedMaxDynamicTableSize(1 << 20)
	fr.ReadMetaHeaders = dec
	fr.MaxHeaderListSize = 16 << 20
	for {
		f, err := fr.ReadFrame()
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrClosedPipe) {
				sock.mu.Lock()
				if sock.decodeErr == nil {
					sock.decodeErr = err
				}
				sock.mu.Unlock()
			}
			return
		}
		sock.mu.Lock()
		switch f := f.(type) {
		case *http2.MetaHeadersFrame:
			if f.StreamEnded() {
				sock.trailerBlocks++
				sock.trailerFields += int64(len(f.Fields))
			} else {
				sock.headerBlocks++
				sock.headerFields += int64(len(f.Fields))
			}
		case *http2.DataFrame:
			sock.dataFrames++
		}
		sock.mu.Unlock()
	}
}

// regressedAt reports whether a checked count at size exceeds its baseline
// by more than its margin, or has no baseline.
func regressedAt(measured, baseline counts, size int) bool {
	for _, m := range metrics {
		b, ok := baseline[m.name][size]
		if m.checked() && (!ok || measured[m.name][size] > b+m.margin) {
			return true
		}
	}
	return false
}

// belowBaseline reports whether a checked count is below its baseline by
// more than its margin.
func belowBaseline(measured, baseline counts) bool {
	for _, m := range metrics {
		for _, size := range sizes {
			if m.checked() && measured[m.name][size] < baseline[m.name][size]-m.margin {
				return true
			}
		}
	}
	return false
}

// annotateDrops emits a GitHub Actions warning for each exact count that
// dropped below its baseline, which is then stale: a later change could
// give the improvement back unnoticed.
func annotateDrops(measured, baseline counts) {
	if os.Getenv("GITHUB_ACTIONS") != "true" {
		return
	}
	for _, m := range metrics {
		for _, size := range sizes {
			if v, b := measured[m.name][size], baseline[m.name][size]; m.exact && v < b-m.margin {
				fmt.Printf("::warning file=protocol/triple/triple_protocol/%s::%s at %s dropped from %.2f to %.2f per call; "+
					"update the baseline with the counts printed by TestUnaryCallCost\n", baselineFile, m.name, sizeName(size), b, v)
			}
		}
	}
}

func formatReport(measured, baseline counts) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "%-24s %6s %9s %9s %7s  %s\n", "count per call", "size", "measured", "baseline", "margin", "")
	for _, m := range metrics {
		for _, size := range sizes {
			v := measured[m.name][size]
			b, ok := baseline[m.name][size]
			status, base, margin := "", "-", fmt.Sprintf("+%g", m.margin)
			if !m.checked() {
				margin = "-"
			}
			if baseline != nil {
				base = fmt.Sprintf("%.2f", b)
				switch {
				case !ok:
					status, base = "MISSING", "-"
				case !m.checked():
					status = "not checked"
				case v > b+m.margin:
					status = "REGRESSED"
				case v < b-m.margin:
					status = "below baseline"
				}
			}
			fmt.Fprintf(&sb, "%-24s %6s %9.2f %9s %7s  %s\n", m.name, sizeName(size), v, base, margin, status)
		}
	}
	return sb.String()
}

// formatBaseline writes the counts as a table with a row per metric and a
// column per message size.
func formatBaseline(c counts) string {
	var sb strings.Builder
	sb.WriteString(licenseHeader)
	sb.WriteString("# Cost of one Triple unary call (protobuf, uncompressed, one call at a time),\n")
	sb.WriteString("# checked by TestUnaryCallCost in this package. Update it with the counts\n")
	fmt.Fprintf(&sb, "# printed by %s.\n", ciJob)
	// A toolchain with experiments reports "go1.25.0 X:name"; keep the version.
	fmt.Fprintf(&sb, "go %s\n\n", strings.Fields(runtime.Version())[0])
	fmt.Fprintf(&sb, "%-24s", "# count per call")
	for _, size := range sizes {
		fmt.Fprintf(&sb, " %8s", sizeName(size))
	}
	sb.WriteString("\n")
	for _, m := range metrics {
		fmt.Fprintf(&sb, "%-24s", m.name)
		for _, size := range sizes {
			fmt.Fprintf(&sb, " %8.2f", c[m.name][size])
		}
		fmt.Fprintf(&sb, "  # %s\n", m.about)
	}
	return sb.String()
}

const licenseHeader = `# Licensed to the Apache Software Foundation (ASF) under one or more
# contributor license agreements.  See the NOTICE file distributed with
# this work for additional information regarding copyright ownership.
# The ASF licenses this file to You under the Apache License, Version 2.0
# (the "License"); you may not use this file except in compliance with
# the License.  You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

`

func parseBaseline(s string) (goVersion string, c counts, err error) {
	c = counts{}
	for i, line := range strings.Split(s, "\n") {
		line, _, _ = strings.Cut(line, "#")
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if f[0] == "go" && len(f) == 2 {
			goVersion = f[1]
			continue
		}
		if len(f) != len(sizes)+1 {
			return "", nil, fmt.Errorf("line %d: want a name and %d counts, got %q", i+1, len(sizes), line)
		}
		for j, size := range sizes {
			v, err := strconv.ParseFloat(f[j+1], 64)
			if err != nil {
				return "", nil, fmt.Errorf("line %d: %w", i+1, err)
			}
			c.set(f[0], size, v)
		}
	}
	if goVersion == "" {
		return "", nil, errors.New("no go line")
	}
	return goVersion, c, nil
}

// goRelease returns the release of a Go version: go1.25 for go1.25.3.
func goRelease(v string) string {
	parts := strings.SplitN(strings.Fields(v)[0], ".", 3)
	return strings.Join(parts[:min(len(parts), 2)], ".")
}

// goModRelease returns the release of the go line of the module's go.mod.
func goModRelease() (string, error) {
	raw, err := os.ReadFile("../../../go.mod")
	if err != nil {
		return "", err
	}
	for line := range strings.SplitSeq(string(raw), "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[0] == "go" {
			return goRelease("go" + f[1]), nil
		}
	}
	return "", errors.New("go.mod has no go line")
}

func sizeName(size int) string {
	if size%1024 == 0 {
		return strconv.Itoa(size/1024) + "KiB"
	}
	return strconv.Itoa(size) + "B"
}
