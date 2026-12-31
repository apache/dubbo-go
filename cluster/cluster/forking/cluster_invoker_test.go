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
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.uber.org/goleak"
)

import (
	"dubbo.apache.org/dubbo-go/v3/cluster/directory/static"
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
)

type contextTestInvoker struct {
	*base.BaseInvoker
	invoke func(context.Context) result.Result
}

func (invoker *contextTestInvoker) Invoke(ctx context.Context, _ base.Invocation) result.Result {
	return invoker.invoke(ctx)
}

func TestForkingBlacklistDoesNotDuplicateHealthyProvider(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t.Cleanup(base.CleanAllStatus)
		u, err := common.NewURL("dubbo://127.0.0.1:20000/test.Service?forks=2&loadbalance=roundrobin")
		require.NoError(t, err)
		var calls, skipped atomic.Int32
		// Fail every branch so Invoke waits for all calls before we count them.
		failure := errors.New("fork failed")
		healthy := &contextTestInvoker{BaseInvoker: base.NewBaseInvoker(u), invoke: func(context.Context) result.Result {
			calls.Add(1)
			return &result.RPCResult{Err: failure}
		}}
		otherURL := u.Clone()
		otherURL.Port = "20001"
		other := &contextTestInvoker{BaseInvoker: base.NewBaseInvoker(otherURL), invoke: func(context.Context) result.Result {
			skipped.Add(1)
			return &result.RPCResult{Err: failure}
		}}
		other.SetAvailable(false)
		base.SetInvokerUnhealthyStatus(other)
		dir := static.NewDirectory([]base.Invoker{healthy, other})
		res := newForkingClusterInvoker(dir).Invoke(t.Context(), invocation.NewRPCInvocation("Call", nil, nil))
		require.ErrorIs(t, res.Error(), failure)
		synctest.Wait()
		assert.EqualValues(t, 1, calls.Load())
		assert.Zero(t, skipped.Load())
	})
}

func TestForkingInvokeCancelsOutstandingCalls(t *testing.T) {
	for _, tc := range []struct {
		name    string
		success bool
		timeout string
	}{
		{name: "first result", success: true, timeout: "1s"},
		{name: "poll timeout", timeout: "50ms"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
			ctx := t.Context() // Also release the test providers if an assertion fails.

			u := common.NewURLWithOptions(common.WithProtocol("dubbo"))
			u.AddParam(constant.ForksKey, "-1") // Invoke every provider without load balancing.
			u.AddParam(constant.TimeoutKey, tc.timeout)
			const slowCalls = 3
			started := make(chan struct{}, slowCalls)
			stopped := make(chan error, slowCalls)
			var providers []base.Invoker
			for range slowCalls {
				providers = append(providers, &contextTestInvoker{
					BaseInvoker: base.NewBaseInvoker(u),
					invoke: func(ctx context.Context) result.Result {
						started <- struct{}{}
						<-ctx.Done()
						stopped <- ctx.Err()
						return &result.RPCResult{Err: ctx.Err()}
					},
				})
			}
			want := &result.RPCResult{Rest: "first result"}
			if tc.success {
				providers = append(providers, &contextTestInvoker{
					BaseInvoker: base.NewBaseInvoker(u),
					invoke: func(ctx context.Context) result.Result {
						// Ensure all losing calls are in flight before returning the winner.
						for range slowCalls {
							select {
							case <-started:
							case <-ctx.Done():
								return &result.RPCResult{Err: ctx.Err()}
							}
						}
						return want
					},
				})
			}
			clusterInvoker := newForkingClusterInvoker(static.NewDirectory(providers))
			returned := make(chan result.Result, 1)
			go func() {
				returned <- clusterInvoker.Invoke(ctx, &invocation.RPCInvocation{})
			}()

			select {
			case got := <-returned:
				if tc.success {
					assert.Same(t, want, got)
					require.NoError(t, got.Error())
				} else {
					require.Error(t, got.Error())
				}
			case <-time.After(5 * time.Second):
				t.Fatal("forking Invoke did not return")
			}

			timer := time.NewTimer(5 * time.Second)
			defer timer.Stop()
			for range slowCalls {
				select {
				case err := <-stopped:
					require.ErrorIs(t, err, context.Canceled)
				case <-timer.C:
					t.Fatal("forked calls remained blocked after Invoke returned")
				}
			}
			require.NoError(t, ctx.Err(), "fork cancellation must not cancel the caller's context")
		})
	}
}

