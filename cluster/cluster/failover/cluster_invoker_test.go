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

package failover

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.uber.org/mock/gomock"
)

import (
	clusterpkg "dubbo.apache.org/dubbo-go/v3/cluster/cluster"
	"dubbo.apache.org/dubbo-go/v3/cluster/directory"
	"dubbo.apache.org/dubbo-go/v3/cluster/directory/static"
	"dubbo.apache.org/dubbo-go/v3/cluster/loadbalance/random"
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/common/rpcerror"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
	"dubbo.apache.org/dubbo-go/v3/protocol/mock"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
	tri "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol"
)

var broadcastUrl, _ = common.NewURL(
	fmt.Sprintf("dubbo://%s:%d/com.ikurento.user.UserProvider", constant.LocalHostValue, constant.DefaultPort))

func registerFailover(mockInvokers ...*mock.MockInvoker) base.Invoker {
	extension.SetLoadbalance("random", random.NewRandomLoadBalance)

	invokers := []base.Invoker{}
	for _, ivk := range mockInvokers {
		invokers = append(invokers, ivk)
		ivk.EXPECT().GetURL().Return(broadcastUrl).AnyTimes()
	}
	staticDir := static.NewDirectory(invokers)

	cluster := newFailoverClusterInvoker(staticDir)
	return cluster
}

func TestBroadcastInvokeSuccess(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	invokers := make([]*mock.MockInvoker, 0)

	mockResult := &result.RPCResult{Rest: clusterpkg.Rest{Tried: 0, Success: true}}
	for range 3 {
		invoker := mock.NewMockInvoker(ctrl)
		invokers = append(invokers, invoker)
		invoker.EXPECT().Invoke(gomock.Any(), gomock.Any()).Return(mockResult).AnyTimes()
		invoker.EXPECT().IsAvailable().Return(true).AnyTimes() // Mock IsAvailable to return true
	}

	clusterInvoker := registerFailover(invokers...)

	result := clusterInvoker.Invoke(context.Background(), &invocation.RPCInvocation{})
	assert.Equal(t, mockResult, result)
}

func TestBroadcastInvokeFailedOver(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	invokers := make([]*mock.MockInvoker, 0)

	mockResult := &result.RPCResult{Rest: clusterpkg.Rest{Tried: 0, Success: true}}
	mockFailedResult := &result.RPCResult{Err: errors.New("just failed")}

	// Create 10 invokers that return a successful result
	for range 10 {
		invoker := mock.NewMockInvoker(ctrl)
		invokers = append(invokers, invoker)
		invoker.EXPECT().IsAvailable().Return(true).AnyTimes() // Mock IsAvailable to return true
		invoker.EXPECT().Invoke(gomock.Any(), gomock.Any()).Return(mockResult).AnyTimes()
	}

	// Create 1 invoker that returns a failed result
	{
		invoker := mock.NewMockInvoker(ctrl)
		invokers = append(invokers, invoker)
		invoker.EXPECT().IsAvailable().Return(false).AnyTimes() // Mock IsAvailable to return true
		invoker.EXPECT().Invoke(gomock.Any(), gomock.Any()).Return(mockFailedResult).AnyTimes()
	}

	// Create 10 more invokers that return successful results
	for range 10 {
		invoker := mock.NewMockInvoker(ctrl)
		invokers = append(invokers, invoker)
		invoker.EXPECT().IsAvailable().Return(true).AnyTimes() // Mock IsAvailable to return true
		invoker.EXPECT().Invoke(gomock.Any(), gomock.Any()).Return(mockResult).AnyTimes()
	}

	// Register the clusterInvoker
	clusterInvoker := registerFailover(invokers...)

	// Perform the invocation
	result := clusterInvoker.Invoke(context.Background(), &invocation.RPCInvocation{})

	// Assert that the result is the same as the failed result
	assert.NoError(t, result.Error())
}

