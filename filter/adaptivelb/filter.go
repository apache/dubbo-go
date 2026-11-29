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

// Package adaptivelb provides the filters of the adaptive load balance: the
// consumer filter feeds each response back into the load balance, and the
// provider filter reports the provider's load, as Dubbo Java does.
package adaptivelb

import (
	"context"
	"math"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

import (
	"github.com/shirou/gopsutil/v3/load"
)

import (
	"dubbo.apache.org/dubbo-go/v3/cluster/loadbalance/adaptive"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/filter"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
)

func init() {
	extension.SetFilter(constant.AdaptiveLoadBalanceConsumerFilterKey, func() filter.Filter { return consumerFilter{} })
	extension.SetFilter(constant.AdaptiveLoadBalanceProviderFilterKey, func() filter.Filter { return providerFilter{} })
}

type consumerFilter struct{}

func (consumerFilter) Invoke(ctx context.Context, invoker base.Invoker, invocation base.Invocation) result.Result {
	adaptive.OnInvoke(invoker, invocation)
	return invoker.Invoke(ctx, invocation)
}

func (consumerFilter) OnResponse(_ context.Context, res result.Result, invoker base.Invoker, invocation base.Invocation) result.Result {
	adaptive.OnResponse(res, invoker, invocation)
	return res
}

type providerFilter struct{}

func (providerFilter) Invoke(ctx context.Context, invoker base.Invoker, invocation base.Invocation) result.Result {
	return invoker.Invoke(ctx, invocation)
}

// OnResponse answers a request that asks for the provider's load with
// "curTime:<ms>,load:<load average * 100 / CPUs>". GOMAXPROCS follows the
// container CPU quota, as the JVM processor count does.
func (providerFilter) OnResponse(_ context.Context, res result.Result, _ base.Invoker, invocation base.Invocation) result.Result {
	if res == nil {
		return res
	}
	if v, _ := invocation.GetAttachment(constant.AdaptiveLoadBalanceAttachmentKey); v == "" {
		return res
	}
	res.AddAttachment(constant.AdaptiveLoadBalanceAttachmentKey,
		"curTime:"+strconv.FormatInt(time.Now().UnixMilli(), 10)+",load:"+strconv.FormatFloat(systemLoad(), 'f', -1, 64))
	return res
}

// The load average is sampled at most once per second.
var (
	loadMu      sync.Mutex
	loadValue   atomic.Uint64 // bits of the float64
	loadSampled atomic.Int64  // unix nanoseconds
	readLoad    = func() (float64, error) {
		avg, err := load.Avg()
		if err != nil {
			return 0, err
		}
		return avg.Load1, nil
	}
)

func systemLoad() float64 {
	now := time.Now().UnixNano()
	if now-loadSampled.Load() < int64(time.Second) {
		return math.Float64frombits(loadValue.Load())
	}
	loadMu.Lock()
	defer loadMu.Unlock()
	if now-loadSampled.Load() >= int64(time.Second) {
		v := 0.0
		if avg, err := readLoad(); err == nil && avg >= 0 {
			v = avg * 100 / float64(runtime.GOMAXPROCS(0))
		}
		loadValue.Store(math.Float64bits(v))
		loadSampled.Store(now)
	}
	return math.Float64frombits(loadValue.Load())
}
