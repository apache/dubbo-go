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

package forking

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

import (
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/cluster/directory/static"
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
	tri "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol"
)

type testStream struct {
	tri.StreamingClientConn
	closed int
}

func (s *testStream) Conn() (tri.StreamingClientConn, error) { return s, nil }

func (s *testStream) CloseResponse() error {
	s.closed++
	return nil
}

func streamInvocation() base.Invocation {
	inv := invocation.NewRPCInvocation("Chat", nil, nil)
	inv.SetAttribute(constant.CallTypeKey, constant.CallBidiStream)
	return inv
}

func TestForkingStreamLifetime(t *testing.T) {
	for _, end := range []string{"close", "cancel", "deadline"} {
		t.Run(end, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				defer cancel()
				url, err := common.NewURL("tri://127.0.0.1:20000/test.Service?forks=-1&timeout=1s")
				require.NoError(t, err)
				kept, discarded := new(testStream), new(testStream)
				var winnerCtx context.Context
				var finish func(error)
				started := make(chan struct{})
				late := &contextTestInvoker{BaseInvoker: base.NewBaseInvoker(url), invoke: func(ctx context.Context) result.Result {
					close(started)
					<-ctx.Done()
					return &result.RPCResult{Rest: discarded}
				}}
				winner := &fnTestInvoker{BaseInvoker: base.NewBaseInvoker(url), invoke: func(ctx context.Context, inv base.Invocation) result.Result {
					<-started
					winnerCtx = ctx
					finish = base.ClaimStreamWatches(ctx, inv)
					return &result.RPCResult{Rest: kept}
				}}
				cluster := newForkingClusterInvoker(static.NewDirectory([]base.Invoker{late, winner}))
				res := cluster.Invoke(ctx, streamInvocation())
				require.NoError(t, res.Error())
				require.Same(t, kept, res.Result())
				synctest.Wait()
				require.Equal(t, 1, discarded.closed)
				require.Zero(t, kept.closed)

				// The selection timeout no longer bounds an open stream.
				time.Sleep(2 * time.Second)
				require.NoError(t, winnerCtx.Err())
				switch end {
				case "close":
					require.NotNil(t, finish)
					finish(nil)
					require.ErrorIs(t, winnerCtx.Err(), context.Canceled)
					require.NoError(t, ctx.Err())
				case "cancel":
					cancel()
					require.ErrorIs(t, winnerCtx.Err(), context.Canceled)
				case "deadline":
					time.Sleep(time.Minute)
					require.ErrorIs(t, winnerCtx.Err(), context.DeadlineExceeded)
				}
			})
		})
	}
}

func TestForkingStreamFailedAttemptExitsBeforeSelection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		url, err := common.NewURL("tri://127.0.0.1:20000/test.Service?forks=-1&timeout=0s")
		require.NoError(t, err)
		var failedCtx context.Context
		unused := new(testStream)
		failed := &contextTestInvoker{BaseInvoker: base.NewBaseInvoker(url), invoke: func(ctx context.Context) result.Result {
			failedCtx = ctx
			return &result.RPCResult{Err: errors.New("open failed"), Rest: unused}
		}}
		waiting := &contextTestInvoker{BaseInvoker: base.NewBaseInvoker(url), invoke: func(ctx context.Context) result.Result {
			<-ctx.Done()
			return &result.RPCResult{Err: ctx.Err()}
		}}
		cluster := newForkingClusterInvoker(static.NewDirectory([]base.Invoker{failed, waiting}))
		returned := make(chan result.Result, 1)
		go func() { returned <- cluster.Invoke(ctx, streamInvocation()) }()

		synctest.Wait()
		require.Empty(t, returned)
		require.ErrorIs(t, failedCtx.Err(), context.Canceled)
		require.Equal(t, 1, unused.closed)
		cancel()
		require.ErrorIs(t, (<-returned).Error(), context.Canceled)
	})
}

func TestForkingStreamTwoReady(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		url, err := common.NewURL("tri://127.0.0.1:20000/test.Service")
		require.NoError(t, err)
		provider := &contextTestInvoker{BaseInvoker: base.NewBaseInvoker(url), invoke: func(context.Context) result.Result {
			return &result.RPCResult{Rest: new(testStream)}
		}}
		// Hold selection until both streams are open, regardless of scheduling.
		results := make(chan forkResult, 2)
		finish := startStreamForks(t.Context(), streamInvocation(), []base.Invoker{provider, provider}, results)
		first, second := <-results, <-results
		finish(first.fork)
		synctest.Wait()
		require.Zero(t, first.res.Result().(*testStream).closed)
		require.Equal(t, 1, second.res.Result().(*testStream).closed)
	})
}

func TestForkingStreamNoWinner(t *testing.T) {
	for _, reason := range []string{"timeout", "cancel", "error"} {
		t.Run(reason, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				url, err := common.NewURL("tri://127.0.0.1:20000/test.Service?forks=-1&timeout=1s")
				require.NoError(t, err)
				failure := errors.New("open failed")
				late := new(testStream)
				var attempt context.Context
				provider := &contextTestInvoker{BaseInvoker: base.NewBaseInvoker(url), invoke: func(ctx context.Context) result.Result {
					attempt = ctx
					if reason == "error" {
						return &result.RPCResult{Err: failure}
					}
					if reason == "cancel" {
						cancel()
					}
					<-ctx.Done()
					return &result.RPCResult{Rest: late}
				}}
				cluster := newForkingClusterInvoker(static.NewDirectory([]base.Invoker{provider}))
				res := cluster.Invoke(ctx, streamInvocation())
				synctest.Wait()
				require.ErrorIs(t, attempt.Err(), context.Canceled)
				switch reason {
				case "timeout":
					require.ErrorContains(t, res.Error(), "timed out")
					require.Equal(t, 1, late.closed)
				case "cancel":
					require.ErrorIs(t, res.Error(), context.Canceled)
					require.Equal(t, 1, late.closed)
				case "error":
					require.ErrorIs(t, res.Error(), failure)
				}
			})
		})
	}
}
