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

package exec_limit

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
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/common/rpcerror"
	"dubbo.apache.org/dubbo-go/v3/filter"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
	tri "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol"
)

func TestFilterInvokeIgnored(t *testing.T) {
	methodName := "hello"
	invoc := invocation.NewRPCInvocation(methodName, []any{"OK"}, make(map[string]any))

	invokeUrl := common.NewURLWithOptions(
		common.WithParams(url.Values{}),
		common.WithParamsValue(constant.InterfaceKey, methodName))

	limitFilter := newFilter()

	result := limitFilter.Invoke(context.Background(), base.NewBaseInvoker(invokeUrl), invoc)
	assert.NotNil(t, result)
	assert.NoError(t, result.Error())
}

// countingInvoker counts the calls that reach the service.
type countingInvoker struct {
	*base.BaseInvoker
	calls int
}

func (c *countingInvoker) Invoke(context.Context, base.Invocation) result.Result {
	c.calls++
	return &result.RPCResult{Rest: "OK"}
}

// TestFilterInvokeConfigureError checks that an invalid execute.limit fails the
// call with an error naming the configuration, without invoking the service.
func TestFilterInvokeConfigureError(t *testing.T) {
	for _, tc := range []struct {
		name   string
		key    string
		target string
	}{
		{name: "service level", key: constant.ExecuteLimitKey, target: "greet.GreetService"},
		{name: "method level", key: "methods.Greet." + constant.ExecuteLimitKey, target: "greet.GreetService#Greet"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			invoc := invocation.NewRPCInvocation("Greet", []any{"OK"}, make(map[string]any))
			invokeURL := common.NewURLWithOptions(
				common.WithParams(url.Values{}),
				common.WithParamsValue(constant.InterfaceKey, "greet.GreetService"),
				common.WithParamsValue(tc.key, "13a"),
			)
			invoker := &countingInvoker{BaseInvoker: base.NewBaseInvoker(invokeURL)}

			res := newFilter().Invoke(context.Background(), invoker, invoc)

			require.Error(t, res.Error())
			assert.Equal(t, "the configuration of execute.limit is invalid, target="+tc.target, res.Error().Error())
			// A configuration error is reported as Unknown, as Dubbo Java's
			// NumberFormatException is over Triple, which keeps it apart from a
			// rejection by the limit (Unavailable).
			assert.Equal(t, tri.CodeUnknown, tri.CodeOf(res.Error()))
			assert.NotContains(t, res.Error().Error(), "13a", "the configured value stays out of the consumer error")
			assert.Zero(t, invoker.calls)
		})
	}
}

func TestFilterInvoke(t *testing.T) {
	methodName := "hello1"
	invoc := invocation.NewRPCInvocation(methodName, []any{"OK"}, make(map[string]any))

	invokeUrl := common.NewURLWithOptions(
		common.WithParams(url.Values{}),
		common.WithParamsValue(constant.InterfaceKey, methodName),
		common.WithParamsValue(constant.ExecuteLimitKey, "20"),
	)

	limitFilter := newFilter()

	result := limitFilter.Invoke(context.Background(), base.NewBaseInvoker(invokeUrl), invoc)
	assert.NotNil(t, result)
	assert.NoError(t, result.Error())
}

