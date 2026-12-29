# Tuning the Go Runtime for Triple Services

English | [中文](TUNING_CN.md)

Garbage collection is the largest runtime cost of a Dubbo-go Triple service that
you can tune without touching code. `GOGC` trades memory for fewer GC cycles.
`GOMEMLIMIT` is a soft limit on all memory the Go runtime manages (heap, goroutine
stacks and runtime metadata), so a higher `GOGC` stays safe under load spikes. PGO
lets the compiler optimize the hot paths of a profile; its gain is much smaller.

## Recommendations

- **Start with `GOGC=400` and `GOMEMLIMIT`.** Set `GOMEMLIMIT` to about 80–90% of
  the container memory limit. The headroom covers memory outside the Go runtime,
  such as cgo allocations, page cache charged to the container, and overshoot of
  the soft limit. Keep the limit well above the live heap at peak concurrency:
  below it, GC runs back to back and throughput falls back to the default. Near the
  limit GC may take up to about half of the CPU, after which the runtime lets memory
  grow past the limit, so too little headroom risks an OOM kill.
- **Memory-tight containers: `GOGC=200` and `GOMEMLIMIT`.** About two thirds of the
  gain of `GOGC=400` for a few MB more RSS.
- **`GOMEMLIMIT` alone** costs nothing measurable while memory stays below the limit,
  and trims peaks of large payloads. Use it as a safety rail.
- **`GOGC=off` and `GOMEMLIMIT`** gives the highest throughput, but the heap then
  grows to the limit even at small payloads, and the limit is the only GC trigger.
  Use it only when the container owns its memory and the limit leaves generous
  room below the cgroup limit.
- **Tune the Dubbo-go side you run.** When only the server or only the client is
  Dubbo-go, tuning that side alone cuts its CPU per call by 8–19% at 128 B–16 KiB.
- **Add PGO last**, and only with profiles from production traffic. It adds 3–5%
  QPS at 128 B–16 KiB (2–3% on top of `GOGC=400`) and nothing at 1 MiB, where memory copies and syscalls
  dominate.

## Measured Effect

Dubbo-go client against Dubbo-go server, unary, protobuf, closed loop at
concurrency 50 and 100, on GitHub-hosted 4 vCPU runners with Go 1.25. Each
configuration alternated with the default on the same runner. Changes are against
`GOGC=100` without a limit.

| Both sides | QPS, 128 B–16 KiB | P99, 128 B–16 KiB | QPS, 1 MiB | Server RSS, 128 B–16 KiB |
|------------|-------------------|-------------------|------------|--------------------------|
| `GOGC=200` | +13% to +16% | −10% to −11% | +3% | +5 to +10 MB |
| `GOGC=400`, `GOMEMLIMIT=512MiB` | +20% to +24% | −14% to −16% | +3% | +15 to +30 MB |
| `GOMEMLIMIT=512MiB` | 0% to +1% | −2% to +1% | −1% | none |
| `GOGC=off`, `GOMEMLIMIT=512MiB` | +25% to +32% | −26% to −27% | +4% | about 520 MB, pinned at the limit |
| PGO | +3% to +5% | −2% to −5% | 0% | none |

At 1 MiB and concurrency 100, `GOGC=400` without a limit raised the client's peak RSS
to 1,762 MB; with `GOMEMLIMIT=512MiB` it stayed at 546 MB. Tuning one side alone
gave about half of the QPS gain of tuning both.

## Measuring with This Suite

`run_matrix.sh` and `run_single.sh` read these variables (`scripts/tuning.sh`).
Unset variables keep the Go defaults.

| Variable | Applies to | Effect |
|----------|------------|--------|
| `SERVER_GOGC`, `CLIENT_GOGC` | Go servers, client | Sets `GOGC`, e.g. `200`, `400`, `off` |
| `SERVER_GOMEMLIMIT`, `CLIENT_GOMEMLIMIT` | Go servers, client | Sets `GOMEMLIMIT`, e.g. `512MiB` |
| `SERVER_PGO`, `CLIENT_PGO` | Dubbo-go server, client | Builds with `go build -pgo=<profile>` |

```bash
FRAMEWORKS=dubbo-go \
SERVER_GOGC=400 SERVER_GOMEMLIMIT=512MiB \
CLIENT_GOGC=400 CLIENT_GOMEMLIMIT=512MiB \
./scripts/run_matrix.sh
```

Each result records non-default settings in `env.client_tuning` and
`env.server_tuning`. The server's environment is read from `/proc`, so outside Linux
only its PGO profile is recorded. The report does not compare cells measured with
different settings.

To build a PGO profile, capture CPU profiles of the server and the client under
load (`--profile-dir`, or the `--pprof` endpoints), and merge them per side with
`go tool pprof -proto a.pprof b.pprof > server.pgo`.
