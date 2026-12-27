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

package tps

import (
	"context"
	"errors"
	"net/url"
	"testing"
	"time"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.uber.org/mock/gomock"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/common/rpcerror"
	"dubbo.apache.org/dubbo-go/v3/filter"
	"dubbo.apache.org/dubbo-go/v3/filter/handler"
	"dubbo.apache.org/dubbo-go/v3/filter/tps/limiter"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
	tri "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol"
)

func TestTpsLimitFilterInvokeWithNoTpsLimiter(t *testing.T) {
	tpsFilter := &tpsLimitFilter{}
	invokeUrl := common.NewURLWithOptions(
		common.WithParams(url.Values{}),
		common.WithParamsValue(constant.TPSLimiterKey, ""))
	attch := make(map[string]any)

	invokeResult := tpsFilter.Invoke(context.Background(),
		base.NewBaseInvoker(invokeUrl),
		invocation.NewRPCInvocation("MethodName",
			[]any{"OK"}, attch))
	require.NoError(t, invokeResult.Error())
	assert.Nil(t, invokeResult.Result())
}

func TestGenericFilterInvokeWithDefaultTpsLimiter(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()
	mockLimiter := limiter.NewMockTpsLimiter(ctrl)
	mockLimiter.EXPECT().IsAllowable(gomock.Any(), gomock.Any()).Return(true).Times(1)
	extension.SetTpsLimiter(constant.DefaultKey, func() filter.TpsLimiter {
		return mockLimiter
	})

	tpsFilter := &tpsLimitFilter{}
	invokeUrl := common.NewURLWithOptions(
		common.WithParams(url.Values{}),
		common.WithParamsValue(constant.TPSLimiterKey, constant.DefaultKey))
	attch := make(map[string]any)

	invokeResult := tpsFilter.Invoke(context.Background(),
		base.NewBaseInvoker(invokeUrl),
		invocation.NewRPCInvocation("MethodName",
			[]any{"OK"}, attch))
	require.NoError(t, invokeResult.Error())
	assert.Nil(t, invokeResult.Result())
}

func TestGenericFilterInvokeWithDefaultTpsLimiterNotAllow(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()
	mockLimiter := limiter.NewMockTpsLimiter(ctrl)
	mockLimiter.EXPECT().IsAllowable(gomock.Any(), gomock.Any()).Return(false).Times(1)
	extension.SetTpsLimiter(constant.DefaultKey, func() filter.TpsLimiter {
		return mockLimiter
	})

	mockResult := &result.RPCResult{}
	mockRejectedHandler := handler.NewMockRejectedExecutionHandler(ctrl)
	mockRejectedHandler.EXPECT().RejectedExecution(gomock.Any(), gomock.Any()).Return(mockResult).Times(1)

	extension.SetRejectedExecutionHandler(constant.DefaultKey, func() filter.RejectedExecutionHandler {
		return mockRejectedHandler
	})
	t.Cleanup(func() {
		extension.SetRejectedExecutionHandler(constant.DefaultKey, handler.GetOnlyLogRejectedExecutionHandler)
	})

	tpsFilter := &tpsLimitFilter{}
	invokeUrl := common.NewURLWithOptions(
		common.WithParams(url.Values{}),
		common.WithParamsValue(constant.TPSLimiterKey, constant.DefaultKey))
	attch := make(map[string]any)

	invokeResult := tpsFilter.Invoke(context.Background(),
		base.NewBaseInvoker(invokeUrl),
		invocation.NewRPCInvocation("MethodName", []any{"OK"}, attch))
	require.NoError(t, invokeResult.Error())
	assert.Nil(t, invokeResult.Result())
}

