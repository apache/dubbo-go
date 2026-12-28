# Dubbo-Go Benchmark Suite

[English](README.md) | 中文

性能基准测试套件，用于横向对比 **Dubbo-Go / Dubbo-Java / gRPC** 三者性能。

## 环境依赖

- **Go**: 1.25+
- **Java**: 8+
- **Maven**: 3.6+
- **protoc**: 3.0+

## 默认端口配置

| 框架 | 默认端口 |
|------|---------|
| Dubbo-Go | 20000 |
| Dubbo-Java | 20001 |
| gRPC（`grpc-server` 同样使用） | 50051 |

## 目录结构

```
tools/benchmark
├── client/                  # 压测客户端
│   ├── main.go              # 压测入口
│   ├── clients/             # 客户端实现
│   │   ├── dubbo_client.go  # Dubbo-Go客户端（grpc-server 用它驱动 gRPC 服务端）
│   │   └── grpc_client.go   # gRPC客户端
│   ├── generate.go          # Generate 流及其指标
│   ├── observe.go           # 窗口内 CPU 读数和瓶颈判定
│   ├── profile.go           # CPU profile 采集
│   ├── result.go            # 结果 JSON
│   ├── timeline.go          # 运行全程的服务端 goroutine 与 RSS
│   ├── engine/              # 压测引擎
│   │   ├── engine.go        # 闭环引擎
│   │   ├── openloop.go      # 开环（固定速率）引擎
│   │   ├── ramp.go          # 阶梯速率和拐点判定
│   │   └── statistics.go    # 统计计算
│   ├── monitor/             # 系统监控
│   │   └── system_monitor.go # CPU/内存监控
│   └── payload/             # 报文生成
│       ├── dist.go          # 报文大小分布
│       └── payload.go       # 随机报文生成器
├── internal/
│   ├── generate/            # 服务端 Generate 流的发块时间表
│   ├── response/            # 服务端响应报文
│   └── rtstats/             # pprof 和运行时指标接口
├── server/                  # 服务端Demo
│   ├── dubbo-go/            # Dubbo-Go服务端
│   │   └── main.go
│   ├── dubbo-java/          # Dubbo-Java服务端
│   │   └── pom.xml
│   └── grpc/                # gRPC服务端
│       └── main.go
├── slowclient/              # 停止读取的慢客户端
├── stream_ab/               # 对比 Triple 流式写缓冲开启和关闭时的性能
├── report/                  # Benchmark 工作流的 markdown 报告
├── proto/                   # 协议定义和生成的代码
│   ├── benchmark.proto      # Protobuf定义文件
│   ├── benchmark.pb.go      # 生成的Go代码
│   ├── benchmark.triple.go  # 生成的Triple代码
│   └── benchmark_grpc.pb.go # 生成的gRPC代码
├── scripts/                 # 自动化脚本
│   ├── common.sh            # 各脚本共用的 CPU 绑定等函数
│   ├── gen_code.sh          # Protobuf代码生成
│   ├── run_all.sh           # 一键全量压测（即默认参数的 run_matrix.sh）
│   ├── run_matrix.sh        # 基准测试报告的 unary 矩阵
│   ├── run_ramp.sh          # 开环阶梯加压，定位拐点并采集 profile
│   ├── run_stream.sh        # AI 流式场景，含慢客户端对照
│   ├── run_single.sh        # 单场景压测
│   └── tuning.sh            # 各脚本共用的 GOGC、GOMEMLIMIT 与 PGO 设置
├── config.yaml              # 压测配置
├── README.md                # 英文文档
└── README_CN.md             # 中文文档
```

## 配置说明

测试配置位于 `config.yaml`，包含：

- `payload_sizes`: 报文大小（单位：字节）
- `serializations`: 序列化协议
- `compressions`: 压缩策略
- `call_modes`: 调用模式
- `concurrency_levels`: 并发数
- `benchmark`: 压测参数（预热时间、测试时长、超时时间）

