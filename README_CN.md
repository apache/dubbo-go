# Apache Dubbo-go

[![CI](https://github.com/apache/dubbo-go/workflows/CI/badge.svg)](https://github.com/apache/dubbo-go/actions)
[![go.dev reference](https://img.shields.io/badge/go.dev-reference-007d9c?logo=go&logoColor=white&style=flat-square)](https://pkg.go.dev/dubbo.apache.org/dubbo-go/v3)
![license](https://img.shields.io/badge/license-Apache--2.0-green.svg)

[English](README.md) | 中文

Apache Dubbo-go 是 [Apache Dubbo](https://cn.dubbo.apache.org/) 的 Go 语言实现，一个 RPC 与微服务框架。它与 Dubbo Java 及其他语言的 Dubbo 实现互通，提供服务发现、负载均衡、路由与流量控制。

## 近期更新

详细变更见 [CHANGELOG.md](CHANGELOG.md)。

- **[3.3.2](https://github.com/apache/dubbo-go/releases/tag/v3.3.2)**：要求 Go 1.25，移除旧版 `config` 包。直接导入该包的应用需迁移到实例/选项 API 与 `global` 下的配置类型，见 [3.3.2 更新日志](CHANGELOG.md#332)与 [dubbo-go-samples](https://github.com/apache/dubbo-go-samples)。
- **3.3.1**：配置热加载改用基于内容的缓存；新增实验性 HTTP/3、Apollo 集成与 Triple 的 OpenAPI 生成；修复高并发下服务发现的竞态。
- **3.3.0**：引入脚本路由、多目标条件路由、Triple keepalive 与连接池、Nacos 多类别订阅。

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

![dubbo-go-architecture](./doc/imgs/arc.png)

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

- [dubbo-go-samples](https://github.com/apache/dubbo-go-samples)：可运行的示例。
- [dubbo-go-pixiu](https://github.com/apache/dubbo-go-pixiu)：Dubbo 与 gRPC 流量的网关与代理。
- [dubbo-go-extensions](https://github.com/apache/dubbo-go-extensions)：在本仓库之外维护的扩展。
- [dubbo-admin](https://github.com/apache/dubbo-admin)：Dubbo 控制台。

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
