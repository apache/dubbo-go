// Licensed to the Apache Software Foundation (ASF) under one or more
// contributor license agreements. See the NOTICE file distributed with
// this work for additional information regarding copyright ownership.
// The ASF licenses this file to You under the Apache License, Version 2.0
// (the "License"); you may not use this file except in compliance with
// the License. You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package server

import (
	"context"
	"net/url"
	"testing"
)

import (
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/cluster/loadbalance/random"
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/global"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
)

type rollingWeightService struct{}

func (*rollingWeightService) SayHello(context.Context, string) (string, error) { return "", nil }
func (*rollingWeightService) Reference() string                                { return "com.example.WeightService" }

func TestRollingUpgradeOldWeightZero(t *testing.T) {
	const name = "com.example.WeightService"
	provider := global.DefaultProviderConfig()
	service := global.DefaultServiceConfig()
	service.Interface = name
	provider.Services[name] = service
	srv, err := NewServer(SetServerProvider(provider))
	require.NoError(t, err)
	handler := &rollingWeightService{}
	require.NoError(t, srv.RegisterService(handler))

	newParams := srv.GetServiceOptions(common.GetReference(handler)).getUrlMap()
	oldParams := url.Values{}
	for key, values := range newParams {
		oldParams[key] = append([]string(nil), values...)
	}
	oldParams.Set(constant.WeightKey, "0")
	oldInvoker := base.NewBaseInvoker(common.NewURLWithOptions(common.WithParams(oldParams)))
	newInvoker := base.NewBaseInvoker(common.NewURLWithOptions(common.WithParams(newParams)))
	inv := invocation.NewRPCInvocation("SayHello", nil, nil)

	oldSelections := 0
	lb := random.NewRandomLoadBalance()
	for range 200 {
		if lb.Select([]base.Invoker{oldInvoker, newInvoker}, inv) == oldInvoker {
			oldSelections++
		}
	}
	require.NotZero(t, oldSelections, "old providers must receive traffic during a rolling upgrade")
}

func TestServiceWeightRatioTwoProviders(t *testing.T) {
	const name = "com.example.WeightService"
	provider := global.DefaultProviderConfig()
	service := global.DefaultServiceConfig()
	service.Interface = name
	service.Weight = 300
	provider.Services[name] = service
	srv, err := NewServer(SetServerProvider(provider))
	require.NoError(t, err)
	handler := &rollingWeightService{}
	require.NoError(t, srv.RegisterService(handler))
	newParams := srv.GetServiceOptions(common.GetReference(handler)).getUrlMap()
	oldParams := url.Values{}
	for key, values := range newParams {
		oldParams[key] = append([]string(nil), values...)
	}
	oldParams.Set(constant.WeightKey, "100")
	oldInvoker := base.NewBaseInvoker(common.NewURLWithOptions(common.WithParams(oldParams)))
	newInvoker := base.NewBaseInvoker(common.NewURLWithOptions(common.WithParams(newParams)))
	inv := invocation.NewRPCInvocation("SayHello", nil, nil)
	lb := random.NewRandomLoadBalance()
	newSelections := 0
	for range 1000 {
		if lb.Select([]base.Invoker{oldInvoker, newInvoker}, inv) == newInvoker {
			newSelections++
		}
	}
	require.Greater(t, newSelections, 650)
	require.Less(t, newSelections, 850)
}
