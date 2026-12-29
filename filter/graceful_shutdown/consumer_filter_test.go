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
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"google.golang.org/grpc/codes"

	"google.golang.org/grpc/status"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/graceful_shutdown"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
)

type testEmbeddedInvoker struct {
	base.BaseInvoker
}

type testClosingEventHandler struct {
	events []graceful_shutdown.ClosingEvent
}

func (h *testClosingEventHandler) HandleClosingEvent(event graceful_shutdown.ClosingEvent) bool {
	h.events = append(h.events, event)
	return true
}

func newTestEmbeddedInvoker(rawURL *common.URL) *testEmbeddedInvoker {
	return &testEmbeddedInvoker{
		BaseInvoker: *base.NewBaseInvoker(rawURL),
	}
}

func (i *testEmbeddedInvoker) Invoke(ctx context.Context, invocation base.Invocation) result.Result {
	return &result.RPCResult{}
}

func TestConsumerFilterInvokeWithGlobalPackage(t *testing.T) {
	var (
		baseUrl        = common.NewURLWithOptions(common.WithParams(url.Values{}))
		rpcInvocation  = invocation.NewRPCInvocation("GetUser", []any{"OK"}, make(map[string]any))
		opt            = graceful_shutdown.NewOptions()
		filterValue, _ = extension.GetFilter(constant.GracefulShutdownConsumerFilterKey)
	)

	opt.Shutdown.RejectRequestHandler = "test"

	filter := filterValue.(*consumerGracefulShutdownFilter)
	filter.Set(constant.GracefulShutdownFilterShutdownConfig, opt.Shutdown)
	assert.Equal(t, filter.shutdownConfig, opt.Shutdown)

	result := filter.Invoke(context.Background(), base.NewBaseInvoker(baseUrl), rpcInvocation)
	assert.NotNil(t, result)
	assert.NoError(t, result.Error())
}

func TestIsClosingError(t *testing.T) {
	assert.True(t, isClosingError(base.ErrClientClosed))
	assert.True(t, isClosingError(status.Error(codes.Unavailable, "server shutting down")))
	assert.True(t, isClosingError(status.Error(codes.Canceled, "request canceled during shutdown")))
	assert.True(t, isClosingError(errors.New("rpc error: code = Unavailable desc = transport is closing")))
	assert.False(t, isClosingError(errors.New("EOF")))
	assert.False(t, isClosingError(errors.New("read tcp: connection reset by peer")))
}

func TestMarkClosingInvokerSetsEmbeddedInvokerUnavailable(t *testing.T) {
	filter := &consumerGracefulShutdownFilter{
		shutdownConfig: graceful_shutdown.NewOptions().Shutdown,
	}
	invoker := newTestEmbeddedInvoker(common.NewURLWithOptions(common.WithParams(url.Values{})))

	assert.True(t, invoker.IsAvailable())

	filter.markClosingInvoker(invoker)

	assert.False(t, invoker.IsAvailable())
	entry, ok := filter.closingInvokers.Load(invoker.GetURL().String())
	require.True(t, ok)
	assert.True(t, entry.(*closingEntry).expireAt.After(time.Now()))
	assert.Equal(t, int64(1), filter.closingCount.Load())
}

func TestMarkClosingInvokerIgnoresDestroyedInvoker(t *testing.T) {
	handler := &testClosingEventHandler{}
	filter := &consumerGracefulShutdownFilter{
		shutdownConfig:      graceful_shutdown.NewOptions().Shutdown,
		closingEventHandler: handler,
	}
	invoker := newPathInvoker("destroyed")
	invoker.Destroy()

	filter.markClosingInvoker(invoker)
	filter.handleClosingEvent(invoker, "closing-event")

	assert.Equal(t, int64(0), filter.closingCount.Load())
	assert.Equal(t, int64(0), closingEntries(filter))
	assert.False(t, invoker.IsAvailable())
	assert.Empty(t, handler.events)
}