// TestFilterInvokeRejectedFails checks that a call over the limit fails with
// Unavailable under the default rejected execution handler, instead of
// returning an empty successful result.
func TestFilterInvokeRejectedFails(t *testing.T) {
	invokeURL := common.NewURLWithOptions(
		common.WithParams(url.Values{}),
		common.WithParamsValue(constant.InterfaceKey, "greet.GreetService"),
		common.WithParamsValue(constant.ExecuteLimitKey, "0"),
	)

	res := newFilter().Invoke(context.Background(), base.NewBaseInvoker(invokeURL), invocation.NewRPCInvocation("Greet", nil, nil))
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

func TestFilterInvokeRejectedRecordsLimitKind(t *testing.T) {
	t.Run("default handler", func(t *testing.T) {
		invokeURL := common.NewURLWithOptions(
			common.WithParams(url.Values{}),
			common.WithParamsValue(constant.InterfaceKey, "greet.GreetService"),
			common.WithParamsValue(constant.ExecuteLimitKey, "0"),
		)

		ctx, o := rpcerror.WithObservation(context.Background())
		res := newFilter().Invoke(ctx, base.NewBaseInvoker(invokeURL), invocation.NewRPCInvocation("Greet", nil, nil))
		require.Error(t, res.Error())
		assert.Equal(t, tri.CodeUnavailable, tri.CodeOf(res.Error()))
		assert.Equal(t, rpcerror.KindLimit, completedKind(t, o, res.Error()))
	})

	t.Run("custom handler returning plain error", func(t *testing.T) {
		plainErr := errors.New("custom execute rejected")
		extension.SetRejectedExecutionHandler("plain-err-exec-kind-test", func() filter.RejectedExecutionHandler {
			return &plainErrRejectedHandler{err: plainErr}
		})

		invokeURL := common.NewURLWithOptions(
			common.WithParams(url.Values{}),
			common.WithParamsValue(constant.InterfaceKey, "greet.GreetService"),
			common.WithParamsValue(constant.ExecuteLimitKey, "0"),
			common.WithParamsValue(constant.ExecuteRejectedExecutionHandlerKey, "plain-err-exec-kind-test"),
		)

		ctx, o := rpcerror.WithObservation(context.Background())
		res := newFilter().Invoke(ctx, base.NewBaseInvoker(invokeURL), invocation.NewRPCInvocation("Greet", nil, nil))
		require.Same(t, plainErr, res.Error())
		assert.Equal(t, rpcerror.KindLimit, completedKind(t, o, res.Error()))
	})
}

type resultRejectedHandler struct{}

func (resultRejectedHandler) RejectedExecution(*common.URL, base.Invocation) result.Result {
	return &result.RPCResult{Rest: "fallback"}
}

// TestFilterInvokeRecordsServiceError checks the mark the Dubbo protocol turns
// into a SERVICE_ERROR response. Java's ExecuteLimitFilter throws a rejection
// and an unparsable limit, so both are marked; everything else is not.
func TestFilterInvokeRecordsServiceError(t *testing.T) {
	extension.SetRejectedExecutionHandler("result-exec-service-error-test", func() filter.RejectedExecutionHandler {
		return resultRejectedHandler{}
	})
	for name, tc := range map[string]struct {
		limit, handler string
		marked         bool
		kind           rpcerror.Kind
	}{
		"rejected by default handler":   {limit: "0", marked: true, kind: rpcerror.KindLimit},
		"rejected, handler answers":     {limit: "0", handler: "result-exec-service-error-test", kind: rpcerror.KindLimit},
		"rejected, handler not found":   {limit: "0", handler: "no-such-handler"},
		"under the limit":               {limit: "20"},
		"limit disabled":                {limit: "-1"},
		"invalid limit is not a reject": {limit: "1O", marked: true},
	} {
		t.Run(name, func(t *testing.T) {
			params := []common.Option{
				common.WithParams(url.Values{}),
				common.WithParamsValue(constant.InterfaceKey, "greet.ServiceError"+name),
				common.WithParamsValue(constant.ExecuteLimitKey, tc.limit),
			}
			if tc.handler != "" {
				params = append(params, common.WithParamsValue(constant.ExecuteRejectedExecutionHandlerKey, tc.handler))
			}
			inv := invocation.NewRPCInvocation("Greet", nil, nil)
			ctx, marked := rpcerror.WithServiceErrorRecorder(context.Background(), inv)
			ctx, o := rpcerror.WithObservation(ctx)
			res := newFilter().Invoke(ctx, base.NewBaseInvoker(common.NewURLWithOptions(params...)), inv)
			assert.Equal(t, tc.marked, marked())
			assert.Equal(t, tc.kind, completedKind(t, o, res.Error()))
		})
	}
}

// A rejection on a downstream call made with a provider request's context,
// for example execute configured on a reference, must not mark the enclosing
// provider request.
func TestFilterInvokeDownstreamRejectionDoesNotMarkEnclosingRequest(t *testing.T) {
	provider := invocation.NewRPCInvocation("Greet", nil, nil)
	ctx, marked := rpcerror.WithServiceErrorRecorder(context.Background(), provider)
	invokeURL := common.NewURLWithOptions(
		common.WithParams(url.Values{}),
		common.WithParamsValue(constant.InterfaceKey, "greet.Downstream"),
		common.WithParamsValue(constant.ExecuteLimitKey, "0"),
	)
	res := newFilter().Invoke(ctx, base.NewBaseInvoker(invokeURL), invocation.NewRPCInvocation("Lookup", nil, nil))
	require.Error(t, res.Error())
	assert.False(t, marked())
}
