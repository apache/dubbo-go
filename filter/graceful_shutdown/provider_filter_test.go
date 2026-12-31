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
	"errors"
	"net/url"
	"testing"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/common/rpcerror"
	"dubbo.apache.org/dubbo-go/v3/filter"
	_ "dubbo.apache.org/dubbo-go/v3/filter/handler"
	"dubbo.apache.org/dubbo-go/v3/graceful_shutdown"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
	tri "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol"
)

func TestProviderFilterInvokeWithGlobalPackage(t *testing.T) {
	var (
		baseUrl        = common.NewURLWithOptions(common.WithParams(url.Values{}))
		rpcInvocation  = invocation.NewRPCInvocation("GetUser", []any{"OK"}, make(map[string]any))
		opt            = graceful_shutdown.NewOptions()
		filterValue, _ = extension.GetFilter(constant.GracefulShutdownProviderFilterKey)
	)

	extension.SetRejectedExecutionHandler("test", func() filter.RejectedExecutionHandler {
		return &TestRejectedExecutionHandler{}
	})

	opt.Shutdown.RejectRequestHandler = "test"

	providerFilter := filterValue.(*providerGracefulShutdownFilter)
	providerFilter.Set(constant.GracefulShutdownFilterShutdownConfig, opt.Shutdown)
	assert.Equal(t, providerFilter.shutdownConfig, opt.Shutdown)

	invokeResult := providerFilter.Invoke(context.Background(), base.NewBaseInvoker(baseUrl), rpcInvocation)
	assert.NotNil(t, invokeResult)
	require.NoError(t, invokeResult.Error())

	opt.Shutdown.RejectRequest.Store(true)
	invokeResult = providerFilter.Invoke(context.Background(), base.NewBaseInvoker(baseUrl), rpcInvocation)
	assert.NotNil(t, invokeResult)
	assert.NotNil(t, invokeResult.Error().Error(), "Rejected")
}

func TestProviderFilterOnResponseDoesNotDecrementRejectedRequest(t *testing.T) {
	baseURL := common.NewURLWithOptions(common.WithParams(url.Values{}))
	rpcInvocation := invocation.NewRPCInvocation("GetUser", []any{"OK"}, make(map[string]any))
	opt := graceful_shutdown.NewOptions()
	extension.SetRejectedExecutionHandler("provider-count-test", func() filter.RejectedExecutionHandler {
		return &TestRejectedExecutionHandler{}
	})
	opt.Shutdown.RejectRequestHandler = "provider-count-test"

	providerFilter := newProviderGracefulShutdownFilter().(*providerGracefulShutdownFilter)
	providerFilter.Set(constant.GracefulShutdownFilterShutdownConfig, opt.Shutdown)
	opt.Shutdown.RejectRequest.Store(true)

	res := providerFilter.Invoke(context.Background(), base.NewBaseInvoker(baseURL), rpcInvocation)
	providerFilter.OnResponse(context.Background(), res, base.NewBaseInvoker(baseURL), rpcInvocation)

	assert.Equal(t, int32(0), opt.Shutdown.ProviderActiveCount.Load())
}

type panicInvoker struct{ base.BaseInvoker }

func (*panicInvoker) Invoke(context.Context, base.Invocation) result.Result {
	panic("handler failed")
}

func TestProviderFilterDecrementsWhenInvokerPanics(t *testing.T) {
	baseURL := common.NewURLWithOptions(common.WithParams(url.Values{}))
	rpcInvocation := invocation.NewRPCInvocation("GetUser", []any{"OK"}, make(map[string]any))
	opt := graceful_shutdown.NewOptions()
	providerFilter := &providerGracefulShutdownFilter{shutdownConfig: opt.Shutdown}

	// the panic still reaches the caller
	assert.PanicsWithValue(t, "handler failed", func() {
		providerFilter.Invoke(context.Background(), &panicInvoker{BaseInvoker: *base.NewBaseInvoker(baseURL)}, rpcInvocation)
	})
	assert.Equal(t, int32(0), opt.Shutdown.ProviderActiveCount.Load())

	// a call that returns is counted until OnResponse, and once
	invoker := base.NewBaseInvoker(baseURL)
	res := providerFilter.Invoke(context.Background(), invoker, rpcInvocation)
	assert.Equal(t, int32(1), opt.Shutdown.ProviderActiveCount.Load())
	providerFilter.OnResponse(context.Background(), res, invoker, rpcInvocation)
	assert.Equal(t, int32(0), opt.Shutdown.ProviderActiveCount.Load())
}