func TestConsumerFilterDoesNotDecrementWithoutIncrement(t *testing.T) {
	filter := &consumerGracefulShutdownFilter{
		shutdownConfig: graceful_shutdown.NewOptions().Shutdown,
	}
	invoker := newTestEmbeddedInvoker(common.NewURLWithOptions(common.WithParams(url.Values{})))
	rpcInvocation := invocation.NewRPCInvocation("GetUser", []any{"OK"}, make(map[string]any))

	filter.markClosingInvoker(invoker)

	res := filter.Invoke(context.Background(), invoker, rpcInvocation)
	require.Error(t, res.Error())
	assert.Equal(t, "provider is closing", res.Error().Error())

	filter.OnResponse(context.Background(), res, invoker, rpcInvocation)
	assert.Equal(t, int32(0), filter.shutdownConfig.ConsumerActiveCount.Load())
}

func TestConsumerFilterDecrementsWhenInvokerPanics(t *testing.T) {
	filter := &consumerGracefulShutdownFilter{
		shutdownConfig: graceful_shutdown.NewOptions().Shutdown,
	}
	baseURL := common.NewURLWithOptions(common.WithParams(url.Values{}))
	rpcInvocation := invocation.NewRPCInvocation("GetUser", []any{"OK"}, make(map[string]any))

	// the panic still reaches the caller
	assert.PanicsWithValue(t, "handler failed", func() {
		filter.Invoke(context.Background(), &panicInvoker{BaseInvoker: *base.NewBaseInvoker(baseURL)}, rpcInvocation)
	})
	assert.Equal(t, int32(0), filter.shutdownConfig.ConsumerActiveCount.Load())

	// a call that returns is counted until OnResponse, and once
	invoker := newTestEmbeddedInvoker(baseURL)
	res := filter.Invoke(context.Background(), invoker, rpcInvocation)
	assert.Equal(t, int32(1), filter.shutdownConfig.ConsumerActiveCount.Load())
	filter.OnResponse(context.Background(), res, invoker, rpcInvocation)
	assert.Equal(t, int32(0), filter.shutdownConfig.ConsumerActiveCount.Load())
}

func TestClosingInvokerExpiryRestoresAvailability(t *testing.T) {
	opt := graceful_shutdown.NewOptions()
	opt.Shutdown.ClosingInvokerExpireTime = "20ms"

	filter := &consumerGracefulShutdownFilter{
		shutdownConfig: opt.Shutdown,
	}
	invoker := newTestEmbeddedInvoker(common.NewURLWithOptions(common.WithParams(url.Values{})))

	filter.markClosingInvoker(invoker)
	assert.False(t, invoker.IsAvailable())
	assert.True(t, filter.isClosingInvoker(invoker))

	time.Sleep(40 * time.Millisecond)
	assert.False(t, filter.isClosingInvoker(invoker))
	assert.True(t, invoker.IsAvailable())
}

func TestHandleRequestErrorDoesNotMarkNonClosingErrors(t *testing.T) {
	filter := &consumerGracefulShutdownFilter{
		shutdownConfig: graceful_shutdown.NewOptions().Shutdown,
	}
	invoker := newTestEmbeddedInvoker(common.NewURLWithOptions(common.WithParams(url.Values{})))

	filter.handleRequestError(invoker, errors.New("EOF"))
	_, ok := filter.closingInvokers.Load(invoker.GetURL().String())
	assert.False(t, ok)
	assert.True(t, invoker.IsAvailable())

	filter.handleRequestError(invoker, errors.New("read tcp: connection reset by peer"))
	_, ok = filter.closingInvokers.Load(invoker.GetURL().String())
	assert.False(t, ok)
	assert.True(t, invoker.IsAvailable())
}

