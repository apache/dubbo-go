# RPC metrics

Dubbo-go records every RPC call on the provider and on the consumer: how many
calls ran, how many failed and why, how long they took, and how many are in
flight. Metric names and failure categories follow Dubbo Java.

## Enable

```yaml
dubbo:
  metrics:
    enable: true     # serve /metrics on port 9090
```

```go
ins, err := dubbo.NewInstance(
	dubbo.WithMetrics(
		metrics.WithEnabled(),
		metrics.WithHistogramEnabled(), // optional
	),
)
```

| Key under `dubbo.metrics` | Default | Meaning |
| --- | --- | --- |
| `enable` | `false` | Record metrics and serve them |
| `port`, `path` | `9090`, `/metrics` | Prometheus endpoint |
| `prometheus.exporter.enabled` | `true` | Serve the Prometheus endpoint |
| `prometheus.pushgateway.*` | disabled | Push to a Pushgateway (`base-url`, `job` = `default_dubbo_job`, `push-interval`, ...) |
| `otlp.enabled`, `otlp.endpoint`, `otlp.protocol` | `false`, empty, `http` | Export over OTLP (`http` or `grpc`) |
| `otlp.insecure`, `otlp.export-interval` | `false`, `30` | OTLP without TLS; export period in seconds |
| `aggregation.enabled` | `true` | Sliding-window metrics: QPS, quantiles, `*_aggregate` |
| `aggregation.bucket-num`, `aggregation.time-window-seconds` | `10`, `120` | Size of the sliding window |
| `histogram.enabled` | `false` | Latency histograms |
| `histogram.buckets` | `[0.1, 0.3, 0.5, 1, 3, 5, 10]` | Histogram buckets, in seconds |

## Metrics

Each name exists for `{side}` = `provider` and `consumer`.

| Metric | Type | Meaning |
| --- | --- | --- |
| `dubbo_{side}_requests_total` | Counter | Calls, one per attempt |
| `dubbo_{side}_requests_succeed_total` | Counter | Successful calls |
| `dubbo_{side}_requests_failed_total` | Counter | Failed calls; the category counters below sum to it |
| `dubbo_{side}_requests_timeout_total` | Counter | Failed: timeout |
| `dubbo_{side}_requests_limit_total` | Counter | Failed: rejected by a limit |
| `dubbo_{side}_requests_failed_service_unavailable_total` | Counter | Failed: no service, method or invoker |
| `dubbo_{side}_requests_business_failed_total` | Counter | Failed: error from the service implementation |
| `dubbo_{side}_requests_failed_network_total` | Counter | Failed: confirmed transport error |
| `dubbo_{side}_requests_failed_codec_total` | Counter | Failed: serialization error |
| `dubbo_{side}_requests_unknown_failed_total` | Counter | Failed: anything else |
| `dubbo_consumer_retries_total` | Counter | Retried attempts of the failover cluster; with failover, `requests_total - retries_total` is the number of calls |
| `dubbo_{side}_requests_processing_total` | Gauge | Calls in flight |
| `dubbo_{side}_rt_milliseconds_{sum,last,min,max,avg}` | Gauge | Latency since start |
| `dubbo_{side}_rt_milliseconds_histogram_seconds` | Histogram | Latency in seconds; needs `histogram.enabled` |
| `dubbo_{side}_qps_total` | Gauge | Calls per second over the window |
| `dubbo_{side}_rt_milliseconds_p{50,90,95,99}` | Gauge | Latency quantiles over the window |
| `dubbo_{side}_rt_{avg,min,max}_milliseconds_aggregate` | Gauge | Latency over the window |
| `dubbo_{side}_requests_total_aggregate`, `dubbo_{side}_requests_*_total_aggregate` | Gauge | Each `requests_*` counter above, over the window |

The last four rows need `aggregation.enabled`. They are computed per instance
and refreshed when Prometheus scrapes. Quantiles cannot be averaged across
instances: use the histogram, or the counters with `rate()`, for
cross-instance views.

