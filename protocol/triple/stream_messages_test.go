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

package triple

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

import (
	"github.com/stretchr/testify/require"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"google.golang.org/protobuf/types/known/wrapperspb"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/filter"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
	tri "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol"
)

// messageLog records the direction of each observed message: S for sent, R
// for received.
type messageLog struct {
	mu  sync.Mutex
	got []string
}

func (l *messageLog) observe(sent bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if sent {
		l.got = append(l.got, "S")
	} else {
		l.got = append(l.got, "R")
	}
}

func (l *messageLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.got, "")
}

func TestOpenStreamObservesMessages(t *testing.T) {
	client := newStreamEndTestServer(t)
	tests := []struct {
		name string
		run  func(t *testing.T, ctx context.Context, inv base.Invocation)
		want string
	}{
		{name: "bidi", want: "SRSR", run: func(t *testing.T, ctx context.Context, inv base.Invocation) {
			raw, err := openStream(ctx, inv, func(ctx context.Context) (any, error) { return client.CallBidiStream(ctx, "Bidi") })
			require.NoError(t, err)
			stream := raw.(*tri.BidiStreamForClient)
			for _, m := range []string{"a", "b"} {
				require.NoError(t, stream.Send(&wrapperspb.StringValue{Value: m}))
				require.NoError(t, stream.Receive(&wrapperspb.StringValue{}))
			}
			require.NoError(t, stream.CloseRequest())
			require.ErrorIs(t, stream.Receive(&wrapperspb.StringValue{}), io.EOF)
			require.NoError(t, stream.CloseResponse())
		}},
		{name: "bidi provider error", want: "SRS", run: func(t *testing.T, ctx context.Context, inv base.Invocation) {
			raw, err := openStream(ctx, inv, func(ctx context.Context) (any, error) { return client.CallBidiStream(ctx, "Bidi") })
			require.NoError(t, err)
			stream := raw.(*tri.BidiStreamForClient)
			require.NoError(t, stream.Send(&wrapperspb.StringValue{Value: "a"}))
			require.NoError(t, stream.Receive(&wrapperspb.StringValue{}))
			require.NoError(t, stream.Send(&wrapperspb.StringValue{Value: "fail"}))
			require.Equal(t, tri.CodeUnavailable, tri.CodeOf(stream.Receive(&wrapperspb.StringValue{})))
			require.NoError(t, stream.CloseResponse())
		}},
		{name: "server", want: "SR", run: func(t *testing.T, ctx context.Context, inv base.Invocation) {
			raw, err := openStream(ctx, inv, func(ctx context.Context) (any, error) {
				return client.CallServerStream(ctx, tri.NewRequest(&wrapperspb.StringValue{Value: "ok"}), "Server")
			})
			require.NoError(t, err)
			stream := raw.(*tri.ServerStreamForClient)
			for stream.Receive(&wrapperspb.StringValue{}) {
			}
			require.NoError(t, stream.Err())
			require.NoError(t, stream.Close())
		}},
		{name: "client", want: "SSR", run: func(t *testing.T, ctx context.Context, inv base.Invocation) {
			raw, err := openStream(ctx, inv, func(ctx context.Context) (any, error) { return client.CallClientStream(ctx, "Client") })
			require.NoError(t, err)
			stream := raw.(*tri.ClientStreamForClient)
			require.NoError(t, stream.Send(&wrapperspb.StringValue{Value: "a"}))
			require.NoError(t, stream.Send(&wrapperspb.StringValue{Value: "b"}))
			require.NoError(t, stream.CloseAndReceive(tri.NewResponse(&wrapperspb.StringValue{})))
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			inv := invocation.NewRPCInvocation("Call", nil, nil)
			log := &messageLog{}
			ctx := base.ObserveStreamMessages(context.Background(), inv, log.observe)
			test.run(t, ctx, inv)
			require.Equal(t, test.want, log.String())
		})
	}
}

