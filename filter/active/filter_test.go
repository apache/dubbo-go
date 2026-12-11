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
	"errors"
	"testing"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.uber.org/mock/gomock"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
	"dubbo.apache.org/dubbo-go/v3/protocol/mock"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
)

func TestFilterInvoke(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
	}{
		{name: "success"},
		{name: "failure", err: errors.New("RPC failure")},
	} {
		t.Run(test.name, func(t *testing.T) {
			url, err := common.NewURL("dubbo://127.0.0.1:20000/ActiveStatusService")
			require.NoError(t, err)
			t.Cleanup(base.CleanAllStatus)
			t.Cleanup(base.RetainURLStatus(url))

			ctx := context.Background()
			inv := invocation.NewRPCInvocation("test", nil, nil)
			want := &result.RPCResult{Err: test.err}
			invoker := mock.NewMockInvoker(gomock.NewController(t))
			invoker.EXPECT().GetURL().Return(url)
			invoker.EXPECT().Invoke(ctx, inv).DoAndReturn(func(context.Context, base.Invocation) result.Result {
				assert.Equal(t, int32(1), base.GetURLStatus(url).GetActive())
				assert.Equal(t, int32(1), base.GetMethodActive(url, inv.MethodName()))
				return want
			})

			filter := activeFilter{}
			res := filter.Invoke(ctx, invoker, inv)
			assert.Same(t, want, filter.OnResponse(ctx, res, invoker, inv))
			for _, status := range []*base.RPCStatus{base.GetURLStatus(url), base.GetMethodStatus(url, inv.MethodName())} {
				assert.Zero(t, status.GetActive())
				assert.Equal(t, int32(1), status.GetTotal())
				if test.err != nil {
					assert.Equal(t, int32(1), status.GetFailed())
					assert.Equal(t, int32(1), status.GetSuccessiveRequestFailureCount())
					assert.NotZero(t, status.GetLastRequestFailedTimestamp())
				} else {
					assert.Zero(t, status.GetFailed())
				}
			}
		})
	}
}

func TestFilterInvokeCompletesDetachedStatus(t *testing.T) {
	url, err := common.NewURL("dubbo://127.0.0.1:20000/ActiveStatusService")
	require.NoError(t, err)
	t.Cleanup(base.CleanAllStatus)
	releaseOld := base.RetainURLStatus(url)

	ctx := context.Background()
	inv := invocation.NewRPCInvocation("test", nil, nil)
	filter := activeFilter{}
	newInvoker := base.NewBaseInvoker(url)
	oldInvoker := mock.NewMockInvoker(gomock.NewController(t))
	oldInvoker.EXPECT().GetURL().Return(url)
	oldService := base.GetURLStatus(url)
	oldMethod := base.GetMethodStatus(url, inv.MethodName())
	oldInvoker.EXPECT().Invoke(ctx, inv).DoAndReturn(func(context.Context, base.Invocation) result.Result {
		require.Equal(t, int32(1), oldService.GetActive())
		require.Equal(t, int32(1), oldMethod.GetActive())
		releaseOld()
		t.Cleanup(base.RetainURLStatus(url))

		// A replacement can record its own attempt on the same invocation before the old one returns.
		res := filter.Invoke(ctx, newInvoker, inv)
		filter.OnResponse(ctx, res, newInvoker, inv)
		return &result.RPCResult{}
	})

	res := filter.Invoke(ctx, oldInvoker, inv)
	filter.OnResponse(ctx, res, oldInvoker, inv)

	for _, status := range []*base.RPCStatus{oldService, oldMethod} {
		assert.Zero(t, status.GetActive())
		assert.Equal(t, int32(1), status.GetTotal())
	}
	for _, status := range []*base.RPCStatus{base.GetURLStatus(url), base.GetMethodStatus(url, inv.MethodName())} {
		assert.Zero(t, status.GetActive())
		assert.Equal(t, int32(1), status.GetTotal())
	}
}

func TestFilterInvokeNilAndPanic(t *testing.T) {
	url, err := common.NewURL("dubbo://127.0.0.1:20000/ActiveStatusService")
	require.NoError(t, err)
	t.Cleanup(base.RetainURLStatus(url))
	filter := activeFilter{}
	ctx := context.Background()
	inv := struct{ base.Invocation }{invocation.NewRPCInvocation("test", nil, nil)}
	for _, res := range []result.Result{nil, (*result.RPCResult)(nil)} {
		invoker := mock.NewMockInvoker(gomock.NewController(t))
		invoker.EXPECT().GetURL().Return(url)
		invoker.EXPECT().Invoke(ctx, inv).Return(res)
		assert.Nil(t, filter.Invoke(ctx, invoker, inv))
	}
	invoker := mock.NewMockInvoker(gomock.NewController(t))
	invoker.EXPECT().GetURL().Return(url)
	invoker.EXPECT().Invoke(ctx, inv).Do(func(context.Context, base.Invocation) {
		panic("downstream")
	})
	assert.PanicsWithValue(t, "downstream", func() { filter.Invoke(ctx, invoker, inv) })
	status := base.GetMethodStatus(url, "test")
	assert.Zero(t, status.GetActive())
	assert.Equal(t, int32(3), status.GetFailed())

	invoker.EXPECT().GetURL().Return(nil)
	want := &result.RPCResult{}
	invoker.EXPECT().Invoke(ctx, inv).Return(want)
	assert.Same(t, want, filter.Invoke(ctx, invoker, inv))
}
