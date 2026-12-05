/*
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements. See the NOTICE file distributed with
 * this work for additional information regarding copyright ownership.
 * The ASF licenses this file to You under the Apache License, Version 2.0
 * (the "License"); you may not use this file except in compliance with
 * the License. You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package integration_test

import (
	"context"
	"errors"
	"sync"
	"testing"
)

import (
	prom "github.com/prometheus/client_golang/prometheus"

	dto "github.com/prometheus/client_model/go"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/filter"
	_ "dubbo.apache.org/dubbo-go/v3/filter/echo"
	_ "dubbo.apache.org/dubbo-go/v3/filter/exec_limit"
	_ "dubbo.apache.org/dubbo-go/v3/filter/generic"
	_ "dubbo.apache.org/dubbo-go/v3/filter/token"
	_ "dubbo.apache.org/dubbo-go/v3/filter/tps"
	_ "dubbo.apache.org/dubbo-go/v3/filter/tps/strategy"
	"dubbo.apache.org/dubbo-go/v3/global"
	"dubbo.apache.org/dubbo-go/v3/protocol"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
	tri "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol"
	_ "dubbo.apache.org/dubbo-go/v3/proxy/proxy_factory"
	"dubbo.apache.org/dubbo-go/v3/server"
)

const providerLimitCaptureProtoName = "provider-limit-capture"

var (
	providerLimitCaptureOnce sync.Once
	providerLimitCapture     = &captureExportProtocol{
		invokers: make(map[string]base.Invoker),
	}
)

type captureExportProtocol struct {
	mu       sync.Mutex
	invokers map[string]base.Invoker
}

func (p *captureExportProtocol) Export(invoker base.Invoker) base.Exporter {
	key := invoker.GetURL().ServiceKey()
	p.mu.Lock()
	p.invokers[key] = invoker
	p.mu.Unlock()
	return base.NewBaseExporter(key, invoker, &sync.Map{})
}

func (p *captureExportProtocol) Refer(*common.URL) base.Invoker { return nil }

func (p *captureExportProtocol) Destroy() {}

func (p *captureExportProtocol) take(serviceKey string) base.Invoker {
	p.mu.Lock()
	defer p.mu.Unlock()
	invoker := p.invokers[serviceKey]
	delete(p.invokers, serviceKey)
	return invoker
}

type ProviderLimitFixtureService struct{}

func (*ProviderLimitFixtureService) TPSDefault(context.Context) (string, error)  { return "ok", nil }
func (*ProviderLimitFixtureService) TPSCustom(context.Context) (string, error)   { return "ok", nil }
func (*ProviderLimitFixtureService) ExecDefault(context.Context) (string, error) { return "ok", nil }
func (*ProviderLimitFixtureService) ExecCustom(context.Context) (string, error)  { return "ok", nil }

type plainErrRejectedHandler struct {
	err error
}

func (h *plainErrRejectedHandler) RejectedExecution(_ *common.URL, _ base.Invocation) result.Result {
	return &result.RPCResult{Err: h.err}
}

func matchesProviderFixtureLabels(t *testing.T, m *dto.Metric, version, method string) bool {
	t.Helper()
	labels := make(map[string]string)
	for _, label := range m.Label {
		labels[label.GetName()] = label.GetValue()
	}
	if labels["method"] != method || labels["application_name"] != integrationApplication || labels["version"] != version {
		return false
	}
	if labels["interface"] != "fixture.Service" || labels["group"] != "fixture" || labels["protocol"] != providerLimitCaptureProtoName || labels["ip"] == "" {
		t.Fatalf("incorrect exported labels: %v", labels)
	}
	if len(labels) != 9 {
		t.Fatalf("unexpected new label dimensions: %v", labels)
	}
	return true
}

func providerMetricValue(t *testing.T, reg *prom.Registry, suffix, version, method string) float64 {
	t.Helper()
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	var value float64
	for _, family := range families {
		if family.GetName() != "dubbo_provider_"+suffix {
			continue
		}
		for _, m := range family.Metric {
			if matchesProviderFixtureLabels(t, m, version, method) {
				value += checkedMetricValue(t, family, m, suffix)
			}
		}
	}
	return value
}

func assertProviderMetrics(t *testing.T, reg *prom.Registry, version, method string, want map[string]float64) {
	t.Helper()
	for suffix, expected := range want {
		if got := providerMetricValue(t, reg, suffix, version, method); got != expected {
			t.Errorf("%s (%s): got %v want %v", suffix, method, got, expected)
		}
	}
}

func TestProviderLimitRejectionMetrics(t *testing.T) {
	reg, _ := initializeMetrics(t)

	providerLimitCaptureOnce.Do(func() {
		extension.SetProtocol(providerLimitCaptureProtoName, func() base.Protocol {
			return providerLimitCapture
		})
	})

	exportProviderChain := func(t *testing.T, version string, opts ...server.ServiceOption) base.Invoker {
		t.Helper()
		enabled := true
		noSignal := false
		srv, err := server.NewServer(
			server.WithServerProtocol(
				protocol.WithProtocol(providerLimitCaptureProtoName),
				protocol.WithPort(20880),
			),
			server.SetServerApplication(&global.ApplicationConfig{Name: integrationApplication}),
			server.SetServerMetrics(&global.MetricsConfig{Enable: &enabled}),
			server.SetServerShutdown(&global.ShutdownConfig{InternalSignal: &noSignal}),
		)
		require.NoError(t, err)

		serviceOpts := append([]server.ServiceOption{
			server.WithInterface("fixture.Service"),
			server.WithGroup("fixture"),
			server.WithVersion(version),
			server.WithNotRegister(),
		}, opts...)
		require.NoError(t, srv.Register(&ProviderLimitFixtureService{}, nil, serviceOpts...))

		svcOpts := srv.GetServiceOptionsByInterfaceName("fixture.Service")
		require.NotNil(t, svcOpts)
		require.NoError(t, svcOpts.Export())

		serviceKey := common.ServiceKey("fixture.Service", "fixture", version)
		t.Cleanup(func() {
			svcOpts.Unexport()
			_ = common.ServiceMap.UnRegister("fixture.Service", providerLimitCaptureProtoName, serviceKey)
		})

		urls := svcOpts.GetExportedUrls()
		require.Len(t, urls, 1)
		require.NotEmpty(t, urls[0].GetParam(constant.ServiceFilterKey, ""))

		chain := providerLimitCapture.take(serviceKey)
		require.NotNil(t, chain)
		return chain
	}

	withTpsLimitInterval := func(interval string) server.ServiceOption {
		return func(opts *server.ServiceOptions) {
			opts.Service.TpsLimitInterval = interval
		}
	}

	t.Run("tps rejection with default handler", func(t *testing.T) {
		version := integrationApplication + "-tps-default"
		chain := exportProviderChain(t, version,
			server.WithTpsLimiter(constant.DefaultKey),
			server.WithTpsLimitRate(1),
			withTpsLimitInterval("60000"),
		)

		first := chain.Invoke(context.Background(), invocation.NewRPCInvocation("TPSDefault", nil, nil))
		require.NoError(t, first.Error())
		for range 2 {
			rejected := chain.Invoke(context.Background(), invocation.NewRPCInvocation("TPSDefault", nil, nil))
			require.Error(t, rejected.Error())
			assert.Equal(t, tri.CodeUnavailable, tri.CodeOf(rejected.Error()))
		}

		assertProviderMetrics(t, reg, version, "TPSDefault", map[string]float64{
			"requests_total":                            3,
			"requests_succeed_total":                    1,
			"requests_failed_total":                     2,
			"requests_limit_total":                      2,
			"requests_failed_service_unavailable_total": 0,
			"requests_processing_total":                 0,
		})
	})

	t.Run("tps rejection with custom handler", func(t *testing.T) {
		plainErr := errors.New("custom tps rejection")
		extension.SetRejectedExecutionHandler("provider-limit-metrics-tps-custom", func() filter.RejectedExecutionHandler {
			return &plainErrRejectedHandler{err: plainErr}
		})
		version := integrationApplication + "-tps-custom"
		chain := exportProviderChain(t, version,
			server.WithTpsLimiter(constant.DefaultKey),
			server.WithTpsLimitRate(1),
			withTpsLimitInterval("60000"),
			server.WithTpsLimitRejectedHandler("provider-limit-metrics-tps-custom"),
		)

		first := chain.Invoke(context.Background(), invocation.NewRPCInvocation("TPSCustom", nil, nil))
		require.NoError(t, first.Error())
		rejected := chain.Invoke(context.Background(), invocation.NewRPCInvocation("TPSCustom", nil, nil))
		require.Same(t, plainErr, rejected.Error())

		assertProviderMetrics(t, reg, version, "TPSCustom", map[string]float64{
			"requests_total":                2,
			"requests_succeed_total":        1,
			"requests_failed_total":         1,
			"requests_limit_total":          1,
			"requests_unknown_failed_total": 0,
		})
	})

	t.Run("execute rejection with default handler", func(t *testing.T) {
		version := integrationApplication + "-exec-default"
		chain := exportProviderChain(t, version,
			server.WithExecuteLimit("0"),
		)

		rejected := chain.Invoke(context.Background(), invocation.NewRPCInvocation("ExecDefault", nil, nil))
		require.Error(t, rejected.Error())
		assert.Equal(t, tri.CodeUnavailable, tri.CodeOf(rejected.Error()))

		assertProviderMetrics(t, reg, version, "ExecDefault", map[string]float64{
			"requests_total":                            1,
			"requests_succeed_total":                    0,
			"requests_failed_total":                     1,
			"requests_limit_total":                      1,
			"requests_failed_service_unavailable_total": 0,
		})
	})

	t.Run("execute rejection with custom handler", func(t *testing.T) {
		plainErr := errors.New("custom execute rejection")
		extension.SetRejectedExecutionHandler("provider-limit-metrics-exec-custom", func() filter.RejectedExecutionHandler {
			return &plainErrRejectedHandler{err: plainErr}
		})
		version := integrationApplication + "-exec-custom"
		chain := exportProviderChain(t, version,
			server.WithExecuteLimit("0"),
			server.WithExecuteLimitRejectedHandler("provider-limit-metrics-exec-custom"),
		)

		rejected := chain.Invoke(context.Background(), invocation.NewRPCInvocation("ExecCustom", nil, nil))
		require.Same(t, plainErr, rejected.Error())

		assertProviderMetrics(t, reg, version, "ExecCustom", map[string]float64{
			"requests_total":                1,
			"requests_succeed_total":        0,
			"requests_failed_total":         1,
			"requests_limit_total":          1,
			"requests_unknown_failed_total": 0,
		})
	})
}