func TestClosingResponseDispatchesClosingEvent(t *testing.T) {
	handler := &testClosingEventHandler{}
	filter := &consumerGracefulShutdownFilter{
		shutdownConfig:      graceful_shutdown.NewOptions().Shutdown,
		closingEventHandler: handler,
	}
	invokerURL, _ := common.NewURL(
		"dubbo://127.0.0.1:20000/org.apache.dubbo-go.mockService",
		common.WithParamsValue(constant.GroupKey, "group"),
		common.WithParamsValue(constant.VersionKey, "1.0.0"),
	)
	invoker := newTestEmbeddedInvoker(invokerURL)
	res := &result.RPCResult{}
	res.AddAttachment(constant.GracefulShutdownClosingKey, "true")

	filter.OnResponse(context.Background(), res, invoker, invocation.NewRPCInvocation("GetUser", []any{"OK"}, map[string]any{}))

	if assert.Len(t, handler.events, 1) {
		assert.Equal(t, invokerURL.GetCacheInvokerMapKey(), handler.events[0].InstanceKey)
		assert.Equal(t, invokerURL.ServiceKey(), handler.events[0].ServiceKey)
		assert.Equal(t, invokerURL.Location, handler.events[0].Address)
		assert.Equal(t, "passive-attachment", handler.events[0].Source)
	}
}

func resultWithAttachments(attrs map[string]any) result.Result {
	return &result.RPCResult{Attrs: attrs}
}

func TestIsClosingResponseAttachmentValues(t *testing.T) {
	filter := &consumerGracefulShutdownFilter{}
	var nilStrings []string
	for _, tc := range []struct {
		name   string
		result result.Result
		want   bool
	}{
		{name: "nil result", result: nil},
		{name: "nil attachments", result: &result.RPCResult{}},
		{name: "missing key", result: resultWithAttachments(map[string]any{"x-mark": "true"})},
		{name: "nil value", result: resultWithAttachments(map[string]any{constant.GracefulShutdownClosingKey: nil})},
		{name: "string true", result: resultWithAttachments(map[string]any{constant.GracefulShutdownClosingKey: "true"}), want: true},
		{name: "string false", result: resultWithAttachments(map[string]any{constant.GracefulShutdownClosingKey: "false"})},
		{name: "string empty", result: resultWithAttachments(map[string]any{constant.GracefulShutdownClosingKey: ""})},
		{name: "string upper TRUE", result: resultWithAttachments(map[string]any{constant.GracefulShutdownClosingKey: "TRUE"})},
		{name: "string title True", result: resultWithAttachments(map[string]any{constant.GracefulShutdownClosingKey: "True"})},
		{name: "string whitespace", result: resultWithAttachments(map[string]any{constant.GracefulShutdownClosingKey: " true "})},
		{name: "string one", result: resultWithAttachments(map[string]any{constant.GracefulShutdownClosingKey: "1"})},
		{name: "string yes", result: resultWithAttachments(map[string]any{constant.GracefulShutdownClosingKey: "yes"})},
		{name: "string slice true", result: resultWithAttachments(map[string]any{constant.GracefulShutdownClosingKey: []string{"true"}}), want: true},
		{name: "string slice false then true", result: resultWithAttachments(map[string]any{constant.GracefulShutdownClosingKey: []string{"false", "true"}}), want: true},
		{name: "string slice true then false", result: resultWithAttachments(map[string]any{constant.GracefulShutdownClosingKey: []string{"true", "false"}}), want: true},
		{name: "string slice empty", result: resultWithAttachments(map[string]any{constant.GracefulShutdownClosingKey: []string{}})},
		{name: "string slice false", result: resultWithAttachments(map[string]any{constant.GracefulShutdownClosingKey: []string{"false"}})},
		{name: "string slice empty element", result: resultWithAttachments(map[string]any{constant.GracefulShutdownClosingKey: []string{""}})},
		{name: "string slice nil", result: resultWithAttachments(map[string]any{constant.GracefulShutdownClosingKey: nilStrings})},
		{name: "string slice upper TRUE", result: resultWithAttachments(map[string]any{constant.GracefulShutdownClosingKey: []string{"TRUE"}})},
		{name: "string slice whitespace", result: resultWithAttachments(map[string]any{constant.GracefulShutdownClosingKey: []string{" true "}})},
		{name: "bool true", result: resultWithAttachments(map[string]any{constant.GracefulShutdownClosingKey: true})},
		{name: "int one", result: resultWithAttachments(map[string]any{constant.GracefulShutdownClosingKey: 1})},
		{name: "any slice true", result: resultWithAttachments(map[string]any{constant.GracefulShutdownClosingKey: []any{"true"}})},
		{name: "key Closing string true", result: resultWithAttachments(map[string]any{"Closing": "true"})},
		{name: "key CLOSING string slice true", result: resultWithAttachments(map[string]any{"CLOSING": []string{"true"}})},
		{name: "key Closing false and lowercase true", result: resultWithAttachments(map[string]any{"Closing": "false", constant.GracefulShutdownClosingKey: "true"}), want: true},
		{name: "similar key", result: resultWithAttachments(map[string]any{"x-closing": "true"})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, filter.isClosingResponse(tc.result))
		})
	}
}