客户端通过 `--config config.yaml` 读取 `benchmark` 段，作为 `--warmup`、`--duration`、
`--timeout` 的默认值，命令行显式传入的参数优先。矩阵列表描述套件支持的场景；
`run_matrix.sh` 和 `run_all.sh` 的矩阵由环境变量决定（见[全量压测](#全量压测)）。

## 代码生成

当需要修改 `proto/benchmark.proto` 后，需要重新生成代码：

```bash
./scripts/gen_code.sh
```

该脚本会生成：
- `benchmark.pb.go` - Protobuf基础代码
- `benchmark.triple.go` - Dubbo Triple协议代码
- `benchmark_grpc.pb.go` - gRPC协议代码

## 使用方式

### 单场景压测

```bash
# 使用脚本运行
./scripts/run_single.sh dubbo-go 1024 protobuf none 100 unary

# 或者直接运行客户端
go run ./client \
  --framework dubbo-go \
  --payload 1024 \
  --serialization protobuf \
  --compression none \
  --concurrency 100 \
  --mode unary
```

### 全量压测

```bash
./scripts/run_all.sh

# 通过环境变量缩小同一矩阵
FRAMEWORKS="dubbo-go grpc" SIZES="128 1024" CONCURRENCIES=100 WARMUP=5s DURATION=10s ./scripts/run_matrix.sh
```

`run_matrix.sh` 执行基准测试报告的 unary 矩阵，每个报文大小和并发数下各框架轮流运行，CPU 绑定方式与 `run_ramp.sh` 相同。
`FRAMEWORKS`、`SIZES`、`CONCURRENCIES`、`SERIALIZATION`、`COMPRESSION`、`WARMUP`（15s）和 `DURATION`（30s）用于缩小矩阵；
服务端或客户端出错、客户端缺少结果文件或用例零成功时，该用例记为失败并记入日志，矩阵跑完后脚本以非零状态退出；
只有部分调用失败或窗口被信号提前中断的用例打印警告，结果照常保留。
额外参数传给每个用例的客户端，矩阵维度（框架、报文、并发、序列化、压缩、负载模式）须保持由上述变量决定，因为结果文件名由这些变量拼成。

`run_all.sh` 现在直接调用 `run_matrix.sh`。与之前的循环相比：每个用例预热 15s、测量 30s（客户端默认为 10s 和 60s）；
Linux 上服务端和客户端各绑定一半物理核；各框架在每个报文大小内轮流运行；端口 20000、20001 或 50051 被占用时脚本一开始就退出；
某个用例失败后矩阵继续跑完。

`DRY_RUN` 设为 `0` 以外的任意值时，脚本把矩阵的每个用例（结果名、端口、服务端命令）打印为一行 `[CASE]`，然后直接退出，跳过编译和运行。
`dubbo-java` 和 `grpc-server` 只支持 protobuf，选中它们且 `SERIALIZATION` 为其他值时，脚本在开始阶段就退出。

### 客户端与服务端开销

矩阵中的框架名指服务端，驱动它的客户端决定了数字衡量的是哪一侧：

| 框架 | 客户端 | 服务端 |
|------|--------|--------|
| `dubbo-go` | Dubbo-Go Triple | Dubbo-Go |
| `dubbo-java` | Dubbo-Go Triple | Dubbo Java |
| `grpc` | gRPC-Go | gRPC-Go |
| `grpc-server` | Dubbo-Go Triple，走 gRPC 协议 | gRPC-Go（即 `grpc` 的服务端，原样使用） |

`grpc-server` 与 `grpc` 只有客户端不同，`dubbo-go` 与 `grpc-server` 只有服务端不同（客户端成为瓶颈时，这一组仍含客户端开销）。
Triple 客户端默认走 gRPC 协议（`application/grpc+proto`、带长度前缀的消息、状态放在 trailer 中），gRPC-Go 服务端直接应答；
它返回的 gRPC 状态码会让调用失败。`grpc-server` 只支持 protobuf，因为 gRPC-Go 服务端使用 protobuf。

报告的“Client and Server Cost”表按这几组用例的 QPS 相除：Client 为 `grpc-server` / `grpc`，Server 为 `dubbo-go` / `grpc-server`，
Both 为 `dubbo-go` / `grpc`。每个比值按单次运行计算，只取三个用例都有成功调用的运行，再用几何平均合并各次运行，因此 Client × Server = Both。
带 `*` 的 Server 值来自 Dubbo-Go 客户端成为 `grpc-server` 瓶颈（单独或与服务端同时）的运行，其中仍含客户端开销，应视为上界。
1 MiB 下 Server 比值高于 1，原因是该报文大小下 Triple 客户端与 gRPC-Go 服务端配合较差，目前正在排查。

## 负载模型

`--load` 选择客户端的发压方式：

| 模型 | 行为 | 适用场景 |
|------|------|----------|
| `closed`（默认） | `--concurrency` 个 worker，每个在上一次调用返回后发下一次 | 相同条件下横向对比框架 |
| `open` | 按 `--rate` 每秒到达（`--arrival poisson` 或 `constant`），与服务快慢解耦 | 已知流量下的延迟 |
| `ramp` | 依次以 `--ramp` 中的每个速率（`a,b,c` 或 `start:stop:step`）运行 `open`，定位拐点 | 容量和瓶颈分析 |

闭环模式下服务变慢，发压也随之变慢，排队被掩盖。开环引擎按计划持续发送：
`--max-inflight` 个 worker 从同样大小的队列取调用，队列满时该调用记为 dropped。
延迟从调用入队时刻开始计算，等待空闲 worker 的时间计入延迟。`dispatch_lag`（派发延迟）
记录调度器相对计划时间的迟到程度：中位数上升说明客户端跟不上目标速率，
仅尾部偏高则来自定时器唤醒抖动（Linux 上 Go 的 netpoller 以整毫秒休眠）或 GC 停顿等客户端停顿。
`qps` 统计窗口内完成的成功调用，`offered_qps` 统计窗口内实际调度的调用，泊松到达时它与
`target_qps` 之间相差抽样噪声。失败调用单独统计为 `failure_latency_ms`，分位延迟只覆盖成功调用。
被信号打断的阶梯标记为 `interrupted`，拐点查找会跳过它。

每个测量窗口读取两侧进程：CPU 核数（来自操作系统，窗口起止之间的差值）、
GOMAXPROCS、goroutine 数和 Go 调度器延迟 P99（可运行 goroutine 等待 CPU 的时间，精度为
`runtime/metrics` 的桶边界，仅作参考，瓶颈判定使用 CPU 和派发延迟）。
服务端以 `--pprof 127.0.0.1:6060` 启动，客户端传入 `--pid` 和 `--server-pprof`
即可得到服务端数据。

## 瓶颈定位

```bash
# Linux 上用 taskset 按物理核把服务端和客户端分到两半，同一物理核的超线程留在同一侧
./scripts/run_ramp.sh dubbo-go 2000:40000:2000

# macOS 等缺少 taskset 的环境，改为限制 Go 使用的核数
SERVER_PROCS=2 CLIENT_PROCS=2 ./scripts/run_ramp.sh dubbo-go 2000:40000:2000
```

满足任一条件，该阶梯视为饱和，即达不到目标速率：

| 条件 | 阈值 |
|------|------|
| 实际 QPS | 低于实际调度速率的 95% |
| 错误率（失败 + dropped） | 高于 1% |
| 派发延迟 P50 | 高于 1ms（客户端跟不上计划） |

容量拐点是第一个饱和且被随后 `--stop-after-knee` 档（默认 1）确认的阶梯；中间出现健康阶梯时重新寻找。
拐点确认后阶梯结束。指定 `--profile-dir` 时，客户端随后以拐点和前一档的速率各重跑一次，
写出两侧进程的 CPU profile（时长 `--profile-seconds`）。

P99 随利用率上升，远早于吞吐饱和，因此延迟单独判定：P99 超过第一档 P99 的 2 倍且至少高出 1ms
的阶梯标记为 `latency_degraded`，第一个这样的阶梯记为 `latency_knee`，阶梯继续运行。

每一档给出瓶颈判定：

| 判定 | 条件 |
|------|------|
| `client` | 派发延迟 P50 高于 1ms，或客户端 CPU 达到其 GOMAXPROCS 的 90% |
| `server` | 服务端 CPU 达到其 GOMAXPROCS 的 90% |
| `both` | 两者同时成立 |
| `host` | 两侧共享整机 CPU（未绑核），合计用满 90% |
| `client` / `server`（原因以 "probably" 开头） | 两侧都未到 90%，较忙的一侧达到 75% 以上 |
| `neither` | 两侧 CPU 都有余量：查找锁竞争或阻塞 |

排查锁竞争时，服务端以 `--mutex-profile-fraction 100 --block-profile-rate 10000` 启动，
profile 重跑会同时保存服务端的 mutex 和 block profile。这两项在每次锁竞争时都有开销，
测容量时保持关闭。

用 `go tool pprof -top` 或 `go tool pprof -http=: <file>` 对比拐点的两份 profile，
前一档的 profile 用来观察哪部分开销在增长。

## 报文大小分布

`--payload-dist` 和 `--response-dist` 以逐次抽样的大小代替固定的 `--payload`，
取值为预设名或 `quantile:size` 锚点，锚点之间按对数插值：

```bash
--payload-dist google-rpc-2023 --response-dist google-rpc-2023
--payload-dist 0:64,0.5:1024,0.99:65536,1:1048576
```

请求设置 `response_size` 时，服务端返回对应字节数，其余情况回显请求报文；
Dubbo-Java 服务端始终回显。

`google-rpc-2023` 取自《A Cloud-Scale Characterization of Remote Procedure Calls》
（Seemakhupt 等，SOSP 2023）第 2.5 节对 Google 线上 RPC 的统计：

| 分位 | 请求 | 响应 |
|------|------|------|
| 0 | 64 B | 64 B |
| 0.5 | 1530 B | 315 B |
| 0.9 | 11.8 KB | 10 KB |
| 0.99 | 196 KB | 563 KB |
| 1 | 1 MiB（截断） | 1 MiB（截断） |

论文的中位数按方法统计，尾部分位按全部 RPC 统计，预设把它们合并为一个分布，
请求和响应大小独立抽样。

## AI 流式推理

`--mode generate` 发起形似大模型推理的服务端流。客户端发送 `--payload` 字节的 prompt；
服务端等待 `--first-chunk-delay`（prefill），之后每隔 `--chunk-interval`（decode 步长）
发送一块 `--chunk-size` 字节的数据，共 `--chunks` 块。服务端从流开始按绝对时间表发块，
某一块迟到时后续块照常按原定时间发出；每块带上服务端交给 `Send` 的时间戳。
Dubbo-Go 和 gRPC 服务端都实现了该接口。

```bash
go run ./client --mode generate --concurrency 50 \
  --chunks 100 --chunk-size 64 --chunk-interval 20ms --first-chunk-delay 100ms
```

该模式使用 `--load closed`：流式场景按同时在途的流数扫描，闭环直接固定这个数。`--concurrency` 设定并发流数，`qps` 即每秒完成的流数。
每个 worker 的第一条流随机推迟一段（小于单条流时长，在调用超时和延迟的计时之外），避免所有流同步开始、同步结束；`--warmup` 应长于单条流。
`latency_ms` 统计整条流的时长，收到最后一块之前结束的流记为失败。每档结果增加 `stream` 字段：

| 字段 | 含义 |
|------|------|
| `streams`、`streams_per_sec` | 收齐全部数据块且在测量窗口内结束的流 |
| `chunks` | 这些流收到的数据块数 |
| `ttft_ms` | 首块到达时间 |
| `ttft_overhead_ms` | `ttft_ms` 减去 `--first-chunk-delay`，即框架和网络增加的时间 |
| `chunk_gap_ms` | 同一条流相邻两块的到达间隔，对照 `--chunk-interval` |
| `chunk_lag_ms` | 到达时间减去服务端发送时间戳（同一台机器的时钟） |
| `stretch` | 流时长与理想时长之比，理想时长为 `--first-chunk-delay` + (`--chunks` − 1) × `--chunk-interval` |

### 慢客户端

`slowclient` 保持流打开但停止读取，模拟卡住的消费方。它使用 gRPC 协议，两个服务端都能连接。
`--streams` 条流（分布在 `--conns` 个连接上）同时打开，读到首块后停止读取 `--hold` 时长；
流控窗口（`--window`，64 KiB）填满后，服务端的 `Send` 进入阻塞。
保持期结束后，每条流最多读取两个窗口的数据块：期间出错说明已被服务端重置，读满说明流仍然打开，随后取消该流并由新流接替。
各条流的首个保持期错开，之后的重建时间随之分散。每条流请求 `--chunks` 块、每块 `--chunk-size` 字节、间隔 `--chunk-interval`
（默认每 1ms 一块 1 KiB，足以立刻填满窗口）；`--duration` 和 `--report` 控制运行时长和汇总输出。

`scripts/run_stream.sh` 分别在有、无慢客户端时运行正常流；Dubbo-Go 再分别开启、关闭服务端的
流发送超时（`--stream-send-timeout`）：

```bash
./scripts/run_stream.sh dubbo-go   # 慢流 0 和 200 条，超时关闭和 5s
./scripts/run_stream.sh grpc       # 慢流 0 和 200 条
SLOW_STREAMS="0 50 200" SEND_TIMEOUTS="0 2s" ./scripts/run_stream.sh dubbo-go
```

每次运行写出 `data/<name>.json`，其中 `server_timeline` 按 `--timeline` 间隔记录服务端 goroutine 和 RSS
（`t` 为距 `timeline_start` 的秒数，测量窗口起点见各档的 `window_start`）；
有慢流时另写 `data/<name>.slowclient.json`（`opened`、`reset_by_server`、`held_to_end`、`stalled`）。
Dubbo-Go 服务端用 RST_STREAM 重置超时的流，gRPC 客户端在 `reset_codes` 中记为 `Internal`。
对比不同慢流数量下正常流的 `ttft_ms` 和 `chunk_gap_ms` P99，以及服务端 goroutine：
卡住的流会一直占用 handler，直到发送超时将其重置，或客户端主动放弃。

## Triple 流式写缓冲对比（`stream_ab`）

用 `stream_ab` 测量发送小消息时客户端写缓冲对吞吐量和尾延迟的影响。
每个工作协程通过 h2c 打开一条 Triple 双向流，发送 `-msgs` 条消息，关闭发送端，再读完所有响应。

在第一个终端进入 `tools/benchmark` 目录，启动 Dubbo-Go 服务端。

```bash
go run ./server/dubbo-go -port 20000 -serialization protobuf -compression none
```

在第二个终端进入同一目录，先运行探测命令。看到 `PROBE OK` 后，保持服务端不变，
只切换 `-buffering`，依次运行两组压测。

```bash
go run ./stream_ab -probe
go run ./stream_ab -buffering=false -concurrency=4 -warmup=1s -duration=5s
go run ./stream_ab -buffering=true -concurrency=4 -warmup=1s -duration=5s
```

| 参数 | 说明 | 默认值 |
|------|------|--------|
| `-addr` | Dubbo-Go 服务端地址 | `127.0.0.1:20000` |
| `-buffering` | 是否开启客户端写缓冲 | `true` |
| `-payload` | 每条消息的负载字节数 | `128` |
| `-msgs` | 每条流发送的消息数 | `128` |
| `-concurrency` | 并发工作协程数 | `50` |
| `-warmup` | 测量前的预热时长 | `10s` |
| `-duration` | 预热后的测量时长 | `60s` |
| `-timeout` | 单条流从开始到结束的超时时间 | `90s` |
| `-probe` | 只运行一条流，输出探测结果或具体错误后退出 | `false` |

先检查 `Failure`，再对比两组的 `QPS`（每秒成功完成的流数）和 `P99`
（成功流的端到端耗时的第 99 百分位数，单位为毫秒）。
`message throughput` 等于 `QPS × msgs`。例如，每秒完成 100 条流，每条流发送 128 条消息，
即每秒发送 12,800 条消息。
`payload throughput` 只统计客户端发送的负载
（`QPS × msgs × payload / 1024²`，输出标为 `MB/s`）。

## 命令行参数

| 参数 | 说明 | 默认值 |
|------|------|--------|
| `--framework` | 测试框架 | dubbo-go |
| `--payload` | 报文大小(字节) | 1024 |
| `--payload-dist` | 请求大小分布（预设或锚点） | - |
| `--response-dist` | 响应大小分布（预设或锚点） | 回显 |
| `--serialization` | 序列化协议 | protobuf |
| `--compression` | 压缩策略 | none |
| `--mode` | 调用模式 | unary |
| `--chunks` | 每条 Generate 流的块数 | 100 |
| `--chunk-size` | 每块字节数 | 64 |
| `--chunk-interval` | 块间隔 | 20ms |
| `--first-chunk-delay` | 首块前的等待时间 | 100ms |
| `--load` | 负载模型：closed / open / ramp | closed |
| `--concurrency` | 并发数（closed） | 100 |
| `--rate` | 目标 QPS（open） | 1000 |
| `--ramp` | 阶梯速率（ramp） | 1000:10000:1000 |
| `--arrival` | 到达过程：poisson / constant | poisson |
| `--max-inflight` | 开环 worker 数 | 1000 |
| `--stop-after-knee` | 确认拐点所需的后续饱和档数 | 1 |
| `--duration` | 测试时长（ramp 为每档） | 60s |
| `--warmup` | 预热时长（ramp 为每档） | 10s |
| `--timeout` | 单次调用超时 | 30s |
| `--addr` | 服务端地址 | 自动选择 |
| `--pid` | 服务端PID(用于系统监控) | 0 |
| `--server-pprof` | 服务端 pprof 地址，用于运行时指标和 profile | - |
| `--server-cpus` | 缺少 `--server-pprof` 时服务端可用的 CPU 数 | 0 |
| `--pprof` | 在该地址暴露客户端 pprof | - |
| `--timeline` | 按该间隔采样服务端 goroutine 和 RSS | 0（关闭） |
| `--profile-dir` | CPU profile 输出目录 | - |
| `--profile-seconds` | 每份 CPU profile 的时长 | 10s |
| `--output` | 结果目录 | ./data |
| `--name` | 结果文件名 | 按参数生成 |
| `--git-sha` | 被测提交 | $GITHUB_SHA |
| `--config` | 提供默认时长的 config.yaml | - |

### 参数取值范围

| 参数 | 可选值 |
|------|--------|
| `--framework` | dubbo-go / dubbo-java / grpc / grpc-server |
| `--serialization` | hessian2 / protobuf / msgpack |
| `--compression` | none / default / fastest |
| `--mode` | unary / streaming / generate |

请求始终原样发送。Triple、gRPC 和 Dubbo Java 服务端默认对原样请求原样返回响应，`--compression none` 即为同口径对比。
`default` 和 `fastest` 下，Dubbo-Go 服务端开启 `server-compress-on-accept`，对 512 B 及以上的响应做 gzip 压缩（dubbo-go 客户端始终声明接受 gzip）。

## 单独启动服务端

```bash
# Dubbo-Go 服务端（--pprof 暴露 pprof 和运行时指标）
cd server/dubbo-go
go run main.go --serialization protobuf --compression none --port 20000 --pprof 127.0.0.1:6060

# gRPC 服务端
cd server/grpc
go run main.go --port 50051 --pprof 127.0.0.1:6061

# 两个服务端都支持 --mutex-profile-fraction 和 --block-profile-rate；
# Dubbo-Go 服务端另支持 --stream-send-timeout

# Dubbo-Java 服务端
cd server/dubbo-java
mvn clean package
java -jar target/benchmark-dubbo-java.jar
```

## CI

`Benchmark` 工作流（`.github/workflows/benchmark.yml`）在 apache/dubbo-go 的 `main` 收到改动 Go 代码、`go.mod`、`go.sum`、本目录、
工作流文件本身或 `.github/actions/setup-go` 的 push 时运行；fork 仓库中只在手动触发时运行。
每个场景在两台 GitHub 托管的 `ubuntu-latest` runner 上各跑一次：unary 矩阵由 `scripts/run_matrix.sh` 执行（配置见[基准测试报告](#基准测试报告)），
AI 流式场景由 `scripts/run_stream.sh` 对 Dubbo-Go 和 gRPC-Go 执行（200 / 800 / 2000 / 4000 条并发流，再让 50 条正常流与 0、200 条慢流并行）。
`report` job 用 `go run ./tools/benchmark/report` 生成报告，表格与基准测试报告相同，每个框架占一行，另附各报文大小的[客户端与服务端开销](#客户端与服务端开销)，写入运行摘要（run summary）。
`benchmark-report` artifact 保存报告、`summary.json` 和原始结果 JSON，保留 90 天；各压测 job 的数据和日志保存在 `bench-*` artifact 中。
手动运行可在 Actions 页面触发，或执行 `gh workflow run benchmark.yml --ref main -f streaming=false`（`streaming` 默认为 true）。
同一分支的运行依次排队，GitHub 为每个分支只保留一个等待中的运行：等待期间新触发的运行会替换它。

unary 用例零成功或缺少结果文件时，所在 job 失败，报告照常汇总各 job 已上传的结果。
以下情况各自在运行上附带一条警告：部分调用或流失败、窗口被信号提前中断的用例，某个 job 缺少的用例，打开失败的慢流，以及早先运行测过而本次缺少的用例。

`ubuntu-latest` 分到的机器 CPU 型号多样，CPU 对数字的影响大于多数代码改动。
目前见到六种型号：AMD EPYC 7763、9V45、9V74，Intel Xeon Platinum 8573C、6973P-C、6975P-C。同一场景的两个 job 常常落在两种型号上。报告的处理方式如下：

- 列出每个 job 的 CPU 型号，取两个 job 的平均，标记两个 job 相差超过 15% 的数值，并在两个 job 的 CPU 型号有差异时加以说明。
- 每种 CPU 型号只与同型号的运行对比：在同一分支上最近 10 次本仓库 push 或手动触发、并上传了报告的运行中，
  取含该型号干净 job（每次调用都成功、窗口完整）的最新一次，完整的运行（两个 unary job 齐全、所有用例的调用全部成功）优先。
  每个找到对照的型号在 QPS 和 P99 旁各有一列 "Change vs <commit> on <型号>"，并有一条说明给出对照运行的 commit、日期和链接。
  配置有变化的单元格、对照运行中有失败调用的单元格略去变化值。这 10 次运行都缺少的型号，报告予以注明并略去对应的列。
  对照运行的报告格式有变化（`summary.json` 的 schema 版本更新）时，报告写明该运行及原因。
- 早先的运行列取或下载失败时，报告略去对比并给出一条 notice，报告 job 照常成功。
- 与同型号对照相比 QPS 下降或 P99 上升超过 20% 时，运行附带警告，状态仍为成功。

## 基准测试报告

以下为 2026-12-15 在 GitHub 托管的 `ubuntu-latest` runner 上测得的快照，之后以自动报告为准（见 [CI](#ci)）。

### 测试环境

- **机器**: AMD EPYC 9V74，4 vCPU，`scripts/common.sh` 将服务端和客户端各绑定到一个物理核（两个超线程）
- **框架**: Dubbo-Go / Dubbo-Java 3.2.0 / gRPC-Go，三个服务端在同一台机器上依次运行
- **Go**: 1.25
- **Java**: 17（Temurin）

### 测试配置

| 参数 | 值 |
|------|-----|
| 调用模式 | unary |
| 序列化 | protobuf |
| 压缩 | none |
| 负载 | closed |
| 报文大小 | 128B / 1KiB / 16KiB / 1MiB |
| 并发数 | 50 / 100 |
| 预热 / 测量 | 每个用例 15s / 30s |

全部调用成功。在 Intel Xeon Platinum 8573C runner 上的第二轮结果，16 KiB 及以下与本表相差在 15% 以内，1 MiB 相差可达 30%，且 Dubbo-Go 与 Dubbo-Java 的先后对调，这一档只作粗略对比。
Dubbo-Go 和 Dubbo-Java 服务端都由 Dubbo-Go Triple 客户端驱动，16 KiB 及以下瓶颈判定偏向客户端（其 CPU 接近两个线程的 80%，高于服务端），这两列衡量的是客户端与服务端的整体。gRPC 的用例偏向服务端。

### 128 bytes 报文

| 并发数 | QPS dubbo-go | QPS dubbo-java | QPS grpc | P99 ms dubbo-go | P99 ms dubbo-java | P99 ms grpc |
| --- | --- | --- | --- | --- | --- | --- |
| 50 | 15,167 | 19,989 | 59,258 | 8.34 | 5.56 | 2.30 |
| 100 | 16,095 | 19,148 | 65,417 | 12.91 | 9.43 | 3.71 |

### 1024 bytes 报文

| 并发数 | QPS dubbo-go | QPS dubbo-java | QPS grpc | P99 ms dubbo-go | P99 ms dubbo-java | P99 ms grpc |
| --- | --- | --- | --- | --- | --- | --- |
| 50 | 14,353 | 17,594 | 54,644 | 7.88 | 6.02 | 2.56 |
| 100 | 15,034 | 17,595 | 62,506 | 13.36 | 10.31 | 3.93 |

### 16384 bytes 报文

| 并发数 | QPS dubbo-go | QPS dubbo-java | QPS grpc | P99 ms dubbo-go | P99 ms dubbo-java | P99 ms grpc |
| --- | --- | --- | --- | --- | --- | --- |
| 50 | 8,621 | 10,493 | 33,147 | 11.53 | 10.86 | 3.58 |
| 100 | 8,959 | 10,883 | 35,174 | 21.27 | 18.03 | 6.29 |

### 1048576 bytes 报文

| 并发数 | QPS dubbo-go | QPS dubbo-java | QPS grpc | P99 ms dubbo-go | P99 ms dubbo-java | P99 ms grpc |
| --- | --- | --- | --- | --- | --- | --- |
| 50 | 594 | 660 | 895 | 251.90 | 164.72 | 93.74 |
| 100 | 595 | 651 | 896 | 515.17 | 423.95 | 176.23 |

### 资源占用（128B 报文，100 并发）

| 框架 | 服务端 CPU（核） | 服务端 RSS（MB） | 瓶颈判定 |
| --- | --- | --- | --- |
| dubbo-go | 1.35 | 53 | client |
| dubbo-java | 1.17 | 343 | client |
| grpc | 1.60 | 33 | server |

### AI 流式推理

同类 runner 上运行 `scripts/run_stream.sh`，Dubbo-Go 和 gRPC-Go 在同一个 job 里，取两个 job 的平均。每条流在 100ms prefill 之后每 20ms 发一块，共 100 块，每块 64 B。

| 并发流数 | 流/秒 dubbo-go / grpc | 服务端 CPU 核数 | 首块减 prefill P50 / P99 ms（dubbo-go · grpc） | 块间隔 P99 ms（dubbo-go / grpc） |
| --- | --- | --- | --- | --- |
| 200 | 96 / 96 | 0.18 / 0.19 | 0.8 / 1.5 · 0.6 / 1.3 | 21.0 / 21.0 |
| 800 | 384 / 384 | 0.59 / 0.37 | 0.9 / 3.9 · 0.5 / 1.5 | 21.6 / 21.1 |
| 2000 | 961 / 962 | 1.45 / 0.80 | 1.2 / 25.9 · 0.6 / 11.8 | 40.0 / 30.4 |
| 4000 | 1864 / 1923 | 2.00 / 1.42 | 47.7 / 182 · 1.1 / 39 | 87.2 / 52.8 |

50 条正常流与 200 条保持 20s 的慢流并行：

| | dubbo-go，0 条慢流 | dubbo-go，200 条慢流 | dubbo-go，200 条慢流，send timeout 5s | grpc，200 条慢流 |
| --- | --- | --- | --- | --- |
| 正常流首块减 prefill P99 | 1.5ms | 1.5ms | 1.6ms | 1.3ms |
| 正常流块间隔 P99 | 21.0ms | 21.0ms | 20.9ms | 21.0ms |
| 服务端 goroutine 中位数 | 67 | 271 | 121 | 268，单独运行时 62 |
| 服务端 RSS | 78 MB | 86 MB | 83 MB | 147 MB，单独运行时 62 MB |
| 被服务端重置的慢流 | | 0 / 389 | 340 / 390 | 0 / 359 |

## 输出文件

### 数据文件

测试结果保存在 `data/` 目录下，命名格式为：
```
{framework}_{payload}_{serialization}_{compression}_{concurrency | rate<N> | ramp}_{mode}.json
```
`{payload}` 为报文大小、预设名，或自定义锚点时的 `dist`。

JSON 结构（`schema_version` 1；closed 和 open 填写 `result`，ramp 填写 `steps` 和 `knee`；
没有成功调用的阶梯 `latency_ms` 为 null）：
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

某一侧改动了 Go 的默认设置时，`env.client_tuning` 与 `env.server_tuning`（`gogc`、`gomemlimit`、`pgo`）记录对应取值，见[运行时调优](#运行时调优)。

### 日志文件

日志保存在 `logs/` 目录下，包括：
- `{scenario}.log` - 客户端压测日志
- `{scenario}.server.log` - 服务端运行日志

## 运行时调优

在保持业务和框架代码保持原样的前提下，垃圾回收是 Triple Go 服务最主要的运行时可调开销。`run_matrix.sh` 和 `run_single.sh` 通过 `scripts/tuning.sh` 支持分别配置服务端与客户端参数；留空时沿用 Go 默认行为：

| 环境变量 | 作用对象 | 说明 |
|----------|----------|------|
| `SERVER_GOGC` / `CLIENT_GOGC` | Go 服务端 / 客户端 | 设置 `GOGC`（如 `200`、`400`、`off`） |
| `SERVER_GOMEMLIMIT` / `CLIENT_GOMEMLIMIT` | Go 服务端 / 客户端 | 设置 `GOMEMLIMIT`（如 `512MiB`、`2GiB`） |
| `SERVER_PGO` / `CLIENT_PGO` | Dubbo-Go 服务端 / 客户端 | 编译时传入 `go build -pgo=<绝对路径>` |

运行示例：

```bash
cd tools/benchmark
FRAMEWORKS=dubbo-go \
SERVER_GOGC=400 SERVER_GOMEMLIMIT=512MiB \
CLIENT_GOGC=400 CLIENT_GOMEMLIMIT=512MiB \
./scripts/run_matrix.sh
```

任意一侧改动默认设置时，结果 JSON 会把取值写入 `env.client_tuning` 和 `env.server_tuning`（含 `gogc`、`gomemlimit`、`pgo`；服务端环境变量在 Linux 上通过 `/proc` 读取，其他系统上只记录服务端的 PGO，客户端同时给出警告）；`report` 工具在环境摘要中列出这些设置，对比时跳过调优配置有差异的单元。

### 同机 A/B 实测结果

测试环境为 GitHub 托管 `ubuntu-latest`（4 vCPU，服务端绑核 0、客户端绑核 1，Go 1.25.0，`dubbo-go` → `dubbo-go`，unary 闭环，protobuf，关闭压缩，预热 15 s / 采样 30 s，并发 c50 与 c100）。每组实验在 2 台独立 runner 上同机交替执行：GC 扫描与单双侧对比各跑 2 轮交替（共 384 组数据），PGO 专项对比跑 4 轮交替（共 256 组数据）。表中百分比为同机基线上的 c50/c100 与双机均值；RSS 为采样窗口中位数（稳态）/ 峰值 `VmHWM`（单位 MB）。

#### GOGC 与 GOMEMLIMIT（双侧同时设置）

| 配置 | 128 B QPS / P99 | 1 KiB QPS / P99 | 16 KiB QPS / P99 | 1 MiB QPS / P99 | 单次调用 CPU 变化（128 B–16 KiB，服务端 / 客户端） | 服务端 RSS 稳态/峰值（128 B–16 KiB \| 1 MiB c100） | 客户端 RSS 稳态/峰值（128 B–16 KiB \| 1 MiB c100） |
|------|-----------------|-----------------|------------------|-----------------|----------------------------------------------------|----------------------------------------------------|----------------------------------------------------|
| `base`（默认 `GOGC=100`） | 基线 | 基线 | 基线 | 基线 | 0 / 0 µs | 51–56 / 52–60 \| 279 / 296 MB | 59–68 / 74–84 \| 661 / 739 MB |
| `GOGC=200` | +13% / -11% | +15% / -11% | +16% / -10% | +3% / -1% | -8 至 -17 / -6 至 -13 µs | 56–65 / 57–70 \| 398 / 413 MB | 68–81 / 93–106 \| 983 / 1,063 MB |
| `GOGC=400` | +21% / -18% | +22% / -15% | +24% / -16% | +5% / -3% | -12 至 -23 / -9 至 -19 µs | 66–82 / 68–89 \| 642 / 669 MB | 85–110 / 119–140 \| 1,652 / 1,762 MB |
| `GOGC=400`, `GOMEMLIMIT=512MiB` | +20% / -16% | +21% / -14% | +24% / -16% | +3% / 0% | -11 至 -23 / -8 至 -18 µs | 66–82 / 68–90 \| 521 / 533 MB | 85–109 / 120–139 \| 524 / 546 MB |
| 仅 `GOMEMLIMIT=512MiB` | +1% / -2% | 0% / +1% | 0% / +1% | -1% / +1% | 0 / 0 µs | 51–56 / 52–60 \| 275 / 291 MB | 59–68 / 74–83 \| 523 / 545 MB |
| `GOGC=off`, `GOMEMLIMIT=512MiB` | +25% / -27% | +28% / -26% | +32% / -26% | +4% / -2% | -14 至 -29 / -10 至 -23 µs | 520–522 / 521–524 \| 520 / 535 MB | 522–523 / 525–534 \| 524 / 546 MB |

#### 仅服务端 vs 仅客户端 vs 双侧（`GOGC=400`）

| 配置 | 128 B QPS / P99 | 1 KiB QPS / P99 | 16 KiB QPS / P99 | 1 MiB QPS / P99 | 服务端 CPU 变化（128 B–16 KiB） | 客户端 CPU 变化（128 B–16 KiB） |
|------|-----------------|-----------------|------------------|-----------------|---------------------------------|---------------------------------|
| `server400` | +9% / -9% | +9% / -9% | +7% / -7% | +4% / 0% | -10% 至 -19%（-7 至 -13 µs） | 约 0%（-4% 至 +7%） |
| `client400` | +8% / -9% | +12% / -13% | +6% / -7% | +1% / 0% | 约 -2%（-13% 至 +1%） | -8% 至 -17%（-6 至 -10 µs） |
| `both400` | +14% / -13% | +21% / -17% | +19% / -17% | +6% / -3% | -12% 至 -24%（-8 至 -16 µs） | -6% 至 -19%（-5 至 -13 µs） |

只调优其中一侧即可获得该进程绝大部分的 CPU 节省以及大约一半的闭环 QPS 提升；双侧同时配置时收益接近线性叠加。

#### PGO（基于 Profile 的编译优化）

在 c100 下分别采集 128 B、1 KiB、16 KiB、1 MiB 各 20 s 的 CPU profile，并通过 `go tool pprof -proto` 合并生成独立的 `server.pgo` 与 `client.pgo`。

| 对比组（双机 × 4 轮交替） | 128 B QPS / P99 | 1 KiB QPS / P99 | 16 KiB QPS / P99 | 1 MiB QPS / P99 | 单次调用 CPU 变化（128 B–16 KiB，服务端 / 客户端） | RSS |
|---------------------------|-----------------|-----------------|------------------|-----------------|----------------------------------------------------|-----|
| `pgo` 对比 `base`（`GOGC=100`） | +4% / -2% | +5% / -5% | +3% / -3% | 0% / +1% | -3 µs / -2 至 -3 µs（-3% 至 -5%） | 持平 |
| `pgo400` 对比 `both400`（`GOGC=400`） | +3% / -3% | +3% / -3% | +2% / -2% | 0% / +1% | -2 µs / -1 至 -2 µs（-2% 至 -4%） | 持平 |

在 128 B–16 KiB 报文下，PGO 带来稳定、可复现的 +2–5% QPS 提升与 -2–5% CPU 节省，且内存占用持平（对比 `base` 时 48 组配对样本中有 43 组为正；叠加 `GOGC=400` 时 48 组中有 38 组为正）；在 1 MiB 大报文下收益为 0%，因为此时 CPU 主要消耗在 `runtime.memmove` 与系统调用上。整体 CPU profile 显示约 50–60% 的耗时集中在系统调用、内存拷贝、GC 与调度器锁上，决定了 PGO 内联优化的幅度保持在个位数区间。

### 推荐配置

- **默认首选（`GOGC=400` + `GOMEMLIMIT`）**：将 `GOGC` 设为 `400`，同时把 `GOMEMLIMIT` 设为容器或进程内存上限的 80–90%。`GOMEMLIMIT` 已计入 Go 运行时管理的全部内存（堆、goroutine 栈与运行时元数据），余量留给运行时之外的内存，例如 cgo 分配、外部 mmap、计入容器的页缓存与内核缓冲区，以及软上限的瞬时超出。中小报文（≤16 KiB）下可获得 +20–24% QPS 提升与 -14–16% P99 降幅，服务端 RSS 仅增加约 15–30 MB；遇到大报文突发（1 MiB c100）时，`GOMEMLIMIT` 可将内存控制在容器配额内（客户端峰值 RSS 从 1,762 MB 压低至 546 MB）。配置时应保证 `GOMEMLIMIT` 高于峰值并发下的常驻活跃堆，避免设得过低导致高频 GC（例如 1 MiB c100 下客户端在默认 `GOGC=100` 时已占用 661 MB 稳态 RSS，将其限制在 `512MiB` 会使吞吐回落到基线附近）。活跃堆本身逼近上限时，GC 会连续运行，最多占用约 50% 的 CPU；超过这一比例后，运行时允许内存越过 `GOMEMLIMIT` 以维持程序运行，余量过小时进程可能被 OOM kill，`GOGC=off` 时风险最高。
- **保守方案（`GOGC=200` + `GOMEMLIMIT`）**：适合内存余量较紧的容器，在 ≤16 KiB 下带来 +13–16% QPS 与 -10–11% P99 收益，服务端 RSS 仅多出约 5–10 MB。
- **仅设内存护栏（默认 `GOGC=100` + `GOMEMLIMIT`）**：在内存低于上限时几乎零开销，在大报文突发时可压低峰值。
- **独占内存的高吞吐容器（`GOGC=off` + `GOMEMLIMIT`）**：在 ≤16 KiB 下取得最高吞吐（+25–32% QPS、-26–27% P99），代价是即使在小报文场景也会把 RSS 推至 `GOMEMLIMIT` 附近（约 520 MB，相对默认 51 MB 扩大约 10 倍）。该方案适合独占内存配额、活跃集可预测且在 cgroup 硬限制之下留足缓冲的容器；此时 `GOMEMLIMIT` 是触发 GC 的唯一条件。
- **单侧为 Go 的部署**：当只有服务端或客户端使用 Dubbo-Go（例如 Dubbo-Go 服务端对接 Java 或浏览器客户端）时，仅调优 Go 这一侧即可在 ≤16 KiB 下降低该进程 10–19% 的 CPU 消耗。
- **PGO 适用场景**：先调 GC 参数（收益大一个量级，构建流程保持原样）。若团队已有生产环境持续 CPU 采集流程，可将线上真实流量的 profile 归档为 `default.pgo` 以获取中小报文下额外 2–4% 的 CPU 收益；大报文为主（≥1 MiB）或缺少持续采集体系的服务可跳过 PGO。

## 性能优化

### Dubbo-Go 客户端优化

为获得最佳性能，Dubbo-Go 客户端使用了以下优化配置：

| 配置项 | 说明 |
|--------|------|
| `WithClientNoCheck()` | 跳过服务检查，减少不必要的开销 |
| `MaxCallRecvMsgSize: 16MiB` | 最大接收消息大小，支持大报文测试 |
| `MaxCallSendMsgSize: 16MiB` | 最大发送消息大小，支持大报文测试 |

### Dubbo-Go 服务端优化

服务端配置了以下优化参数：

| 配置项 | 说明 |
|--------|------|
| `WithMaxServerRecvMsgSize("16MiB")` | 最大接收消息大小 |
| `WithMaxServerSendMsgSize("16MiB")` | 最大发送消息大小 |

## 许可证

Apache License 2.0
