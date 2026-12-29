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
	"fmt"
	"sync/atomic"
	"time"
)

import (
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	semconv "go.opentelemetry.io/otel/semconv/v1.21.0"
	"go.opentelemetry.io/otel/trace"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/common/rpcerror"
	"dubbo.apache.org/dubbo-go/v3/filter"
	"dubbo.apache.org/dubbo-go/v3/internal/rpcexemplar"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
)

func init() {
	// TODO: use single filter to simplify filter field in configuration
	extension.SetFilter(constant.OTELServerTraceKey, func() filter.Filter {
		return &otelServerFilter{
			Propagators:      otel.GetTextMapPropagator(),
			TracerProvider:   otel.GetTracerProvider(),
			captureExemplars: rpcexemplar.Enabled(),
		}
	})
	extension.SetFilter(constant.OTELClientTraceKey, func() filter.Filter {
		return &otelClientFilter{
			Propagators:      otel.GetTextMapPropagator(),
			TracerProvider:   otel.GetTracerProvider(),
			captureExemplars: rpcexemplar.Enabled(),
		}
	})
}

func rpcSpanAttributes(serviceURL *common.URL, methodName string) []attribute.KeyValue {
	attributes := []attribute.KeyValue{
		semconv.RPCSystemApacheDubbo,
		semconv.RPCService(serviceURL.Service()),
		semconv.RPCMethod(methodName),
	}
	if group := serviceURL.Group(); group != "" {
		attributes = append(attributes, attribute.Key(constant.DubboGroupKey).String(group))
	}
	if version := serviceURL.Version(); version != "" {
		attributes = append(attributes, attribute.Key(constant.DubboVersionKey).String(version))
	}
	return attributes
}

var _ filter.Filter = (*otelServerFilter)(nil)

// otelServerFilter implements server-side tracing for Dubbo requests
// by creating and managing trace spans using the configured propagator
// and tracer provider.
type otelServerFilter struct {
	Propagators      propagation.TextMapPropagator
	TracerProvider   trace.TracerProvider
	captureExemplars bool
}

func (f *otelServerFilter) OnResponse(ctx context.Context, result result.Result, invoker base.Invoker, protocol base.Invocation) result.Result {
	return result
}

func (f *otelServerFilter) Invoke(ctx context.Context, invoker base.Invoker, invocation base.Invocation) result.Result {
	attachments := invocation.Attachments()
	bags, spanCtx := Extract(ctx, attachments, f.Propagators)
	ctx = baggage.ContextWithBaggage(ctx, bags)

	tracer := f.TracerProvider.Tracer(
		constant.TraceScopeName,
		trace.WithInstrumentationVersion(constant.Version),
	)

	// The filter runs before the generic service filter resolves a $invoke
	// call, so name the span and set rpc.method from the actual method.
	methodName := invocation.ActualMethodName()
	ctx, span := tracer.Start(
		trace.ContextWithRemoteSpanContext(ctx, spanCtx),
		methodName,
		trace.WithSpanKind(trace.SpanKindServer),
		trace.WithAttributes(rpcSpanAttributes(invoker.GetURL(), methodName)...),
	)

	if f.captureExemplars {
		var release func()
		ctx, release = rpcexemplar.WithSpan(ctx, invocation, span, trace.SpanKindServer)
		defer release()
	}
	var messages *streamMessages
	if relay := base.ServerStreamMessagesOf(ctx); relay != nil {
		if m := newStreamMessages(span, false); m != nil && relay.Observe(m.observe) {
			messages = m
		}
	}

	ctx, observation, owner := rpcerror.EnsureObservation(ctx, invocation, false)
	finished := false
	defer func() {
		if !finished {
			if r := recover(); r != nil {
				span.RecordError(fmt.Errorf("%v", r))
				if owner {
					observation.FinishInvoke(nil, false)
				}
				panic(r)
			}
			if owner {
				observation.FinishInvoke(nil, false)
			}
		}
	}()
	ctx = rpcerror.WithSpanOwner(ctx, span.SpanContext().SpanID().String())
	if span.SpanContext().IsValid() {
		observation.RecordTraceID(span.SpanContext().TraceID().String())
	}
	observation.OnComplete(func(c rpcerror.Completion) {
		recordSpanCompletion(span, messages, c)
	})
	res := invoker.Invoke(ctx, invocation)
	finished = true
	if owner {
		var err error
		if res != nil {
			err = res.Error()
		}
		observation.FinishInvoke(err, res != nil)
	}

	return res
}

var _ filter.Filter = (*otelClientFilter)(nil)

// otelClientFilter implements client-side tracing for Dubbo requests
// by creating and managing trace spans using the configured propagator
// and tracer provider.
type otelClientFilter struct {
	Propagators      propagation.TextMapPropagator
	TracerProvider   trace.TracerProvider
	captureExemplars bool
}