type testDirectoryClosingRemover struct {
	removed []string
}

func (r *testDirectoryClosingRemover) RemoveClosingInstance(instanceKey string) bool {
	r.removed = append(r.removed, instanceKey)
	return true
}

func TestClosingArrayResponseMarksInvokerAndRemovesDirectoryInstance(t *testing.T) {
	handler := graceful_shutdown.DefaultClosingEventHandler()
	filter := &consumerGracefulShutdownFilter{closingEventHandler: handler}
	invokerURL, err := common.NewURL(
		"tri://127.0.0.1:20000/test.Service?interface=test.Service&group=group-array&version=1.0.0",
	)
	require.NoError(t, err)
	invoker := newTestEmbeddedInvoker(invokerURL)
	remover := &testDirectoryClosingRemover{}
	graceful_shutdown.DefaultClosingDirectoryRegistry().Register(invokerURL.ServiceKey(), remover)
	t.Cleanup(func() {
		graceful_shutdown.DefaultClosingDirectoryRegistry().Unregister(invokerURL.ServiceKey(), remover)
	})

	res := resultWithAttachments(map[string]any{
		constant.GracefulShutdownClosingKey: []string{"false", "true"},
	})
	rpcInvocation := invocation.NewRPCInvocation("GetUser", []any{"OK"}, map[string]any{})
	filter.OnResponse(context.Background(), res, invoker, rpcInvocation)

	assert.False(t, invoker.IsAvailable())
	assert.Equal(t, []string{invokerURL.GetCacheInvokerMapKey()}, remover.removed)
	assert.Equal(t, int64(1), filter.closingCount.Load())

	next := filter.Invoke(context.Background(), invoker, rpcInvocation)
	require.Error(t, next.Error())
	assert.Equal(t, "provider is closing", next.Error().Error())
}

func TestClosingResponseNonTrueValuesDoNotMarkInvoker(t *testing.T) {
	handler := &testClosingEventHandler{}
	filter := &consumerGracefulShutdownFilter{closingEventHandler: handler}
	rpcInvocation := invocation.NewRPCInvocation("GetUser", []any{"OK"}, map[string]any{})
	for _, tc := range []struct {
		name  string
		value any
	}{
		{name: "string-false", value: "false"},
		{name: "string-one", value: "1"},
		{name: "bool", value: true},
		{name: "int", value: 1},
		{name: "slice-false", value: []string{"false", "TRUE"}},
		{name: "slice-empty", value: []string{}},
		{name: "nil", value: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			invoker := newPathInvoker("not-closing-" + tc.name)
			res := resultWithAttachments(map[string]any{
				constant.GracefulShutdownClosingKey: tc.value,
			})
			filter.OnResponse(context.Background(), res, invoker, rpcInvocation)

			assert.True(t, invoker.IsAvailable())
			assert.Equal(t, int64(0), filter.closingCount.Load())
		})
	}
	assert.Empty(t, handler.events)
	assert.Equal(t, int64(0), closingEntries(filter))
}