func TestBroadcastInvokeFailed(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	invokers := make([]*mock.MockInvoker, 0)

	mockFailedResult := &result.RPCResult{Err: errors.New("just failed")}

	// Create 1 invoker that returns a failed result
	{
		invoker := mock.NewMockInvoker(ctrl)
		invokers = append(invokers, invoker)
		invoker.EXPECT().IsAvailable().Return(true).AnyTimes() // Mock IsAvailable to return true
		invoker.EXPECT().Invoke(gomock.Any(), gomock.Any()).Return(mockFailedResult).AnyTimes()
	}

	// Register the clusterInvoker
	clusterInvoker := registerFailover(invokers...)

	// Perform the invocation
	result := clusterInvoker.Invoke(context.Background(), &invocation.RPCInvocation{})

	// Assert that the result is the same as the failed result
	assert.Equal(t, mockFailedResult.Err, result.Error())
}

func TestBroadcastInvokeFailedNoServer(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	invokers := make([]*mock.MockInvoker, 0)

	mockFailedResult := &result.RPCResult{Err: errors.New("just failed")}

	// Create 1 invoker that returns a failed result
	{
		invoker := mock.NewMockInvoker(ctrl)
		invokers = append(invokers, invoker)
		invoker.EXPECT().IsAvailable().Return(false).AnyTimes() // Mock IsAvailable to return true
		invoker.EXPECT().Invoke(gomock.Any(), gomock.Any()).Return(mockFailedResult).AnyTimes()
	}

	// Register the clusterInvoker
	clusterInvoker := registerFailover(invokers...)

	// Perform the invocation
	result := clusterInvoker.Invoke(context.Background(), &invocation.RPCInvocation{})

	// Assert that the result is the same as the failed result
	assert.Equal(t, "failed to invoke the method  of the service com.ikurento.user.UserProvider .No provider is available because can't connect server", result.Error().Error())
}

func TestGetRetries(t *testing.T) {
	url, _ := common.NewURL("dubbo://127.0.0.1:20000/com.example.Service?retries=4")
	ctrl := gomock.NewController(t)
	ivk := mock.NewMockInvoker(ctrl)
	ivk.EXPECT().GetURL().Return(url).AnyTimes()
	invokers := []base.Invoker{ivk}
	inv := func(retries string) base.Invocation {
		return invocation.NewRPCInvocationWithOptions(invocation.WithMethodName("Say"),
			invocation.WithAttachments(map[string]any{constant.RetriesKey: retries}))
	}

	assert.Equal(t, 2, getRetries(invokers, "Say", inv("2")))
	assert.Equal(t, 4, getRetries(invokers, "Say", inv("")), "an empty attachment falls back to the URL")
	assert.Equal(t, 4, getRetries(invokers, "Say", inv("x")), "an invalid attachment falls back to the URL")
}

type retryEvents []string

func (e *retryEvents) NoProvider() { *e = append(*e, "no provider") }

func (e *retryEvents) Select(attempt int, _, _ string) {
	*e = append(*e, fmt.Sprintf("select %d", attempt))
}

func (e *retryEvents) Retry(attempt int, _ error) {
	*e = append(*e, fmt.Sprintf("retry %d", attempt))
}

func TestFailoverSkipsDoneContext(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	expired, stop := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer stop()
	for _, ctx := range []context.Context{canceled, expired} {
		t.Run(ctx.Err().Error(), func(t *testing.T) {
			inv := &invocation.RPCInvocation{}
			var events retryEvents
			provider := mock.NewMockInvoker(gomock.NewController(t))
			cluster := registerFailover(provider).(*failoverClusterInvoker)
			dir := &cancelingDirectory{Directory: cluster.Directory}
			cluster.Directory = dir
			res := cluster.Invoke(clusterpkg.WithDiagnostics(ctx, inv, &events), inv)
			require.ErrorIs(t, res.Error(), ctx.Err())
			assert.Zero(t, dir.calls)
			assert.Empty(t, events)
		})
	}
}