// TestTpsLimitFilterRejectedFails checks that a call rejected by the TPS limiter
// fails with Unavailable under the default rejected execution handler.
func TestTpsLimitFilterRejectedFails(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockLimiter := limiter.NewMockTpsLimiter(ctrl)
	mockLimiter.EXPECT().IsAllowable(gomock.Any(), gomock.Any()).Return(false).Times(1)
	extension.SetTpsLimiter("rejected-fails-test", func() filter.TpsLimiter {
		return mockLimiter
	})

	invokeURL := common.NewURLWithOptions(
		common.WithParams(url.Values{}),
		common.WithParamsValue(constant.InterfaceKey, "greet.GreetService"),
		common.WithParamsValue(constant.TPSLimiterKey, "rejected-fails-test"))

	res := (&tpsLimitFilter{}).Invoke(context.Background(), base.NewBaseInvoker(invokeURL),
		invocation.NewRPCInvocation("Greet", nil, nil))
	require.Error(t, res.Error())
	assert.Equal(t, tri.CodeUnavailable, tri.CodeOf(res.Error()))
}

type plainErrRejectedHandler struct {
	err error
}

func (h *plainErrRejectedHandler) RejectedExecution(_ *common.URL, _ base.Invocation) result.Result {
	return &result.RPCResult{Err: h.err}
}

func completedKind(t *testing.T, o *rpcerror.Observation, err error) rpcerror.Kind {
	t.Helper()
	got := make(chan rpcerror.Completion, 1)
	o.OnComplete(func(c rpcerror.Completion) { got <- c })
	o.FinishInvoke(err, true)
	select {
	case c := <-got:
		return c.Kind
	case <-time.After(time.Second):
		t.Fatal("observation did not complete")
		return rpcerror.KindUnknown
	}
}

func TestTpsLimitFilterRejectedRecordsLimitKind(t *testing.T) {
	t.Run("default handler", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		mockLimiter := limiter.NewMockTpsLimiter(ctrl)
		mockLimiter.EXPECT().IsAllowable(gomock.Any(), gomock.Any()).Return(false).Times(1)
		extension.SetTpsLimiter("rejected-kind-default-test", func() filter.TpsLimiter {
			return mockLimiter
		})

		invokeURL := common.NewURLWithOptions(
			common.WithParams(url.Values{}),
			common.WithParamsValue(constant.InterfaceKey, "greet.GreetService"),
			common.WithParamsValue(constant.TPSLimiterKey, "rejected-kind-default-test"))

		ctx, o := rpcerror.WithObservation(context.Background())
		res := (&tpsLimitFilter{}).Invoke(ctx, base.NewBaseInvoker(invokeURL),
			invocation.NewRPCInvocation("Greet", nil, nil))
		require.Error(t, res.Error())
		assert.Equal(t, tri.CodeUnavailable, tri.CodeOf(res.Error()))
		assert.Equal(t, rpcerror.KindLimit, completedKind(t, o, res.Error()))
	})

	t.Run("custom handler returning plain error", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		mockLimiter := limiter.NewMockTpsLimiter(ctrl)
		mockLimiter.EXPECT().IsAllowable(gomock.Any(), gomock.Any()).Return(false).Times(1)
		extension.SetTpsLimiter("rejected-kind-custom-test", func() filter.TpsLimiter {
			return mockLimiter
		})

		plainErr := errors.New("custom tps rejected")
		extension.SetRejectedExecutionHandler("plain-err-tps-kind-test", func() filter.RejectedExecutionHandler {
			return &plainErrRejectedHandler{err: plainErr}
		})

		invokeURL := common.NewURLWithOptions(
			common.WithParams(url.Values{}),
			common.WithParamsValue(constant.InterfaceKey, "greet.GreetService"),
			common.WithParamsValue(constant.TPSLimiterKey, "rejected-kind-custom-test"),
			common.WithParamsValue(constant.TPSRejectedExecutionHandlerKey, "plain-err-tps-kind-test"))

		ctx, o := rpcerror.WithObservation(context.Background())
		res := (&tpsLimitFilter{}).Invoke(ctx, base.NewBaseInvoker(invokeURL),
			invocation.NewRPCInvocation("Greet", nil, nil))
		require.Same(t, plainErr, res.Error())
		assert.Equal(t, rpcerror.KindLimit, completedKind(t, o, res.Error()))
	})
}
