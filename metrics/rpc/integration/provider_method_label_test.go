/*
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements.  See the NOTICE file distributed with
 * this work for additional information regarding copyright ownership.
 * The ASF licenses this file to You under the Apache License, Version 2.0
 * (the "License"); you may not use this file except in compliance with
 * the License.  You may obtain a copy of the License at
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
	"strconv"
	"testing"
)

import (
	prom "github.com/prometheus/client_golang/prometheus"

	dto "github.com/prometheus/client_model/go"

	"github.com/stretchr/testify/assert"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/rpcerror"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
)

// TestProviderUnknownMethodHasBoundedLabel reproduces issue #3947: a Dubbo
// provider must not create one metric series per requested method name. A call
// to a method the service does not export is counted as service_unavailable
// under the fixed method label "unknown".
func TestProviderUnknownMethodHasBoundedLabel(t *testing.T) {
	reg, mf := initializeMetrics(t)
	url := common.NewURLWithOptions(
		common.WithProtocol("dubbo"),
		common.WithPath("fixture.Service"),
		common.WithParamsValue(constant.ApplicationKey, integrationApplication),
		common.WithParamsValue(constant.InterfaceKey, "fixture.Service"),
		common.WithParamsValue(constant.GroupKey, "fixture"),
		common.WithParamsValue(constant.VersionKey, "1"),
		common.WithParamsValue(constant.RegistryRoleKey, strconv.Itoa(common.PROVIDER)),
		common.WithMethods([]string{"Greet"}),
	)
	leaf := &functionInvoker{
		BaseInvoker: base.NewBaseInvoker(url),
		call: func(_ context.Context, inv base.Invocation) result.Result {
			if inv.MethodName() == "Greet" {
				return &result.RPCResult{Rest: "hello"}
			}
			return &result.RPCResult{Err: rpcerror.WithKind(
				errors.New("cannot find method"), rpcerror.KindServiceUnavailable)}
		},
	}

	for _, method := range []string{"Greet", "NoSuchMethod0", "NoSuchMethod1", "NoSuchMethod2"} {
		assert.NotNil(t, mf.Invoke(context.Background(), leaf,
			invocation.NewRPCInvocation(method, nil, nil)))
	}

	await(t, func() bool {
		return providerMethodMetricValue(t, reg, "requests_total", "unknown") == 3
	})
	assert.InDelta(t, float64(1), providerMethodMetricValue(t, reg, "requests_total", "Greet"), 0)
	assert.InDelta(t, float64(3),
		providerMethodMetricValue(t, reg, "requests_failed_service_unavailable_total", "unknown"), 0)
	assert.Equal(t, map[string]struct{}{"Greet": {}, "unknown": {}},
		providerMethodLabels(t, reg, "requests_total"),
		"the provider must keep one series per exported method and one for unknown names")
}

func providerMethodMetricValue(t *testing.T, reg *prom.Registry, suffix, method string) float64 {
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
			labels := metricLabels(m)
			if labels["method"] != method || labels["application_name"] != integrationApplication {
				continue
			}
			value += m.GetCounter().GetValue()
		}
	}
	return value
}

func providerMethodLabels(t *testing.T, reg *prom.Registry, suffix string) map[string]struct{} {
	t.Helper()
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	seen := make(map[string]struct{})
	for _, family := range families {
		if family.GetName() != "dubbo_provider_"+suffix {
			continue
		}
		for _, m := range family.Metric {
			labels := metricLabels(m)
			if labels["application_name"] != integrationApplication {
				continue
			}
			seen[labels["method"]] = struct{}{}
		}
	}
	return seen
}

func metricLabels(m *dto.Metric) map[string]string {
	labels := make(map[string]string, len(m.Label))
	for _, pair := range m.Label {
		labels[pair.GetName()] = pair.GetValue()
	}
	return labels
}
