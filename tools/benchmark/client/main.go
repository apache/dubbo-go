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
	"cmp"
	"context"
	"flag"
	"fmt"
	"math"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

import (
	"github.com/dubbogo/gost/log/logger"

	"go.yaml.in/yaml/v4"
)

import (
	"dubbo.apache.org/dubbo-go/v3/tools/benchmark/client/clients"
	"dubbo.apache.org/dubbo-go/v3/tools/benchmark/client/engine"
	"dubbo.apache.org/dubbo-go/v3/tools/benchmark/client/monitor"
	"dubbo.apache.org/dubbo-go/v3/tools/benchmark/internal/generate"
	"dubbo.apache.org/dubbo-go/v3/tools/benchmark/internal/response"
	"dubbo.apache.org/dubbo-go/v3/tools/benchmark/internal/rtstats"
)

const (
	FrameworkDubboGo   = "dubbo-go"
	FrameworkDubboJava = "dubbo-java"
	FrameworkGRPC      = "grpc"
	Separator          = "========================================"
	MaxPayloadSize     = response.MaxSize
	MinPayloadSize     = 1
	MinConcurrency     = 1
	MaxConcurrency     = 10000

	// FrameworkGRPCServer drives the gRPC-Go server with the Dubbo-Go Triple
	// client on the gRPC wire. Against the gRPC case, which drives the same
	// server with the gRPC-Go client, it isolates the cost of the client.
	FrameworkGRPCServer = "grpc-server"

	ModeGenerate = "generate"
	// MaxChunkSize is the payload limit, which leaves room under the message
	// limit for the other fields of a chunk.
	MaxChunkSize = response.MaxSize

	LoadClosed = "closed"
	LoadOpen   = "open"
	LoadRamp   = "ramp"
)

var (
	framework      = flag.String("framework", FrameworkDubboGo, "Framework: dubbo-go / dubbo-java / grpc / grpc-server (the dubbo-go client against the gRPC-Go server)")
	payloadSize    = flag.Int("payload", 1024, "Payload size (bytes)")
	payloadDist    = flag.String("payload-dist", "", "Request size distribution: a preset (google-rpc-2023) or quantile:size anchors; overrides --payload")
	responseDist   = flag.String("response-dist", "", "Response size distribution: a preset (google-rpc-2023) or quantile:size anchors; unset echoes the request")
	serialization  = flag.String("serialization", "protobuf", "Serialization protocol: hessian2 / protobuf / msgpack")
	compression    = flag.String("compression", "none", "Compression strategy: none / default / fastest")
	callMode       = flag.String("mode", "unary", "Call mode: unary / streaming / generate (an LLM-like server stream; --payload sizes the prompt)")
	chunks         = flag.Int("chunks", 100, "Chunks per Generate stream")
	chunkSize      = flag.Int("chunk-size", 64, "Bytes per Generate chunk")
	chunkInterval  = flag.Duration("chunk-interval", 20*time.Millisecond, "Time between Generate chunks (the decode step)")
	firstChunk     = flag.Duration("first-chunk-delay", 100*time.Millisecond, "Time before the first Generate chunk (the prefill)")
	timeline       = flag.Duration("timeline", 0, "Sample the server's goroutines and RSS at this interval for the whole run (0: off); needs --server-pprof or --pid")
	load           = flag.String("load", LoadClosed, "Load model: closed (fixed concurrency) / open (fixed rate) / ramp (increasing rates)")
	concurrency    = flag.Int("concurrency", 100, "Concurrency level (closed load)")
	rate           = flag.Float64("rate", 1000, "Target calls per second (open load)")
	rampSpec       = flag.String("ramp", "1000:10000:1000", "Rates of a ramp: a,b,c or start:stop:step (ramp load)")
	arrival        = flag.String("arrival", engine.ArrivalPoisson, "Arrival process: poisson / constant (open and ramp load)")
	maxInFlight    = flag.Int("max-inflight", 1000, "Workers of an open or ramp load; calls beyond them queue, then drop")
	stopAfterKnee  = flag.Int("stop-after-knee", 1, "Saturated ramp steps that must follow the first one to confirm the knee (0 or more)")
	testDuration   = flag.String("duration", "60s", "Test duration (per step for ramp load)")
	warmupDuration = flag.String("warmup", "10s", "Warmup duration (per step for ramp load)")
	requestTimeout = flag.String("timeout", "30s", "Timeout of one call")
	serverAddr     = flag.String("addr", "", "Server address")
	serverPID      = flag.Int("pid", 0, "Server process PID (for system monitoring)")
	serverPprof    = flag.String("server-pprof", "", "Server pprof address (server --pprof), for runtime stats and profiles")
	serverCPUs     = flag.Int("server-cpus", 0, "CPUs the server may use, when --server-pprof is unavailable")
	clientPprof    = flag.String("pprof", "", "Expose the client's pprof and runtime stats on this address")
	profileDir     = flag.String("profile-dir", "", "Write CPU profiles here; a ramp profiles the knee and the step before it")
	profileSeconds = flag.String("profile-seconds", "10s", "Length of each CPU profile")
	outputDir      = flag.String("output", "", "Output directory for results (default: ./data)")
	resultName     = flag.String("name", "", "Base name of the result file (default: derived from the parameters)")
	gitSHA         = flag.String("git-sha", "", "Commit being measured (default: $GITHUB_SHA)")
	configFile     = flag.String("config", "", "Path to config.yaml; its benchmark durations apply to flags left unset")
)

