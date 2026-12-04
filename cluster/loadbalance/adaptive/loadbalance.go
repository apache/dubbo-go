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

// Package adaptive implements the adaptive load balance of Dubbo Java: power of
// two choices over a load score built from the provider's reported load, the
// observed latency, the in-flight requests and the success rate.
package adaptive

import (
	"math/rand/v2"
)

import (
	"dubbo.apache.org/dubbo-go/v3/cluster/loadbalance"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
)

const (
	// balancedKey marks an invocation balanced by this package.
	balancedKey = "adaptive_loadbalance"
	// startTimeKey holds when the current attempt was sent, in milliseconds.
	startTimeKey = "adaptive_startTime"
)

func init() {
	extension.SetLoadbalance(constant.LoadBalanceKeyAdaptive, newLoadBalance)
}

type adaptiveLoadBalance struct{}

var instance loadbalance.LoadBalance = adaptiveLoadBalance{}

func newLoadBalance() loadbalance.LoadBalance {
	return instance
}

// Select picks the less loaded of two random providers and asks it to report
// its load with the response.
func (adaptiveLoadBalance) Select(invokers []base.Invoker, invocation base.Invocation) base.Invoker {
	var picked base.Invoker
	switch n := len(invokers); n {
	case 0:
		return nil
	case 1:
		picked = invokers[0]
	default:
		i := rand.IntN(n)     // NOSONAR
		j := rand.IntN(n - 1) // NOSONAR
		if j >= i {
			j++
		}
		picked = lessLoaded(invokers[i], invokers[j], invocation)
	}
	// The consumer filter counts the attempt when it is sent, so a candidate
	// the cluster discards, for example on reselection, is never counted.
	invocation.SetAttachment(constant.AdaptiveLoadBalanceAttachmentKey, constant.AdaptiveLoadBalanceRequestValue)
	invocation.SetAttribute(balancedKey, true)
	return picked
}

func lessLoaded(a, b base.Invoker, invocation base.Invocation) base.Invoker {
	method := invocation.MethodName()
	now := nowMillis()
	weightA := loadbalance.GetWeight(a, invocation)
	weightB := loadbalance.GetWeight(b, invocation)
	loadA := statsOf(a.GetURL()).load(weightA, timeoutMillis(a.GetURL(), method), now)
	loadB := statsOf(b.GetURL()).load(weightB, timeoutMillis(b.GetURL(), method), now)
	if loadA == loadB {
		if total := weightA + weightB; total > 0 {
			if rand.Int64N(total) < weightA { // NOSONAR
				return a
			}
			return b
		}
		if rand.IntN(2) == 0 { // NOSONAR
			return a
		}
		return b
	}
	if loadA > loadB {
		return b
	}
	return a
}

func balanced(invocation base.Invocation) bool {
	v, _ := invocation.GetAttribute(balancedKey)
	b, _ := v.(bool)
	return b
}

// OnInvoke counts an attempt of a call balanced by this package as sent to
// invoker.
func OnInvoke(invoker base.Invoker, invocation base.Invocation) {
	if !balanced(invocation) {
		return
	}
	now := nowMillis()
	invocation.SetAttribute(startTimeKey, now)
	statsOf(invoker.GetURL()).picked(now)
}

// OnResponse records the outcome of an attempt counted by OnInvoke, reads the
// load report from res and removes it, so the caller sees the result without it.
func OnResponse(res result.Result, invoker base.Invoker, invocation base.Invocation) {
	if !balanced(invocation) {
		return
	}
	startRaw, ok := invocation.GetAttribute(startTimeKey)
	if !ok {
		return
	}
	s := statsOf(invoker.GetURL())
	if res == nil {
		s.failed()
		return
	}
	attachments := res.Attachments()
	report := parseReport(attachmentValue(attachments[constant.AdaptiveLoadBalanceAttachmentKey]))
	delete(attachments, constant.AdaptiveLoadBalanceAttachmentKey)
	if res.Error() != nil {
		s.failed()
		return
	}
	if report != nil {
		if start, isInt := startRaw.(int64); isInt {
			report["rt"] = itoa(nowMillis() - start)
		}
	}
	s.succeeded(report)
}

func attachmentValue(v any) string {
	switch val := v.(type) {
	case string:
		return val
	case []string:
		if len(val) > 0 {
			return val[0]
		}
	}
	return ""
}
