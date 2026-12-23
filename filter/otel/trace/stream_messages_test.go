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

package trace

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

import (
	"github.com/stretchr/testify/require"

	"go.opentelemetry.io/otel/attribute"

	"go.opentelemetry.io/otel/propagation"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
)

func requireStreamMessages(t *testing.T, span tracetest.SpanStub, requests, responses int64) {
	t.Helper()
	require.Equal(t, attribute.INT64, spanValue(span, constant.DubboStreamRequestMessagesKey).Type())
	require.Equal(t, requests, spanValue(span, constant.DubboStreamRequestMessagesKey).AsInt64())
	require.Equal(t, responses, spanValue(span, constant.DubboStreamResponseMessagesKey).AsInt64())
}

func requireNoStreamAttributes(t *testing.T, span tracetest.SpanStub) {
	t.Helper()
	for _, key := range []string{constant.DubboStreamRequestMessagesKey, constant.DubboStreamResponseMessagesKey,
		constant.DubboStreamTimeToFirstResponseKey} {
		require.Equal(t, attribute.INVALID, spanValue(span, key).Type(), key)
	}
}

func TestStreamFirstResponseWithinClockTick(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tp, exporter := traceTestProvider(t)
		_, span := tp.Tracer("test").Start(t.Context(), "stream")
		messages := newStreamMessages(span, false)
		messages.observe(true)
		// A later response must not replace the first, even when it took zero time.
		time.Sleep(time.Second)
		messages.observe(true)
		messages.setAttributes(span)
		span.End()

		spans := exporter.GetSpans()
		require.Len(t, spans, 1)
		requireStreamMessages(t, spans[0], 0, 2)
		first := spanValue(spans[0], constant.DubboStreamTimeToFirstResponseKey)
		require.Equal(t, attribute.FLOAT64, first.Type())
		require.Zero(t, first.AsFloat64())
	})
}

func TestClientSpanCountsStreamMessages(t *testing.T) {
	tp, exporter := traceTestProvider(t)
	filter := &otelClientFilter{TracerProvider: tp, Propagators: propagation.TraceContext{}}
	var end func(error)
	var called, later time.Time
	transport := &traceTestInvoker{BaseInvoker: base.NewBaseInvoker(traceTestURL(true)),
		call: func(ctx context.Context, inv base.Invocation) result.Result {
			called = time.Now()
			observe := base.StreamMessageObserver(ctx, inv)
			require.NotNil(t, observe)
			observe(true)
			time.Sleep(20 * time.Millisecond)
			observe(false)
			observe(true)
			time.Sleep(200 * time.Millisecond)
			later = time.Now()
			observe(false)
			observe(false)
			end = base.ClaimStreamWatches(ctx, inv)
			return &result.RPCResult{Rest: "stream"}
		}}

	res := filter.Invoke(context.Background(), transport, newStreamInvocation())
	require.NoError(t, res.Error())
	end(nil)
	spans := exporter.GetSpans()
	require.Len(t, spans, 1)
	requireStreamMessages(t, spans[0], 2, 3)
	first := spanValue(spans[0], constant.DubboStreamTimeToFirstResponseKey).AsFloat64()
	require.GreaterOrEqual(t, first, 0.02)
	require.Less(t, first, later.Sub(called).Seconds(), "a later response must not replace the first")
	require.Empty(t, spans[0].Events)
}

func TestClientSpanOfUnopenedStreamCountsSentRequest(t *testing.T) {
	tp, exporter := traceTestProvider(t)
	filter := &otelClientFilter{TracerProvider: tp, Propagators: propagation.TraceContext{}}
	transport := &traceTestInvoker{BaseInvoker: base.NewBaseInvoker(traceTestURL(true)),
		call: func(ctx context.Context, inv base.Invocation) result.Result {
			// Opening a server stream sends its request before it can fail.
			base.StreamMessageObserver(ctx, inv)(true)
			return &result.RPCResult{Err: errors.New("open failed")}
		}}

	require.Error(t, filter.Invoke(context.Background(), transport, newStreamInvocation()).Error())
	spans := exporter.GetSpans()
	require.Len(t, spans, 1)
	requireStreamMessages(t, spans[0], 1, 0)
	require.Equal(t, attribute.INVALID, spanValue(spans[0], constant.DubboStreamTimeToFirstResponseKey).Type())
}

func TestClientSpanOfUnaryCallHasNoStreamAttributes(t *testing.T) {
	tp, exporter := traceTestProvider(t)
	filter := &otelClientFilter{TracerProvider: tp, Propagators: propagation.TraceContext{}}
	transport := &traceTestInvoker{BaseInvoker: base.NewBaseInvoker(traceTestURL(true)),
		call: func(ctx context.Context, inv base.Invocation) result.Result {
			require.Nil(t, base.StreamMessageObserver(ctx, inv))
			return &result.RPCResult{}
		}}

	require.NoError(t, filter.Invoke(context.Background(), transport, invocation.NewRPCInvocation("Call", nil, nil)).Error())
	spans := exporter.GetSpans()
	require.Len(t, spans, 1)
	requireNoStreamAttributes(t, spans[0])
}

