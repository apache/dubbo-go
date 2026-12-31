# Dubbo-go End-to-End (E2E) Test Suite

This directory hosts the in-repo E2E test suite for `dubbo-go` as a standalone Go module (`replace dubbo.apache.org/dubbo-go/v3 => ../..`).

## Layout

- `proto/`: Shared `dubbo.e2e.v1.EchoService` IDL and generated Go/Triple stubs.
- `fixture/triple-node/`: Unified programmable Triple provider binary compiled once in `TestMain`.
- `fixture/legacy-node/`: Lightweight provider fixture for legacy protocols (Dubbo2 / Hessian2).
- `harness/`: Multi-process lifecycle manager, ephemeral port allocator, readiness probes, header-based fault injection, in-process Mock OTLP receiver, and middleware isolation helpers.
- `core/`: Tier 1 zero-Docker, zero-Java E2E suites (`//go:build e2e`).
- `infra/`: Tier 2 middleware E2E suites partitioned by build tags (`e2e_zk`, `e2e_nacos`, `e2e_etcd`, `e2e_o11y`).
- `docker/`: Profile-based `docker-compose.yml` so each Tier 2 job starts only the single service it requires.

## Running Locally

### Tier 1: Core E2E (zero Docker, zero Java)

```bash
make test-e2e-core
```

### Tier 2: Infra E2E (per-middleware profile)

```bash
# Example: ZooKeeper
docker compose -f tests/e2e/docker/docker-compose.yml --profile zk up -d --wait
make test-e2e-zk
docker compose -f tests/e2e/docker/docker-compose.yml --profile zk down -v
```

Replace `zk` with `nacos`, `etcd`, or `o11y` for the other Tier 2 suites.

## Regenerating Protobuf & Triple Stubs

If you update `proto/e2e.proto`, regenerate `proto/e2e.pb.go` and `proto/e2e.triple.go` using `protoc` with `protoc-gen-go` and `protoc-gen-go-triple`:

```bash
protoc --go_out=. --go_opt=paths=source_relative \
  --go-triple_out=. --go-triple_opt=paths=source_relative \
  tests/e2e/proto/e2e.proto
```
