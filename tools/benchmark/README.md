# Dubbo-Go Benchmark Suite

English | [中文](README_CN.md)

Performance benchmark suite for comparing **Dubbo-Go / Dubbo-Java / gRPC** frameworks.

## Environment Requirements

- **Go**: 1.25+
- **Java**: 8+
- **Maven**: 3.6+
- **protoc**: 3.0+

## Default Port Configuration

| Framework | Default Port |
|-----------|-------------|
| Dubbo-Go | 20000 |
| Dubbo-Java | 20001 |
| gRPC (also for `grpc-server`) | 50051 |

## Directory Structure

```
tools/benchmark
├── client/                  # Benchmark client
│   ├── main.go              # Entry point
│   ├── clients/             # Client implementations
│   │   ├── dubbo_client.go  # Dubbo-Go client (also drives the gRPC server for grpc-server)
│   │   └── grpc_client.go   # gRPC client
│   ├── generate.go          # Generate streams and their metrics
│   ├── observe.go           # Per-window CPU readings and bottleneck verdict
│   ├── profile.go           # CPU profile capture
│   ├── result.go            # Result JSON
│   ├── timeline.go          # Server goroutines and RSS over a run
│   ├── engine/              # Benchmark engine
│   │   ├── engine.go        # Closed-loop engine
│   │   ├── openloop.go      # Open-loop (fixed rate) engine
│   │   ├── ramp.go          # Ramp rates and knee criteria
│   │   └── statistics.go    # Statistics calculation
│   ├── monitor/             # System monitor
│   │   └── system_monitor.go # CPU/Memory monitor
│   └── payload/             # Payload generator
│       ├── dist.go          # Payload size distributions
│       └── payload.go       # Random payload generator
├── internal/
│   ├── generate/            # Generate stream schedule of the servers
│   ├── response/            # Response payloads of the servers
│   └── rtstats/             # pprof and runtime stats endpoint
├── server/                  # Server demos
│   ├── dubbo-go/            # Dubbo-Go server
│   │   └── main.go
│   ├── dubbo-java/          # Dubbo-Java server
│   │   └── pom.xml
│   └── grpc/                # gRPC server
│       └── main.go
├── slowclient/              # Holds streams unread, like a stalled consumer
├── stream_ab/               # Compare buffered and unbuffered Triple stream writes
├── report/                  # Markdown report of the Benchmark workflow
├── proto/                   # Protocol definitions and generated code
│   ├── benchmark.proto      # Protobuf definition
│   ├── benchmark.pb.go      # Generated Go code
│   ├── benchmark_grpc.pb.go # Generated gRPC code
│   └── benchmark.triple.go  # Generated Triple code
├── scripts/                 # Automation scripts
│   ├── common.sh            # CPU pinning and helpers shared by the runners
│   ├── gen_code.sh          # Protobuf code generation
│   ├── run_all.sh           # Run all benchmarks (run_matrix.sh with its defaults)
│   ├── run_matrix.sh        # Unary matrix of the benchmark report
│   ├── run_ramp.sh          # Open-loop ramp with knee detection and profiles
│   ├── run_stream.sh        # AI streaming with and without slow clients
│   ├── run_single.sh        # Run single benchmark
│   └── tuning.sh            # GOGC, GOMEMLIMIT and PGO knobs of the runners
├── config.yaml              # Benchmark configuration
├── README.md                # English documentation
└── README_CN.md             # Chinese documentation
```

## Configuration

Test configuration is in `config.yaml`, including:

- `payload_sizes`: Payload sizes (in bytes)
- `serializations`: Serialization protocols
- `compressions`: Compression strategies
- `call_modes`: Call modes
- `concurrency_levels`: Concurrency levels
- `benchmark`: Benchmark parameters (warmup time, test duration, timeout)

