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
	expireTime, ok := filter.closingInvokers.Load(invoker.GetURL().String())
	assert.True(t, ok)
	assert.True(t, expireTime.(time.Time).After(time.Now()))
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

// TestClosingResponseAttachmentValues checks the closing flag in the forms it
// arrives in: a string, or a []string when Triple carries it as a response
// trailer.
func TestClosingResponseAttachmentValues(t *testing.T) {
	for _, tc := range []struct {
		name    string
		value   any
		closing bool
	}{
		{name: "string true", value: "true", closing: true},
		{name: "triple trailer true", value: []string{"true"}, closing: true},
		{name: "string false", value: "false"},
		{name: "triple trailer false", value: []string{"false"}},
		{name: "empty trailer", value: []string{}},
		{name: "other type", value: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := &testClosingEventHandler{}
			filter := &consumerGracefulShutdownFilter{
				shutdownConfig:      graceful_shutdown.NewOptions().Shutdown,
				closingEventHandler: handler,
			}
			invokerURL, _ := common.NewURL("tri://127.0.0.1:20000/org.apache.dubbo-go.mockService")
			invoker := newTestEmbeddedInvoker(invokerURL)
			res := &result.RPCResult{}
			res.AddAttachment(constant.GracefulShutdownClosingKey, tc.value)

			filter.OnResponse(context.Background(), res, invoker, invocation.NewRPCInvocation("GetUser", []any{"OK"}, map[string]any{}))

			_, marked := filter.closingInvokers.Load(invokerURL.String())
			assert.Equal(t, tc.closing, marked)
			assert.Equal(t, !tc.closing, invoker.IsAvailable())
			if tc.closing {
				assert.Len(t, handler.events, 1)
			} else {
				assert.Empty(t, handler.events)
			}
		})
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