func TestStreamMessageInterceptorRelaysMessages(t *testing.T) {
	logs := make(chan *messageLog, 1)
	observe := func(ctx context.Context) {
		log := &messageLog{}
		messages := base.ServerStreamMessagesOf(ctx)
		require.NotNil(t, messages)
		require.True(t, messages.Observe(log.observe))
		logs <- log
	}
	interceptor := tri.WithInterceptors(streamMessageInterceptor{})
	mux := http.NewServeMux()
	mux.Handle("/svc/Bidi", tri.NewBidiStreamHandler("/svc/Bidi", func(ctx context.Context, stream *tri.BidiStream) error {
		observe(ctx)
		for {
			msg := &wrapperspb.StringValue{}
			if err := stream.Receive(msg); err != nil {
				if errors.Is(err, io.EOF) {
					return nil
				}
				return err
			}
			if err := stream.Send(msg); err != nil {
				return err
			}
		}
	}, interceptor))
	mux.Handle("/svc/Server", tri.NewServerStreamHandler("/svc/Server", func() any { return &wrapperspb.StringValue{} },
		func(ctx context.Context, _ *tri.Request, stream *tri.ServerStream) error {
			observe(ctx)
			for _, m := range []string{"a", "b"} {
				if err := stream.Send(&wrapperspb.StringValue{Value: m}); err != nil {
					return err
				}
			}
			return nil
		}, interceptor))
	server := httptest.NewUnstartedServer(mux)
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)
	client := tri.NewClient(server.Client(), server.URL+"/svc")
	ctx := context.Background()

	bidi, err := client.CallBidiStream(ctx, "Bidi")
	require.NoError(t, err)
	for _, m := range []string{"a", "b"} {
		require.NoError(t, bidi.Send(&wrapperspb.StringValue{Value: m}))
		require.NoError(t, bidi.Receive(&wrapperspb.StringValue{}))
	}
	require.NoError(t, bidi.CloseRequest())
	require.ErrorIs(t, bidi.Receive(&wrapperspb.StringValue{}), io.EOF)
	require.NoError(t, bidi.CloseResponse())
	require.Equal(t, "RSRS", (<-logs).String())

	serverStream, err := client.CallServerStream(ctx, tri.NewRequest(&wrapperspb.StringValue{Value: "ok"}), "Server")
	require.NoError(t, err)
	for serverStream.Receive(&wrapperspb.StringValue{}) {
	}
	require.NoError(t, serverStream.Err())
	require.NoError(t, serverStream.Close())
	// The request arrives before the handler attaches and is replayed.
	require.Equal(t, "RSS", (<-logs).String())
}

// filteredInvoker runs one filter in front of an invoker, as the provider's
// filter chain does.
type filteredInvoker struct {
	base.Invoker
	filter filter.Filter
	next   base.Invoker
}

func (i *filteredInvoker) Invoke(ctx context.Context, inv base.Invocation) result.Result {
	return i.filter.Invoke(ctx, i.next, inv)
}

// echoStreamInvoker serves the streaming methods of the message event test.
type echoStreamInvoker struct{ base.Invoker }

func (i *echoStreamInvoker) Invoke(_ context.Context, inv base.Invocation) result.Result {
	res := &result.RPCResult{}
	switch first := inv.Arguments()[0].(type) {
	case *tri.BidiStream:
		// Flushing the headers sends no message.
		if err := first.Send(nil); err != nil {
			res.SetError(err)
			return res
		}
		for {
			msg := &wrapperspb.StringValue{}
			if err := first.Receive(msg); err != nil {
				if !errors.Is(err, io.EOF) {
					res.SetError(err)
				}
				return res
			}
			if err := first.Send(msg); err != nil {
				res.SetError(err)
				return res
			}
		}
	case *tri.ClientStream:
		for first.Receive(&wrapperspb.StringValue{}) {
		}
		res.SetResult(tri.NewResponse(&wrapperspb.StringValue{Value: "done"}))
	default:
		stream := inv.Arguments()[1].(*tri.ServerStream)
		for _, m := range []string{"a", "b"} {
			if err := stream.Send(&wrapperspb.StringValue{Value: m}); err != nil {
				res.SetError(err)
				return res
			}
		}
	}
	return res
}

// streamCounts reads the message counts recorded on span.
func streamCounts(span sdktrace.ReadOnlySpan) [2]int64 {
	var counts [2]int64
	for _, attr := range span.Attributes() {
		switch string(attr.Key) {
		case constant.DubboStreamRequestMessagesKey:
			counts[0] = attr.Value.AsInt64()
		case constant.DubboStreamResponseMessagesKey:
			counts[1] = attr.Value.AsInt64()
		}
	}
	return counts
}

func requireTimeToFirstResponse(t *testing.T, span sdktrace.ReadOnlySpan, want bool) {
	t.Helper()
	for _, attr := range span.Attributes() {
		if string(attr.Key) == constant.DubboStreamTimeToFirstResponseKey {
			require.True(t, want, "unexpected first response time on %s span", span.SpanKind())
			require.Equal(t, attribute.FLOAT64, attr.Value.Type())
			require.GreaterOrEqual(t, attr.Value.AsFloat64(), 0.0)
			return
		}
	}
	require.False(t, want, "missing first response time on %s span", span.SpanKind())
}

func spanOfKind(t *testing.T, spans []sdktrace.ReadOnlySpan, kind trace.SpanKind) sdktrace.ReadOnlySpan {
	t.Helper()
	for _, span := range spans {
		if span.SpanKind() == kind {
			return span
		}
	}
	t.Fatalf("no %s span", kind)
	return nil
}