func TestServerSpanCountsStreamMessages(t *testing.T) {
	tp, exporter := traceTestProvider(t)
	filter := &otelServerFilter{TracerProvider: tp, Propagators: propagation.TraceContext{}}
	ctx, relay := base.WithServerStreamMessages(context.Background())
	// The request of a server streaming call arrives before the filter runs.
	relay.Record(false)
	handler := &traceTestInvoker{BaseInvoker: base.NewBaseInvoker(traceTestURL(true)),
		call: func(context.Context, base.Invocation) result.Result {
			time.Sleep(20 * time.Millisecond)
			relay.Record(true)
			relay.Record(true)
			return &result.RPCResult{}
		}}

	require.NoError(t, filter.Invoke(ctx, handler, invocation.NewRPCInvocation("Watch", nil, nil)).Error())
	spans := exporter.GetSpans()
	require.Len(t, spans, 1)
	requireStreamMessages(t, spans[0], 1, 2)
	require.GreaterOrEqual(t, spanValue(spans[0], constant.DubboStreamTimeToFirstResponseKey).AsFloat64(), 0.02)
}

func TestServerSpanOfUnaryCallHasNoStreamAttributes(t *testing.T) {
	tp, exporter := traceTestProvider(t)
	filter := &otelServerFilter{TracerProvider: tp, Propagators: propagation.TraceContext{}}
	handler := &traceTestInvoker{BaseInvoker: base.NewBaseInvoker(traceTestURL(true)),
		call: func(context.Context, base.Invocation) result.Result { return &result.RPCResult{} }}

	require.NoError(t, filter.Invoke(context.Background(), handler, invocation.NewRPCInvocation("Call", nil, nil)).Error())
	spans := exporter.GetSpans()
	require.Len(t, spans, 1)
	requireNoStreamAttributes(t, spans[0])
}

func TestUnsampledSpanObservesNoMessages(t *testing.T) {
	tp := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.NeverSample()))
	t.Cleanup(func() { require.NoError(t, tp.Shutdown(context.Background())) })

	client := &otelClientFilter{TracerProvider: tp, Propagators: propagation.TraceContext{}}
	transport := &traceTestInvoker{BaseInvoker: base.NewBaseInvoker(traceTestURL(true)),
		call: func(ctx context.Context, inv base.Invocation) result.Result {
			require.Nil(t, base.StreamMessageObserver(ctx, inv))
			return &result.RPCResult{}
		}}
	require.NoError(t, client.Invoke(context.Background(), transport, newStreamInvocation()).Error())

	server := &otelServerFilter{TracerProvider: tp, Propagators: propagation.TraceContext{}}
	ctx, relay := base.WithServerStreamMessages(context.Background())
	handler := &traceTestInvoker{BaseInvoker: base.NewBaseInvoker(traceTestURL(true)),
		call: func(context.Context, base.Invocation) result.Result { return &result.RPCResult{} }}
	require.NoError(t, server.Invoke(ctx, handler, invocation.NewRPCInvocation("Watch", nil, nil)).Error())
	require.True(t, relay.Observe(func(bool) {}), "an unsampled span must not attach to the relay")
}

func TestServerSpanOfNestedCallIgnoresClaimedStreamRelay(t *testing.T) {
	tp, exporter := traceTestProvider(t)
	filter := &otelServerFilter{TracerProvider: tp, Propagators: propagation.TraceContext{}}
	ctx, relay := base.WithServerStreamMessages(context.Background())
	require.True(t, relay.Observe(func(bool) {}))
	handler := &traceTestInvoker{BaseInvoker: base.NewBaseInvoker(traceTestURL(true)),
		call: func(context.Context, base.Invocation) result.Result { return &result.RPCResult{} }}

	require.NoError(t, filter.Invoke(ctx, handler, invocation.NewRPCInvocation("Call", nil, nil)).Error())
	spans := exporter.GetSpans()
	require.Len(t, spans, 1)
	requireNoStreamAttributes(t, spans[0])
}

func TestServerSpanCountsStreamMessagesOnPanic(t *testing.T) {
	tp, exporter := traceTestProvider(t)
	filter := &otelServerFilter{TracerProvider: tp, Propagators: propagation.TraceContext{}}
	ctx, relay := base.WithServerStreamMessages(context.Background())
	handler := &traceTestInvoker{BaseInvoker: base.NewBaseInvoker(traceTestURL(true)),
		call: func(context.Context, base.Invocation) result.Result {
			relay.Record(false)
			relay.Record(true)
			panic("handler failed")
		}}

	require.Panics(t, func() { filter.Invoke(ctx, handler, invocation.NewRPCInvocation("Watch", nil, nil)) })
	spans := exporter.GetSpans()
	require.Len(t, spans, 1)
	requireStreamMessages(t, spans[0], 1, 1)
}
