# Dubbo-go 压测套件

[English](README.md) | 中文

这套工具对比 Dubbo-go Triple 客户端、服务端与 Dubbo Java、gRPC-Go 的性能，包括闭环 unary 矩阵、找容量拐点与瓶颈的开环 ramp、模拟 LLM 的服务端流，以及停止读取的慢客户端。

`main` 上有代码改动的 push 会触发 [Benchmark workflow](https://github.com/apache/dubbo-go/actions/workflows/benchmark.yml)，跑一遍并生成报告。最新数据以报告为准，本文只讲怎么跑。

## 环境依赖

- Go 1.25 及以上。
- Java 8+ 与 Maven 3.6+，仅 Dubbo Java 服务端需要。
- `nc`，脚本用它等待服务端端口就绪。
- Linux 上需要 `taskset` 与 `lscpu`，脚本用它们把服务端和客户端分别绑到各自的物理核。
- `protoc` 3.0+、`protoc-gen-go` 与 `protoc-gen-go-grpc`，仅在从 `proto/benchmark.proto` 重新生成代码时需要。

## 快速开始

以下命令都在 `tools/benchmark` 下执行。

```bash
# 单个用例：编译并启动服务端，运行客户端，结束后停掉服务端
./scripts/run_single.sh dubbo-go 1024 protobuf none 100 unary

# 报告使用的完整 unary 矩阵
./scripts/run_matrix.sh

# 缩小矩阵
FRAMEWORKS="dubbo-go grpc" SIZES="128 1024" CONCURRENCIES=100 WARMUP=5s DURATION=10s ./scripts/run_matrix.sh

# 只打印用例，跳过运行
DRY_RUN=1 ./scripts/run_matrix.sh
```

结果写入 `data/`，日志写入 `logs/`。

## 框架

`--framework` 指定服务端，驱动它的客户端决定了结果测的是哪一侧。

| Framework | 服务端 | 客户端 | 端口 |
|-----------|--------|--------|------|
| `dubbo-go` | Dubbo-go | Dubbo-go Triple | 20000 |
| `dubbo-java` | Dubbo Java | Dubbo-go Triple | 20001 |
| `grpc` | gRPC-Go | gRPC-Go | 50051 |
| `grpc-server` | gRPC-Go（即 `grpc` 的服务端） | 走 gRPC 协议的 Dubbo-go Triple | 50051 |

`grpc-server` 与 `grpc` 只有客户端有差异，`dubbo-go` 与 `grpc-server` 只有服务端有差异。报告据此把与 gRPC-Go 的差距拆成客户端开销和服务端开销。`dubbo-java` 与 `grpc-server` 只支持 protobuf，`grpc` 固定使用 protobuf。

## 脚本

| 脚本 | 作用 |
|------|------|
| `run_single.sh [framework] [payload] [serialization] [compression] [concurrency] [mode]` | 跑一个闭环用例 |
| `run_matrix.sh [客户端参数...]` | 报告使用的 unary 矩阵，同一大小和并发下各框架轮流跑 |
| `run_all.sh` | 按默认值运行 `run_matrix.sh` |
| `run_ramp.sh [framework] [ramp] [客户端参数...]` | 开环 ramp，并对拐点采集 profile（`dubbo-go`、`grpc`、`grpc-server`） |
| `run_stream.sh [framework] [客户端参数...]` | AI 流式场景，单独跑和与慢客户端同跑（`dubbo-go`、`grpc`） |
| `gen_code.sh` | 从 `proto/benchmark.proto` 重新生成代码 |

`run_matrix.sh` 的额外客户端参数会传给每个用例。这些参数要保持矩阵维度原样，因为结果文件名由这些维度拼成。

环境变量：

| 变量 | 适用脚本 | 默认值 |
|------|----------|--------|
| `FRAMEWORKS` | matrix | `dubbo-go dubbo-java grpc grpc-server` |
| `SIZES` | matrix | `128 1024 16384 1048576` |
| `CONCURRENCIES` | matrix | `50 100` |
| `SERIALIZATION`、`COMPRESSION` | matrix | `protobuf`、`none` |
| `WARMUP`、`DURATION` | matrix | `15s`、`30s` |
| `WARMUP`、`DURATION` | stream | `5s`、`30s` |
| `STEP_WARMUP`、`STEP_DURATION` | ramp | `3s`、`15s` |
| `SWEEP` | stream | `50 200 800`（CI 用 `200 800 2000 4000`），置空则跳过并发扫描 |
| `CONCURRENCY` | stream | 与慢客户端同跑的正常流数，`50` |
| `SLOW_STREAMS`、`SLOW_HOLD` | stream | `0 200`、`20s` |
| `SEND_TIMEOUTS` | stream | `0 5s`（仅 `dubbo-go`，`0` 表示关闭） |
| `TIMELINE` | stream | `1s` |
| `PPROF_ADDR` | ramp、stream | `127.0.0.1:6060`（服务端 pprof） |
| `SERVER_CPUS`、`CLIENT_CPUS` | matrix、ramp、stream | 物理核的前一半与后一半 |
| `SERVER_PROCS`、`CLIENT_PROCS` | matrix、ramp、stream | 缺少 `taskset` 时两侧的 GOMAXPROCS |
| `DRY_RUN` | matrix | 默认为空；设为 `0` 以外的值时只打印用例 |
| `SERVER_GOGC`、`CLIENT_GOGC` 等 | matrix、single | Go 运行时与 PGO 参数，见 [TUNING_CN.md](TUNING_CN.md) |

服务端端口被占用时，`run_matrix.sh` 在第一个用例前退出。服务端或客户端失败、结果文件缺失、或成功调用数为 0 时，该用例记为失败。脚本记录失败后继续跑剩下的用例，最后以非零状态退出。

## 负载模型

`--load` 决定客户端如何施加负载。

| Load | 行为 |
|------|------|
| `closed`（默认） | `--concurrency` 个 worker，每个在上一次调用返回后发下一次 |
| `open` | 按 `--rate` 每秒到达（`--arrival poisson` 或 `constant`），与服务端快慢脱钩 |
| `ramp` | 依次以 `--ramp` 的每个速率（`a,b,c` 或 `start:stop:step`）跑 `open`，并找出拐点 |

对比框架用 `closed`。服务端变慢时闭环负载也会跟着变小，排队被掩盖。要看给定流量下的延迟，用 `open` 或 `ramp`。

开环负载下，`--max-inflight` 个 worker 从同样大小的队列取调用，队列满时调用记为 dropped。延迟从调用入队时开始计。`dispatch_lag_ms` 表示调用入队晚了多少，中位数持续变大说明客户端已落后于目标速率。

## 定位瓶颈

```bash
./scripts/run_ramp.sh dubbo-go 2000:40000:2000

# 缺少 taskset（macOS）时，改为限制 Go 使用的核数
SERVER_PROCS=2 CLIENT_PROCS=2 ./scripts/run_ramp.sh dubbo-go 2000:40000:2000
```

满足以下任一条件，该步即为饱和：

| 指标 | 阈值 |
|------|------|
| 实际 QPS | 低于目标速率的 95% |
| 错误率（失败 + dropped） | 高于 1% |
| Dispatch lag P50 | 高于 1 ms |

拐点是第一个饱和、且随后 `--stop-after-knee` 步（默认 1）都确认饱和的步。确认后 ramp 停止；设置了 `--profile-dir` 时，再重跑拐点和它的前一步，采集两个进程的 CPU profile。`run_ramp.sh` 把 profile 写到 `profiles/`。P99 超过第一步两倍且至少高出 1 ms 的步标记为 `latency_degraded`，第一个这样的步即 `latency_knee`。

每一步都会给出瓶颈判断：

| 判断 | 条件 |
|------|------|
| `client` | Dispatch lag P50 高于 1 ms，或客户端 CPU 达到其 GOMAXPROCS 的 90% |
| `server` | 服务端 CPU 达到其 GOMAXPROCS 的 90% |
| `both` | 以上两条同时满足 |
| `host` | 两侧共用 CPU，合计用到 90% |
| `client` / `server`，原因以 "probably" 开头 | 两侧都在 90% 以下，较忙的一侧达到 75% |
| `neither` | 瓶颈在 CPU 以外，或缺少服务端可用 CPU 的数据（需同时传 `--pid` 与 `--server-pprof`，或传 `--server-cpus`）；排查锁竞争或阻塞 |

客户端通过 `--pid` 与 `--server-pprof` 读取服务端数据（服务端需带 `--pprof` 启动）。排查锁竞争时，服务端加上 `--mutex-profile-fraction 100 --block-profile-rate 10000`，重跑时会一并保存 mutex 与 block profile。测容量时关掉这两项。

## 消息大小分布

`--payload-dist` 与 `--response-dist` 按次抽取消息大小，取代固定的 `--payload`。取值为预设名或 `quantile:size` 锚点，锚点之间按对数插值：

```bash
--payload-dist google-rpc-2023 --response-dist google-rpc-2023
--payload-dist 0:64,0.5:1024,0.99:65536,1:1048576
```

`google-rpc-2023` 取自论文 "A Cloud-Scale Characterization of Remote Procedure Calls"（SOSP 2023）第 2.5 节：请求中位数 1530 B，响应中位数 315 B，尾部到 1 MiB。Dubbo Java 服务端总是原样返回请求，忽略 `--response-dist`。

## AI 流式

`--mode generate` 打开类似 LLM 推理的服务端流。客户端发送 `--payload` 字节的 prompt，服务端等待 `--first-chunk-delay`（prefill）后，每隔 `--chunk-interval` 发送一个 `--chunk-size` 字节的 chunk，共 `--chunks` 个。Dubbo-go 与 gRPC-Go 服务端支持该模式。

```bash
go run ./client --mode generate --concurrency 50 \
  --chunks 100 --chunk-size 64 --chunk-interval 20ms --first-chunk-delay 100ms
```

`--concurrency` 是同时进行的流数，`qps` 是每秒完成的流数。`--warmup` 要长于一条流。每一步会多出一个 `stream` 对象：

| 字段 | 含义 |
|------|------|
| `streams`、`streams_per_sec` | 窗口内收齐全部 chunk 的流 |
| `ttft_ms` | 收到第一个 chunk 的时间 |
| `ttft_overhead_ms` | `ttft_ms` 减去 `--first-chunk-delay` |
| `chunk_gap_ms` | 相邻 chunk 的间隔，对照 `--chunk-interval` |
| `chunk_lag_ms` | 到达时间减去服务端发送时间戳 |
| `stretch` | 流的实际时长与理想时长之比 |

`slowclient` 打开 `--streams` 条流后停止读取，模拟卡住的 consumer。它使用 gRPC，两种服务端都能压。`run_stream.sh` 先跑并发扫描，再让 `CONCURRENCY` 条正常流分别与 `SLOW_STREAMS` 中的每个慢流数同跑；`dubbo-go` 还会依次使用 `SEND_TIMEOUTS` 中的每个服务端 `--stream-send-timeout`：

```bash
./scripts/run_stream.sh dubbo-go
SLOW_STREAMS="0 50 200" SEND_TIMEOUTS="0 2s" ./scripts/run_stream.sh dubbo-go
```

对比正常流的 `ttft_ms` 与 `chunk_gap_ms` P99，以及 `server_timeline` 中的服务端 goroutine 数。卡住的流会一直占着 handler，直到发送超时把它重置。慢客户端的汇总写入 `data/<name>.slowclient.json`。

| `slowclient` 参数 | 默认值 | 含义 |
|---|---|---|
| `--streams` | `10` | 同时保持打开的流数 |
| `--conns` | `1` | 流分布到的连接数 |
| `--hold` | `30s` | 每条流停读的时长，之后读空并换一条新流 |
| `--window` | `64 KiB` | 每条流和每条连接的 HTTP/2 接收窗口 |

## 流式写缓冲（`stream_ab`）

`stream_ab` 在 h2c 上的双向 Triple 流中，对比客户端开启与关闭写缓冲的效果。每个 worker 发送 `--msgs` 条消息，关闭发送端，再读完全部回复。

```bash
go run ./server/dubbo-go --port 20000                  # 终端 1
go run ./stream_ab --probe                             # 终端 2，应输出 PROBE OK
go run ./stream_ab --buffering=false --concurrency=4 --warmup=1s --duration=5s
go run ./stream_ab --buffering=true --concurrency=4 --warmup=1s --duration=5s
```

参数：`--addr`（`127.0.0.1:20000`）、`--payload`（128）、`--msgs`（128）、`--concurrency`（50）、`--warmup`（10s）、`--duration`（60s）、`--timeout`（90s）、`--buffering`（true）。先看 `Failure`，再对比 `QPS`（每秒完成的流数）和 `P99`（流的耗时）。

## 客户端参数

| 参数 | 默认值 | 取值 |
|------|--------|------|
| `--framework` | `dubbo-go` | `dubbo-go`、`dubbo-java`、`grpc`、`grpc-server` |
| `--mode` | `unary` | `unary`、`streaming`、`generate` |
| `--payload` | 1024 | 字节数 |
| `--payload-dist`、`--response-dist` | – | 预设名或锚点 |
| `--serialization` | `protobuf` | `protobuf`、`hessian2`、`msgpack` |
| `--compression` | `none` | `none`、`default`、`fastest` |
| `--load` | `closed` | `closed`、`open`、`ramp` |
| `--concurrency` | 100 | worker 数（closed）或流数（generate） |
| `--rate`、`--arrival` | 1000、`poisson` | 开环负载 |
| `--ramp`、`--stop-after-knee` | `1000:10000:1000`、1 | ramp 负载 |
| `--max-inflight` | 1000 | 开环与 ramp 的 worker 数 |
| `--warmup`、`--duration`、`--timeout` | 10s、60s、30s | ramp 下按每步计 |
| `--chunks`、`--chunk-size`、`--chunk-interval`、`--first-chunk-delay` | 100、64、20ms、100ms | generate 流 |
| `--addr` | 按框架选择 | 服务端地址 |
| `--pid`、`--server-pprof`、`--server-cpus` | – | 服务端数据来源 |
| `--pprof` | – | 客户端 pprof 地址 |
| `--timeline` | 0（关闭） | 服务端 goroutine 与 RSS 的采样间隔 |
| `--profile-dir`、`--profile-seconds` | –、10s | CPU profile |
| `--output`、`--name` | `./data`、自动生成 | 结果位置 |
| `--git-sha` | `$GITHUB_SHA` | 结果中记录的 commit |
| `--config` | – | `config.yaml`，其 `benchmark` 段设置预热、时长与超时 |

请求都以原文发送，所有服务端默认也以原文响应。使用 `--compression default` 或 `fastest`（两者效果相同）时，Dubbo-go 服务端会 gzip 512 B 及以上的响应。

## 单独启动服务端

```bash
go run ./server/dubbo-go --port 20000 --serialization protobuf --pprof 127.0.0.1:6060
go run ./server/grpc --port 50051 --pprof 127.0.0.1:6061
(cd server/dubbo-java && mvn clean package -DskipTests && java -jar target/benchmark-dubbo-java.jar)
```

两个 Go 服务端都支持 `--mutex-profile-fraction` 与 `--block-profile-rate`，Dubbo-go 服务端还支持 `--compression` 与 `--stream-send-timeout`。

## 输出

每个用例写出 `data/<name>.json`。客户端按 `{framework}_{payload}_{serialization}_{compression}_{load}_{mode}` 生成 `<name>`：`{payload}` 是字节数、预设名或 `dist`，`{load}` 是并发数、`rate<N>` 或 `ramp`。`--name` 可以覆盖，`run_stream.sh` 使用自己的命名。闭环或开环结果写在 `result`，ramp 写在 `steps`、`knee` 与 `latency_knee`。Go 运行时参数改过默认值时，记录在 `env.client_tuning` 与 `env.server_tuning`。

`run_matrix.sh` 与 `run_stream.sh` 把客户端日志写到 `logs/<name>.log`，服务端日志写到 `logs/<name>.server.log`；`run_ramp.sh` 写到 `logs/<framework>_ramp.log` 与 `logs/<framework>_ramp.server.log`。`run_single.sh` 的客户端输出直接打印在终端。

## CI

Benchmark workflow（`.github/workflows/benchmark.yml`）在 push 到 `main` 且改动了 Go 代码、`go.mod`、`go.sum`、本目录、workflow 文件或 `.github/actions/setup-go` 时运行。unary 矩阵和 `run_stream.sh` 各跑两遍，分别在两台 GitHub 托管的 runner 上。`report` job 把报告写进本次运行的 summary，并上传为 `benchmark-report` artifact。

GitHub 托管的 runner CPU 型号各异，型号对数字的影响比大多数代码改动都大。因此报告只拿同一 CPU 型号上的历史运行做对比。QPS 下降或 P99 上升超过 20% 时会给出警告，运行本身仍然通过。

手动触发：`gh workflow run benchmark.yml --ref main -f streaming=false`。在 fork 上只有手动触发才会运行。

## 重新生成代码

```bash
./scripts/gen_code.sh
```

脚本重新生成 `proto/benchmark.pb.go` 与 `proto/benchmark_grpc.pb.go`。`proto/benchmark.triple.go` 由人工维护，因为生成的类型名会与同包的 gRPC 桩代码冲突。脚本把生成结果写到 `proto/benchmark.triple.go.generated`，新增方法需要从这里手动移植。

## 调优

[TUNING_CN.md](TUNING_CN.md) 介绍 Triple 服务的 `GOGC`、`GOMEMLIMIT` 与 PGO 取值，以及如何用本套件测量。
