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

// Package exec_limit provides a filter for limiting the number of in-progress request and it's thread-safe.
/*
 example:
 "UserProvider":
   registry: "hangzhouzk"
   protocol : "dubbo"
   interface : "com.ikurento.user.UserProvider"
   ... # other configuration
   execute.limit: 200 # the max number of concurrent invocations. if the value < 0, invocation will be ignored.
   execute.limit.rejected.handler: "default" # the name of rejected handler
   methods:
    - name: "GetUser"
      execute.limit: 20, # in this case, this configuration in service-level will be ignored.
    - name: "UpdateUser"
      execute.limit: -1, # If the rate<0, the method will be ignored
    - name: "DeleteUser"
      execute.limit.rejected.handler: "customHandler" # Using the custom handler to do something when the request was rejected.
    - name: "AddUser"
 From the example, the configuration in service-level is 200, and the configuration of method GetUser is 20.
 it means that, the GetUser will be counted separately.
 The configuration of method UpdateUser is -1, so the invocation for it will not be counted.
 So the method DeleteUser and method AddUser will be limited by service-level configuration.
 Sometimes we want to do something, like log the request or return default value when the request is over limitation.
 Then you can implement the RejectedExecutionHandler interface and register it by invoking SetRejectedExecutionHandler.
*/
package exec_limit

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
)

import (
	"github.com/dubbogo/gost/log/logger"

	"github.com/modern-go/concurrent"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/common/rpcerror"
	"dubbo.apache.org/dubbo-go/v3/filter"
	_ "dubbo.apache.org/dubbo-go/v3/filter/handler"
	dubboLogger "dubbo.apache.org/dubbo-go/v3/logger"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
)

var (
	once         sync.Once
	executeLimit *executeLimitFilter
)

func init() {
	extension.SetFilter(constant.ExecuteLimitFilterKey, newFilter)
}

type executeLimitFilter struct {
	executeState *concurrent.Map
}

// ExecuteState defines the concurrent count
type ExecuteState struct {
	concurrentCount int64
}

// newFilter returns the singleton Filter instance
func newFilter() filter.Filter {
	if executeLimit == nil {
		once.Do(func() {
			executeLimit = &executeLimitFilter{
				executeState: concurrent.NewMap(),
			}
		})
	}
	return executeLimit
}

// Invoke judges whether the current processing requests over the threshold
func (f *executeLimitFilter) Invoke(ctx context.Context, invoker base.Invoker, invocation base.Invocation) result.Result {
	methodConfigPrefix := "methods." + invocation.MethodName() + "."
	ivkURL := invoker.GetURL()
	limitTarget := ivkURL.ServiceKey()
	var limitRateConfig string

	methodLevelConfig := ivkURL.GetParam(methodConfigPrefix+constant.ExecuteLimitKey, "")
	if len(methodLevelConfig) > 0 {
		// we have the method-level configuration
		limitTarget = limitTarget + "#" + invocation.MethodName()
		limitRateConfig = methodLevelConfig
	} else {
		limitRateConfig = ivkURL.GetParam(constant.ExecuteLimitKey, constant.DefaultExecuteLimit)
	}

	limitRate, err := strconv.ParseInt(limitRateConfig, 0, 0)
	if err != nil {
		spanErr := fmt.Errorf("[Filter][ExecLimit] the configuration of execute.limit is invalid, target=%s", limitTarget)
		logger.CtxErrorf(dubboLogger.WithSpanError(ctx, spanErr),
			"[Filter][ExecLimit] the configuration of execute.limit is invalid, limitRateConfig=%s", limitRateConfig)
		// Fail the call with an error that names the configuration, as Dubbo Java
		// does when it cannot parse the limit, instead of an empty result. The
		// error goes to the consumer, so it leaves out the configured value, which
		// the log line above keeps. It is a plain error, reported over Triple as
		// Unknown like Java's NumberFormatException, so a configuration error stays
		// apart from a rejection by the limit, which is Unavailable.
		// Java's NumberFormatException leaves the filter chain, so the Dubbo
		// protocol writes it as SERVICE_ERROR. It is not a limit rejection.
		rpcerror.RecordServiceError(ctx, invocation)
		return &result.RPCResult{
			Err: fmt.Errorf("the configuration of execute.limit is invalid, target=%s", limitTarget),
		}
	}

	if limitRate < 0 {
		return invoker.Invoke(ctx, invocation)
	}

	state, _ := f.executeState.LoadOrStore(limitTarget, &ExecuteState{
		concurrentCount: 0,
	})

	executeState := state.(*ExecuteState)
	if executeState.tryAcquire(limitRate) {
		defer executeState.release()
	} else {
		// The URL can hold credentials, so the span gets the limit target only.
		spanErr := fmt.Errorf("[Filter][ExecLimit] the invocation was rejected due to over the execute limitation, target=%s", limitTarget)
		logger.CtxErrorf(dubboLogger.WithSpanError(ctx, spanErr),
			"[Filter][ExecLimit] the invocation was rejected due to over the execute limitation, url=%s", ivkURL.String())
		rejectedHandlerConfig := ivkURL.GetParam(methodConfigPrefix+constant.ExecuteRejectedExecutionHandlerKey,
			ivkURL.GetParam(constant.ExecuteRejectedExecutionHandlerKey, constant.DefaultKey))
		rejectedExecutionHandler, err := extension.GetRejectedExecutionHandler(rejectedHandlerConfig)
		if err != nil {
			logger.CtxWarnf(ctx, "[Filter][ExecLimit] get rejected execution handler failed, err=%v", err)
			// The call runs anyway, so it counts as running.
			atomic.AddInt64(&executeState.concurrentCount, 1)
			defer executeState.release()
		} else {
			rpcerror.RecordKind(ctx, rpcerror.KindLimit)
			res := rejectedExecutionHandler.RejectedExecution(ivkURL, invocation)
			// Java's ExecuteLimitFilter throws the rejection out of the filter
			// chain, so the Dubbo protocol writes it as SERVICE_ERROR. A handler
			// that answers with a result instead keeps the normal response.
			if res != nil && res.Error() != nil {
				rpcerror.RecordServiceError(ctx, invocation)
			}
			return res
		}
	}

	return invoker.Invoke(ctx, invocation)
}

// OnResponse dummy process, returns the result directly
func (f *executeLimitFilter) OnResponse(_ context.Context, result result.Result, _ base.Invoker, _ base.Invocation) result.Result {
	return result
}

// tryAcquire takes a slot only when fewer than limit calls run, with a
// compare-and-set loop like Dubbo Java's RpcStatus.beginCount. A rejected call
// leaves the count alone, so it cannot crowd out calls that fit under the
// limit.
func (state *ExecuteState) tryAcquire(limit int64) bool {
	for {
		count := atomic.LoadInt64(&state.concurrentCount)
		if count >= limit {
			return false
		}
		if atomic.CompareAndSwapInt64(&state.concurrentCount, count, count+1) {
			return true
		}
	}
}

// release frees the slot of an admitted call.
func (state *ExecuteState) release() {
	atomic.AddInt64(&state.concurrentCount, -1)
}
