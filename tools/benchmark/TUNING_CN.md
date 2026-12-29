# Triple 服务的 Go 运行时调优

[English](TUNING.md) | 中文

Dubbo-go Triple 服务在代码之外能调整的运行时开销里，垃圾回收占比最大。`GOGC` 用内存换更少的 GC 次数；`GOMEMLIMIT` 是 Go 运行时所管理的全部内存（堆、goroutine 栈与运行时元数据）的软上限，让较高的 `GOGC` 在负载突增时也安全。PGO 让编译器按 profile 优化热点路径，收益小得多。

## 建议

- **先用 `GOGC=400` 加 `GOMEMLIMIT`。** `GOMEMLIMIT` 设为容器内存上限的 80%–90% 左右，余量留给 Go 运行时之外的内存，例如 cgo 分配、计入容器的 page cache，以及软上限的超出部分。上限要明显高于峰值并发时的存活堆；低于存活堆时 GC 会连续运行，吞吐回落到默认水平。接近上限时 GC 最多会占用约一半 CPU，之后运行时允许内存超出上限，余量过小有被 OOM kill 的风险。
- **内存紧张的容器：`GOGC=200` 加 `GOMEMLIMIT`。** 拿到 `GOGC=400` 约三分之二的收益，RSS 只多几 MB。
- **只设 `GOMEMLIMIT`**：内存低于上限时几乎零开销，还能压住大消息的内存峰值，适合作为兜底。
- **`GOGC=off` 加 `GOMEMLIMIT`** 吞吐最高，但小消息下堆也会涨到上限，且上限成为唯一的 GC 触发条件。只在容器独占内存、上限离 cgroup 硬限制留有充足余量时使用。
- **只调自己运行的那一侧。** 只有服务端或只有客户端是 Dubbo-go 时，单调这一侧，在 128 B–16 KiB 下每次调用的 CPU 就能降 8%–19%。
- **最后再加 PGO**，且只用生产流量采集的 profile。在 128 B–16 KiB 下 QPS 提升 3%–5%（在 `GOGC=400` 之上再提升 2%–3%）；到 1 MiB 时内存拷贝和系统调用占主导，收益为零。

## 实测效果

Dubbo-go 客户端压 Dubbo-go 服务端，unary、protobuf、闭环并发 50 与 100，GitHub 托管的 4 vCPU runner，Go 1.25。每种配置都在同一台 runner 上与默认配置交替运行。变化均相对默认配置：`GOGC=100`，内存上限留空。

| 两侧配置 | QPS，128 B–16 KiB | P99，128 B–16 KiB | QPS，1 MiB | 服务端 RSS，128 B–16 KiB |
|----------|-------------------|-------------------|------------|--------------------------|
| `GOGC=200` | +13% 至 +16% | −10% 至 −11% | +3% | +5 至 +10 MB |
| `GOGC=400`、`GOMEMLIMIT=512MiB` | +20% 至 +24% | −14% 至 −16% | +3% | +15 至 +30 MB |
| `GOMEMLIMIT=512MiB` | 0% 至 +1% | −2% 至 +1% | −1% | 持平 |
| `GOGC=off`、`GOMEMLIMIT=512MiB` | +25% 至 +32% | −26% 至 −27% | +4% | 约 520 MB，贴住上限 |
| PGO | +3% 至 +5% | −2% 至 −5% | 0% | 持平 |

1 MiB、并发 100 时，只设 `GOGC=400` 会让客户端峰值 RSS 涨到 1,762 MB；加上 `GOMEMLIMIT=512MiB` 后为 546 MB。只调一侧，QPS 收益约为两侧都调的一半。

## 用本套件测量

`run_matrix.sh` 与 `run_single.sh` 读取以下变量（定义在 `scripts/tuning.sh`），留空时保持 Go 默认值。

| 变量 | 作用对象 | 效果 |
|------|----------|------|
| `SERVER_GOGC`、`CLIENT_GOGC` | Go 服务端、客户端 | 设置 `GOGC`，如 `200`、`400`、`off` |
| `SERVER_GOMEMLIMIT`、`CLIENT_GOMEMLIMIT` | Go 服务端、客户端 | 设置 `GOMEMLIMIT`，如 `512MiB` |
| `SERVER_PGO`、`CLIENT_PGO` | Dubbo-go 服务端、客户端 | 用 `go build -pgo=<profile>` 编译 |

```bash
FRAMEWORKS=dubbo-go \
SERVER_GOGC=400 SERVER_GOMEMLIMIT=512MiB \
CLIENT_GOGC=400 CLIENT_GOMEMLIMIT=512MiB \
./scripts/run_matrix.sh
```

改过默认值的参数记录在每个结果的 `env.client_tuning` 与 `env.server_tuning` 中。服务端的环境变量从 `/proc` 读取，Linux 以外只记录其 PGO profile。参数有差异的结果，报告里会跳过对比。

生成 PGO profile：在负载下采集服务端和客户端的 CPU profile（`--profile-dir` 或 `--pprof` 接口），再按侧合并，例如 `go tool pprof -proto a.pprof b.pprof > server.pgo`。