type BenchmarkConfig struct {
	Benchmark struct {
		WarmupDuration string `yaml:"warmup_duration"`
		TestDuration   string `yaml:"test_duration"`
		RequestTimeout string `yaml:"request_timeout"`
	} `yaml:"benchmark"`
}

type Caller interface {
	Call(ctx context.Context, payload []byte, respSize int32) error
	Close() error
	String() string
}

var (
	validFrameworks     = map[string]bool{FrameworkDubboGo: true, FrameworkDubboJava: true, FrameworkGRPC: true, FrameworkGRPCServer: true}
	validSerializations = map[string]bool{"hessian2": true, "protobuf": true, "msgpack": true}
	validCompressions   = map[string]bool{"none": true, "default": true, "fastest": true}
	validCallModes      = map[string]bool{"unary": true, "streaming": true, ModeGenerate: true}
	validLoads          = map[string]bool{LoadClosed: true, LoadOpen: true, LoadRamp: true}
)

// settings are the validated flags.
type settings struct {
	warmup, duration, timeout, profileLength time.Duration
	rates                                    []float64
}

func validateParams() settings {
	validateChoices()
	s := validateDurations()
	validateLoad(&s)
	return s
}

// validateChoices checks the framework, payload and call settings.
func validateChoices() {
	if !validFrameworks[*framework] {
		logger.Fatalf("Invalid framework: %s. Valid values: dubbo-go, dubbo-java, grpc, grpc-server", *framework)
	}
	if *payloadDist == "" && (*payloadSize < MinPayloadSize || *payloadSize > MaxPayloadSize) {
		logger.Fatalf("Invalid payload size: %d. Must be between %d and %d bytes", *payloadSize, MinPayloadSize, MaxPayloadSize)
	}
	if !validSerializations[*serialization] {
		logger.Fatalf("Invalid serialization: %s. Valid values: hessian2, protobuf, msgpack", *serialization)
	}
	if !validCompressions[*compression] {
		logger.Fatalf("Invalid compression: %s. Valid values: none, default, fastest", *compression)
	}
	if !validCallModes[*callMode] {
		logger.Fatalf("Invalid call mode: %s. Valid values: unary, streaming, generate", *callMode)
	}
	if *callMode == ModeGenerate {
		validateGenerate()
	}
	if *timeline < 0 {
		logger.Fatalf("Invalid timeline: %s. Must be zero or positive", *timeline)
	}
	if !validLoads[*load] {
		logger.Fatalf("Invalid load: %s. Valid values: closed, open, ramp", *load)
	}
	if *framework == FrameworkDubboJava {
		validateDubboJava()
	}
	if *framework == FrameworkGRPCServer && *serialization != "protobuf" {
		logger.Fatalf("Invalid serialization for grpc-server: %s. The gRPC-Go server only speaks protobuf", *serialization)
	}
}

