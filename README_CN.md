# Apache Dubbo-go

[![CI](https://github.com/apache/dubbo-go/workflows/CI/badge.svg)](https://github.com/apache/dubbo-go/actions)
[![go.dev reference](https://img.shields.io/badge/go.dev-reference-007d9c?logo=go&logoColor=white&style=flat-square)](https://pkg.go.dev/dubbo.apache.org/dubbo-go/v3)
![license](https://img.shields.io/badge/license-Apache--2.0-green.svg)

[English](README.md) | 中文

Apache Dubbo-go 是 [Apache Dubbo](https://cn.dubbo.apache.org/) 的 Go 语言实现，一个面向生产服务的 RPC 与流量治理框架，以兼容 gRPC 的 Triple 协议为核心。

用 Dubbo-go 编写的 Go 服务可以直接调用 Dubbo Java 与 gRPC 服务，承载大模型与 Agent 场景的长时 token 流，并与 Dubbo 体系共用服务发现、路由、负载均衡与可观测能力。[Pixiu](https://github.com/apache/dubbo-go-pixiu) 作为 API 与 AI 网关把这些服务暴露出去，[Dubbo Admin](https://github.com/apache/dubbo-admin) 在同一个控制台里把它们与 Java 服务一起管理。

[快速开始](#快速开始) · [性能](#性能) · [生态](#生态) · [用户文档](https://cn.dubbo.apache.org/zh-cn/overview/mannual/golang-sdk/)

## 为什么选择 Dubbo-go

- **与 Dubbo Java、gRPC 互通。** Triple 在 HTTP/2 上承载 gRPC 协议，也在 HTTP/1.1 与 HTTP/2 上承载普通 JSON 请求；Dubbo 协议配合 Hessian2 直连存量 Dubbo Java 服务。Go 与 Java 服务共用注册中心、元数据与路由规则。
- **最高达 Dubbo Java 的 1.9 倍，内存约五分之一。** 3.3.3 服务端在 16 KiB 及以上追平或超过 Dubbo Java，更小的调用达到它的 70%–86%，详见[性能](#性能)。
- **治理能力内置。** 路由、负载均衡、集群策略、限流与优雅停机随框架提供，Prometheus 与 OTLP 指标、OpenTelemetry 链路追踪同样内置。
- **为长时流式调用而生。** 服务端流、客户端流与双向流都会传播取消，客户端会合并小块写入。可选的发送超时会重置读端停滞的流并回收其 goroutine。

## 性能

3.3.3 的一元吞吐在 16 KiB 及以下是 3.3.2 的 1.7–3.2 倍，1 MiB 下是 13–14 倍；2,000 条并发流下完成的流数是 3.3.2 的 2.6–3 倍。

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="./doc/imgs/performance-unary-dark.png">
  <img alt="Dubbo-go 3.3.3、3.3.2、Dubbo Java 与 gRPC-Go 的一元吞吐与服务端内存" src="./doc/imgs/performance-unary.png">
</picture>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="./doc/imgs/performance-streaming-dark.png">
  <img alt="Dubbo-go 3.3.3、3.3.2 与 gRPC-Go 的流式吞吐与慢读端开销" src="./doc/imgs/performance-streaming.png">
</picture>

数据由 [tools/benchmark](./tools/benchmark/README_CN.md) 在 GitHub 托管的 runner 上测得，每个场景各用两台 runner，服务端绑定 4 个 vCPU 中的 2 个，客户端绑定另外 2 个。一元场景中各版本在同一台机器上交替运行。3.3.3 的数据取自发版前的发布代码。

- **对比 3.3.2**：1 MiB、100 并发下，3.3.2 已跑满 CPU，p99 超过 3 秒。
- **对比 Dubbo Java 3.2.0**（默认 JVM 参数，使用同一个 Dubbo-go 客户端）：128 B 与 1 KiB 为 70%–86%，此时客户端先跑满；16 KiB 为 98%–108%；1 MiB 为 161%–191%。16 KiB 及以下，Dubbo-go 服务端 RSS 峰值为 52–59 MiB，Java 为 292–509 MiB。
- **对比 gRPC-Go**（使用自己的客户端）：gRPC-Go 在 1 MiB 以下快 2.6–3 倍，内存也更少，客户端与服务端每次调用的 CPU 开销都更低。1 MiB 下 Dubbo-go 快 1.2–1.3 倍。
- **AI 流式**：每条流持续约 2 秒，因此 2,000 条并发流每秒最多完成约 960 条。3.3.3 与 gRPC-Go 都达到这个上限；3.3.2 每秒完成 321–367 条，p99 为 12–13 秒。4,000 条并发流下，3.3.3 用满 2 个 vCPU 完成 1,846–1,912 条，gRPC-Go 完成 1,917 条且 CPU 仍有余量，3.3.2 完成 296–353 条并出现失败。
- **慢读端**（50 条正常流之外叠加 200 条停止读取的流）：3.3.3 服务端内存保持在 83–85 MiB，gRPC-Go 为 142–147 MiB。关闭发送超时时两者都持有约 270 个 goroutine；设置 5 秒发送超时后，3.3.3 降到约 120 个。

[TUNING_CN.md](./tools/benchmark/TUNING_CN.md) 介绍了能进一步提升这些数字的 Go 运行时参数。

## 快速开始

Dubbo-go 需要 Go 1.25 或更高版本。

```shell
go get dubbo.apache.org/dubbo-go/v3@latest
```

用 Protobuf 定义服务，用 [protoc-gen-go-triple](./tools/protoc-gen-go-triple/README_CN.md) 生成代码，然后实现并启动服务：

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

`dubbo.apache.org/dubbo-go/v3/imports` 的空导入负责注册内置扩展。去掉它，服务端和客户端启动时都会 panic。gRPC 协议（`protocol/grpc`）与亲和路由（`cluster/router/affinity`）需要各自单独空导入。

用 cURL 调用：

```shell
curl \
    --header "Content-Type: application/json" \
    --data '{"name": "Dubbo"}' \
    http://localhost:20000/greet.GreetService/Greet
```

或者用 Dubbo-go 客户端调用：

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

完整可运行的代码见 [helloworld 示例](https://github.com/apache/dubbo-go-samples/tree/main/helloworld)，其他功能的示例见 [dubbo-go-samples](https://github.com/apache/dubbo-go-samples)。

## 功能

- **协议**：Triple（兼容 gRPC，基于 HTTP/2，HTTP/3 为实验特性）、Dubbo、gRPC、JSON-RPC、REST。
- **服务发现**：Nacos、ZooKeeper、etcd、Polaris，支持接口级与应用级服务发现。
- **负载均衡**：随机、轮询、最少活跃、一致性哈希、交错加权轮询、别名采样、P2C、自适应。
- **集群策略**：failover、failfast、failsafe、failback、forking、broadcast、available、zone-aware。
- **路由**：条件路由、标签路由、脚本路由、亲和路由、Polaris 路由。
- **流量控制**：TPS 与 execute 限流、自适应限流、Sentinel、优雅停机。
- **配置**：YAML 文件、Go 选项（options），以及来自 Nacos、ZooKeeper、Apollo 的动态配置。
- **可观测性**：Prometheus 与 OTLP 指标、OpenTelemetry 链路追踪、与 Dubbo Java 兼容的 QoS 命令。

## 工具

| 工具 | 用途 |
| --- | --- |
| [dubbogo-cli](./tools/dubbogo-cli/README_CN.md) | 生成 demo 与应用脚手架、安装配套工具、查看元数据、调试服务。 |
| [protoc-gen-go-triple](./tools/protoc-gen-go-triple/README_CN.md) | 从 Protobuf 服务定义生成 Triple 代码。 |
| [protoc-gen-triple-openapi](./tools/protoc-gen-triple-openapi/README_CN.md) | 从 Triple Protobuf 服务生成 OpenAPI v3 文档。 |
| [imports-formatter](./tools/imports-formatter/README_CN.md) | 按 dubbo-go 的分组规则整理 Go import 块。 |
| [dubbo-go-schema](./tools/dubbo-go-schema/README_CN.md) | 为 dubbo-go YAML 配置提供 JSON Schema 补全与校验。 |
| [benchmark](./tools/benchmark/README_CN.md) | 对比 Dubbo-go、Dubbo Java 与 gRPC-Go 的性能。 |

## 生态

本仓库专注 RPC 与治理运行时，网关、控制台与可选扩展由配套仓库承担。Pixiu 基于 Dubbo-go 构建，Dubbo Admin 通过 Dubbo-go 调用服务。

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="./doc/imgs/ecosystem-dark.png">
  <img alt="Dubbo-go 与配套项目" src="./doc/imgs/ecosystem.png">
</picture>

| 仓库 | 定位 |
| --- | --- |
| [dubbo-go-pixiu](https://github.com/apache/dubbo-go-pixiu) | API 与 AI 网关。把 HTTP 请求转为 Dubbo 或 Triple 调用，对外提供 MCP 工具，代理大模型流量，也可作为 Kubernetes Ingress Controller 运行。示例见 [dubbo-go-pixiu-samples](https://github.com/apache/dubbo-go-pixiu-samples)。 |
| [dubbo-admin](https://github.com/apache/dubbo-admin) | 在一个控制台里管理 Go 与 Java 服务：从 Nacos 或 ZooKeeper 读取实例与元数据，下发条件路由和标签路由规则，通过泛化调用或服务端反射在线调试，并经 QoS `/metrics` 命令采集指标。 |
| [dubbo-go-extensions](https://github.com/apache/dubbo-go-extensions) | 核心模块之外维护的可选扩展，例如 Hystrix 熔断 filter，按各扩展 README 的说明导入并注册即可启用。 |
| [dubbo-go-samples](https://github.com/apache/dubbo-go-samples) | 可运行的示例，覆盖 Triple、流式调用、Go 与 Java 互通、Dubbo Admin、可观测与流量治理。 |

Dubbo-go 构建在 [dubbo-go-hessian2](https://github.com/apache/dubbo-go-hessian2)（与 Dubbo Java 兼容的 Hessian 2.0 序列化）、[dubbo-getty](https://github.com/apache/dubbo-getty)（Dubbo 协议使用的网络库）与 [gost](https://github.com/dubbogo/gost)（公共 Go 工具库）之上。

## 近期更新

详细变更见 [CHANGELOG.md](CHANGELOG.md)。

- **[3.3.2](https://github.com/apache/dubbo-go/releases/tag/v3.3.2)**：要求 Go 1.25，移除旧版 `config` 包。直接导入该包的应用需迁移到实例/选项 API 与 `global` 下的配置类型，见 [3.3.2 更新日志](CHANGELOG.md#332)与 [dubbo-go-samples](https://github.com/apache/dubbo-go-samples)。
- **3.3.1**：配置热加载改用基于内容的缓存；新增实验性 HTTP/3、Apollo 集成与 Triple 的 OpenAPI 生成；修复高并发下服务发现的竞态。
- **3.3.0**：引入脚本路由、多目标条件路由、Triple keepalive 与连接池、Nacos 多类别订阅。

## 文档

- [Dubbo-go 用户文档](https://cn.dubbo.apache.org/zh-cn/overview/mannual/golang-sdk/)
- [与 Dubbo Java 互通](https://cn.dubbo.apache.org/zh-cn/overview/mannual/golang-sdk/tutorial/interoperability/dubbo-java/)
- [序列化扩展](./serialization/README.md)
- [CHANGELOG](./CHANGELOG.md)

## 社区

- 问题与需求提交到 [GitHub Issues](https://github.com/apache/dubbo-go/issues)。
- 订阅[邮件列表](https://cn.dubbo.apache.org/zh-cn/contact/)。
- 提交 PR 前请阅读 [CONTRIBUTING](./CONTRIBUTING.md)。

加入钉钉或微信群：

![invite.png](./doc/imgs/invite.png)

## 用户

如果你在使用 Dubbo-go，欢迎把公司加到[用户列表](https://github.com/apache/dubbo-go/issues/2)。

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

## 许可证

Apache Dubbo-go 基于 [Apache License 2.0](./LICENSE) 发布。
