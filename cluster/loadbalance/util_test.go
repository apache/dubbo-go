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

package loadbalance_test

import (
	"strconv"
	"testing"
	"time"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/cluster/loadbalance"
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/metadata/info"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
	"dubbo.apache.org/dubbo-go/v3/registry"
)

func newWarmupProviderURL(t *testing.T, exportedAt time.Time) *common.URL {
	t.Helper()
	providerURL, err := common.NewURL(
		"tri://10.0.0.5:20000/greet.GreetService?interface=greet.GreetService&methods=SayHello&warmup=600",
		common.WithParamsValue(constant.TimestampKey, strconv.FormatInt(exportedAt.Unix(), 10)),
	)
	require.NoError(t, err)
	return providerURL
}

func warmupWeightAt(t *testing.T, providerURL *common.URL, now time.Time) int64 {
	t.Helper()
	consumerURL, err := common.NewURL(
		"tri://127.0.0.1:0/greet.GreetService?interface=greet.GreetService",
		common.WithParamsValue(constant.TimestampKey, strconv.FormatInt(now.Add(-time.Hour).Unix(), 10)),
	)
	require.NoError(t, err)
	invoker := base.NewBaseInvoker(providerURL.MergeURL(consumerURL))
	return loadbalance.GetWeightAt(invoker, invocation.NewRPCInvocation("SayHello", nil, nil), now.Unix())
}

func TestGetWeightAt_InterfaceLevelWarmup(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	tests := []struct {
		name   string
		uptime time.Duration
		want   int64
	}{
		{name: "warming up", uptime: time.Minute, want: 10},
		{name: "warmed up", uptime: 10 * time.Minute, want: 100},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			providerURL := newWarmupProviderURL(t, now.Add(-tt.uptime))
			assert.Equal(t, tt.want, warmupWeightAt(t, providerURL, now))
		})
	}
}

func TestGetWeightAt_ApplicationLevelWarmup(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	tests := []struct {
		name         string
		registeredAt string
		want         int64
	}{
		{name: "warming up", registeredAt: strconv.FormatInt(now.Add(-time.Minute).UnixMilli(), 10), want: 10},
		{name: "halfway", registeredAt: strconv.FormatInt(now.Add(-5*time.Minute).UnixMilli(), 10), want: 50},
		{name: "warmed up", registeredAt: strconv.FormatInt(now.Add(-10*time.Minute).UnixMilli(), 10), want: 100},
		{name: "without registration timestamp", registeredAt: "", want: 100},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			instance := &registry.DefaultServiceInstance{
				Host: "10.0.0.5",
				Port: 20000,
				Metadata: map[string]string{
					constant.TimestampKey:             tt.registeredAt,
					constant.ServiceInstanceEndpoints: `[{"port":20000,"protocol":"tri"}]`,
				},
			}
			urls := instance.ToURLs(info.NewServiceInfoWithURL(newWarmupProviderURL(t, now.Add(-time.Minute))))
			require.Len(t, urls, 1)
			assert.Equal(t, tt.want, warmupWeightAt(t, urls[0], now))
		})
	}
}

func TestGetWeightAt_RemoteTimestampTakesPrecedence(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	providerURL := newWarmupProviderURL(t, now.Add(-time.Minute))
	providerURL.SetParam(constant.InstanceTimestampKey, strconv.FormatInt(now.Add(-5*time.Minute).UnixMilli(), 10))

	assert.Equal(t, int64(10), warmupWeightAt(t, providerURL, now))
}