// validateDubboJava checks what the Dubbo-Java server supports.
func validateDubboJava() {
	if *callMode != "unary" {
		logger.Fatalf("Invalid call mode for dubbo-java: %s. Only unary is supported", *callMode)
	}
	if *serialization != "protobuf" {
		logger.Fatalf("Invalid serialization for dubbo-java: %s. Only protobuf is supported", *serialization)
	}
	if *responseDist != "" {
		logger.Fatalf("--response-dist needs a server that honors response_size; the dubbo-java server echoes")
	}
}

// validateGenerate checks the flags of the generate call mode.
func validateGenerate() {
	if *load != LoadClosed {
		// Streams are swept by how many run at once, which closed load
		// fixes directly.
		logger.Fatalf("generate runs with --load closed; raise --concurrency to load it further")
	}
	if *payloadDist != "" || *responseDist != "" {
		logger.Fatalf("--payload-dist and --response-dist apply to unary and streaming calls; generate sizes its stream with --chunks and --chunk-size")
	}
	if *chunks < 1 {
		logger.Fatalf("Invalid chunks: %d. Must be 1 or more", *chunks)
	}
	if *chunkSize < 0 || *chunkSize > MaxChunkSize {
		logger.Fatalf("Invalid chunk-size: %d. Must be between 0 and %d", *chunkSize, MaxChunkSize)
	}
	if err := generate.Validate(currentShape().request(nil)); err != nil {
		logger.Fatalf("Invalid Generate stream: %v", err)
	}
}

func validateDurations() settings {
	var s settings
	s.warmup = mustDuration("warmup", *warmupDuration)
	s.duration = mustDuration("duration", *testDuration)
	s.timeout = mustDuration("timeout", *requestTimeout)
	s.profileLength = mustDuration("profile-seconds", *profileSeconds)
	if s.duration <= 0 || s.timeout <= 0 || s.warmup < 0 {
		logger.Fatalf("Durations must be positive (warmup may be zero)")
	}
	if *callMode == ModeGenerate {
		validateStreamDurations(s)
	}
	return s
}

// validateStreamDurations checks that a Generate stream fits the call
// timeout and the window.
func validateStreamDurations(s settings) {
	ideal := currentShape().ideal()
	if s.timeout < ideal*3/2 {
		logger.Fatalf("--timeout %s is too short for a %s stream; give it at least %s", s.timeout, ideal, ideal*3/2)
	}
	if s.duration < 2*ideal {
		logger.Fatalf("--duration %s is too short for a %s stream; give it at least %s", s.duration, ideal, 2*ideal)
	}
	if s.warmup < ideal {
		logger.Warnf("[WARN] --warmup %s is shorter than a stream (%s); the first streams still end in step", s.warmup, ideal)
	}
}

// validateLoad checks the load model's flags and fills s.rates.
func validateLoad(s *settings) {
	switch *load {
	case LoadClosed:
		if *concurrency < MinConcurrency || *concurrency > MaxConcurrency {
			logger.Fatalf("Invalid concurrency: %d. Must be between %d and %d", *concurrency, MinConcurrency, MaxConcurrency)
		}
	case LoadOpen:
		if math.IsNaN(*rate) || *rate <= 0 || math.IsInf(*rate, 0) {
			logger.Fatalf("Invalid rate: %v. Must be a positive finite number", *rate)
		}
		s.rates = []float64{*rate}
	case LoadRamp:
		rates, err := engine.ParseRates(*rampSpec)
		if err != nil {
			logger.Fatalf("Invalid ramp: %v", err)
		}
		s.rates = rates
		if *stopAfterKnee < 0 {
			logger.Fatalf("Invalid stop-after-knee: %d. Must be 0 or more", *stopAfterKnee)
		}
	}
	if *load != LoadClosed {
		validateArrivals()
	}
}