type TestRejectedExecutionHandler struct{}

// RejectedExecution will do nothing, it only log the invocation.
func (handler *TestRejectedExecutionHandler) RejectedExecution(url *common.URL,
	_ base.Invocation) result.Result {

	return &result.RPCResult{
		Err: errors.New("Rejected"),
	}
}

func TestProviderFilterWithoutShutdownConfigPassThrough(t *testing.T) {
	baseURL := common.NewURLWithOptions(common.WithParams(url.Values{}))
	rpcInvocation := invocation.NewRPCInvocation("GetUser", []any{"OK"}, make(map[string]any))
	providerFilter := &providerGracefulShutdownFilter{}

	res := providerFilter.Invoke(context.Background(), base.NewBaseInvoker(baseURL), rpcInvocation)
	assert.NotNil(t, res)
	require.NoError(t, res.Error())

	assert.NotPanics(t, func() {
		providerFilter.OnResponse(context.Background(), res, base.NewBaseInvoker(baseURL), rpcInvocation)
	})
}

// TestProviderFilterRejectsWithDefaultHandler checks that a request arriving
// while the application is closing fails with Unavailable under the default
// rejected execution handler, so the consumer's cluster can retry another
// provider instead of receiving an empty successful result.
func TestProviderFilterRejectsWithDefaultHandler(t *testing.T) {
	baseURL := common.NewURLWithOptions(common.WithParamsValue(constant.InterfaceKey, "greet.GreetService"))
	rpcInvocation := invocation.NewRPCInvocation("Greet", nil, nil)
	opt := graceful_shutdown.NewOptions()

	// A local filter, so the closing state does not leak into the package singleton.
	providerFilter := &providerGracefulShutdownFilter{}
	providerFilter.Set(constant.GracefulShutdownFilterShutdownConfig, opt.Shutdown)
	opt.Shutdown.Closing.Store(true)
	opt.Shutdown.RejectRequest.Store(true)

	res := providerFilter.Invoke(context.Background(), base.NewBaseInvoker(baseURL), rpcInvocation)
	require.Error(t, res.Error())
	assert.Equal(t, tri.CodeUnavailable, tri.CodeOf(res.Error()))

	res = providerFilter.OnResponse(context.Background(), res, base.NewBaseInvoker(baseURL), rpcInvocation)
	assert.Equal(t, "true", res.Attachment(constant.GracefulShutdownClosingKey, ""))
	assert.Equal(t, int32(0), opt.Shutdown.ProviderActiveCount.Load())
}

func TestProviderFilterAddsClosingFlagToEveryResultWhileClosing(t *testing.T) {
	opt := graceful_shutdown.NewOptions()
	providerFilter := &providerGracefulShutdownFilter{}
	providerFilter.Set(constant.GracefulShutdownFilterShutdownConfig, opt.Shutdown)
	opt.Shutdown.Closing.Store(true)
	baseURL := common.NewURLWithOptions(common.WithParamsValue(constant.InterfaceKey, "greet.GreetService"))
	rpcInvocation := invocation.NewRPCInvocation("GetUser", []any{"OK"}, map[string]any{})

	for _, tc := range []struct {
		name string
		res  result.Result
	}{
		{name: "success", res: &result.RPCResult{Rest: "ok"}},
		{name: "business error", res: &result.RPCResult{Err: errors.New("business failure")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := providerFilter.OnResponse(context.Background(), tc.res, base.NewBaseInvoker(baseURL), rpcInvocation)
			assert.Equal(t, "true", out.Attachment(constant.GracefulShutdownClosingKey, ""))
		})
	}
}

