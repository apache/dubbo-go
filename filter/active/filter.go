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

package active

import (
	"context"
	"strconv"
	"sync"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/filter"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
)

const dubboInvokeStartTime = "dubboInvokeStartTime"

var (
	once   sync.Once
	active *activeFilter
)

func init() {
	extension.SetFilter(constant.ActiveFilterKey, newActiveFilter)
}

// Filter tracks the requests status
type activeFilter struct{}

func newActiveFilter() filter.Filter {
	if active == nil {
		once.Do(func() {
			active = &activeFilter{}
		})
	}
	return active
}

// Invoke starts to record the requests status
func (f *activeFilter) Invoke(ctx context.Context, invoker base.Invoker, inv base.Invocation) result.Result {
	rpcInv := inv.(*invocation.RPCInvocation)

	startTime := base.CurrentTimeMillis()
	rpcInv.SetAttachment(dubboInvokeStartTime, strconv.FormatInt(startTime, 10))
	// Keep the counters local because cluster attempts can share an invocation.
	call := base.BeginStatusCall(invoker.GetURL(), inv.MethodName())
	res := invoker.Invoke(ctx, inv)
	call.End(base.CurrentTimeMillis()-startTime, res != nil && res.Error() == nil)
	return res
}

func (f *activeFilter) OnResponse(_ context.Context, res result.Result, _ base.Invoker, _ base.Invocation) result.Result {
	return res
}
