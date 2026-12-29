# Dubbo-go Benchmark Suite

English | [中文](README_CN.md)

This suite measures the Dubbo-go Triple client and server against Dubbo Java and
gRPC-Go: a closed-loop unary matrix, open-loop ramps that find the capacity knee
and the bottleneck, LLM-style server streams, and slow clients that stop reading.

The [Benchmark workflow](https://github.com/apache/dubbo-go/actions/workflows/benchmark.yml)
runs the suite on pushes to `main` that change code and publishes a report. Read
current numbers there; this README only explains how to run the suite.

## Requirements

- Go 1.25 or later.
- Java 8+ and Maven 3.6+, only for the Dubbo Java server.
- `nc`, used by the scripts to wait for the server port.
- On Linux, `taskset` and `lscpu`. The scripts use them to pin the server and the
  client to separate physical cores.
- `protoc` 3.0+, `protoc-gen-go` and `protoc-gen-go-grpc`, only to regenerate code
  from `proto/benchmark.proto`.

## Quick Start

Run all commands from `tools/benchmark`.

```bash
# One case: build and start the server, run the client, stop the server
./scripts/run_single.sh dubbo-go 1024 protobuf none 100 unary

# The full unary matrix of the report
./scripts/run_matrix.sh

# A smaller matrix
FRAMEWORKS="dubbo-go grpc" SIZES="128 1024" CONCURRENCIES=100 WARMUP=5s DURATION=10s ./scripts/run_matrix.sh

# Print the cases without running them
DRY_RUN=1 ./scripts/run_matrix.sh
```

Results go to `data/`, logs to `logs/`.

## Frameworks

`--framework` names the server. The client that drives it decides which side a
result measures.

| Framework | Server | Client | Port |
|-----------|--------|--------|------|
| `dubbo-go` | Dubbo-go | Dubbo-go Triple | 20000 |
| `dubbo-java` | Dubbo Java | Dubbo-go Triple | 20001 |
| `grpc` | gRPC-Go | gRPC-Go | 50051 |
| `grpc-server` | gRPC-Go (the `grpc` server) | Dubbo-go Triple on the gRPC wire | 50051 |

`grpc-server` and `grpc` differ only in the client. `dubbo-go` and `grpc-server`
differ only in the server. The report uses these pairs to split the gap to gRPC-Go
into client cost and server cost. `dubbo-java` and `grpc-server` support protobuf
only, and `grpc` always uses protobuf.

## Scripts

| Script | What it runs |
|--------|--------------|
| `run_single.sh [framework] [payload] [serialization] [compression] [concurrency] [mode]` | One closed-loop case |
| `run_matrix.sh [client flags...]` | The unary matrix of the report; frameworks take turns within each size and concurrency |
| `run_all.sh` | `run_matrix.sh` with its defaults |
| `run_ramp.sh [framework] [ramp] [client flags...]` | An open-loop ramp; profiles the knee (`dubbo-go`, `grpc`, `grpc-server`) |
| `run_stream.sh [framework] [client flags...]` | AI streaming, alone and next to slow clients (`dubbo-go`, `grpc`) |
| `gen_code.sh` | Regenerates code from `proto/benchmark.proto` |

Extra client flags of `run_matrix.sh` go to every case. They must not change the
matrix dimensions, since the result names are built from them.

Environment variables:

| Variable | Scripts | Default |
|----------|---------|---------|
| `FRAMEWORKS` | matrix | `dubbo-go dubbo-java grpc grpc-server` |
| `SIZES` | matrix | `128 1024 16384 1048576` |
| `CONCURRENCIES` | matrix | `50 100` |
| `SERIALIZATION`, `COMPRESSION` | matrix | `protobuf`, `none` |
| `WARMUP`, `DURATION` | matrix | `15s`, `30s` |
| `WARMUP`, `DURATION` | stream | `5s`, `30s` |
| `STEP_WARMUP`, `STEP_DURATION` | ramp | `3s`, `15s` |
| `SWEEP` | stream | `50 200 800` (CI uses `200 800 2000 4000`); empty skips the sweep |
| `CONCURRENCY` | stream | `50` normal streams next to the slow client |
| `SLOW_STREAMS`, `SLOW_HOLD` | stream | `0 200`, `20s` |
| `SEND_TIMEOUTS` | stream | `0 5s` (`dubbo-go` only; `0` means none) |
| `TIMELINE` | stream | `1s` |
| `PPROF_ADDR` | ramp, stream | `127.0.0.1:6060` (server pprof) |
| `SERVER_CPUS`, `CLIENT_CPUS` | matrix, ramp, stream | First and second half of the physical cores |
| `SERVER_PROCS`, `CLIENT_PROCS` | matrix, ramp, stream | GOMAXPROCS of each side when `taskset` is missing |
| `DRY_RUN` | matrix | Unset; any value but `0` prints the cases and exits |
| `SERVER_GOGC`, `CLIENT_GOGC`, … | matrix, single | Go runtime and PGO knobs, see [TUNING.md](TUNING.md) |

`run_matrix.sh` stops before the first case when a server port is in use. A case
fails when its server or client fails, it writes no result, or no call succeeds.
The script logs the failure, runs the remaining cases, and exits non-zero.

## Load Models

`--load` selects how the client offers load.

| Load | Behavior |
|------|----------|
| `closed` (default) | `--concurrency` workers each send the next call when the previous one returns |
| `open` | Calls arrive at `--rate` per second (`--arrival poisson` or `constant`), whatever the server's speed |
| `ramp` | Runs `open` at each rate of `--ramp` (`a,b,c` or `start:stop:step`) and finds the knee |

Use `closed` to compare frameworks. A slow server also slows a closed load down,
so queueing stays hidden. Use `open` or `ramp` for latency at a given traffic level.

In an open load, `--max-inflight` workers take calls from a queue of the same size.
A call that finds the queue full counts as dropped. Latency starts when a call is
queued. `dispatch_lag_ms` shows how late calls were queued: a growing median means
the client cannot keep the rate.

## Finding the Bottleneck

```bash
./scripts/run_ramp.sh dubbo-go 2000:40000:2000

# Without taskset (macOS): cap the cores Go uses instead
SERVER_PROCS=2 CLIENT_PROCS=2 ./scripts/run_ramp.sh dubbo-go 2000:40000:2000
```

A step is saturated when any of these holds:

| Criterion | Threshold |
|-----------|-----------|
| Achieved QPS | below 95% of the offered rate |
| Error rate (failures + drops) | above 1% |
| Dispatch lag P50 | above 1 ms |

The knee is the first saturated step that the next `--stop-after-knee` steps
(default 1) confirm. The ramp then stops and, with `--profile-dir`, reruns the knee
and the step before it to write CPU profiles of both processes. `run_ramp.sh`
writes them to `profiles/`. A step whose P99 exceeds twice the first step's P99,
and by at least 1 ms, is marked `latency_degraded`. The first such step is the
`latency_knee`.

Each step names its bottleneck:

| Verdict | Condition |
|---------|-----------|
| `client` | Dispatch lag P50 above 1 ms, or client CPU at 90% of its GOMAXPROCS |
| `server` | Server CPU at 90% of its GOMAXPROCS |
| `both` | Both of the above |
| `host` | Server and client share the CPUs and together use 90% of them |
| `client` / `server`, reason "probably …" | No side at 90%, the busier one at 75% or more |
| `neither` | No side is CPU bound, or the server CPU allotment is unknown (pass `--pid` with `--server-pprof`, or `--server-cpus`); look for contention or blocking |

The client reads the server side from `--pid` and `--server-pprof` (start the
server with `--pprof`). For contention, start the server with
`--mutex-profile-fraction 100 --block-profile-rate 10000`; the profile reruns then
also save mutex and block profiles. Leave both off for capacity numbers.

## Payload Distributions

`--payload-dist` and `--response-dist` draw sizes per call instead of the fixed
`--payload`. Each takes a preset or `quantile:size` anchors, interpolated on a log
scale:

```bash
--payload-dist google-rpc-2023 --response-dist google-rpc-2023
--payload-dist 0:64,0.5:1024,0.99:65536,1:1048576
```

`google-rpc-2023` follows section 2.5 of "A Cloud-Scale Characterization of Remote
Procedure Calls" (SOSP 2023): medians of 1530 B requests and 315 B responses, tails
up to 1 MiB. The Dubbo Java server always echoes the request and ignores
`--response-dist`.

## AI Streaming

`--mode generate` opens server streams shaped like LLM inference. The client sends
a `--payload`-byte prompt. The server waits `--first-chunk-delay` (the prefill),
then sends `--chunks` chunks of `--chunk-size` bytes every `--chunk-interval`. The
Dubbo-go and gRPC-Go servers implement it.

```bash
go run ./client --mode generate --concurrency 50 \
  --chunks 100 --chunk-size 64 --chunk-interval 20ms --first-chunk-delay 100ms
```

`--concurrency` is the number of concurrent streams, and `qps` counts completed
streams per second. Keep `--warmup` longer than one stream. Each step adds a
`stream` object:

| Field | Meaning |
|-------|---------|
| `streams`, `streams_per_sec` | Streams that delivered every chunk inside the window |
| `ttft_ms` | Time to the first chunk |
| `ttft_overhead_ms` | `ttft_ms` minus `--first-chunk-delay` |
| `chunk_gap_ms` | Time between consecutive chunks, against `--chunk-interval` |
| `chunk_lag_ms` | Arrival time minus the server's send stamp |
| `stretch` | Stream duration over its ideal duration |

`slowclient` holds `--streams` streams open without reading them, like a stalled
consumer. It speaks gRPC, so it works against both servers. `run_stream.sh` runs the
concurrency sweep, then `CONCURRENCY` normal streams next to each `SLOW_STREAMS`
count, and for `dubbo-go` with each server `--stream-send-timeout` in
`SEND_TIMEOUTS`:

```bash
./scripts/run_stream.sh dubbo-go
SLOW_STREAMS="0 50 200" SEND_TIMEOUTS="0 2s" ./scripts/run_stream.sh dubbo-go
```

Compare the `ttft_ms` and `chunk_gap_ms` P99 of the normal streams, and the server
goroutines in `server_timeline`. A stalled stream holds its handler until the send
timeout resets it. The slow client's summary goes to `data/<name>.slowclient.json`.

| `slowclient` flag | Default | Meaning |
|---|---|---|
| `--streams` | `10` | Streams held open at a time |
| `--conns` | `1` | Connections the streams spread over |
| `--hold` | `30s` | How long a stream stays unread before it is drained and replaced |
| `--window` | `64 KiB` | HTTP/2 receive window per stream and per connection |

## Stream Write Buffering (`stream_ab`)

`stream_ab` compares buffered and unbuffered client writes on bidirectional Triple
streams over h2c. Each worker sends `--msgs` messages, closes its send side and
reads all replies.

```bash
go run ./server/dubbo-go --port 20000                  # terminal 1
go run ./stream_ab --probe                             # terminal 2: expect PROBE OK
go run ./stream_ab --buffering=false --concurrency=4 --warmup=1s --duration=5s
go run ./stream_ab --buffering=true --concurrency=4 --warmup=1s --duration=5s
```

Flags: `--addr` (`127.0.0.1:20000`), `--payload` (128), `--msgs` (128),
`--concurrency` (50), `--warmup` (10s), `--duration` (60s), `--timeout` (90s),
`--buffering` (true). Check `Failure` first, then compare `QPS` (streams per second)
and `P99` (stream duration).

## Client Flags

| Flag | Default | Values |
|------|---------|--------|
| `--framework` | `dubbo-go` | `dubbo-go`, `dubbo-java`, `grpc`, `grpc-server` |
| `--mode` | `unary` | `unary`, `streaming`, `generate` |
| `--payload` | 1024 | Bytes |
| `--payload-dist`, `--response-dist` | – | Preset or anchors |
| `--serialization` | `protobuf` | `protobuf`, `hessian2`, `msgpack` |
| `--compression` | `none` | `none`, `default`, `fastest` |
| `--load` | `closed` | `closed`, `open`, `ramp` |
| `--concurrency` | 100 | Workers (closed) or streams (generate) |
| `--rate`, `--arrival` | 1000, `poisson` | Open load |
| `--ramp`, `--stop-after-knee` | `1000:10000:1000`, 1 | Ramp load |
| `--max-inflight` | 1000 | Open and ramp workers |
| `--warmup`, `--duration`, `--timeout` | 10s, 60s, 30s | Per step for a ramp |
| `--chunks`, `--chunk-size`, `--chunk-interval`, `--first-chunk-delay` | 100, 64, 20ms, 100ms | Generate streams |
| `--addr` | By framework | Server address |
| `--pid`, `--server-pprof`, `--server-cpus` | – | Server-side readings |
| `--pprof` | – | Client pprof address |
| `--timeline` | 0 (off) | Server goroutines and RSS sampling interval |
| `--profile-dir`, `--profile-seconds` | –, 10s | CPU profiles |
| `--output`, `--name` | `./data`, derived | Result location |
| `--git-sha` | `$GITHUB_SHA` | Commit recorded in the result |
| `--config` | – | `config.yaml`; its `benchmark` section sets warmup, duration and timeout |

Requests are sent uncompressed, and all servers answer them uncompressed by default.
With `--compression default` or `fastest`, which behave the same, the Dubbo-go
server gzips responses of 512 B or more.

## Running a Server by Hand

```bash
go run ./server/dubbo-go --port 20000 --serialization protobuf --pprof 127.0.0.1:6060
go run ./server/grpc --port 50051 --pprof 127.0.0.1:6061
(cd server/dubbo-java && mvn clean package -DskipTests && java -jar target/benchmark-dubbo-java.jar)
```

Both Go servers take `--mutex-profile-fraction` and `--block-profile-rate`. The
Dubbo-go server also takes `--compression` and `--stream-send-timeout`.

## Output

Each case writes `data/<name>.json`. The client derives `<name>` as
`{framework}_{payload}_{serialization}_{compression}_{load}_{mode}`. `{payload}` is
the size, the preset name or `dist`, and `{load}` is the concurrency, `rate<N>` or
`ramp`. `--name` overrides it; `run_stream.sh` sets its own names. A closed or open run
fills `result`; a ramp fills `steps`, `knee` and `latency_knee`. Non-default Go
runtime settings appear in `env.client_tuning` and `env.server_tuning`.

`run_matrix.sh` and `run_stream.sh` write the client log to `logs/<name>.log` and the
server log to `logs/<name>.server.log`. `run_ramp.sh` uses `logs/<framework>_ramp.log`
and `logs/<framework>_ramp.server.log`. `run_single.sh` prints the client output to
the terminal.

## CI

The Benchmark workflow (`.github/workflows/benchmark.yml`) runs on pushes to `main`
that change Go code, `go.mod`, `go.sum`, this directory, the workflow file or
`.github/actions/setup-go`. It runs the unary matrix and `run_stream.sh` twice each,
on two GitHub-hosted runners. The `report` job writes the report to the run summary
and to the `benchmark-report` artifact.

GitHub-hosted runners come with different CPU models, and the CPU model moves the
numbers more than most code changes. The report therefore compares each run only with
earlier runs on the same CPU model. A QPS drop or a P99 rise above 20% adds a warning
and leaves the run green.

Run it by hand with `gh workflow run benchmark.yml --ref main -f streaming=false`.
On a fork it runs only when dispatched.

## Regenerating Code

```bash
./scripts/gen_code.sh
```

It regenerates `proto/benchmark.pb.go` and `proto/benchmark_grpc.pb.go`.
`proto/benchmark.triple.go` is maintained by hand, because the generated type names
collide with the gRPC stubs. The script writes the generator output to
`proto/benchmark.triple.go.generated`; port new methods from it by hand.

## Tuning

[TUNING.md](TUNING.md) covers `GOGC`, `GOMEMLIMIT` and PGO for Triple services, and
how to measure them with this suite.
