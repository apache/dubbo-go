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

package adaptive

import (
	"fmt"
	"testing"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
)

// The expected values follow AdaptiveMetrics.getLoad of Dubbo Java 3.3.
func TestLoadFollowsDubboJava(t *testing.T) {
	s := &stats{pickTime: 1000, requests: 1}
	s.succeeded(map[string]string{"curTime": "1000", "load": "50", "rt": "100"})
	require.InDelta(t, 50, s.ewma, 1e-9)

	// The first read after a report applies the penalty: lastLatency = 2 * timeout.
	got := s.load(100, 1000, 1500)
	assert.InDelta(t, 50*(32.01562118716424+1)/51, got, 1e-9)
	assert.InDelta(t, 1025, s.ewma, 1e-9)

	// Later reads decay the latency by 2^multiple.
	got = s.load(100, 1000, 2600)
	assert.EqualValues(t, 500, s.lastLatency)
	assert.InDelta(t, 762.5, s.ewma, 1e-9)
	assert.InDelta(t, 50*(27.613402542968153+1)/51, got, 1e-9)
}

func TestLoadIsZeroForAProviderLeftOutTooLong(t *testing.T) {
	s := &stats{pickTime: 1000, providerLoad: 80, requests: 3}
	assert.Zero(t, s.load(100, 1000, 3001))
}

func TestLoadCountsInflightRequests(t *testing.T) {
	idle := &stats{pickTime: 1000, providerLoad: 10, requests: 1, successes: 1}
	busy := &stats{pickTime: 1000, providerLoad: 10, requests: 5, successes: 1}
	assert.Less(t, idle.load(100, 1000, 1000), busy.load(100, 1000, 1000))
}

func TestSucceededDiscardsAnOlderReport(t *testing.T) {
	s := &stats{}
	s.succeeded(map[string]string{"curTime": "2000", "load": "30", "rt": "10"})
	s.succeeded(map[string]string{"curTime": "1000", "load": "90", "rt": "10"})
	assert.InDelta(t, 30, s.providerLoad, 0)
	assert.EqualValues(t, 2, s.successes)
}

func TestParseReport(t *testing.T) {
	assert.Equal(t, map[string]string{"curTime": "1700000000000", "load": "12.5"},
		parseReport("curTime:1700000000000,load:12.5"))
	assert.Equal(t, map[string]string{"load": "1"}, parseReport("a:b:c,load:1,junk"))
	assert.Equal(t, map[string]string{"load": "2"}, parseReport("load:2,load:"))
	// Java's StringUtils.isNumeric rejects signs, exponents and a second dot.
	assert.Zero(t, parseFloat("1e2"))
	assert.Zero(t, parseFloat("1.2.3"))
	assert.Zero(t, parseInt("+5"))
	assert.InDelta(t, 2.5, parseFloat("2.5"), 0)
	assert.Nil(t, parseReport(""))
	assert.Zero(t, parseFloat("-1"))
	assert.Zero(t, parseInt("x"))
}

func TestTimeoutMillis(t *testing.T) {
	u, err := common.NewURL("tri://127.0.0.1:20000/svc?timeout=3s&methods.Slow.timeout=10s")
	require.NoError(t, err)
	assert.EqualValues(t, 3000, timeoutMillis(u, "Fast"))
	assert.EqualValues(t, 10000, timeoutMillis(u, "Slow"))
	u2, _ := common.NewURL("tri://127.0.0.1:20000/svc")
	assert.EqualValues(t, constant.DefaultTimeout, timeoutMillis(u2, "Fast"))
}

func newInvoker(t *testing.T, name string) base.Invoker {
	t.Helper()
	u, err := common.NewURL(fmt.Sprintf("tri://%s:20000/%s?interface=%s", name, t.Name(), t.Name()))
	require.NoError(t, err)
	return base.NewBaseInvoker(u)
}

func TestSelectPrefersTheLessLoadedProvider(t *testing.T) {
	registry.Clear()
	light, heavy := newInvoker(t, "10.0.0.1"), newInvoker(t, "10.0.0.2")
	now := nowMillis()
	for inv, load := range map[base.Invoker]string{light: "10", heavy: "90"} {
		s := statsOf(inv.GetURL())
		s.picked(now)
		s.succeeded(map[string]string{"curTime": fmt.Sprint(now), "load": load, "rt": "5"})
	}

	for range 20 {
		inv := invocation.NewRPCInvocation("Call", nil, nil)
		picked := instance.Select([]base.Invoker{light, heavy}, inv)
		require.Equal(t, light.GetURL().Location, picked.GetURL().Location)
		v, _ := inv.GetAttachment(constant.AdaptiveLoadBalanceAttachmentKey)
		assert.Equal(t, constant.AdaptiveLoadBalanceRequestValue, v)
		// Send and complete the call so the in-flight count stays even.
		OnInvoke(picked, inv)
		OnResponse(&result.RPCResult{}, picked, inv)
	}
	assert.Nil(t, instance.Select(nil, invocation.NewRPCInvocation("Call", nil, nil)))
}