// validateArrivals checks the flags of the open-loop schedule.
func validateArrivals() {
	if *maxInFlight < 1 || *maxInFlight > MaxConcurrency {
		logger.Fatalf("Invalid max-inflight: %d. Must be between 1 and %d", *maxInFlight, MaxConcurrency)
	}
	if *arrival != engine.ArrivalPoisson && *arrival != engine.ArrivalConstant {
		logger.Fatalf("Invalid arrival: %s. Valid values: poisson, constant", *arrival)
	}
}

func mustDuration(name, v string) time.Duration {
	d, err := time.ParseDuration(v)
	if err != nil {
		logger.Fatalf("Invalid %s: %v", name, err)
	}
	return d
}

func main() {
	flag.Parse()
	applyConfig(*configFile)
	cfg := validateParams()

	wl, err := newWorkload(*payloadSize, *payloadDist, *responseDist)
	if err != nil {
		logger.Fatalf("Invalid workload: %v", err)
	}

	printHeader(wl)

	if *clientPprof != "" {
		go func() {
			if serveErr := rtstats.Serve(*clientPprof); serveErr != nil {
				logger.Fatalf("Failed to serve client pprof: %v", serveErr)
			}
		}()
	}

	caller, err := createCaller()
	if err != nil {
		logger.Fatalf("Failed to create client: %v", err)
	}
	defer caller.Close()

	sysMonitor := startSysMonitor()
	if sysMonitor != nil {
		defer sysMonitor.Stop()
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	call, streams := benchmarkCall(caller, wl)

	r := &Result{
		Name:      *resultName,
		Timestamp: time.Now().UTC().Format(time.RFC3339),
		Params:    buildParams(cfg, wl),
		Env:       currentEnv(*gitSHA, *serverPID),
	}
	if r.Name == "" {
		r.Name = defaultName(wl, cfg)
	}

	obs := newObserver(*serverPID, *serverPprof, *serverCPUs)
	b := &bench{cfg: cfg, obs: obs, call: call, streams: streams, name: r.Name, host: currentHost()}
	if *profileDir != "" {
		b.serverProfiles = serverProfileKinds(ctx, *serverPprof)
	}

	stopTimeline := startTimeline(ctx, r)

	logger.Info("[INFO] Starting benchmark...")
	if err := b.run(ctx, r); err != nil {
		logger.Fatalf("Benchmark failed: %v", err)
	}
	r.ServerTimeline = stopTimeline()
	addPeakRSS(r, sysMonitor)
	saveResult(r)
}

// benchmarkCall returns the call the engine repeats, and the recorder of the
// Generate streams in generate mode.
func benchmarkCall(caller Caller, wl *workload) (engine.BenchmarkFunc, *streamRecorder) {
	if *callMode != ModeGenerate {
		return func(ctx context.Context) error {
			p, respSize := wl.next()
			return caller.Call(ctx, p, respSize)
		}, nil
	}
	gen, ok := caller.(Generator)
	if !ok {
		logger.Fatalf("%s cannot open Generate streams", caller)
	}
	prompt, _ := wl.next()
	streams := &streamRecorder{shape: currentShape()}
	return streams.call(gen, prompt), streams
}

// startTimeline samples the server for --timeline and returns the function
// that stops it and hands back the readings.
func startTimeline(ctx context.Context, r *Result) func() []TimelinePoint {
	if *timeline <= 0 {
		return func() []TimelinePoint { return nil }
	}
	if *serverPprof == "" && *serverPID == 0 {
		logger.Warnf("[WARN] --timeline needs --server-pprof or --pid; skipping it")
		return func() []TimelinePoint { return nil }
	}
	r.TimelineStart = time.Now().UTC().Format(time.RFC3339Nano)
	return sampleServer(ctx, *timeline, *serverPID, *serverPprof)
}

func startSysMonitor() *monitor.SystemMonitor {
	if *serverPID == 0 {
		return nil
	}
	m := monitor.NewSystemMonitor(*serverPID, 1*time.Second)
	m.Start()
	logger.Infof("[INFO] System monitor started, monitoring PID: %d", *serverPID)
	return m
}

// addPeakRSS reports the monitor's view of the server and keeps the larger
// of its peak RSS and the window's reading.
func addPeakRSS(r *Result, m *monitor.SystemMonitor) {
	if m == nil {
		return
	}
	logger.Info(m.String())
	if r.Result != nil && r.Result.Server != nil {
		_, peak := m.GetSummary()
		r.Result.Server.RSSMB = max(r.Result.Server.RSSMB, float64(peak)/1024/1024)
	}
}

func saveResult(r *Result) {
	dir := *outputDir
	if dir == "" {
		dir = "data"
	}
	path, err := writeResult(dir, r)
	if err != nil {
		logger.Warnf("[WARN] Failed to write result: %v", err)
		return
	}
	logger.Infof("[INFO] Test results saved to: %s", path)
}

// bench runs the load models with a shared caller and observer.
type bench struct {
	cfg  settings
	obs  *observer
	call engine.BenchmarkFunc
	// streams records Generate streams; nil for other call modes.
	streams *streamRecorder
	name    string
	host    host
	// serverProfiles lists the server profiles to take with --profile-dir.
	serverProfiles []string
}

// addStreams attaches the Generate streams that ended inside the window.
func (b *bench) addStreams(step *Step, stats *engine.Statistics) {
	if b.streams == nil {
		return
	}
	step.Stream = b.streams.result(stats.MeasureStart, stats.Window)
	if step.Stream != nil {
		logger.Info("[STREAM] " + step.Stream.String())
	}
}

// streamVerdict replaces the advice of a "neither" verdict on Generate
// streams: they wait on their schedule by design, so idle CPUs are expected.
func (b *bench) streamVerdict(v *Verdict) *Verdict {
	if b.streams != nil && v != nil && v.Bottleneck == "neither" {
		v.Reason = "neither side is saturated; Generate streams spend most of their time waiting on their schedule"
	}
	return v
}

// run measures with the load model of --load and fills r.
func (b *bench) run(ctx context.Context, r *Result) error {
	var err error
	switch *load {
	case LoadClosed:
		r.Result, r.Profiles = b.closed(ctx)
	case LoadOpen:
		var stats *engine.Statistics
		r.Result, stats, r.Profiles, err = b.open(ctx, b.cfg.rates[0], b.cfg.warmup, b.cfg.duration, *profileDir != "")
		if err == nil {
			logger.Info(stats.String())
			logger.Infof("[INFO] Bottleneck: %s (%s)", r.Result.Bottleneck.Bottleneck, r.Result.Bottleneck.Reason)
		}
	case LoadRamp:
		r.Steps, r.Knee, r.LatencyKnee, r.Profiles, err = b.ramp(ctx)
	}
	return err
}

// profile captures CPU profiles over the measurement window, or the first
// --profile-seconds of it.
func (b *bench) profile(ctx context.Context, label string, warmup, window time.Duration, rate float64) func() []Profile {
	if *profileDir == "" {
		return func() []Profile { return nil }
	}
	return captureProfiles(ctx, *profileDir, label, warmup, min(b.cfg.profileLength, window), *serverPprof, b.serverProfiles, rate)
}

func (b *bench) closed(ctx context.Context) (*Step, []Profile) {
	e := engine.NewEngine(*concurrency, b.cfg.warmup, b.cfg.duration, b.cfg.timeout)
	if b.streams != nil {
		// Streams that open together would finish and reopen together for
		// the whole run.
		e.SetStartJitter(b.streams.shape.ideal())
	}
	go func() {
		<-ctx.Done()
		e.Stop()
	}()
	wait := b.obs.watch(ctx, b.cfg.warmup, b.cfg.duration)
	profiles := b.profile(ctx, b.name, b.cfg.warmup, b.cfg.duration, 0)
	stats := e.Run(b.call)
	logger.Info(stats.String())
	step := newStep(stats)
	b.addStreams(step, stats)
	step.Client, step.Server = wait()
	step.Bottleneck = b.streamVerdict(judge(step.Client, step.Server, 0, 0, b.host))
	logger.Infof("[INFO] Bottleneck: %s (%s)", step.Bottleneck.Bottleneck, step.Bottleneck.Reason)
	return step, profiles()
}

func (b *bench) open(ctx context.Context, r float64, warmup, duration time.Duration, profile bool) (*Step, *engine.Statistics, []Profile, error) {
	wait := b.obs.watch(ctx, warmup, duration)
	profiles := func() []Profile { return nil }
	if profile {
		label := b.name
		if *load == LoadRamp {
			label = fmt.Sprintf("%s_rate%g", b.name, r)
		}
		profiles = b.profile(ctx, label, warmup, duration, r)
	}
	stats, err := engine.RunOpenLoop(ctx, engine.OpenLoopConfig{
		Rate:           r,
		Arrival:        *arrival,
		MaxInFlight:    *maxInFlight,
		Warmup:         warmup,
		Duration:       duration,
		RequestTimeout: b.cfg.timeout,
	}, b.call)
	if err != nil {
		return nil, nil, nil, err
	}
	step := newStep(stats)
	b.addStreams(step, stats)
	step.Client, step.Server = wait()
	step.Bottleneck = b.streamVerdict(judge(step.Client, step.Server, stats.DispatchLagP50, engine.DefaultKneeCriteria().MaxDispatchLagP50, b.host))
	return step, stats, profiles(), nil
}

func (b *bench) ramp(ctx context.Context) ([]*Step, *Knee, *LatencyKnee, []Profile, error) {
	search := newKneeSearch(engine.DefaultKneeCriteria(), *stopAfterKnee)
	var steps []*Step
	for i, r := range b.cfg.rates {
		if ctx.Err() != nil {
			break
		}
		logger.Infof("[INFO] Ramp step %d/%d: %g QPS", i+1, len(b.cfg.rates), r)
		step, st, _, err := b.open(ctx, r, b.cfg.warmup, b.cfg.duration, false)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		steps = append(steps, step)
		if st.Interrupted {
			// A step cut short by a signal says nothing about the service.
			logger.Infof("[INFO] Ramp interrupted at %g QPS", r)
			break
		}
		stop := search.add(step, st)
		logStep(step)
		if stop {
			break
		}
	}

	knee, latencyKnee := search.result()
	if knee.Found {
		logger.Infof("[INFO] Knee at %g QPS (last healthy %g): %s", knee.Rate, knee.LastHealthyRate, knee.Reason)
	} else {
		logger.Info("[INFO] No capacity knee within the ramp; raise the top rate")
	}
	if latencyKnee != nil {
		logger.Infof("[INFO] Latency knee at %g QPS: %s", latencyKnee.Rate, latencyKnee.Reason)
	}

	var profiles []Profile
	if knee.Found && *profileDir != "" && ctx.Err() == nil {
		var err error
		if profiles, err = b.profileKnee(ctx, knee); err != nil {
			return nil, nil, nil, nil, err
		}
	}
	return steps, knee, latencyKnee, profiles, nil
}

// profileKnee reruns the knee and the step before it with CPU profiles.
func (b *bench) profileKnee(ctx context.Context, knee *Knee) ([]Profile, error) {
	rates := []float64{knee.Rate}
	if knee.LastHealthyRate > 0 {
		rates = []float64{knee.LastHealthyRate, knee.Rate}
	}
	duration := max(b.cfg.duration, b.cfg.profileLength+time.Second)
	var profiles []Profile
	for _, r := range rates {
		logger.Infof("[INFO] Profiling at %g QPS", r)
		_, _, p, err := b.open(ctx, r, b.cfg.warmup, duration, true)
		if err != nil {
			return nil, err
		}
		profiles = append(profiles, p...)
	}
	return profiles, nil
}

func logStep(s *Step) {
	var p50, p99 float64
	if s.LatencyMs != nil {
		p50, p99 = s.LatencyMs.P50, s.LatencyMs.P99
	}
	line := fmt.Sprintf("target %8g | qps %8.0f | p50 %7.2fms | p99 %7.2fms | err %5.2f%% | lag p50/p99 %.3f/%.3fms",
		s.TargetQPS, s.QPS, p50, p99, 100-s.SuccessRate, s.DispatchLagMs.P50, s.DispatchLagMs.P99)
	logger.Info("[STEP] " + line + stepFindings(s))
}

// stepFindings formats the CPU readings and the verdicts of a ramp step.
func stepFindings(s *Step) string {
	var b strings.Builder
	if s.Client != nil {
		fmt.Fprintf(&b, " | client cpu %.2f", s.Client.CPUCores)
	}
	if s.Server != nil {
		fmt.Fprintf(&b, " | server cpu %.2f", s.Server.CPUCores)
	}
	if s.LatencyDegraded {
		b.WriteString(" | P99 degraded")
	}
	if s.Saturated {
		b.WriteString(" | SATURATED: " + s.SaturatedReason)
	}
	if s.Bottleneck != nil {
		b.WriteString(" | " + s.Bottleneck.Bottleneck)
	}
	return b.String()
}

// applyConfig fills the duration flags left unset from config.yaml.
func applyConfig(configPath string) {
	if configPath == "" {
		return
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		logger.Fatalf("Failed to read config file: %v", err)
	}
	var config BenchmarkConfig
	if err := yaml.Unmarshal(data, &config); err != nil {
		logger.Fatalf("Failed to parse config file: %v", err)
	}

	set := map[string]bool{}
	flag.Visit(func(f *flag.Flag) { set[f.Name] = true })
	for name, v := range map[string]string{
		"warmup":   config.Benchmark.WarmupDuration,
		"duration": config.Benchmark.TestDuration,
		"timeout":  config.Benchmark.RequestTimeout,
	} {
		if v != "" && !set[name] {
			if err := flag.Set(name, v); err != nil {
				logger.Fatalf("Invalid %s in config file: %v", name, err)
			}
		}
	}
	logger.Infof("[INFO] Loaded config from %s", configPath)
}

func printHeader(wl *workload) {
	logger.Info(Separator)
	logger.Info("       Dubbo-Go Benchmark Client")
	logger.Info(Separator)
	logger.Infof("Framework:         %s", *framework)
	if *payloadDist != "" || *responseDist != "" {
		logger.Infof("Payload:           request %s, response %s", orDefault(*payloadDist, fmt.Sprintf("%d bytes", *payloadSize)), orDefault(*responseDist, "echo"))
	} else {
		logger.Infof("Payload Size:      %d bytes", *payloadSize)
	}
	logger.Infof("Serialization:     %s", *serialization)
	logger.Infof("Compression:       %s", *compression)
	logger.Infof("Call Mode:         %s", *callMode)
	if *callMode == ModeGenerate {
		s := currentShape()
		logger.Infof("Stream:            %d x %d B chunks every %s after %s, %d B prompt", s.Chunks, s.ChunkSize, s.ChunkInterval, s.FirstChunkDelay, s.PromptSize)
	}
	switch *load {
	case LoadClosed:
		logger.Infof("Load:              closed, concurrency %d", *concurrency)
	case LoadOpen:
		logger.Infof("Load:              open, %.0f QPS (%s arrivals, %d workers)", *rate, *arrival, *maxInFlight)
	case LoadRamp:
		logger.Infof("Load:              ramp %s (%s arrivals, %d workers)", *rampSpec, *arrival, *maxInFlight)
	}
	logger.Infof("Warmup Duration:   %s", *warmupDuration)
	logger.Infof("Test Duration:     %s", *testDuration)
	if *serverAddr != "" {
		logger.Infof("Server Address:    %s", *serverAddr)
	}
	if *serverPID != 0 {
		logger.Infof("Server PID:        %d", *serverPID)
	}
	logger.Info(Separator)
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

func buildParams(cfg settings, wl *workload) Params {
	p := Params{
		Framework:     *framework,
		CallMode:      *callMode,
		Load:          *load,
		Serialization: *serialization,
		Compression:   *compression,
		PayloadDist:   *payloadDist,
		ResponseDist:  *responseDist,
		Warmup:        cfg.warmup.String(),
		Duration:      cfg.duration.String(),
		Timeout:       cfg.timeout.String(),
	}
	if wl.request == nil {
		p.PayloadSize = *payloadSize
	}
	if *callMode == ModeGenerate {
		s := currentShape()
		p.Generate = &GenerateParams{
			FirstChunkDelay: s.FirstChunkDelay.String(),
			Chunks:          s.Chunks,
			ChunkSize:       s.ChunkSize,
			ChunkInterval:   s.ChunkInterval.String(),
		}
	}
	switch *load {
	case LoadClosed:
		p.Concurrency = *concurrency
	case LoadOpen:
		p.Rate = cfg.rates[0]
	case LoadRamp:
		p.Ramp = cfg.rates
	}
	if *load != LoadClosed {
		p.Arrival = *arrival
		p.MaxInFlight = *maxInFlight
	}
	return p
}

func defaultName(wl *workload, cfg settings) string {
	var loadPart string
	switch *load {
	case LoadClosed:
		loadPart = fmt.Sprint(*concurrency)
	case LoadOpen:
		loadPart = fmt.Sprintf("rate%g", cfg.rates[0])
	case LoadRamp:
		loadPart = "ramp"
	}
	label := wl.label()
	if *callMode == ModeGenerate {
		s := currentShape()
		label = fmt.Sprintf("gen%dx%dB-%s-p%s-prompt%dB", s.Chunks, s.ChunkSize, s.ChunkInterval, s.FirstChunkDelay, s.PromptSize)
	}
	return strings.Join([]string{*framework, label, *serialization, *compression, loadPart, *callMode}, "_")
}

func currentShape() genShape {
	return genShape{
		FirstChunkDelay: *firstChunk,
		Chunks:          *chunks,
		ChunkSize:       *chunkSize,
		ChunkInterval:   *chunkInterval,
		PromptSize:      *payloadSize,
	}
}

func createCaller() (Caller, error) {
	addr := cmp.Or(*serverAddr, defaultAddr(*framework))
	switch *framework {
	case FrameworkDubboGo, FrameworkDubboJava, FrameworkGRPCServer:
		// The Triple client speaks the gRPC wire by default, which the
		// gRPC-Go server of grpc-server answers as is.
		return clients.NewDubboGoClient(addr, *serialization, *compression, *callMode)
	case FrameworkGRPC:
		return clients.NewGrpcClient(addr, *callMode)
	default:
		return nil, fmt.Errorf("unsupported framework: %s", *framework)
	}
}

// defaultAddr is the address the server of a framework listens on by default.
func defaultAddr(framework string) string {
	switch framework {
	case FrameworkDubboJava:
		return "127.0.0.1:20001"
	case FrameworkGRPC, FrameworkGRPCServer:
		return "127.0.0.1:50051"
	default:
		return "127.0.0.1:20000"
	}
}