func TestForkingInvokeIgnoresFastErrorAndReturnsFirstSuccess(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	u := common.NewURLWithOptions(common.WithProtocol("dubbo"))
	u.AddParam(constant.ForksKey, "-1")
	u.AddParam(constant.TimeoutKey, "0s") // Disable the Forking timer.
	fastFailed := make(chan struct{})
	want := &result.RPCResult{Rest: "healthy provider"}
	providers := []base.Invoker{
		&contextTestInvoker{
			BaseInvoker: base.NewBaseInvoker(u),
			invoke: func(context.Context) result.Result {
				close(fastFailed)
				return &result.RPCResult{Err: errors.New("fast provider failed")}
			},
		},
		&contextTestInvoker{
			BaseInvoker: base.NewBaseInvoker(u),
			invoke: func(ctx context.Context) result.Result {
				<-fastFailed
				select {
				case <-time.After(30 * time.Millisecond):
					if err := ctx.Err(); err != nil {
						return &result.RPCResult{Err: err}
					}
					return want
				case <-ctx.Done():
					return &result.RPCResult{Err: ctx.Err()}
				}
			},
		},
	}
	clusterInvoker := newForkingClusterInvoker(static.NewDirectory(providers))
	got := clusterInvoker.Invoke(ctx, &invocation.RPCInvocation{})
	require.NoError(t, got.Error())
	require.Same(t, want, got)
}

func TestForkingInvokeAllFailed(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())

	u := common.NewURLWithOptions(common.WithProtocol("dubbo"))
	u.AddParam(constant.ForksKey, "-1")
	u.AddParam(constant.TimeoutKey, "5s")
	providerErrs := []error{
		errors.New("first provider failed"),
		errors.New("second provider failed"),
	}
	providers := make([]base.Invoker, 0, len(providerErrs))
	for _, err := range providerErrs {
		providers = append(providers, &contextTestInvoker{
			BaseInvoker: base.NewBaseInvoker(u),
			invoke: func(context.Context) result.Result {
				return &result.RPCResult{Err: err}
			},
		})
	}
	clusterInvoker := newForkingClusterInvoker(static.NewDirectory(providers))
	start := time.Now()
	got := clusterInvoker.Invoke(t.Context(), &invocation.RPCInvocation{})
	require.Less(t, time.Since(start), time.Second)
	for _, err := range providerErrs {
		require.ErrorIs(t, got.Error(), err)
	}
}

func TestForkingInvokeHonorsContextCancellation(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	u := common.NewURLWithOptions(common.WithProtocol("dubbo"))
	u.AddParam(constant.ForksKey, "-1")
	u.AddParam(constant.TimeoutKey, "5s")
	const calls = 2
	started := make(chan struct{}, calls)
	canceled := make(chan error, calls)
	release := make(chan struct{})
	defer close(release)
	providers := make([]base.Invoker, 0, calls)
	for range calls {
		providers = append(providers, &contextTestInvoker{
			BaseInvoker: base.NewBaseInvoker(u),
			invoke: func(ctx context.Context) result.Result {
				started <- struct{}{}
				<-ctx.Done()
				canceled <- ctx.Err()
				// Hold provider results until the caller has checked that Invoke returned.
				<-release
				return &result.RPCResult{Err: ctx.Err()}
			},
		})
	}
	clusterInvoker := newForkingClusterInvoker(static.NewDirectory(providers))
	returned := make(chan result.Result, 1)
	go func() {
		returned <- clusterInvoker.Invoke(ctx, &invocation.RPCInvocation{})
	}()
	startDeadline := time.NewTimer(time.Second)
	defer startDeadline.Stop()
	for range calls {
		select {
		case <-started:
		case <-startDeadline.C:
			t.Fatal("forked calls did not start")
		}
	}
	cancelTimer := time.AfterFunc(30*time.Millisecond, cancel)
	defer cancelTimer.Stop()
	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	select {
	case got := <-returned:
		require.ErrorIs(t, got.Error(), context.Canceled)
	case <-deadline.C:
		t.Fatal("forking Invoke did not return promptly after the caller canceled")
	}
	for range calls {
		select {
		case err := <-canceled:
			require.ErrorIs(t, err, context.Canceled)
		case <-deadline.C:
			t.Fatal("forked calls did not observe cancellation")
		}
	}
}