func TestOnResponseReadsAndRemovesTheReport(t *testing.T) {
	registry.Clear()
	inv := newInvoker(t, "10.0.0.3")
	call := invocation.NewRPCInvocation("Call", nil, nil)
	instance.Select([]base.Invoker{inv}, call)
	OnInvoke(inv, call)

	res := &result.RPCResult{}
	res.AddAttachment(constant.AdaptiveLoadBalanceAttachmentKey, []string{"curTime:5,load:42"})
	res.AddAttachment("other", "kept")
	OnResponse(res, inv, call)

	_, present := res.Attachments()[constant.AdaptiveLoadBalanceAttachmentKey]
	assert.False(t, present)
	assert.Equal(t, "kept", res.Attachment("other", nil))
	s := statsOf(inv.GetURL())
	assert.InDelta(t, 42, s.providerLoad, 0)
	assert.EqualValues(t, 1, s.successes)

	failed := invocation.NewRPCInvocation("Call", nil, nil)
	instance.Select([]base.Invoker{inv}, failed)
	OnInvoke(inv, failed)
	errRes := &result.RPCResult{Err: fmt.Errorf("boom")}
	errRes.AddAttachment(constant.AdaptiveLoadBalanceAttachmentKey, "curTime:6,load:1")
	OnResponse(errRes, inv, failed)
	assert.EqualValues(t, 1, s.failures)
	assert.Nil(t, errRes.Attachment(constant.AdaptiveLoadBalanceAttachmentKey, nil))

	// A call balanced by another load balance is left alone.
	other := &result.RPCResult{}
	other.AddAttachment(constant.AdaptiveLoadBalanceAttachmentKey, "curTime:9,load:1")
	OnResponse(other, inv, invocation.NewRPCInvocation("Call", nil, nil))
	assert.NotNil(t, other.Attachment(constant.AdaptiveLoadBalanceAttachmentKey, nil))
}

func TestOnlySentAttemptsAreCounted(t *testing.T) {
	registry.Clear()
	discarded, sent := newInvoker(t, "10.0.0.4"), newInvoker(t, "10.0.0.5")
	call := invocation.NewRPCInvocation("Call", nil, nil)
	// The cluster reselects: the first pick is never sent.
	instance.Select([]base.Invoker{discarded}, call)
	instance.Select([]base.Invoker{sent}, call)
	OnInvoke(sent, call)
	OnResponse(&result.RPCResult{}, sent, call)

	assert.Zero(t, statsOf(discarded.GetURL()).requests)
	s := statsOf(sent.GetURL())
	assert.EqualValues(t, 1, s.requests)
	assert.EqualValues(t, 1, s.successes)
}

func TestIdleStatsAreDropped(t *testing.T) {
	registry.Clear()
	t.Cleanup(registry.Clear)
	realNow, base := nowMillis, nowMillis()
	t.Cleanup(func() { nowMillis = realNow })
	now := base
	nowMillis = func() int64 { return now }
	lastSweep.Store(0)

	gone, busy := newInvoker(t, "10.0.1.1"), newInvoker(t, "10.0.1.2")
	done := statsOf(gone.GetURL())
	done.picked(now)
	done.succeeded(nil)
	inFlight := statsOf(busy.GetURL())
	inFlight.picked(now)

	// A sweep runs at most once per TTL.
	now = base + idleStatsTTL.Milliseconds()/2
	statsOf(newInvoker(t, "10.0.1.3").GetURL())
	_, ok := registry.Load(statsKey(gone.GetURL()))
	require.True(t, ok)

	now = base + idleStatsTTL.Milliseconds() + 1
	statsOf(newInvoker(t, "10.0.1.4").GetURL())
	_, ok = registry.Load(statsKey(gone.GetURL()))
	assert.False(t, ok)
	// The call in flight is still recorded on the stats it was picked with.
	assert.Same(t, inFlight, statsOf(busy.GetURL()))
}

func TestLatencyShiftMasksLikeJava(t *testing.T) {
	s := &stats{pickTime: 66, currentProviderTime: 1, currentTime: 2, lastLatency: 8}
	// multiple = (66 - 2) / 1 + 1 = 65, and Java shifts by 65 & 63 = 1.
	s.load(100, 1, 66)
	assert.EqualValues(t, 4, s.lastLatency)
}
