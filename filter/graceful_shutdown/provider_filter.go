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

package graceful_shutdown

import (
	"context"
	"fmt"
	"sync"
	"time"
)

import (
	"github.com/dubbogo/gost/log/logger"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/common/rpcerror"
	"dubbo.apache.org/dubbo-go/v3/filter"
	"dubbo.apache.org/dubbo-go/v3/global"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
	tri "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol"
)

var (
	psfOnce sync.Once
	psf     *providerGracefulShutdownFilter
)

func init() {
	extension.SetFilter(constant.GracefulShutdownProviderFilterKey, func() filter.Filter {
		return newProviderGracefulShutdownFilter()
	})
}

type providerGracefulShutdownFilter struct {
	shutdownConfig *global.ShutdownConfig
}

const providerCountMarkedKey = "dubbo-go-graceful-shutdown-provider-counted"

func newProviderGracefulShutdownFilter() filter.Filter {
	if psf == nil {
		psfOnce.Do(func() {
			psf = &providerGracefulShutdownFilter{}
		})
	}
	return psf
}

// Invoke adds the requests count and blocks the new requests if application is closing
func (f *providerGracefulShutdownFilter) Invoke(ctx context.Context, invoker base.Invoker, invocation base.Invocation) result.Result {
	if f.shutdownConfig == nil {
		return invoker.Invoke(ctx, invocation)
	}

	if f.rejectNewRequest() {
		logger.CtxInfo(ctx, "[Filter][GracefulShutdown] the application is closing, new request will be rejected.")
		handler := constant.DefaultKey
		if f.shutdownConfig != nil && len(f.shutdownConfig.RejectRequestHandler) > 0 {
			handler = f.shutdownConfig.RejectRequestHandler
		}
		rejectedExecutionHandler, err := extension.GetRejectedExecutionHandler(handler)
		if err != nil {
			logger.CtxWarnf(ctx, "[Filter][GracefulShutdown] get rejected execution handler failed, err=%v", err)
		} else {
			res := rejectedExecutionHandler.RejectedExecution(invoker.GetURL(), invocation)
			if res != nil && res.Error() != nil {
				rpcerror.RecordServiceError(ctx, invocation)
				if f.isClosing() {
					if rpcRes, ok := res.(*result.RPCResult); ok {
						rpcRes.Err = tri.NewError(tri.CodeUnavailable,
							fmt.Errorf("provider is closing: %w", res.Error()))
					}
				}
			}
			return res
		}
	}
	// use the same config for Inc and the deferred Dec, even if Set replaces it during the call
	shutdownConfig := f.shutdownConfig
	shutdownConfig.ProviderActiveCount.Inc()
	shutdownConfig.ProviderLastReceivedRequestTime.Store(time.Now())

	// OnResponse lowers the count, but it is not called when the invoker panics.
	// The HTTP server recovers such a panic per request, so lower the count here,
	// or shutdown waits the full step timeout for a call that no longer runs.
	returned := false
	defer func() {
		if !returned {
			shutdownConfig.ProviderActiveCount.Dec()
		}
	}()
	res := markProviderCountedResult(invoker.Invoke(ctx, invocation))
	returned = true
	return res
}

// OnResponse reduces the number of active processes then return the process result
func (f *providerGracefulShutdownFilter) OnResponse(ctx context.Context, res result.Result, invoker base.Invoker, invocation base.Invocation) result.Result {
	if f.shutdownConfig == nil {
		return res
	}

	if shouldDecrementProviderActive(res) {
		f.shutdownConfig.ProviderActiveCount.Dec()
	}

	// add closing flag to response
	if f.isClosing() {
		if res == nil {
			res = &result.RPCResult{}
		}
		res.AddAttachment(constant.GracefulShutdownClosingKey, "true")
	}

	return res
}

func (f *providerGracefulShutdownFilter) Set(name string, conf any) {
	switch name {
	case constant.GracefulShutdownFilterShutdownConfig:
		switch ct := conf.(type) {
		case *global.ShutdownConfig:
			f.shutdownConfig = ct
		default:
			logger.Warnf("[Filter][GracefulShutdown] the type of config for %s should be *global.ShutdownConfig", constant.GracefulShutdownFilterShutdownConfig)
		}
		return
	default:
		// do nothing
	}
}

func (f *providerGracefulShutdownFilter) rejectNewRequest() bool {
	if f.shutdownConfig == nil {
		return false
	}
	return f.shutdownConfig.RejectRequest.Load()
}

func (f *providerGracefulShutdownFilter) isClosing() bool {
	if f.shutdownConfig == nil {
		return false
	}
	return f.shutdownConfig.Closing.Load()
}

func markProviderCountedResult(res result.Result) result.Result {
	if res == nil {
		res = &result.RPCResult{}
	}
	res.AddAttachment(providerCountMarkedKey, true)
	return res
}

func shouldDecrementProviderActive(res result.Result) bool {
	if res == nil {
		return false
	}
	marked, ok := res.Attachment(providerCountMarkedKey, false).(bool)
	return ok && marked
}
