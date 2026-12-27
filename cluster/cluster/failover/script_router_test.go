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

package failover

import (
	"context"
	"errors"
	"testing"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/cluster/directory/static"
	"dubbo.apache.org/dubbo-go/v3/cluster/loadbalance/random"
	_ "dubbo.apache.org/dubbo-go/v3/cluster/router/script"
	"dubbo.apache.org/dubbo-go/v3/common"
	commonConfig "dubbo.apache.org/dubbo-go/v3/common/config"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/config_center"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
)

// scriptRuleConfig is a config center that only holds one script rule.
type scriptRuleConfig struct {
	config_center.DynamicConfiguration
}

func (scriptRuleConfig) AddListener(string, config_center.ConfigurationListener, ...config_center.Option) {
}

func (scriptRuleConfig) GetRule(key string, _ ...config_center.Option) (string, error) {
	if key != "script-app"+constant.ScriptRouterRuleSuffix {
		return "", nil
	}
	return `configVersion: v3.0
key: script-app
type: javascript
enabled: true
script: |
  (function route(invokers, invocation, context) {
    var result = [];
    for (var i = 0; i < invokers.length; i++) {
      if (invokers[i].GetURL().Port === "20000") {
        result.push(invokers[i]);
      }
    }
    return result;
  }(invokers, invocation, context));
`, nil
}

type countingInvoker struct {
	*base.BaseInvoker
	err   error
	calls int
}

func (c *countingInvoker) Invoke(context.Context, base.Invocation) result.Result {
	c.calls++
	return &result.RPCResult{Err: c.err}
}

func newScriptRoutedCluster(t *testing.T, params string) (base.Invoker, *countingInvoker, *countingInvoker) {
	t.Helper()
	env := commonConfig.GetEnvInstance()
	previous := env.GetDynamicConfiguration()
	env.SetDynamicConfiguration(scriptRuleConfig{})
	t.Cleanup(func() { env.SetDynamicConfiguration(previous) })
	extension.SetLoadbalance(constant.LoadBalanceKeyRandom, random.NewRandomLoadBalance)

	newInvoker := func(host string, err error) *countingInvoker {
		url, urlErr := common.NewURL("dubbo://" + host + ":20000/com.ikurento.user.UserProvider?application=script-app&" + params)
		require.NoError(t, urlErr)
		return &countingInvoker{BaseInvoker: base.NewBaseInvoker(url), err: err}
	}
	bad := newInvoker("192.168.1.1", errors.New("provider is broken"))
	good := newInvoker("192.168.1.2", nil)
	return newFailoverClusterInvoker(static.NewDirectory([]base.Invoker{bad, good})), bad, good
}

func TestFailoverWithScriptRouterRetriesAnotherProvider(t *testing.T) {
	cluster, bad, good := newScriptRoutedCluster(t, "retries=1")

	const calls = 100
	failed := 0
	for range calls {
		if res := cluster.Invoke(context.Background(), invocation.NewRPCInvocation("getUser", nil, nil)); res.Error() != nil {
			failed++
		}
	}

	assert.Zero(t, failed, "calls failed although one provider works")
	assert.Equal(t, calls, good.calls)
	assert.Positive(t, bad.calls)
}

func TestStickyWithScriptRouterKeepsProvider(t *testing.T) {
	cluster, bad, good := newScriptRoutedCluster(t, "sticky=true")
	bad.err = nil

	const calls = 100
	for range calls {
		require.NoError(t, cluster.Invoke(context.Background(), invocation.NewRPCInvocation("getUser", nil, nil)).Error())
	}

	assert.ElementsMatch(t, []int{0, calls}, []int{bad.calls, good.calls})
}