The client reads the `benchmark` section when started with `--config config.yaml`;
its values apply to `--warmup`, `--duration` and `--timeout` when those flags are
not given. The matrix lists describe the scenarios the suite supports;
`run_matrix.sh` and `run_all.sh` take their matrix from environment variables
instead (see [Full Benchmark](#full-benchmark)).

## Code Generation

After modifying `proto/benchmark.proto`, regenerate code:

```bash
./scripts/gen_code.sh
```

This script generates:
- `benchmark.pb.go` - Protobuf basic code
- `benchmark.triple.go` - Dubbo Triple protocol code
- `benchmark_grpc.pb.go` - gRPC protocol code

## Usage

### Single Benchmark

```bash
# Using script
./scripts/run_single.sh dubbo-go 1024 protobuf none 100 unary

# Or run directly
go run ./client \
  --framework dubbo-go \
  --payload 1024 \
  --serialization protobuf \
  --compression none \
  --concurrency 100 \
  --mode unary
```

### Full Benchmark

```bash
./scripts/run_all.sh

# The same matrix, narrowed through the environment
FRAMEWORKS="dubbo-go grpc" SIZES="128 1024" CONCURRENCIES=100 WARMUP=5s DURATION=10s ./scripts/run_matrix.sh
```

`run_matrix.sh` runs the unary matrix of the benchmark report, the frameworks
taking turns within each payload size and concurrency, pinned like
`run_ramp.sh`. `FRAMEWORKS`, `SIZES`, `CONCURRENCIES`, `SERIALIZATION`,
`COMPRESSION`, `WARMUP` (15s) and `DURATION` (30s) narrow it. A case fails when
its server or client fails, when the client writes no result, or when no call
succeeded: it is logged, and the script exits non-zero after the matrix. A case
where only some calls failed, or that a signal cut short, prints a warning and
keeps its result. Extra arguments go to the client of every case; they must
leave the matrix dimensions (framework, payload, concurrency, serialization,
compression, load mode) alone, since the result names are built from the
variables above.

`run_all.sh` now runs `run_matrix.sh`. Compared with its earlier loop, each
case warms up for 15s and measures for 30s (the client defaults are 10s and
60s), the server and the client are pinned to halves of the physical cores on
Linux, the frameworks take turns within each payload size, the script stops at
the start when port 20000, 20001 or 50051 is in use, and a failed case no
longer stops the matrix.

`DRY_RUN` set to any value but `0` prints each case of the matrix (result
name, port and server command) on a `[CASE]` line and exits without building
or running anything. `dubbo-java` and `grpc-server` support protobuf only, so
the script stops at the start when either is selected with another
`SERIALIZATION`.

### Client and Server Cost

In the matrix, a framework name names the server. The client that drives it
decides which side a result measures:

| Framework | Client | Server |
|-----------|--------|--------|
| `dubbo-go` | Dubbo-Go Triple | Dubbo-Go |
| `dubbo-java` | Dubbo-Go Triple | Dubbo Java |
| `grpc` | gRPC-Go | gRPC-Go |
| `grpc-server` | Dubbo-Go Triple, on the gRPC wire | gRPC-Go (the server of `grpc`, unchanged) |

`grpc-server` and `grpc` differ in the client only, `dubbo-go` and
`grpc-server` in the server only (as long as the client is not the
bottleneck). The Triple client speaks the gRPC wire by default
(`application/grpc+proto`, length-prefixed messages, status in the trailers),
which the gRPC-Go server answers as is; a gRPC status from it fails the call.
`grpc-server` supports protobuf only, since the gRPC-Go server speaks protobuf.

The "Client and Server Cost" table of the report divides the QPS of these
pairs: Client is `grpc-server` / `grpc`, Server is `dubbo-go` / `grpc-server`
and Both is `dubbo-go` / `grpc`. It takes each ratio per run, from the runs
where all three cases had successful calls, and averages the runs with the
geometric mean, so Client × Server = Both. A Server value marked `*` comes
from a run where the Dubbo-Go client was a bottleneck of `grpc-server`, alone
or with the server; it still includes client cost and is an upper bound. At 1 MiB the Server ratio
lies above 1 because the Triple client and the gRPC-Go server work poorly
together at that size, which is under investigation.

## Load Models

`--load` selects how the client offers load:

| Load | Behavior | Use it for |
|------|----------|------------|
| `closed` (default) | `--concurrency` workers each send the next call when the previous one returns | Comparing frameworks under identical conditions |
| `open` | Calls arrive at `--rate` per second (`--arrival poisson` or `constant`), whatever the service's speed | Latency at a known traffic level |
| `ramp` | Runs `open` at each rate of `--ramp` (`a,b,c` or `start:stop:step`) and finds the knee | Capacity and bottleneck analysis |

In a closed loop a slower service also slows the load down, so queueing stays
hidden. The open-loop engine keeps sending on schedule: `--max-inflight` workers
take calls from a queue of the same size, and a call that finds the queue full is
counted as dropped. Latency starts when a call is queued, so waiting for a busy
worker counts. `dispatch_lag` reports how late the scheduler queued calls; its
median grows when the client cannot keep up with the target rate, while a long
tail alone is timer wake-up jitter (Go's Linux netpoller sleeps in whole
milliseconds) or a client stall such as a GC pause. `qps` counts the successes
completed inside the window, `offered_qps` the calls scheduled in it; with
Poisson arrivals the latter differs from `target_qps` by sampling noise.
Failed calls are left out of the latency percentiles and reported as
`failure_latency_ms`. A step cut short by a signal is marked `interrupted` and
left out of the knee search.

Each window reads both processes: CPU cores used (from the OS, between the start
and the end of the window), GOMAXPROCS, goroutines and the Go scheduler latency
P99 (how long runnable goroutines waited for a CPU, at the bucket resolution of
`runtime/metrics`; reported, not used by the verdict). Start the server with
`--pprof 127.0.0.1:6060` and pass `--pid` and `--server-pprof` to the client to
get the server side.

## Finding the Bottleneck

```bash
# Server and client pinned to separate halves of the physical cores (Linux,
# taskset); SMT siblings stay on the same side
./scripts/run_ramp.sh dubbo-go 2000:40000:2000

# Without taskset (macOS), cap the cores Go uses instead
SERVER_PROCS=2 CLIENT_PROCS=2 ./scripts/run_ramp.sh dubbo-go 2000:40000:2000
```

A ramp step is saturated, meaning it no longer delivers its target rate, when
any of these holds:

| Criterion | Threshold |
|-----------|-----------|
| Achieved QPS | below 95% of the offered rate |
| Error rate (failures + drops) | above 1% |
| Dispatch lag P50 | above 1ms (the client cannot keep the schedule) |

The capacity knee is the first saturated step that the next `--stop-after-knee`
steps (default 1) confirm; a healthy step after it resets the search. The ramp
stops once the knee is confirmed. With `--profile-dir`, the client then reruns
the knee and the step before it and writes CPU profiles of both processes
(`--profile-seconds` long).

P99 grows with utilization long before throughput saturates, so latency is
tracked separately: a step whose P99 exceeds 2x the first step's P99, and by at
least 1ms, is marked `latency_degraded`, and the first such step is reported as
`latency_knee`. It does not stop the ramp.

Each step names its bottleneck:

| Verdict | Condition |
|---------|-----------|
| `client` | Dispatch lag P50 above 1ms, or client CPU at 90% of its GOMAXPROCS |
| `server` | Server CPU at 90% of its GOMAXPROCS |
| `both` | Both of the above |
| `host` | The two share the machine's CPUs (not pinned) and together use 90% of them |
| `client` / `server` (reason starts with "probably") | No side at 90%, the busier one at 75% or more |
| `neither` | Neither side is CPU bound: look for contention or blocking |

For contention, start the server with `--mutex-profile-fraction 100
--block-profile-rate 10000`; the profile reruns then also save its mutex and
block profiles. Both cost CPU on every contended lock, so leave them off for
capacity numbers.

Compare the two profiles of the knee with `go tool pprof -top` or
`go tool pprof -http=: <file>`; the step before the knee shows what grows.

## Payload Distributions

`--payload-dist` and `--response-dist` replace the fixed `--payload` with sizes
drawn per call. Each takes a preset or `quantile:size` anchors, interpolated on a
log scale:

```bash
--payload-dist google-rpc-2023 --response-dist google-rpc-2023
--payload-dist 0:64,0.5:1024,0.99:65536,1:1048576
```

The servers return `response_size` bytes when a request sets it and echo the
payload otherwise; the Dubbo-Java server always echoes.

`google-rpc-2023` follows section 2.5 of "A Cloud-Scale Characterization of
Remote Procedure Calls" (Seemakhupt et al., SOSP 2023), which measured RPCs in
Google's fleet:

| Quantile | Request | Response |
|----------|---------|----------|
| 0 | 64 B | 64 B |
| 0.5 | 1530 B | 315 B |
| 0.9 | 11.8 KB | 10 KB |
| 0.99 | 196 KB | 563 KB |
| 1 | 1 MiB (truncated) | 1 MiB (truncated) |

The paper gives the medians per method and the tails over all RPCs; the preset
uses them as one distribution, and draws request and response sizes
independently.

## AI Streaming

`--mode generate` opens server streams shaped like LLM inference. The client
sends a prompt of `--payload` bytes; the server waits `--first-chunk-delay`
(the prefill), then sends `--chunks` chunks of `--chunk-size` bytes, one every
`--chunk-interval` (the decode step). The server follows an absolute schedule
from the start of the stream, so a late chunk does not delay the ones after
it, and stamps each chunk with the time it handed it to `Send`. The Dubbo-Go
and gRPC servers implement it.

```bash
go run ./client --mode generate --concurrency 50 \
  --chunks 100 --chunk-size 64 --chunk-interval 20ms --first-chunk-delay 100ms
```

It runs with `--load closed`: streams are swept by how many run at once, which
closed load fixes directly. `--concurrency` sets the number of concurrent
streams, and `qps` counts streams completed per second. Each worker delays
its first stream by a random part of the stream's duration, outside the call
timeout and latency, so the streams do not open and finish in lockstep; keep
`--warmup` longer than one stream. `latency_ms` covers whole streams, and a stream that ends
before its last chunk counts as a failure. Each step adds a `stream` object:

| Field | Meaning |
|-------|---------|
| `streams`, `streams_per_sec` | Streams that delivered every chunk and ended inside the window |
| `chunks` | Chunks those streams delivered |
| `ttft_ms` | Time to the first chunk |
| `ttft_overhead_ms` | `ttft_ms` minus `--first-chunk-delay`: what the framework and the network add |
| `chunk_gap_ms` | Time between consecutive chunks of a stream, against `--chunk-interval` |
| `chunk_lag_ms` | Arrival time minus the server's send stamp (same host clock) |
| `stretch` | Stream duration over its ideal, `--first-chunk-delay` + (`--chunks` − 1) × `--chunk-interval` |

### Slow Clients

`slowclient` holds streams open without reading them, like a consumer that
stalled. It speaks gRPC, so it works against both servers. Its `--streams`
streams (spread over `--conns` connections) open at once, read their first
chunk and stop reading for `--hold`; the server's `Send` blocks once the
stream's flow-control window (`--window`, 64 KiB) is full. After the hold a
stream reads at most two windows of chunks: an error there means the server
reset it, reading past it means it is still open, and the stream is then
canceled and replaced. The first holds are staggered so the streams cycle at
different times. A stream asks for `--chunks` chunks of `--chunk-size` bytes
every `--chunk-interval` (default 1 KiB every 1ms), enough to fill the window
at once; `--duration` and `--report` bound the run and write its summary.

`scripts/run_stream.sh` runs the normal streams alone and next to the slow
streams, and for Dubbo-Go with and without a stream send timeout on the
server (`--stream-send-timeout`):

```bash
./scripts/run_stream.sh dubbo-go   # slow streams 0 and 200, timeout off and 5s
./scripts/run_stream.sh grpc       # slow streams 0 and 200
SLOW_STREAMS="0 50 200" SEND_TIMEOUTS="0 2s" ./scripts/run_stream.sh dubbo-go
```

Each run writes `data/<name>.json` with a `server_timeline` (server goroutines
and RSS every `--timeline`, `t` in seconds from `timeline_start`; the step's
`window_start` marks the window) and, with slow streams,
`data/<name>.slowclient.json` (`opened`, `reset_by_server`, `held_to_end`,
`stalled`). A Dubbo-Go server resets a timed-out stream with RST_STREAM, which
gRPC clients report as `Internal` in `reset_codes`.
Compare the normal streams' `ttft_ms` and `chunk_gap_ms` P99 across the slow
counts, and the server goroutines: a stalled stream holds its handler until
the send timeout resets it or the client lets go.

## Triple stream write buffering (`stream_ab`)

Use `stream_ab` to measure how client write buffering affects throughput and
tail latency for small messages. Each worker opens a bidirectional Triple
stream over h2c, sends `-msgs` messages, closes its send side and reads all
replies.

In one terminal, start the Dubbo-Go server from `tools/benchmark`.

```bash
go run ./server/dubbo-go -port 20000 -serialization protobuf -compression none
```

In a second terminal in the same directory, run the probe. Once it prints
`PROBE OK`, run both cases against the same server, changing only `-buffering`.

```bash
go run ./stream_ab -probe
go run ./stream_ab -buffering=false -concurrency=4 -warmup=1s -duration=5s
go run ./stream_ab -buffering=true -concurrency=4 -warmup=1s -duration=5s
```

| Flag | Description | Default |
|------|-------------|---------|
| `-addr` | Dubbo-Go server address | `127.0.0.1:20000` |
| `-buffering` | Enable client write buffering | `true` |
| `-payload` | Payload bytes per message | `128` |
| `-msgs` | Messages sent per stream | `128` |
| `-concurrency` | Number of concurrent workers | `50` |
| `-warmup` | Warmup time before measurement | `10s` |
| `-duration` | Measurement time after warmup | `60s` |
| `-timeout` | Timeout for one complete stream | `90s` |
| `-probe` | Run one stream, report any error and exit | `false` |

Check `Failure` first, then compare `QPS` (successful streams per second) and
`P99` (99th percentile of successful stream durations in milliseconds).
`message throughput` is `QPS × msgs`. For example, 100 QPS with 128 messages
per stream gives 12,800 msgs/s.
`payload throughput` counts only the payload sent by the client
(`QPS × msgs × payload / 1024²`, displayed as `MB/s`).

## Command Line Parameters

| Parameter | Description | Default |
|-----------|-------------|---------|
| `--framework` | Test framework | dubbo-go |
| `--payload` | Payload size (bytes) | 1024 |
| `--payload-dist` | Request size distribution (preset or anchors) | - |
| `--response-dist` | Response size distribution (preset or anchors) | echo |
| `--serialization` | Serialization protocol | protobuf |
| `--compression` | Compression strategy | none |
| `--mode` | Call mode | unary |
| `--chunks` | Chunks per Generate stream | 100 |
| `--chunk-size` | Bytes per Generate chunk | 64 |
| `--chunk-interval` | Time between Generate chunks | 20ms |
| `--first-chunk-delay` | Time before the first Generate chunk | 100ms |
| `--load` | Load model: closed / open / ramp | closed |
| `--concurrency` | Concurrency level (closed) | 100 |
| `--rate` | Target QPS (open) | 1000 |
| `--ramp` | Ramp rates (ramp) | 1000:10000:1000 |
| `--arrival` | Arrival process: poisson / constant | poisson |
| `--max-inflight` | Open-loop workers | 1000 |
| `--stop-after-knee` | Saturated steps that confirm the knee | 1 |
| `--duration` | Test duration (per step for ramp) | 60s |
| `--warmup` | Warmup duration (per step for ramp) | 10s |
| `--timeout` | Timeout of one call | 30s |
| `--addr` | Server address | Auto select |
| `--pid` | Server PID (for system monitoring) | 0 |
| `--server-pprof` | Server pprof address, for runtime stats and profiles | - |
| `--server-cpus` | Server CPUs when `--server-pprof` is unavailable | 0 |
| `--pprof` | Expose the client's pprof on this address | - |
| `--timeline` | Sample the server's goroutines and RSS at this interval | 0 (off) |
| `--profile-dir` | Write CPU profiles here | - |
| `--profile-seconds` | Length of each CPU profile | 10s |
| `--output` | Result directory | ./data |
| `--name` | Result file base name | derived |
| `--git-sha` | Commit being measured | $GITHUB_SHA |
| `--config` | config.yaml for default durations | - |

### Parameter Values

| Parameter | Values |
|-----------|--------|
| `--framework` | dubbo-go / dubbo-java / grpc / grpc-server |
| `--serialization` | hessian2 / protobuf / msgpack |
| `--compression` | none / default / fastest |
| `--mode` | unary / streaming / generate |

Requests are sent uncompressed. Triple, gRPC and Dubbo Java servers answer an
uncompressed request uncompressed by default, so `--compression none` compares
like with like. With `default` and `fastest` the Dubbo-Go server turns on
`server-compress-on-accept` and gzips responses of 512 B or more, since
dubbo-go clients always accept gzip.

## Start Server Separately

```bash
# Dubbo-Go Server (--pprof exposes pprof and runtime stats)
cd server/dubbo-go
go run main.go --serialization protobuf --compression none --port 20000 --pprof 127.0.0.1:6060

# gRPC Server
cd server/grpc
go run main.go --port 50051 --pprof 127.0.0.1:6061

# Both servers take --mutex-profile-fraction and --block-profile-rate; the
# Dubbo-Go server also takes --stream-send-timeout

# Dubbo-Java Server
cd server/dubbo-java
mvn clean package
java -jar target/benchmark-dubbo-java.jar
```

## CI

The `Benchmark` workflow (`.github/workflows/benchmark.yml`) runs on every push
to `main` of apache/dubbo-go that changes Go code, `go.mod`, `go.sum`, this
directory, the workflow itself or `.github/actions/setup-go`. On a fork it runs
only when dispatched by hand. Each scenario runs twice, on two GitHub-hosted
`ubuntu-latest` runners: the unary matrix of `scripts/run_matrix.sh` (the
configuration of the [Benchmark Report](#benchmark-report)), and
`scripts/run_stream.sh` for Dubbo-Go and gRPC-Go (200 / 800 / 2000 / 4000
concurrent streams, then 50 streams next to 0 and 200 slow streams). The
`report` job builds the report with `go run ./tools/benchmark/report`: the
same tables as the Benchmark Report, one row per framework, and the
[client and server cost](#client-and-server-cost) of each payload. It writes the
report to the run summary. The `benchmark-report` artifact keeps it for 90 days
with `summary.json` and the raw result JSON; each benchmark job keeps its data
and logs in a `bench-*` artifact. To run it by hand, start it from the Actions
tab or with `gh workflow run benchmark.yml --ref main -f streaming=false`
(`streaming` defaults to true). Runs of one branch queue one after another,
and GitHub keeps one waiting run per branch: a run started while another one
waits replaces the waiting one.

A unary case where no call succeeded, or that wrote no result, fails its job;
the report still covers what the jobs uploaded. The report adds a warning to
the run for every case where some calls or streams failed or a signal cut the
window short, every case missing from a job, slow streams that failed to open,
and every case an earlier run measured that this run lacks.

`ubuntu-latest` hands out machines with different CPUs, and the CPU moves the
numbers more than most code changes. Six models have shown up so far: AMD EPYC
7763, 9V45 and 9V74, and Intel Xeon Platinum 8573C, 6973P-C and 6975P-C. The
two jobs of a scenario often land on different models. The report handles it
this way:

- It lists the CPU model of each job and shows the mean of the two jobs. It
  marks a value whose jobs differ by more than 15% and notes when the jobs ran
  on different CPU models.
- It compares each CPU model only with runs on the same model. It looks back
  over the last 10 push or dispatched runs of this repository on the same
  branch that uploaded a report. For each model it takes the newest of them
  with a clean job on that model (every call succeeded in a full window),
  complete runs first (both unary jobs there, every call of every case
  succeeded). Each such model gets its own "Change vs <commit> on <model>"
  column next to QPS and P99, and a note names the run it compares with
  (commit, date and link). A cell measured with another configuration, or with
  failed calls in the earlier run, has no change. A model none of those runs
  had gets no column, and the report says so. An earlier run whose report it
  cannot read (another `summary.json` schema) is named with the reason.
- When the earlier runs cannot be listed or downloaded, the report leaves the
  comparison out with a notice; the report job still succeeds.
- A QPS drop or a P99 rise of more than 20% against the same CPU model adds a
  warning to the run and leaves the run green.

## Benchmark Report

A snapshot, measured on 2026-12-15 on a GitHub-hosted `ubuntu-latest` runner.
The automated report of later runs ([CI](#ci)) supersedes it.

### Test Environment

- **Machine**: AMD EPYC 9V74, 4 vCPUs; `scripts/common.sh` pins the server and the client to one physical core (two hyperthreads) each
- **Frameworks**: Dubbo-Go / Dubbo-Java 3.2.0 / gRPC-Go, the three servers one after another on the same machine
- **Go**: 1.25
- **Java**: 17 (Temurin)

### Test Configuration

| Parameter | Value |
|-----------|-------|
| Call Mode | unary |
| Serialization | protobuf |
| Compression | none |
| Load | closed |
| Payload Size | 128B / 1KiB / 16KiB / 1MiB |
| Concurrency | 50 / 100 |
| Warmup / Duration | 15s / 30s per case |

Every call succeeded. A second run on an Intel Xeon Platinum 8573C runner stays
within 15% of these numbers up to 16 KiB; at 1 MiB it differs by up to 30%
and Dubbo-Go and Dubbo-Java swap places, so read that row as a rough
comparison. The Dubbo-Go Triple client drives the Dubbo-Go and Dubbo-Java
servers, and up to 16 KiB the bottleneck verdict leans to it (its CPU near 80%
of its two threads, above the server's): those columns measure the client and
the server together. The gRPC cases lean to the server.

### 128 bytes Payload

| Concurrency | QPS dubbo-go | QPS dubbo-java | QPS grpc | P99 ms dubbo-go | P99 ms dubbo-java | P99 ms grpc |
| --- | --- | --- | --- | --- | --- | --- |
| 50 | 15,167 | 19,989 | 59,258 | 8.34 | 5.56 | 2.30 |
| 100 | 16,095 | 19,148 | 65,417 | 12.91 | 9.43 | 3.71 |

### 1024 bytes Payload

| Concurrency | QPS dubbo-go | QPS dubbo-java | QPS grpc | P99 ms dubbo-go | P99 ms dubbo-java | P99 ms grpc |
| --- | --- | --- | --- | --- | --- | --- |
| 50 | 14,353 | 17,594 | 54,644 | 7.88 | 6.02 | 2.56 |
| 100 | 15,034 | 17,595 | 62,506 | 13.36 | 10.31 | 3.93 |

### 16384 bytes Payload

| Concurrency | QPS dubbo-go | QPS dubbo-java | QPS grpc | P99 ms dubbo-go | P99 ms dubbo-java | P99 ms grpc |
| --- | --- | --- | --- | --- | --- | --- |
| 50 | 8,621 | 10,493 | 33,147 | 11.53 | 10.86 | 3.58 |
| 100 | 8,959 | 10,883 | 35,174 | 21.27 | 18.03 | 6.29 |

### 1048576 bytes Payload

| Concurrency | QPS dubbo-go | QPS dubbo-java | QPS grpc | P99 ms dubbo-go | P99 ms dubbo-java | P99 ms grpc |
| --- | --- | --- | --- | --- | --- | --- |
| 50 | 594 | 660 | 895 | 251.90 | 164.72 | 93.74 |
| 100 | 595 | 651 | 896 | 515.17 | 423.95 | 176.23 |

### Resource Usage (128B Payload, 100 Concurrency)

| Framework | Server CPU (cores) | Server RSS (MB) | Bottleneck |
| --- | --- | --- | --- |
| dubbo-go | 1.35 | 53 | client |
| dubbo-java | 1.17 | 343 | client |
| grpc | 1.60 | 33 | server |

### AI Streaming

`scripts/run_stream.sh` on the same kind of runner, Dubbo-Go and gRPC-Go in
the same job, the mean of two jobs. Each stream sends 100 chunks of 64 B every
20ms after a 100ms prefill.

| Concurrent streams | Streams/s (dubbo-go / grpc) | Server CPU cores | First chunk minus prefill P50 / P99 ms (dubbo-go · grpc) | Chunk gap P99 ms (dubbo-go / grpc) |
| --- | --- | --- | --- | --- |
| 200 | 96 / 96 | 0.18 / 0.19 | 0.8 / 1.5 · 0.6 / 1.3 | 21.0 / 21.0 |
| 800 | 384 / 384 | 0.59 / 0.37 | 0.9 / 3.9 · 0.5 / 1.5 | 21.6 / 21.1 |
| 2000 | 961 / 962 | 1.45 / 0.80 | 1.2 / 25.9 · 0.6 / 11.8 | 40.0 / 30.4 |
| 4000 | 1864 / 1923 | 2.00 / 1.42 | 47.7 / 182 · 1.1 / 39 | 87.2 / 52.8 |

50 normal streams next to 200 slow streams held for 20s:

| | dubbo-go, 0 slow | dubbo-go, 200 slow | dubbo-go, 200 slow, send timeout 5s | grpc, 200 slow |
| --- | --- | --- | --- | --- |
| Normal streams: first chunk minus prefill P99 | 1.5ms | 1.5ms | 1.6ms | 1.3ms |
| Normal streams: chunk gap P99 | 21.0ms | 21.0ms | 20.9ms | 21.0ms |
| Server goroutines (median) | 67 | 271 | 121 | 268 (62 alone) |
| Server RSS | 78 MB | 86 MB | 83 MB | 147 MB (62 MB alone) |
| Slow streams reset by the server | | 0 of 389 | 340 of 390 | 0 of 359 |

## Output Files

### Data Files

Test results are saved in `data/` directory with the naming format:
```
{framework}_{payload}_{serialization}_{compression}_{concurrency | rate<N> | ramp}_{mode}.json
```
`{payload}` is the size, the preset name, or `dist` for custom anchors.

JSON structure (`schema_version` 1; a closed or open run fills `result`, a ramp
fills `steps` and `knee`; `latency_ms` is null for a step without successes):
```json
{
  "schema_version": 1,
  "name": "dubbo-go_1024_protobuf_none_ramp_unary",
  "timestamp": "2026-12-10T08:00:00Z",
  "params": {"framework": "dubbo-go", "call_mode": "unary", "load": "ramp", "payload_size": 1024,
             "ramp": [2000, 4000, 6000], "arrival": "poisson", "max_inflight": 1000,
             "warmup": "3s", "duration": "15s", "timeout": "30s"},
  "env": {"go_version": "go1.25.0", "goos": "linux", "goarch": "amd64", "cpu_model": "AMD EPYC 7763 64-Core Processor",
          "host_cpus": 4, "num_cpu": 2, "gomaxprocs": 2, "git_sha": "...", "runner": "..."},
  "steps": [{
    "target_qps": 2000, "offered_qps": 1998.6, "qps": 1998.3, "window_seconds": 15,
    "success": 29979, "failure": 0, "dropped": 0, "total": 29979, "success_rate": 100,
    "latency_ms": {"min": 0.11, "avg": 0.3, "p50": 0.25, "p90": 0.4, "p95": 0.5, "p99": 0.9, "p999": 2.1, "max": 4.2},
    "dispatch_lag_ms": {"p50": 0.02, "p99": 0.3, "max": 1.1},
    "client": {"cpu_cores": 0.4, "cpu_util": 0.2, "gomaxprocs": 2, "sched_latency_p99_ms": 0.05, "goroutines": 1012, "rss_mb": 50},
    "server": {"cpu_cores": 0.6, "cpu_util": 0.3, "gomaxprocs": 2, "sched_latency_p99_ms": 0.04, "goroutines": 30, "rss_mb": 60},
    "bottleneck": {"bottleneck": "neither", "reason": "..."}
  }],
  "knee": {"found": true, "confirmed": true, "step": 5, "rate": 12000, "last_healthy_rate": 10000,
           "last_healthy_qps": 9990, "reason": "...", "bottleneck": {"bottleneck": "server", "reason": "..."}},
  "latency_knee": {"step": 2, "rate": 6000, "reason": "..."},
  "profiles": [{"kind": "server-cpu", "rate": 12000, "path": "..._rate12000_server.cpu.pprof"}]
}
```

`env.client_tuning` and `env.server_tuning` (`gogc`, `gomemlimit`, `pgo`)
appear when a side left the Go defaults, see [Tuning](#tuning).

### Log Files

Logs are saved in `logs/` directory, including:
- `{scenario}.log` - Client benchmark logs
- `{scenario}.server.log` - Server runtime logs

## Tuning

Garbage collection is the largest runtime cost a Triple Go service can adjust
without code changes. `run_matrix.sh` and `run_single.sh` accept per-side
environment variables (defined in `scripts/tuning.sh`) while keeping the Go
defaults whenever they are unset:

| Variable | Target | Effect |
|----------|--------|--------|
| `SERVER_GOGC` / `CLIENT_GOGC` | Go servers / client | Sets `GOGC` (e.g. `200`, `400`, `off`) |
| `SERVER_GOMEMLIMIT` / `CLIENT_GOMEMLIMIT` | Go servers / client | Sets `GOMEMLIMIT` (e.g. `512MiB`, `2GiB`) |
| `SERVER_PGO` / `CLIENT_PGO` | Dubbo-Go server / client | Builds with `go build -pgo=<abs-path>` |

Example:

```bash
cd tools/benchmark
FRAMEWORKS=dubbo-go \
SERVER_GOGC=400 SERVER_GOMEMLIMIT=512MiB \
CLIENT_GOGC=400 CLIENT_GOMEMLIMIT=512MiB \
./scripts/run_matrix.sh
```

Each result JSON records non-default settings in `env.client_tuning` and
`env.server_tuning` (`gogc`, `gomemlimit`, `pgo`; the server's environment
variables are read via `/proc` on Linux, so elsewhere only its PGO profile is
recorded and the client prints a warning). `report` prints them in the
environment section and skips comparisons between cells measured with
different settings.

### Same-Runner A/B Results

Measured on GitHub-hosted `ubuntu-latest` runners (4 vCPU, server pinned to
core 0, client pinned to core 1, Go 1.25.0, `dubbo-go` → `dubbo-go`, unary
closed loop, protobuf, compression `none`, 15 s warmup / 30 s measurement,
c50 and c100). Each block alternates configs on the same runner across
2 runners: 2 alternating reps for the GC sweep and side split (384 cells),
and 4 alternating reps for PGO (256 cells). Percentages are means over c50/c100
and both runners against the baseline on the same runner; RSS is steady median
in-window / peak `VmHWM` in MB.

#### GOGC and GOMEMLIMIT (both sides)

| Config | 128 B QPS / P99 | 1 KiB QPS / P99 | 16 KiB QPS / P99 | 1 MiB QPS / P99 | CPU Δ/call (128 B–16 KiB, srv / cli) | Server RSS steady/peak (128 B–16 KiB \| 1 MiB c100) | Client RSS steady/peak (128 B–16 KiB \| 1 MiB c100) |
|--------|-----------------|-----------------|------------------|-----------------|---------------------------------------|------------------------------------------------------|------------------------------------------------------|
| `base` (`GOGC=100`) | baseline | baseline | baseline | baseline | 0 / 0 µs | 51–56 / 52–60 \| 279 / 296 MB | 59–68 / 74–84 \| 661 / 739 MB |
| `GOGC=200` | +13% / -11% | +15% / -11% | +16% / -10% | +3% / -1% | -8 to -17 / -6 to -13 µs | 56–65 / 57–70 \| 398 / 413 MB | 68–81 / 93–106 \| 983 / 1,063 MB |
| `GOGC=400` | +21% / -18% | +22% / -15% | +24% / -16% | +5% / -3% | -12 to -23 / -9 to -19 µs | 66–82 / 68–89 \| 642 / 669 MB | 85–110 / 119–140 \| 1,652 / 1,762 MB |
| `GOGC=400`, `GOMEMLIMIT=512MiB` | +20% / -16% | +21% / -14% | +24% / -16% | +3% / 0% | -11 to -23 / -8 to -18 µs | 66–82 / 68–90 \| 521 / 533 MB | 85–109 / 120–139 \| 524 / 546 MB |
| `GOMEMLIMIT=512MiB` only | +1% / -2% | 0% / +1% | 0% / +1% | -1% / +1% | 0 / 0 µs | 51–56 / 52–60 \| 275 / 291 MB | 59–68 / 74–83 \| 523 / 545 MB |
| `GOGC=off`, `GOMEMLIMIT=512MiB` | +25% / -27% | +28% / -26% | +32% / -26% | +4% / -2% | -14 to -29 / -10 to -23 µs | 520–522 / 521–524 \| 520 / 535 MB | 522–523 / 525–534 \| 524 / 546 MB |

#### Server-only vs Client-only vs Both (`GOGC=400`)

| Config | 128 B QPS / P99 | 1 KiB QPS / P99 | 16 KiB QPS / P99 | 1 MiB QPS / P99 | Server CPU Δ (128 B–16 KiB) | Client CPU Δ (128 B–16 KiB) |
|--------|-----------------|-----------------|------------------|-----------------|-----------------------------|-----------------------------|
| `server400` | +9% / -9% | +9% / -9% | +7% / -7% | +4% / 0% | -10% to -19% (-7 to -13 µs) | ~0% (-4% to +7%) |
| `client400` | +8% / -9% | +12% / -13% | +6% / -7% | +1% / 0% | ~-2% (-13% to +1%) | -8% to -17% (-6 to -10 µs) |
| `both400` | +14% / -13% | +21% / -17% | +19% / -17% | +6% / -3% | -12% to -24% (-8 to -16 µs) | -6% to -19% (-5 to -13 µs) |

Tuning one side alone recovers almost all of that process's CPU savings and
roughly half of the closed-loop QPS gain; tuning both sides is nearly additive.

#### PGO (Profile-Guided Optimization)

Profiles were collected from 20 s CPU captures at each payload size (128 B,
1 KiB, 16 KiB, 1 MiB at c100) and merged with `go tool pprof -proto` into
separate `server.pgo` and `client.pgo` files.

| Comparison (4 alternating reps × 2 runners) | 128 B QPS / P99 | 1 KiB QPS / P99 | 16 KiB QPS / P99 | 1 MiB QPS / P99 | CPU Δ (128 B–16 KiB, srv / cli) | RSS |
|---------------------------------------------|-----------------|-----------------|------------------|-----------------|---------------------------------|-----|
| `pgo` vs `base` (`GOGC=100`) | +4% / -2% | +5% / -5% | +3% / -3% | 0% / +1% | -3 µs / -2 to -3 µs (-3% to -5%) | unchanged |
| `pgo400` vs `both400` (`GOGC=400`) | +3% / -3% | +3% / -3% | +2% / -2% | 0% / +1% | -2 µs / -1 to -2 µs (-2% to -4%) | unchanged |

PGO delivers a real, reproducible +2–5% QPS and -2–5% CPU improvement at
128 B–16 KiB with zero memory overhead (43/48 paired reps positive vs `base`,
38/48 positive vs `both400`), and 0% at 1 MiB where `runtime.memmove` and
syscalls dominate. The gain is bounded because ~50–60% of flat CPU sits in
syscalls, memory copies, GC, and scheduler locks that PGO inlining cannot remove.

### Recommended Settings

- **Default recommendation (`GOGC=400` + `GOMEMLIMIT`)**: Set `GOGC=400`
  together with `GOMEMLIMIT` at roughly 80–90% of the container or process
  memory limit. `GOMEMLIMIT` already counts all memory the Go runtime manages
  (heap, goroutine stacks, runtime metadata); the headroom is for memory
  outside it, such as cgo allocations, external mmap, page cache and kernel
  buffers charged to the container, and overshoot of the soft limit. For small
  and medium payloads (≤16 KiB), this recovers
  +20–24% QPS and -14–16% P99 for only ~15–30 MB of extra server RSS. Under
  large-payload spikes (1 MiB c100), `GOMEMLIMIT` prevents the unbounded
  `GOGC=400` heap growth (capping client peak RSS from 1,762 MB down to 546 MB).
  Size `GOMEMLIMIT` comfortably above the live heap at peak concurrency; if
  the limit falls below the steady live working set (as happened to the client
  at 1 MiB c100 with `512MiB`, where even `GOGC=100` needed 661 MB steady),
  GC cycles frequently and throughput drops back toward baseline. When the live
  heap itself approaches the limit, GC runs back to back and takes up to about
  50% of the CPU; beyond that the runtime lets memory exceed `GOMEMLIMIT` to
  keep the program running, so tight headroom risks an OOM kill, most of all
  with `GOGC=off`.
- **Conservative option (`GOGC=200` + `GOMEMLIMIT`)**: Good for memory-tight
  containers; captures +13–16% QPS and -10–11% P99 at ≤16 KiB with minimal
  extra RSS (+5–10 MB on the server).
- **Safety rail only (`GOMEMLIMIT` with default `GOGC=100`)**: Adds no
  measurable overhead while memory stays below the limit and trims large-payload
  peaks.
- **Dedicated high-throughput containers (`GOGC=off` + `GOMEMLIMIT`)**: Gives
  the highest throughput (+25–32% QPS, -26–27% P99 at ≤16 KiB), at the cost of
  keeping RSS pinned near `GOMEMLIMIT` even at low payload sizes (~520 MB vs
  51 MB default). Use only when the container owns its memory budget exclusively
  and `GOMEMLIMIT` leaves generous headroom below the cgroup hard limit: with
  no `GOGC` trigger, the limit is the only thing that starts a GC cycle.
- **Single-side deployments**: When only one side runs Dubbo-Go (for example,
  a Dubbo-Go server serving Java or browser clients), tuning that side alone
  already cuts its CPU by 10–19% at ≤16 KiB.
- **PGO**: Apply GC tuning first (5–10× larger impact, zero build changes).
  Add PGO (`default.pgo` collected from production traffic, not from synthetic
  benchmarks) only if you already run continuous CPU profiling in production
  and care about an extra 2–4% CPU reduction on small/medium payloads; skip it
  for large-payload (≥1 MiB) services.

## Performance Optimization

### Dubbo-Go Client Optimization

For best performance, Dubbo-Go client uses the following optimizations:

| Configuration | Description |
|---------------|-------------|
| `WithClientNoCheck()` | Skip service check, reduce unnecessary overhead |
| `MaxCallRecvMsgSize: 16MiB` | Max receive message size for large payload tests |
| `MaxCallSendMsgSize: 16MiB` | Max send message size for large payload tests |

### Dubbo-Go Server Optimization

Server configuration includes the following optimizations:

| Configuration | Description |
|---------------|-------------|
| `WithMaxServerRecvMsgSize("16MiB")` | Max receive message size |
| `WithMaxServerSendMsgSize("16MiB")` | Max send message size |

## License

Apache License 2.0