func TestClosingResponseConcurrentMarks(t *testing.T) {
	filter := &consumerGracefulShutdownFilter{}
	invokers := make([]*testEmbeddedInvoker, 4)
	for i := range invokers {
		invokers[i] = newPathInvoker("concurrent-" + string(rune('a'+i)))
	}
	rpcInvocation := invocation.NewRPCInvocation("GetUser", []any{"OK"}, map[string]any{})

	var wg sync.WaitGroup
	for g := range 8 {
		for i := range len(invokers) {
			wg.Go(func() {
				invoker := invokers[(g+i)%len(invokers)]
				value := any("true")
				if g%2 == 1 {
					value = []string{"false", "true"}
				}
				res := resultWithAttachments(map[string]any{
					constant.GracefulShutdownClosingKey: value,
				})
				filter.OnResponse(context.Background(), res, invoker, rpcInvocation)
			})
		}
	}
	wg.Wait()

	assert.Equal(t, int64(len(invokers)), filter.closingCount.Load())
	assert.Equal(t, int64(len(invokers)), closingEntries(filter))
	for _, invoker := range invokers {
		assert.False(t, invoker.IsAvailable())
		assert.True(t, filter.isClosingInvoker(invoker))
	}
}

func TestClosingErrorDispatchesClosingEvent(t *testing.T) {
	handler := &testClosingEventHandler{}
	filter := &consumerGracefulShutdownFilter{
		shutdownConfig:      graceful_shutdown.NewOptions().Shutdown,
		closingEventHandler: handler,
	}
	invokerURL, _ := common.NewURL(
		"dubbo://127.0.0.1:20000/org.apache.dubbo-go.mockService",
		common.WithParamsValue(constant.GroupKey, "group"),
		common.WithParamsValue(constant.VersionKey, "1.0.0"),
	)
	invoker := newTestEmbeddedInvoker(invokerURL)

	filter.handleRequestError(invoker, errors.New("rpc error: code = Unavailable desc = transport is closing"))

	if assert.Len(t, handler.events, 1) {
		assert.Equal(t, invokerURL.GetCacheInvokerMapKey(), handler.events[0].InstanceKey)
		assert.Equal(t, invokerURL.ServiceKey(), handler.events[0].ServiceKey)
		assert.Equal(t, "connection-closing-error", handler.events[0].Source)
	}
}

func closingEntries(filter *consumerGracefulShutdownFilter) int64 {
	var n int64
	filter.closingInvokers.Range(func(_, _ any) bool {
		n++
		return true
	})
	return n
}

func TestClosingCountIgnoresRepeatedMarks(t *testing.T) {
	filter := &consumerGracefulShutdownFilter{
		shutdownConfig: graceful_shutdown.NewOptions().Shutdown,
	}
	invoker := newTestEmbeddedInvoker(common.NewURLWithOptions(common.WithParams(url.Values{})))

	filter.markClosingInvoker(invoker)
	filter.markClosingInvoker(invoker)

	assert.Equal(t, int64(1), filter.closingCount.Load())
	assert.Equal(t, int64(1), closingEntries(filter))
	assert.True(t, filter.isClosingInvoker(invoker))
}

// testClock is a clock that moves only when a test advances it.
type testClock struct {
	nanos atomic.Int64
}

func newTestClock() *testClock {
	c := &testClock{}
	c.nanos.Store(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano())
	return c
}

func (c *testClock) Now() time.Time { return time.Unix(0, c.nanos.Load()) }

func (c *testClock) Advance(d time.Duration) { c.nanos.Add(int64(d)) }

func newClockedFilter(expire string, clock *testClock) *consumerGracefulShutdownFilter {
	opt := graceful_shutdown.NewOptions()
	opt.Shutdown.ClosingInvokerExpireTime = expire
	return &consumerGracefulShutdownFilter{shutdownConfig: opt.Shutdown, now: clock.Now}
}

func newPathInvoker(path string) *testEmbeddedInvoker {
	return newTestEmbeddedInvoker(common.NewURLWithOptions(common.WithPath(path), common.WithParams(url.Values{})))
}

func TestClosingCountDropsOnExpiry(t *testing.T) {
	clock := newTestClock()
	filter := newClockedFilter("20ms", clock)
	invoker := newPathInvoker("closing")

	filter.markClosingInvoker(invoker)
	assert.Equal(t, int64(1), filter.closingCount.Load())
	clock.Advance(19 * time.Millisecond)
	assert.True(t, filter.isClosingInvoker(invoker))

	clock.Advance(time.Millisecond)
	assert.False(t, filter.isClosingInvoker(invoker))
	assert.Equal(t, int64(0), filter.closingCount.Load())
	assert.Equal(t, int64(0), closingEntries(filter))
	assert.True(t, invoker.IsAvailable())
}