func TestFailoverStopsWhenContextCanceled(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"success", nil},
		{"transport failure", errors.New("connection closed")},
		{"unavailable", tri.NewError(tri.CodeUnavailable, nil)},
		{"timeout", context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			first := &result.RPCResult{Err: tc.err, Attrs: map[string]any{"key": "value"}}
			provider := mock.NewMockInvoker(gomock.NewController(t))
			provider.EXPECT().IsAvailable().Return(true).AnyTimes()
			provider.EXPECT().Invoke(gomock.Any(), gomock.Any()).DoAndReturn(func(ctx context.Context, inv base.Invocation) result.Result {
				assert.False(t, base.IsRetryAttempt(ctx, inv))
				cancel()
				return first
			})
			inv := &invocation.RPCInvocation{}
			var events retryEvents
			got := registerFailover(provider).Invoke(clusterpkg.WithDiagnostics(ctx, inv, &events), inv)
			require.Same(t, first, got)
			assert.Equal(t, retryEvents{"select 1"}, events)
		})
	}
}

func TestFailoverStopsOnNonRetryableError(t *testing.T) {
	cause := errors.New("failure")
	biz := tri.NewWireError(tri.CodeBizError, cause)
	cases := map[string]error{
		"wire business":                         biz,
		"wire business with conflicting status": errors.Join(biz, tri.NewError(tri.CodeUnavailable, cause)),
		"wrapped argument":                      fmt.Errorf("wrapped: %w", tri.NewWireError(tri.CodeInvalidArgument, cause)),
		"business kind":                         rpcerror.WithKind(cause, rpcerror.KindBusiness),
		"codec kind":                            rpcerror.WithKind(cause, rpcerror.KindCodec),
		"local codec":                           rpcerror.Mark(cause, rpcerror.Codec),
		"canceled":                              context.Canceled,
		"wrapped cancellation":                  fmt.Errorf("wrapped: %w", context.Canceled),
	}
	for _, code := range []tri.Code{
		tri.CodeCanceled, tri.CodeInvalidArgument, tri.CodeNotFound, tri.CodeAlreadyExists,
		tri.CodePermissionDenied, tri.CodeFailedPrecondition, tri.CodeOutOfRange,
		tri.CodeDataLoss, tri.CodeUnauthenticated, tri.CodeBizError,
	} {
		cases["triple "+code.String()] = tri.NewError(code, cause)
	}
	for name, err := range cases {
		t.Run(name, func(t *testing.T) {
			provider := mock.NewMockInvoker(gomock.NewController(t))
			provider.EXPECT().IsAvailable().Return(true).AnyTimes()
			first := &result.RPCResult{Err: err}
			provider.EXPECT().Invoke(gomock.Any(), gomock.Any()).Return(first)
			inv := &invocation.RPCInvocation{}
			var events retryEvents
			ctx := clusterpkg.WithDiagnostics(context.Background(), inv, &events)
			got := registerFailover(provider).Invoke(ctx, inv)
			require.Same(t, first, got)
			require.ErrorIs(t, got.Error(), err)
			assert.Equal(t, retryEvents{"select 1"}, events)
		})
	}
}

func TestFailoverRetriesRetryableErrors(t *testing.T) {
	cause := errors.New("permission denied")
	for name, err := range map[string]error{
		"unclassified":       cause,
		"network":            rpcerror.Mark(cause, rpcerror.Network),
		"closed":             base.ErrClientClosed,
		"destroyed":          base.ErrDestroyedInvoker,
		"limit":              rpcerror.WithKind(cause, rpcerror.KindLimit),
		"unknown":            tri.NewError(tri.CodeUnknown, cause),
		"internal":           tri.NewError(tri.CodeInternal, cause),
		"aborted":            tri.NewError(tri.CodeAborted, cause),
		"exhausted":          tri.NewError(tri.CodeResourceExhausted, cause),
		"unavailable":        tri.NewError(tri.CodeUnavailable, context.Canceled),
		"unimplemented":      tri.NewError(tri.CodeUnimplemented, cause),
		"wire unimplemented": tri.NewWireError(tri.CodeUnimplemented, cause),
		"attempt timeout":    context.DeadlineExceeded,
		"wrapped timeout":    fmt.Errorf("wrapped: %w", context.DeadlineExceeded),
		"read timeout":       rpcerror.WithKind(cause, rpcerror.KindTimeout),
		"local deadline":     tri.NewError(tri.CodeDeadlineExceeded, cause),
		"remote deadline":    tri.NewWireError(tri.CodeDeadlineExceeded, cause),
	} {
		t.Run(name, func(t *testing.T) {
			provider := mock.NewMockInvoker(gomock.NewController(t))
			provider.EXPECT().IsAvailable().Return(true).AnyTimes()
			provider.EXPECT().Invoke(gomock.Any(), gomock.Any()).Return(&result.RPCResult{Err: err})
			provider.EXPECT().Invoke(gomock.Any(), gomock.Any()).Return(&result.RPCResult{})
			inv := &invocation.RPCInvocation{}
			var events retryEvents
			ctx := clusterpkg.WithDiagnostics(context.Background(), inv, &events)
			require.NoError(t, registerFailover(provider).Invoke(ctx, inv).Error())
			assert.Equal(t, retryEvents{"select 1", "retry 2", "select 2"}, events)
		})
	}
}