func TestProviderFilterRejectRequestWithoutClosingDoesNotAddClosingFlag(t *testing.T) {
	opt := graceful_shutdown.NewOptions()
	providerFilter := &providerGracefulShutdownFilter{}
	providerFilter.Set(constant.GracefulShutdownFilterShutdownConfig, opt.Shutdown)
	opt.Shutdown.RejectRequest.Store(true)
	baseURL := common.NewURLWithOptions(common.WithParamsValue(constant.InterfaceKey, "greet.GreetService"))
	rpcInvocation := invocation.NewRPCInvocation("GetUser", []any{"OK"}, map[string]any{})

	out := providerFilter.OnResponse(context.Background(), &result.RPCResult{Err: errors.New("Rejected")},
		base.NewBaseInvoker(baseURL), rpcInvocation)
	assert.Nil(t, out.Attachment(constant.GracefulShutdownClosingKey, nil))
}

func TestProviderFilterInvokeRecordsServiceError(t *testing.T) {
	extension.SetRejectedExecutionHandler("service-error-rejecting-test", func() filter.RejectedExecutionHandler {
		return &TestRejectedExecutionHandler{}
	})
	extension.SetRejectedExecutionHandler("service-error-answering-test", func() filter.RejectedExecutionHandler {
		return &answeringRejectedExecutionHandler{}
	})

	for name, tc := range map[string]struct {
		handler string
		reject  bool
		marked  bool
	}{
		"rejected while closing": {handler: "service-error-rejecting-test", reject: true, marked: true},
		"handler answers":        {handler: "service-error-answering-test", reject: true},
		"not rejecting":          {handler: "service-error-rejecting-test"},
	} {
		t.Run(name, func(t *testing.T) {
			opt := graceful_shutdown.NewOptions()
			opt.Shutdown.RejectRequestHandler = tc.handler
			opt.Shutdown.RejectRequest.Store(tc.reject)

			providerFilter := &providerGracefulShutdownFilter{}
			providerFilter.Set(constant.GracefulShutdownFilterShutdownConfig, opt.Shutdown)

			baseURL := common.NewURLWithOptions(common.WithParams(url.Values{}))
			inv := invocation.NewRPCInvocation("GetUser", []any{"OK"}, make(map[string]any))
			ctx, marked := rpcerror.WithServiceErrorRecorder(context.Background(), inv)

			res := providerFilter.Invoke(ctx, base.NewBaseInvoker(baseURL), inv)
			assert.Equal(t, tc.marked, marked())
			if tc.marked {
				assert.Error(t, res.Error())
			} else {
				assert.NoError(t, res.Error())
			}
		})
	}
}

type answeringRejectedExecutionHandler struct{}

func (handler *answeringRejectedExecutionHandler) RejectedExecution(url *common.URL,
	_ base.Invocation) result.Result {
	return &result.RPCResult{Rest: "ok"}
}

func TestConsumerMarksClosingFromProviderClosingError(t *testing.T) {
	consumer := &consumerGracefulShutdownFilter{}
	baseURL := common.NewURLWithOptions(common.WithParams(url.Values{}),
		common.WithParamsValue(constant.InterfaceKey, "greet.GreetService"))
	invoker := base.NewBaseInvoker(baseURL)
	inv := invocation.NewRPCInvocation("Greet", nil, nil)

	// What a Dubbo consumer decodes from a status 70 shutdown rejection.
	res := &result.RPCResult{Err: errors.New(
		"java exception:unavailable: provider is closing: the invocation was rejected by the provider")}
	consumer.OnResponse(context.Background(), res, invoker, inv)
	assert.True(t, consumer.isClosingInvoker(invoker))

	// A plain rejection (TPS / execute limit) must not mark closing.
	assert.False(t, isClosingError(errors.New(
		"java exception:unavailable: the invocation was rejected by the provider")))
}
