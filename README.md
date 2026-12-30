# Apache Dubbo-go

[![CI](https://github.com/apache/dubbo-go/workflows/CI/badge.svg)](https://github.com/apache/dubbo-go/actions)
[![go.dev reference](https://img.shields.io/badge/go.dev-reference-007d9c?logo=go&logoColor=white&style=flat-square)](https://pkg.go.dev/dubbo.apache.org/dubbo-go/v3)
![license](https://img.shields.io/badge/license-Apache--2.0-green.svg)

English | [中文](README_CN.md)

Apache Dubbo-go is the Go implementation of [Apache Dubbo](https://dubbo.apache.org/): an RPC and traffic-governance framework for production services, built around the gRPC-compatible Triple protocol.

Write Go services that call Dubbo Java and gRPC services directly, carry long-running token streams for LLM and agent workloads, and share discovery, routing, load balancing and observability with the rest of the Dubbo stack. [Pixiu](https://github.com/apache/dubbo-go-pixiu) puts them behind an API and AI gateway, and [Dubbo Admin](https://github.com/apache/dubbo-admin) manages them next to Java services in one console.

[Getting started](#getting-started) · [Performance](#performance) · [Ecosystem](#ecosystem) · [User guide](https://dubbo.apache.org/en/overview/mannual/golang-sdk/)

## Recent Updates

See [CHANGELOG.md](CHANGELOG.md) for details.

- **3.3.3** ([changelog](CHANGELOG.md#333)):
  - **Unary**: 1.7–3.2× the throughput of 3.3.2 up to 16 KiB and 13–14× at 1 MiB. Dubbo-go now matches or beats Dubbo Java from 16 KiB up, by up to 1.9×, on at most a fifth of its memory.
  - **Streaming**: 5–6× as many completed streams as 3.3.2 at 4,000 concurrent streams, within 4% of gRPC-Go, and less memory than gRPC-Go when readers stall.
  - **Operations**: Dubbo Admin manages Go services next to Dubbo Java ones, through a Java-compatible QoS server, interface-level service definitions and aligned RPC metrics.
  - **Upgrading**: response compression and RPC metrics change by default; read the changelog first.
- **[3.3.2](https://github.com/apache/dubbo-go/releases/tag/v3.3.2)**: requires Go 1.25 and removes the legacy `config` package. Applications that imported it migrate to the instance/options APIs and the configuration types under `global`; see the [3.3.2 changelog](CHANGELOG.md#332) and [dubbo-go-samples](https://github.com/apache/dubbo-go-samples).
- **3.3.1**: content-based caching for configuration hot reloading, experimental HTTP/3, Apollo, and OpenAPI generation for Triple; fixes races in service discovery under high concurrency.
- **3.3.0**: script routing, multi-destination condition routing, Triple keepalive and connection pooling, and Nacos multi-category subscriptions.

## Why Dubbo-go

- **Talks to Dubbo Java and gRPC.** Triple speaks the gRPC protocol over HTTP/2 and plain JSON over HTTP/1.1 and HTTP/2, and the Dubbo protocol with Hessian2 reaches existing Dubbo Java services. Go and Java services share registries, metadata and routing rules.
- **Up to 1.9× Dubbo Java, on a fifth of the memory.** A Dubbo-go server matches or beats Dubbo Java from 16 KiB up and reaches 70–86% of it on smaller calls. See [Performance](#performance).
- **Governance built in.** Routing, load balancing, cluster strategies, rate limiting and graceful shutdown ship with the framework, as do Prometheus and OTLP metrics and OpenTelemetry tracing.
- **Built for long-running streams.** Server, client and bidirectional streams propagate cancellation, and the client batches small writes. An optional send timeout resets a stream whose reader stalls and frees its goroutine.

## Performance

Dubbo-go matches or beats Dubbo Java from 16 KiB up on about a fifth of its memory, outruns gRPC-Go at 1 MiB, and keeps pace with gRPC-Go on thousands of concurrent streams while using less memory when readers stall.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="./doc/imgs/performance-unary-dark.png">
  <img alt="Unary throughput and server memory of Dubbo-go, Dubbo Java and gRPC-Go" src="./doc/imgs/performance-unary.png">
</picture>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="./doc/imgs/performance-streaming-dark.png">
  <img alt="Streaming throughput and slow-reader cost of Dubbo-go and gRPC-Go" src="./doc/imgs/performance-streaming.png">
</picture>

Measured with [tools/benchmark](./tools/benchmark/README.md) on GitHub-hosted runners. [TUNING.md](./tools/benchmark/TUNING.md) covers the Go runtime settings that push these numbers further.

## Getting started

Dubbo-go requires Go 1.25 or later.

```shell
go get dubbo.apache.org/dubbo-go/v3@latest
```

Define a service in Protobuf, generate its code with [protoc-gen-go-triple](./tools/protoc-gen-go-triple/README.md), then implement and serve it:

```go
import (
	"context"

	_ "dubbo.apache.org/dubbo-go/v3/imports"
	"dubbo.apache.org/dubbo-go/v3/protocol"
	"dubbo.apache.org/dubbo-go/v3/server"
	"github.com/dubbogo/gost/log/logger"

	"example.com/greet"
)

type GreetTripleServer struct{}

func (srv *GreetTripleServer) Greet(ctx context.Context, req *greet.GreetRequest) (*greet.GreetResponse, error) {
	return &greet.GreetResponse{Greeting: req.Name}, nil
}

func main() {
	srv, err := server.NewServer(
		server.WithServerProtocol(
			protocol.WithPort(20000),
			protocol.WithTriple(),
		),
	)
	if err != nil {
		panic(err)
	}
	if err := greet.RegisterGreetServiceHandler(srv, &GreetTripleServer{}); err != nil {
		panic(err)
	}
	if err := srv.Serve(); err != nil {
		logger.Error(err)
	}
}
```

The blank import of `dubbo.apache.org/dubbo-go/v3/imports` registers the built-in extensions. Leave it out and the server or client panics at startup. The gRPC protocol (`protocol/grpc`) and the affinity router (`cluster/router/affinity`) need their own blank import.

Call the service with cURL:

```shell
curl \
    --header "Content-Type: application/json" \
    --data '{"name": "Dubbo"}' \
    http://localhost:20000/greet.GreetService/Greet
```

Or with a Dubbo-go client:

```go
import (
	"context"

	_ "dubbo.apache.org/dubbo-go/v3/imports"
	"dubbo.apache.org/dubbo-go/v3/client"
	"github.com/dubbogo/gost/log/logger"

	"example.com/greet"
)

func main() {
	cli, err := client.NewClient(
		client.WithClientURL("127.0.0.1:20000"),
	)
	if err != nil {
		panic(err)
	}
	svc, err := greet.NewGreetService(cli)
	if err != nil {
		panic(err)
	}
	resp, err := svc.Greet(context.Background(), &greet.GreetRequest{Name: "hello world"})
	if err != nil {
		logger.Error(err)
		return
	}
	logger.Infof("Greet response: %s", resp.Greeting)
}
```

The [helloworld sample](https://github.com/apache/dubbo-go-samples/tree/main/helloworld) is the complete, runnable version. [dubbo-go-samples](https://github.com/apache/dubbo-go-samples) covers the other features.

## Features

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="./doc/imgs/arc-dark.png">
  <img alt="Dubbo-go capabilities" src="./doc/imgs/arc.png">
</picture>

- **Protocols**: Triple (gRPC-compatible, over HTTP/2, with experimental HTTP/3), Dubbo, gRPC, JSON-RPC and REST.
- **Service discovery**: Nacos, ZooKeeper, etcd and Polaris, with interface-level and application-level discovery.
- **Load balancing**: random, round robin, least active, consistent hashing, interleaved weighted round robin, alias method, P2C and adaptive.
- **Cluster strategies**: failover, failfast, failsafe, failback, forking, broadcast, available and zone-aware.
- **Routing**: condition, tag, script, affinity and Polaris routers.
- **Traffic control**: TPS and execute limits, adaptive service limiting, Sentinel and graceful shutdown.
- **Configuration**: YAML files, Go options, and dynamic configuration from Nacos, ZooKeeper or Apollo.
- **Observability**: Prometheus and OTLP metrics, OpenTelemetry tracing, and QoS commands compatible with Dubbo Java.

## Tools

| Tool | Purpose |
| --- | --- |
| [dubbogo-cli](./tools/dubbogo-cli/README.md) | Scaffold demos and applications, install companion tools, inspect metadata and debug services. |
| [protoc-gen-go-triple](./tools/protoc-gen-go-triple/README.md) | Generate Triple bindings from Protobuf service definitions. |
| [protoc-gen-triple-openapi](./tools/protoc-gen-triple-openapi/README.md) | Generate OpenAPI v3 documents from Triple Protobuf services. |
| [imports-formatter](./tools/imports-formatter/README.md) | Group Go import blocks the way dubbo-go does. |
| [dubbo-go-schema](./tools/dubbo-go-schema/README.md) | JSON Schema completion and validation for dubbo-go YAML configuration. |
| [benchmark](./tools/benchmark/README.md) | Benchmark Dubbo-go against Dubbo Java and gRPC-Go. |

## Ecosystem

This repository stays focused on the RPC and governance runtime; the gateway, the console and optional extensions live alongside it. Pixiu is built on Dubbo-go, and Dubbo Admin uses Dubbo-go to call services.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="./doc/imgs/ecosystem-dark.png">
  <img alt="Dubbo-go and its companion projects" src="./doc/imgs/ecosystem.png">
</picture>

| Repository | Role |
| --- | --- |
| [dubbo-go-pixiu](https://github.com/apache/dubbo-go-pixiu) | API and AI gateway. It turns HTTP requests into Dubbo or Triple calls, serves MCP tools, proxies LLM traffic and runs as a Kubernetes Ingress controller. Examples live in [dubbo-go-pixiu-samples](https://github.com/apache/dubbo-go-pixiu-samples). |
| [dubbo-admin](https://github.com/apache/dubbo-admin) | One console for Go and Java services: instances and metadata from Nacos or ZooKeeper, condition and tag routing rules, debug calls through generic invocation or server reflection, and metrics from the QoS `/metrics` command. |
| [dubbo-go-extensions](https://github.com/apache/dubbo-go-extensions) | Optional extensions kept out of the core module, such as the Hystrix circuit-breaker filter. Import one and register it as its README describes. |
| [dubbo-go-samples](https://github.com/apache/dubbo-go-samples) | Runnable examples for Triple, streaming, Go–Java interoperability, Dubbo Admin, observability and traffic governance. |

Dubbo-go builds on [dubbo-go-hessian2](https://github.com/apache/dubbo-go-hessian2) (Hessian 2.0 serialization compatible with Dubbo Java), [dubbo-getty](https://github.com/apache/dubbo-getty) (the network library under the Dubbo protocol) and [gost](https://github.com/dubbogo/gost) (shared Go utilities).

## Documentation

- [Dubbo-go user guide](https://dubbo.apache.org/en/overview/mannual/golang-sdk/)
- [Interoperability with Dubbo Java](https://dubbo.apache.org/en/overview/mannual/golang-sdk/tutorial/interoperability/dubbo-java/)
- [Serialization extensions](./serialization/README.md)
- [CHANGELOG](./CHANGELOG.md)

## Community

- Report bugs and request features in [GitHub Issues](https://github.com/apache/dubbo-go/issues).
- Join the [mailing lists](https://dubbo.apache.org/en/community/).
- Read [CONTRIBUTING](./CONTRIBUTING.md) before you open a pull request.

Join the DingTalk or WeChat group:

![invite.png](./doc/imgs/invite.png)

## Users

If you use Dubbo-go, add your company to the [user list](https://github.com/apache/dubbo-go/issues/2).

<table>
  <tr>
    <td align="center"><img width="160" src="./doc/imgs/usecase-beike.png"></td>
    <td align="center"><img width="160" src="./doc/imgs/usecase-gaode.png"></td>
    <td align="center"><img width="160" src="./doc/imgs/usecase-eht.png"></td>
    <td align="center"><img width="160" src="./doc/imgs/usecase-mosn.png"></td>
    <td align="center"><img width="160" src="./doc/imgs/usecase-pdd.png"></td>
  </tr>
  <tr>
    <td align="center"><img width="160" src="./doc/imgs/usecase-jd.png"></td>
    <td align="center"><img width="160" src="./doc/imgs/usecase-kaikele.png"></td>
    <td align="center"><img width="160" src="./doc/imgs/usecase-sohu.png"></td>
    <td align="center"><img width="160" src="./doc/imgs/usecase-zto.png"></td>
    <td align="center"><img width="160" src="./doc/imgs/usecase-tianyi.png"></td>
  </tr>
  <tr>
    <td align="center"><img width="160" src="./doc/imgs/usecase-mgtv.png"></td>
    <td align="center"><img width="160" src="./doc/imgs/usecase-vivo.png"></td>
    <td align="center"><img width="160" src="./doc/imgs/usecase-tuya.png"></td>
    <td align="center"><img width="160" src="./doc/imgs/usecase-xiecheng.png"></td>
    <td align="center"><img width="160" src="./doc/imgs/usecase-autohome.png"></td>
  </tr>
  <tr>
    <td align="center"><img width="160" src="./doc/imgs/usecase-mi.png"></td>
    <td align="center"><img width="160" src="./doc/imgs/usecase-zonghengwenxue.png"></td>
    <td align="center"><img width="160" src="./doc/imgs/usecase-tiger-brokers.png"></td>
    <td align="center"><img width="160" src="./doc/imgs/usecase-zhanzhang.png"></td>
    <td align="center"><img width="160" src="./doc/imgs/usecase-genshuixue.png"></td>
  </tr>
</table>

## License

Apache Dubbo-go is licensed under the [Apache License, Version 2.0](./LICENSE).
