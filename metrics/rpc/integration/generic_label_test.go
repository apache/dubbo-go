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
	"testing"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	_ "dubbo.apache.org/dubbo-go/v3/filter/generic"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
	"dubbo.apache.org/dubbo-go/v3/protocol/protocolwrapper"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
)

func TestConsumerGenericInvocationMetrics(t *testing.T) {
	reg, _ := initializeMetrics(t)

	newConsumerChain := func(seenMethod *string) base.Invoker {
		url := fixtureURL(t, "127.0.0.1:20880")
		url.SetParam(constant.GenericKey, constant.GenericSerializationDefault)
		url.SetParam(constant.ReferenceFilterKey, constant.GenericFilterKey+","+constant.MetricsFilterKey)
		leaf := &functionInvoker{
			BaseInvoker: base.NewBaseInvoker(url),
			call: func(_ context.Context, inv base.Invocation) result.Result {
				*seenMethod = inv.MethodName()
				return &result.RPCResult{Rest: "ok"}
			},
		}
		return protocolwrapper.BuildInvokerChain(leaf, constant.ReferenceFilterKey)
	}

	assertConsumerMetrics := func(t *testing.T, method string, want map[string]float64) {
		t.Helper()
		for suffix, expected := range want {
			if got := metricValue(t, reg, suffix, method); got != expected {
				t.Errorf("%s (%s): got %v want %v", suffix, method, got, expected)
			}
		}
	}

	t.Run("generic filter rewrites method to $invoke", func(t *testing.T) {
		var seenMethod string
		chain := newConsumerChain(&seenMethod)

		res := chain.Invoke(context.Background(), invocation.NewRPCInvocation("SayHello", []any{"world"}, nil))
		require.NoError(t, res.Error())
		assert.Equal(t, constant.Generic, seenMethod)

		assertConsumerMetrics(t, "SayHello", map[string]float64{
			"requests_total":         1,
			"requests_succeed_total": 1,
		})
		assertConsumerMetrics(t, constant.Generic, map[string]float64{
			"requests_total": 0,
		})
	})

	t.Run("direct $invoke generic call", func(t *testing.T) {
		var seenMethod string
		chain := newConsumerChain(&seenMethod)

		inv := invocation.NewRPCInvocation(
			constant.Generic,
			[]any{"SayHelloDirect", []string{"java.lang.String"}, []any{"world"}},
			nil,
		)
		res := chain.Invoke(context.Background(), inv)
		require.NoError(t, res.Error())
		assert.Equal(t, constant.Generic, seenMethod)

		assertConsumerMetrics(t, "SayHelloDirect", map[string]float64{
			"requests_total":         1,
			"requests_succeed_total": 1,
		})
		assertConsumerMetrics(t, constant.Generic, map[string]float64{
			"requests_total": 0,
		})
	})
}