// TestTripleStreamMessageCounts goes through the production TripleInvoker and
// Triple server with the client and server trace filters.
func TestTripleStreamMessageCounts(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() { otel.SetTracerProvider(previous) })
	clientFilter, ok := extension.GetFilter(constant.OTELClientTraceKey)
	require.True(t, ok)
	serverFilter, ok := extension.GetFilter(constant.OTELServerTraceKey)
	require.True(t, ok)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := listener.Addr().String()
	require.NoError(t, listener.Close())
	url, err := common.NewURL("tri://" + addr + "/svc?interface=svc")
	require.NoError(t, err)

	server := NewServer(nil)
	server.triServer = tri.NewServer(addr, nil)
	streamInit := func(stream any) any { return stream }
	info := &common.ServiceInfo{Methods: []common.MethodInfo{
		{Name: "Bidi", Type: constant.CallBidiStream, StreamInitFunc: streamInit},
		{Name: "Client", Type: constant.CallClientStream, StreamInitFunc: streamInit},
		{Name: "Server", Type: constant.CallServerStream, StreamInitFunc: streamInit,
			ReqInitFunc: func() any { return &wrapperspb.StringValue{} }},
	}}
	providerInvoker := &filteredInvoker{
		Invoker: base.NewBaseInvoker(url),
		filter:  serverFilter,
		next:    &echoStreamInvoker{Invoker: base.NewBaseInvoker(url)},
	}
	require.NoError(t, server.refreshService(providerInvoker, info))
	server.triServer.Start(constant.CallHTTP2, nil)
	t.Cleanup(func() { _ = server.triServer.Stop() })
	require.Eventually(t, func() bool {
		conn, dialErr := net.DialTimeout("tcp", addr, 100*time.Millisecond)
		if dialErr == nil {
			_ = conn.Close()
		}
		return dialErr == nil
	}, 3*time.Second, 20*time.Millisecond)

	cm, err := newClientManager(url)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cm.close() })
	consumerInvoker := newTestTripleInvoker(url, cm)
	call := func(method, callType string, args ...any) any {
		inv := invocation.NewRPCInvocationWithOptions(invocation.WithMethodName(method), invocation.WithParameterRawValues(args))
		inv.SetAttribute(constant.CallTypeKey, callType)
		res := clientFilter.Invoke(context.Background(), consumerInvoker, inv)
		require.NoError(t, res.Error())
		return res.Result()
	}
	tests := []struct {
		name         string
		run          func(t *testing.T)
		wantConsumer [2]int64
		wantProvider [2]int64
	}{
		{
			name: "bidi",
			run: func(t *testing.T) {
				stream := call("Bidi", constant.CallBidiStream).(*tri.BidiStreamForClient)
				require.NoError(t, stream.Send(nil))
				for _, m := range []string{"a", "b"} {
					require.NoError(t, stream.Send(&wrapperspb.StringValue{Value: m}))
					require.NoError(t, stream.Receive(&wrapperspb.StringValue{}))
				}
				require.NoError(t, stream.CloseRequest())
				require.ErrorIs(t, stream.Receive(&wrapperspb.StringValue{}), io.EOF)
				require.NoError(t, stream.CloseResponse())
			},
			wantConsumer: [2]int64{2, 2},
			wantProvider: [2]int64{2, 2},
		},
		{
			name: "server",
			run: func(t *testing.T) {
				stream := call("Server", constant.CallServerStream, &wrapperspb.StringValue{Value: "go"}).(*tri.ServerStreamForClient)
				for stream.Receive(&wrapperspb.StringValue{}) {
				}
				require.NoError(t, stream.Err())
				require.NoError(t, stream.Close())
			},
			wantConsumer: [2]int64{1, 2},
			wantProvider: [2]int64{1, 2},
		},
		{
			// The provider sends the response after its method returns, when
			// its span has already ended.
			name: "client",
			run: func(t *testing.T) {
				stream := call("Client", constant.CallClientStream).(*tri.ClientStreamForClient)
				require.NoError(t, stream.Send(&wrapperspb.StringValue{Value: "a"}))
				require.NoError(t, stream.Send(&wrapperspb.StringValue{Value: "b"}))
				require.NoError(t, stream.CloseAndReceive(tri.NewResponse(&wrapperspb.StringValue{})))
			},
			wantConsumer: [2]int64{2, 1},
			wantProvider: [2]int64{2, 0},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			recorder.Reset()
			test.run(t)
			ended := recorder.Ended()
			require.Len(t, ended, 2)
			consumer, provider := spanOfKind(t, ended, trace.SpanKindClient), spanOfKind(t, ended, trace.SpanKindServer)
			require.Equal(t, test.wantConsumer, streamCounts(consumer), "consumer requests, responses")
			require.Equal(t, test.wantProvider, streamCounts(provider), "provider requests, responses")
			requireTimeToFirstResponse(t, consumer, test.wantConsumer[1] > 0)
			requireTimeToFirstResponse(t, provider, test.wantProvider[1] > 0)
		})
	}
}