A few names differ from the
[Dubbo standard metrics](https://cn.dubbo.apache.org/zh-cn/overview/reference/metrics/standard_metrics/)
and stay as they are for compatibility:

| Dubbo Java | Dubbo-go |
| --- | --- |
| `requests_succeed_aggregate` | `requests_succeed_total_aggregate` |
| `dubbo_consumer_requests_timeout_failed_aggregate` | `dubbo_consumer_requests_timeout_total_aggregate` |
| `requests_processing` | `requests_processing_total` (Dubbo Java exports both) |

## Labels

Every series carries these labels.

| Label | Value |
| --- | --- |
| `application_name`, `application_version` | The local application, also on the consumer |
| `hostname`, `ip` | The local host |
| `interface` | Service interface, e.g. `org.apache.dubbo.UserService` |
| `method` | Method name (see below) |
| `group`, `version` | Service group and version, empty when unset |
| `protocol` | Protocol of the service URL: `dubbo`, `tri`, ... |

On the provider, the method name comes from the request, so it is bounded:

- An exported method keeps its name. `$echo` keeps its name.
- A generic call is labeled with the method it invokes when the service
  exports it, and with `$invoke` (or `$invokeAsync`) otherwise.
- Any other method name is labeled `unknown`.

There is no `side` label: provider and consumer metrics have different names.
There is no error label: each failure category has its own counter. Request
IDs, addresses and error messages are never labels.

The series count of one metric is about
`instances x interfaces x methods x groups x versions x protocols`. The two
real risks are generic calls on the consumer, whose method names come from
input, and groups or versions generated at runtime. Avoid both, or drop the
labels with Prometheus `metric_relabel_configs`. Series are created on first
use, so success-only traffic creates no failure series.

## Failure categories

Every failed call increments `requests_failed_total` and exactly one category.

| Category | Counter | Dubbo Java code | Typical causes |
| --- | --- | --- | --- |
| timeout | `requests_timeout_total` | `TIMEOUT_EXCEPTION`, `TIMEOUT_TERMINATE` | Triple `DeadlineExceeded`, expired context deadline, Getty read timeout, Dubbo `CLIENT_TIMEOUT` / `SERVER_TIMEOUT` |
| limit | `requests_limit_total` | `LIMIT_EXCEEDED_EXCEPTION` | Triple `ResourceExhausted`, provider `tps` and `execute` rejections, Sentinel default fallback |
| service_unavailable | `requests_failed_service_unavailable_total` | `FORBIDDEN_EXCEPTION`, `NO_INVOKER_AVAILABLE_AFTER_FILTER`, `METHOD_NOT_FOUND` | Triple `Unavailable` / `PermissionDenied`, destroyed invoker, closed Triple client (`base.ErrClientClosed`), service or method not found, Dubbo `SERVICE_NOT_FOUND` |
| business | `requests_business_failed_total` | `BIZ_EXCEPTION` | Triple `BizError`, error returned by the service, Dubbo exception payload with status `OK` |
| network | `requests_failed_network_total` | `NETWORK_EXCEPTION` | `net.OpError` on a Getty write or a Triple HTTP request, missing Getty session, closed Getty client, Dubbo `SERVICE_ERROR` / `SERVER_THREADPOOL_EXHAUSTED_ERROR` |
| codec | `requests_failed_codec_total` | `SERIALIZATION_EXCEPTION` | Local serialization error, Dubbo `SERIALIZATION_ERROR` / `BAD_REQUEST` / `BAD_RESPONSE` |
| unknown | `requests_unknown_failed_total` | `UNKNOWN_EXCEPTION` | Anything else, e.g. a provider panic, a canceled context, Dubbo `SERVER_ERROR` / `CLIENT_ERROR` |

The category is decided in this order:

1. Triple `DeadlineExceeded`, `ResourceExhausted`, `PermissionDenied` and
   `BizError` codes.
2. A network or codec error marked where it happened. It wins over the timeout
   that often follows it.
3. A category declared by the code that created the error.
4. Triple `Unavailable`, as service_unavailable.

Conflicting evidence, error text alone, or a plain `Internal` /
`InvalidArgument` code count as unknown.

### Declaring a category

Filters and extensions can declare a category with `common/rpcerror`. Neither
way changes the error message or breaks `errors.Is` / `errors.As`.

- On the error: `rpcerror.WithKind(err, kind)`, or a sentinel built with
  `rpcerror.NewKindError`.
- On the call, when the error must reach the caller untouched:
  `rpcerror.RecordKind(ctx, kind)`, or `rpcerror.RecordKindFor(ctx, invocation, kind)`
  on the consumer.

### Where the two sides disagree

- A Dubbo-go provider answers a missing method or a panic with status `OK`
  and an exception payload. The consumer cannot tell it from an application
  error and counts business; the provider counts it precisely.
- A Triple consumer sees a provider's `tps` or `execute` rejection as
  service_unavailable. A Dubbo protocol consumer sees an `execute` rejection
  as network (status `SERVICE_ERROR`) and a `tps` rejection as business, as
  Dubbo Java sends them.
- A Dubbo protocol consumer counts `BAD_REQUEST` / `BAD_RESPONSE` as codec,
  `SERVICE_NOT_FOUND` as service_unavailable and `SERVER_ERROR` /
  `CLIENT_ERROR` as unknown. Dubbo Java counts all of them as network.

### What is counted

- The metrics filter only sees failures of filters it wraps. On the provider
  it runs first, after the OpenTelemetry server filter, so `tps`, `execute`,
  `sentinel-provider` and adaptive service rejections are counted (adaptive
  service rejections as unknown). On the consumer, reference filters such as
  `sentinel-consumer` run inside it unless listed before `default`.
- Failures before an invoker is selected, such as "no provider available",
  are not counted. Dubbo Java counts them as service_unavailable.
- Errors in provider request decoding and response encoding happen outside
  the filter and are not counted.
- The health check (`grpc.health.v1.Health`) and server reflection are not
  application RPCs. The provider skips metrics, tracing and limits for them. A
  consumer that calls them still records them.

## Streaming and callback calls

A Triple streaming call is recorded when the stream ends: it reaches its end,
a send or receive fails, the consumer closes the receive side, or the context
ends. RT is the stream's duration and the category comes from its final
status. `requests_processing_total` counts the stream while it is open. A
stream that is never closed and whose context never ends is never recorded.

An async callback call is recorded when its response arrives. If the context
ends or the request timeout passes first, only `requests_processing_total` is
released; no result, category or latency is recorded, and a late response does
not change the metrics.

Streaming spans also carry `dubbo.stream.request_messages`,
`dubbo.stream.response_messages` and `dubbo.stream.time_to_first_response`
(see `common/constant/otel.go`).

## Queries

Replace `provider` with `consumer` for the caller's view.

```promql
# QPS per service
sum by (application_name, interface) (rate(dubbo_provider_requests_total[1m]))

# Error rate
sum by (interface) (rate(dubbo_provider_requests_failed_total[5m]))
  / sum by (interface) (rate(dubbo_provider_requests_total[5m]))

# Timeout rate on the consumer
sum by (interface) (rate(dubbo_consumer_requests_timeout_total[5m]))
  / sum by (interface) (rate(dubbo_consumer_requests_total[5m]))

# P99 latency across instances, with histograms enabled (seconds)
histogram_quantile(0.99,
  sum by (le, interface, method) (rate(dubbo_provider_rt_milliseconds_histogram_seconds_bucket[5m])))

# P99 latency without histograms: take the worst instance
max by (interface, method) (dubbo_provider_rt_milliseconds_p99)

# Mean latency across instances
sum by (interface) (rate(dubbo_provider_rt_milliseconds_sum[5m]))
  / sum by (interface) (rate(dubbo_provider_requests_total[5m]))
```


## Upgrading from 3.3.2

- Every series has a new `protocol` label. Selectors and `sum by (...)` keep
  working. Queries and recording rules that list the full label set need it.
  A service exported over both `dubbo` and `tri` now has one series per
  protocol.
- Failures that used to count as unknown now count in their category: Dubbo
  timeouts and expired contexts as timeout, Dubbo business exceptions as
  business, destroyed invokers, closed Triple clients and missing services or
  methods as service_unavailable, missing Getty sessions and closed Getty clients and Dubbo `SERVICE_ERROR` /
  `SERVER_THREADPOOL_EXHAUSTED_ERROR` as network, Dubbo `SERIALIZATION_ERROR` /
  `BAD_REQUEST` / `BAD_RESPONSE` as codec, consumer Sentinel fallbacks as
  limit. `requests_failed_total` is unchanged.
- A Dubbo provider call to a method the service does not export is labeled
  `method="unknown"` instead of the requested name.
- On the consumer, `application_name` and `application_version` hold the
  local application, as on the provider. They used to hold the remote one.
- The provider no longer records health check and reflection calls.
- A consumer streaming call is recorded when the stream ends, not when it
  opens.
- `aggregation.bucket-num` and `aggregation.time-window-seconds` take effect;
  they used to be ignored.
- New metrics: `requests_failed_network_total`, `requests_failed_codec_total`
  and their `_aggregate` gauges, `dubbo_consumer_retries_total`, opt-in
  histograms and OTLP export.
- No metric is renamed or removed.

## Tests

```sh
go test ./common/rpcerror ./filter/metrics ./metrics/...
go test -tags=rpc_failure_integration ./metrics/rpc/integration
```

The integration tests drive a real `DubboInvoker`, Getty client, Hessian codec
and Prometheus registry against a controlled peer. They sit behind a build tag
because Getty has known races on connection teardown.