func (f *otelClientFilter) OnResponse(ctx context.Context, result result.Result, invoker base.Invoker, protocol base.Invocation) result.Result {
	return result
}

func (f *otelClientFilter) Invoke(ctx context.Context, invoker base.Invoker, invocation base.Invocation) result.Result {
	tracer := f.TracerProvider.Tracer(
		constant.TraceScopeName,
		trace.WithInstrumentationVersion(constant.Version),
	)

	var span trace.Span
	ctx, span = tracer.Start(
		ctx,
		invocation.ActualMethodName(),
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(rpcSpanAttributes(invoker.GetURL(), invocation.MethodName())...),
	)
	if f.captureExemplars {
		var release func()
		ctx, release = rpcexemplar.WithSpan(ctx, invocation, span, trace.SpanKindClient)
		defer release()
	}

	f.inject(ctx, invocation)
	ctx, observation, owner := rpcerror.EnsureObservation(ctx, invocation, true)
	finished := false
	defer func() {
		if !finished {
			if r := recover(); r != nil {
				span.RecordError(fmt.Errorf("%v", r))
				if owner {
					observation.FinishInvoke(nil, false)
				}
				panic(r)
			}
			if owner {
				observation.FinishInvoke(nil, false)
			}
		}
	}()
	ctx = rpcerror.WithSpanOwner(ctx, span.SpanContext().SpanID().String())
	if span.SpanContext().IsValid() {
		observation.RecordTraceID(span.SpanContext().TraceID().String())
	}
	var messages *streamMessages
	var streamClaimed func() bool
	if base.IsStreamingCall(invocation) {
		messages = newStreamMessages(span, true)
		if messages != nil {
			ctx = base.ObserveStreamMessages(ctx, invocation, messages.observe)
		}
		if owner {
			ctx, streamClaimed = base.WatchStream(ctx, invocation, func(err error) {
				observation.FinishInvoke(err, true)
			})
		}
	}
	observation.OnComplete(func(c rpcerror.Completion) {
		recordSpanCompletion(span, messages, c)
	})
	res := invoker.Invoke(ctx, invocation)
	if streamClaimed != nil && streamClaimed() {
		finished = true
		return res
	}
	finished = true
	if owner {
		var err error
		if res != nil {
			err = res.Error()
		}
		observation.FinishInvoke(err, res != nil)
	}

	return res
}

func (f *otelClientFilter) inject(ctx context.Context, invocation base.Invocation) {
	attachments := invocation.Attachments()
	if attachments == nil {
		attachments = map[string]any{}
	}
	Inject(ctx, attachments, f.Propagators)
	for k, v := range attachments {
		invocation.SetAttachment(k, v)
	}
}

func recordSpanCompletion(span trace.Span, messages *streamMessages, c rpcerror.Completion) {
	defer span.End()
	messages.setAttributes(span)
	if !c.Known {
		return
	}
	if c.Err != nil {
		classification := c.Classify()
		recordSpanError(span, c.Err, classification.Category.String())
		span.SetAttributes(attribute.String("rpc.error.origin", classification.Origin.String()))
	} else {
		span.SetStatus(codes.Ok, codes.Ok.String())
	}
}

// streamMessages counts the messages of one stream for its span: requests go
// from the consumer to the provider and responses back.
type streamMessages struct {
	start     time.Time
	consumer  bool
	requests  atomic.Int64
	responses atomic.Int64
	// firstResponse is the time from start to the first response.
	firstResponse atomic.Int64
}

// newStreamMessages returns the counter of the stream that span covers on the
// consumer or the provider side, or nil if span is not recorded.
func newStreamMessages(span trace.Span, consumer bool) *streamMessages {
	if !span.IsRecording() {
		return nil
	}
	return &streamMessages{start: time.Now(), consumer: consumer}
}

func (m *streamMessages) observe(sent bool) {
	if sent == m.consumer {
		m.requests.Add(1)
		return
	}
	if m.responses.Add(1) == 1 {
		m.firstResponse.Store(int64(time.Since(m.start)))
	}
}

// setAttributes records the message counts and the time to the first response
// on span. A nil counter records nothing.
func (m *streamMessages) setAttributes(span trace.Span) {
	if m == nil {
		return
	}
	span.SetAttributes(
		attribute.Int64(constant.DubboStreamRequestMessagesKey, m.requests.Load()),
		attribute.Int64(constant.DubboStreamResponseMessagesKey, m.responses.Load()),
	)
	if first := m.firstResponse.Load(); first > 0 {
		span.SetAttributes(attribute.Float64(constant.DubboStreamTimeToFirstResponseKey, time.Duration(first).Seconds()))
	}
}