type cancelingDirectory struct {
	directory.Directory
	cancel context.CancelFunc
	calls  int
}

func (d *cancelingDirectory) List(inv base.Invocation) []base.Invoker {
	d.calls++
	if d.cancel != nil {
		d.cancel()
		return nil
	}
	return d.Directory.List(inv)
}

func TestFailoverCanceledDuringRetryRouting(t *testing.T) {
	for _, phase := range []string{"list", "select"} {
		t.Run(phase, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			provider := mock.NewMockInvoker(gomock.NewController(t))
			cluster := registerFailover(provider).(*failoverClusterInvoker)
			dir := &cancelingDirectory{Directory: cluster.Directory}
			cluster.Directory = dir
			first := &result.RPCResult{Err: errors.New("connection closed")}
			provider.EXPECT().IsAvailable().Return(true)
			provider.EXPECT().Invoke(gomock.Any(), gomock.Any()).DoAndReturn(func(context.Context, base.Invocation) result.Result {
				if phase == "list" {
					dir.cancel = cancel
				}
				return first
			})
			if phase == "select" {
				provider.EXPECT().IsAvailable().DoAndReturn(func() bool {
					cancel()
					return true
				})
			}
			inv := &invocation.RPCInvocation{}
			var events retryEvents
			got := cluster.Invoke(clusterpkg.WithDiagnostics(ctx, inv, &events), inv)
			require.ErrorIs(t, ctx.Err(), context.Canceled)
			require.Same(t, first, got)
			assert.Equal(t, retryEvents{"select 1"}, events)
		})
	}
}

func TestFailoverStopsOnSecondAttempt(t *testing.T) {
	for _, nilContext := range []bool{false, true} {
		t.Run(fmt.Sprintf("nil context=%t", nilContext), func(t *testing.T) {
			provider := mock.NewMockInvoker(gomock.NewController(t))
			provider.EXPECT().IsAvailable().Return(true).AnyTimes()
			last := &result.RPCResult{Err: tri.NewWireError(tri.CodePermissionDenied, nil)}
			var marks []bool
			provider.EXPECT().Invoke(gomock.Any(), gomock.Any()).DoAndReturn(func(ctx context.Context, inv base.Invocation) result.Result {
				marks = append(marks, base.IsRetryAttempt(ctx, inv))
				if len(marks) == 1 {
					return &result.RPCResult{Err: errors.New("connection closed")}
				}
				return last
			}).Times(2)
			inv := &invocation.RPCInvocation{}
			var events retryEvents
			var ctx context.Context
			if !nilContext {
				ctx = clusterpkg.WithDiagnostics(context.Background(), inv, &events)
			}
			require.Same(t, last, registerFailover(provider).Invoke(ctx, inv))
			assert.Equal(t, []bool{false, true}, marks)
			if !nilContext {
				assert.Equal(t, retryEvents{"select 1", "retry 2", "select 2"}, events)
			}
		})
	}
}