// TestClosingInvokerSweptWithoutQuery checks that an expired entry is removed,
// and its invoker made available again, by a call to another invoker, so that
// an invoker that is not called again does not keep every call on the slow
// path.
func TestClosingInvokerSweptWithoutQuery(t *testing.T) {
	clock := newTestClock()
	filter := newClockedFilter("20ms", clock)
	closing, other := newPathInvoker("closing"), newPathInvoker("other")

	filter.markClosingInvoker(closing)
	assert.False(t, filter.isClosingInvoker(other))
	assert.Equal(t, int64(1), filter.closingCount.Load())
	assert.False(t, closing.IsAvailable())

	clock.Advance(20 * time.Millisecond)
	assert.False(t, filter.isClosingInvoker(other))
	assert.Equal(t, int64(0), filter.closingCount.Load())
	assert.Equal(t, int64(0), closingEntries(filter))
	assert.True(t, closing.IsAvailable())
}

// TestClosingInvokerSweepKeepsDestroyedInvokerUnavailable checks that the
// sweep does not make an invoker available again once it has been destroyed,
// for example by a directory refresh while it was closing.
func TestClosingInvokerSweepKeepsDestroyedInvokerUnavailable(t *testing.T) {
	clock := newTestClock()
	filter := newClockedFilter("20ms", clock)
	closing, other := newPathInvoker("closing"), newPathInvoker("other")

	filter.markClosingInvoker(closing)
	closing.Destroy()
	clock.Advance(20 * time.Millisecond)
	assert.False(t, filter.isClosingInvoker(other))
	assert.Equal(t, int64(0), filter.closingCount.Load())
	assert.True(t, closing.IsDestroyed())
	assert.False(t, closing.IsAvailable())
}

// TestClosingInvokerSweepWaitsForEarliestExpiry checks that a sweep removes
// only the expired entries and runs again at the next expiry.
func TestClosingInvokerSweepWaitsForEarliestExpiry(t *testing.T) {
	clock := newTestClock()
	filter := newClockedFilter("20ms", clock)
	first, second, other := newPathInvoker("first"), newPathInvoker("second"), newPathInvoker("other")

	filter.markClosingInvoker(first)
	clock.Advance(10 * time.Millisecond)
	filter.markClosingInvoker(second)
	clock.Advance(10 * time.Millisecond)
	assert.False(t, filter.isClosingInvoker(other))
	assert.True(t, first.IsAvailable())
	assert.False(t, second.IsAvailable())
	assert.Equal(t, int64(1), filter.closingCount.Load())

	clock.Advance(10 * time.Millisecond)
	assert.False(t, filter.isClosingInvoker(other))
	assert.True(t, second.IsAvailable())
	assert.Equal(t, int64(0), filter.closingCount.Load())
}

// TestClosingCountConcurrentMarkAndExpire checks that closingCount matches the
// entries once concurrent marks, lookups and expiries settle.
func TestClosingCountConcurrentMarkAndExpire(t *testing.T) {
	clock := newTestClock()
	filter := newClockedFilter("1ms", clock)
	invokers := make([]*testEmbeddedInvoker, 4)
	for i := range invokers {
		invokers[i] = newPathInvoker(string(rune('a' + i)))
	}

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for i := range 2000 {
				invoker := invokers[(g+i)%len(invokers)]
				switch i % 3 {
				case 0:
					filter.markClosingInvoker(invoker)
				case 1:
					clock.Advance(100 * time.Microsecond)
					filter.isClosingInvoker(invoker)
				default:
					filter.isClosingInvoker(invoker)
				}
			}
		})
	}
	wg.Wait()
	assert.Equal(t, closingEntries(filter), filter.closingCount.Load())

	clock.Advance(time.Hour)
	filter.isClosingInvoker(invokers[0])
	assert.Equal(t, int64(0), filter.closingCount.Load())
	assert.Equal(t, int64(0), closingEntries(filter))
}
