# 泛化调用结果与 Java 异常

本改动对应 Issue #3742 中“展示 typed result 与 Java GenericException”的 SDK 支持。复用现有 `GenericService.InvokeWithType` 和 generalizer，补充公共错误类型及 provider 异常保留。

## 公共错误入口

| 类型 | 用途 |
| --- | --- |
| generic.GenericException | hessian.GenericException 的类型别名，保留 Java ExceptionClass 与 ExceptionMessage |
| *generic.ResultDecodingError | 标识结果 realization 失败，保存目标 Go reflect.Type 和原始 Err |

GenericException 与 Hessian 原类型身份一致，无需复制或转换异常结构。实际 codec 返回指针；应用自行返回值形式时，errors.As 需另外使用值类型目标。

ResultDecodingError 由 `InvokeWithType` 和 consumer 响应过滤器共用的 `realizeResult` 返回。错误文字保持原格式，Unwrap 保留原始 generalizer 错误链。它不涵盖所有 transport 序列化错误、reply 参数校验或赋值错误。

## 调用方使用

保留 SDK 返回的错误链后，可按类型提取异常信息：

```go
var business *generic.GenericException
var decoding *generic.ResultDecodingError
switch {
case errors.As(err, &business):
    // 展示 business.ExceptionClass 和 business.ExceptionMessage。
case errors.As(err, &decoding):
    // 结果解码失败，目标 Go 类型为 decoding.TargetType。
case errors.Is(err, context.DeadlineExceeded):
    // 超时；其他 transport timeout 需依据其公开错误类型判断。
default:
    // 继续使用既有错误处理。
}
```

目标 Go 类型与 provider metadata 的 Java 返回类型是不同信息。成功结果由现有 InvokeWithType 写入 reply；本次不新增结果解码器或主动类型选择接口。

## Provider 行为

`genericServiceFilter.OnResponse` 遇到已有 RPC 错误时，直接返回原响应，避免后续 mode 选择或结果 generalization 失败覆盖业务异常。成功响应继续使用原处理逻辑。

## 验证

```sh
go test -race ./filter/generic/... ./protocol/dubbo/hessian2
git diff --check
```

上述检查通过。新增回归覆盖：

- 公共 alias 可被 errors.As 识别，保留异常 class、中文 message 和对象身份。
- 结果解码错误保留目标类型及原始错误链，与业务异常、超时区分。
- 实际 Dubbo/Hessian codec 对异常指针和值编码后再解码，异常信息保持一致。
- provider 在 true、gson、bean、protobuf-json 及非法 mode 下已有错误时，保留原错误。

codec 测试在进程内执行；真实 Java/Go provider 到 Admin UI 的端到端验收及完整跨语言矩阵尚未完成。

## Admin 对接状态

Admin 侧展示 SDK 已返回结果的种类、metadata 声明的返回类型，以及结构化异常字段；收缩后的实现不动态构建 Go 目标类型，也不额外调用 InvokeWithType。

当前 Admin 固定的旧 SDK 尚未包含本次公共入口，使用其实际 codec 对应的 `protocol/dubbo/hessian2.GenericException` 兼容 alias。升级到包含本改动的 SDK 后，应同步迁移到 `filter/generic.GenericException`；主动 typed realization 的结果解码错误可使用本次新增的 ResultDecodingError 识别。
