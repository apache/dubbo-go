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

package adaptivesvc

import (
	"context"
	"testing"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.uber.org/mock/gomock"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/filter/adaptivesvc/limiter"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
	"dubbo.apache.org/dubbo-go/v3/protocol/mock"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
)

type mockUpdater struct {
	called bool
}

func (m *mockUpdater) DoUpdate() error {
	m.called = true
	return nil
}

func (m *mockUpdater) Report(_ uint64) {}

func TestAdaptiveServiceProviderFilter_Invoke(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	u, _ := common.NewURL("dubbo://127.0.0.1:20000/com.test.Service")
	methodName := "GetInfo"
	filter := newAdaptiveServiceProviderFilter()

	t.Run("AdaptiveDisabled", func(t *testing.T) {
		invoc := invocation.NewRPCInvocation(methodName, nil, nil)
		invoker := mock.NewMockInvoker(ctrl)
		invoker.EXPECT().Invoke(gomock.Any(), gomock.Any()).Return(&result.RPCResult{Rest: "ok"})

		res := filter.Invoke(context.Background(), invoker, invoc)
		assert.NoError(t, res.Error())
	})

	t.Run("AdaptiveEnabled_AcquireSuccess", func(t *testing.T) {
		invoc := invocation.NewRPCInvocation(methodName, nil, map[string]any{
			constant.AdaptiveServiceEnabledKey: constant.AdaptiveServiceIsEnabled,
		})
		invoker := mock.NewMockInvoker(ctrl)
		invoker.EXPECT().GetURL().Return(u).AnyTimes()
		invoker.EXPECT().Invoke(gomock.Any(), gomock.Any()).Return(&result.RPCResult{Rest: "ok"})

		res := filter.Invoke(context.Background(), invoker, invoc)
		require.NoError(t, res.Error())

		updater, _ := invoc.GetAttribute(constant.AdaptiveServiceUpdaterKey)
		assert.NotNil(t, updater)
	})

	t.Run("AdaptiveEnabled_PanicReleasesSlot", func(t *testing.T) {
		const panicMethod = "PanicMethod"
		newInvocation := func() *invocation.RPCInvocation {
			return invocation.NewRPCInvocation(panicMethod, nil, map[string]any{
				constant.AdaptiveServiceEnabledKey: constant.AdaptiveServiceIsEnabled,
			})
		}
		invoker := mock.NewMockInvoker(ctrl)
		invoker.EXPECT().GetURL().Return(u).AnyTimes()
		invoker.EXPECT().Invoke(gomock.Any(), gomock.Any()).DoAndReturn(
			func(context.Context, base.Invocation) result.Result { panic("handler failed") })

		// the panic still reaches the caller
		assert.PanicsWithValue(t, "handler failed", func() {
			filter.Invoke(context.Background(), invoker, newInvocation())
		})

		l, err := limiterMapperSingleton.getMethodLimiter(u, panicMethod)
		require.NoError(t, err)
		assert.Zero(t, l.Inflight())

		// a call that returns is released once, by OnResponse
		invoker.EXPECT().Invoke(gomock.Any(), gomock.Any()).Return(&result.RPCResult{Rest: "ok"})
		invoc := newInvocation()
		res := filter.Invoke(context.Background(), invoker, invoc)
		assert.Equal(t, uint64(1), l.Inflight())
		filter.OnResponse(context.Background(), res, invoker, invoc)
		assert.Zero(t, l.Inflight())
	})
}

func TestAdaptiveServiceProviderFilter_OnResponse(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	u, _ := common.NewURL("dubbo://127.0.0.1:20000/com.test.Service")
	methodName := "GetInfo"
	filter := newAdaptiveServiceProviderFilter()

	t.Run("DisabledInResponse", func(t *testing.T) {
		invoc := invocation.NewRPCInvocation(methodName, nil, nil)
		res := &result.RPCResult{Rest: "ok"}
		invoker := mock.NewMockInvoker(ctrl)

		ret := filter.OnResponse(context.Background(), res, invoker, invoc)
		assert.Equal(t, res, ret)
	})

	t.Run("InterruptedErrorShouldSkip", func(t *testing.T) {
		invoc := invocation.NewRPCInvocation(methodName, nil, map[string]any{
			constant.AdaptiveServiceEnabledKey: constant.AdaptiveServiceIsEnabled,
		})
		updater := &mockUpdater{}
		invoc.SetAttribute(constant.AdaptiveServiceUpdaterKey, updater)
		res := &result.RPCResult{Err: wrapErrAdaptiveSvcInterrupted("limit exceeded")}
		invoker := mock.NewMockInvoker(ctrl)

		ret := filter.OnResponse(context.Background(), res, invoker, invoc)
		assert.Equal(t, res, ret)
		assert.True(t, isErrAdaptiveSvcInterrupted(ret.Error()))
		assert.False(t, updater.called)
	})

	t.Run("EnabledOnlyInResponseShouldSkip", func(t *testing.T) {
		invoc := invocation.NewRPCInvocation(methodName, nil, nil)
		res := &result.RPCResult{Rest: "ok"}
		res.AddAttachment(constant.AdaptiveServiceEnabledKey, constant.AdaptiveServiceIsEnabled)
		invoker := mock.NewMockInvoker(ctrl)

		ret := filter.OnResponse(context.Background(), res, invoker, invoc)
		require.NoError(t, ret.Error())
		assert.Nil(t, ret.Attachment(constant.AdaptiveServiceRemainingKey, nil))
	})

	// Triple IDL handlers return results that carry only the attachments
	// written by the handler, so the flag lives on the request alone.
	t.Run("SuccessWithAttachments", func(t *testing.T) {
		invoc := invocation.NewRPCInvocation(methodName, nil, map[string]any{
			constant.AdaptiveServiceEnabledKey: []string{constant.AdaptiveServiceIsEnabled},
		})
		updater := &mockUpdater{}
		invoc.SetAttribute(constant.AdaptiveServiceUpdaterKey, updater)

		res := &result.RPCResult{Rest: "ok"}

		invoker := mock.NewMockInvoker(ctrl)
		invoker.EXPECT().GetURL().Return(u).AnyTimes()

		_, _ = limiterMapperSingleton.newAndSetMethodLimiter(u, methodName, limiter.HillClimbingLimiter)

		ret := filter.OnResponse(context.Background(), res, invoker, invoc)

		require.NoError(t, ret.Error())
		assert.NotEmpty(t, ret.Attachment(constant.AdaptiveServiceRemainingKey, ""))
		assert.NotEmpty(t, ret.Attachment(constant.AdaptiveServiceInflightKey, ""))
		assert.True(t, updater.called)
	})
}
