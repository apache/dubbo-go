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

package triple_protocol

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

import (
	"github.com/dubbogo/grpc-go"
	"github.com/dubbogo/grpc-go/metadata"
)

import (
	"dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol/internal/assert"
	pingv1 "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol/internal/gen/proto/connect/ping/v1"
)

func TestStreamingHandlerMetadata(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		typ  StreamType
	}{
		{"client", StreamTypeClient},
		{"server", StreamTypeServer},
		{"bidi", StreamTypeBidi},
	} {
		t.Run(test.name, func(t *testing.T) {
			conn := newMockHandlerConn()
			conn.requestHdr.Set("X-Request", "in")
			setMetadata := func(ctx context.Context) {
				incoming, ok := FromIncomingContext(ctx)
				assert.True(t, ok)
				assert.Equal(t, incoming.Get("X-Request"), "in")
				assert.Nil(t, SetHeader(ctx, http.Header{"X-Header": {"one"}}))
				assert.Equal(t, conn.sendCalls, 0)
				assert.Nil(t, SendHeader(ctx, http.Header{"X-Header": {"two"}}))
				late := http.Header{"X-Header": {"late"}}
				assert.Equal(t, CodeOf(SetHeader(ctx, late)), CodeInternal)
				assert.Equal(t, CodeOf(SendHeader(ctx, late)), CodeInternal)
				assert.Equal(t, conn.sendCalls, 1)
				assert.Nil(t, SetTrailer(ctx, http.Header{"X-Trailer": {"end"}}))
			}

			var handle StreamingHandlerFunc
			switch test.typ {
			case StreamTypeClient:
				handle = generateClientStreamHandlerFunc("Sum", func(ctx context.Context, _ *ClientStream) (*Response, error) {
					setMetadata(ctx)
					return NewResponse(&pingv1.SumResponse{}), nil
				}, nil)
			case StreamTypeServer:
				handle = generateServerStreamHandlerFunc("CountUp", func() any { return &pingv1.CountUpRequest{} },
					func(ctx context.Context, _ *Request, _ *ServerStream) error {
						setMetadata(ctx)
						return nil
					}, nil)
			case StreamTypeBidi:
				handle = generateBidiStreamHandlerFunc("CumSum", func(ctx context.Context, _ *BidiStream) error {
					setMetadata(ctx)
					return nil
				}, nil)
			}
			assert.Nil(t, handle(t.Context(), conn))
			assert.Equal(t, conn.responseHdr.Values("X-Header"), []string{"one", "two"})
			assert.Equal(t, conn.responseTrlr.Values("X-Trailer"), []string{"end"})
			assert.Equal(t, conn.requestHdr, http.Header{"X-Request": {"in"}})
		})
	}
}

func TestStreamHeaderAfterFirstMessage(t *testing.T) {
	t.Parallel()
	conn := newMockHandlerConn()
	handle := generateBidiStreamHandlerFunc("CumSum", func(ctx context.Context, stream *BidiStream) error {
		assert.Nil(t, stream.Send(&pingv1.CumSumResponse{}))
		assert.Equal(t, CodeOf(SetHeader(ctx, http.Header{"X-Late": {"1"}})), CodeInternal)
		assert.Equal(t, CodeOf(SendHeader(ctx, nil)), CodeInternal)
		assert.Nil(t, SetTrailer(ctx, http.Header{"X-End": {"done"}}))
		return stream.Send(&pingv1.CumSumResponse{})
	}, nil)
	assert.Nil(t, handle(t.Context(), conn))
	assert.Equal(t, conn.sendCalls, 2)
	assert.Equal(t, len(conn.responseHdr), 0)
	assert.Equal(t, conn.responseTrlr.Get("X-End"), "done")
}

type earlyHeaderInterceptor struct{ UnaryInterceptorFunc }

func (earlyHeaderInterceptor) WrapStreamingHandler(next StreamingHandlerFunc) StreamingHandlerFunc {
	return func(ctx context.Context, conn StreamingHandlerConn) error {
		if err := conn.Send(nil); err != nil {
			return err
		}
		// An interceptor may expose only the public connection interface.
		return next(ctx, struct{ StreamingHandlerConn }{conn})
	}
}

func TestStreamHeaderAfterInterceptorFlush(t *testing.T) {
	t.Parallel()
	conn := newMockHandlerConn()
	handle := generateServerStreamHandlerFunc("CountUp", func() any { return &pingv1.CountUpRequest{} },
		func(ctx context.Context, _ *Request, _ *ServerStream) error {
			return SetHeader(ctx, http.Header{"X-Late": {"1"}})
		}, earlyHeaderInterceptor{})
	assert.Equal(t, CodeOf(handle(t.Context(), conn)), CodeInternal)
	assert.Equal(t, len(conn.responseHdr), 0)
	assert.Equal(t, conn.sendCalls, 1)
}

func TestClientStreamResponseHeaders(t *testing.T) {
	t.Parallel()
	t.Run("buffered", func(t *testing.T) {
		res, err := callSumWithHeaders(t, SetHeader, "ok")
		assert.Nil(t, err)
		assert.Equal(t, res.Header().Get("X-Result"), "ok")
		assert.Equal(t, res.Msg.(*pingv1.SumResponse).Sum, int64(42))
	})
	t.Run("flushed", func(t *testing.T) {
		res, err := callSumWithHeaders(t, SendHeader, "")
		assert.Nil(t, err)
		assert.Equal(t, res.Msg.(*pingv1.SumResponse).Sum, int64(42))
	})
	t.Run("late result header", func(t *testing.T) {
		res, err := callSumWithHeaders(t, SendHeader, "late")
		assert.Equal(t, CodeOf(err), CodeInternal)
		assert.Equal(t, res.Header().Get("X-Result"), "")
		assert.Equal(t, res.Msg.(*pingv1.SumResponse).Sum, int64(0))
	})
}

func callSumWithHeaders(t *testing.T, writeHeader func(context.Context, http.Header) error, resultHeader string) (*Response, error) {
	t.Helper()
	handler := NewClientStreamHandler("/ping.v1.PingService/Sum", func(ctx context.Context, stream *ClientStream) (*Response, error) {
		if !stream.Receive(&pingv1.SumRequest{}) {
			return nil, stream.Err()
		}
		if err := writeHeader(ctx, http.Header{"X-Early": {"1"}}); err != nil {
			return nil, err
		}
		res := NewResponse(&pingv1.SumResponse{Sum: 42})
		if resultHeader != "" {
			res.Header().Set("X-Result", resultHeader)
		}
		res.Trailer().Set("X-End", "done")
		return res, nil
	})
	server := httptest.NewUnstartedServer(handler)
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	client := NewClient(server.Client(), server.URL+"/ping.v1.PingService")
	stream, err := client.CallClientStream(ctx, "Sum")
	assert.Nil(t, err)
	assert.Nil(t, stream.Send(&pingv1.SumRequest{Number: 42}))
	res := NewResponse(&pingv1.SumResponse{})
	err = stream.CloseAndReceive(res)
	assert.Equal(t, res.Header().Get("X-Early"), "1")
	assert.Equal(t, res.Trailer().Get("X-End"), "done")
	return res, err
}

// The handler cannot send the first message until the client sees its headers.
// This catches implementations that buffer SendHeader until Send or write an empty frame.
func TestStreamSendHeaderBeforeMessage(t *testing.T) {
	t.Parallel()
	const procedure = "/ping.v1.PingService/CountUp"
	for _, test := range []struct {
		name       string
		newHandler func(string, <-chan struct{}) *Handler
		wantExtra  []string
	}{
		{name: "native", newHandler: newNativeEarlyHeaderHandler},
		{name: "compat", newHandler: newCompatEarlyHeaderHandler, wantExtra: []string{"a", "b"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			headersRead := make(chan struct{})
			handler := test.newHandler(procedure, headersRead)
			server := httptest.NewUnstartedServer(handler)
			server.EnableHTTP2 = true
			server.StartTLS()
			defer server.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			client := NewClient(server.Client(), server.URL+"/ping.v1.PingService")
			stream, err := client.CallServerStream(ctx, NewRequest(&pingv1.CountUpRequest{Number: 42}), "CountUp")
			assert.Nil(t, err)
			defer stream.Close()
			header := stream.ResponseHeader()
			close(headersRead)
			assert.Equal(t, header.Values("X-Early"), []string{"1"})
			assert.Equal(t, header.Values("X-Extra"), test.wantExtra)
			got := &pingv1.CountUpResponse{}
			assert.True(t, stream.Receive(got))
			assert.Equal(t, got.Number, int64(42))
			assert.False(t, stream.Receive(got))
			assert.Nil(t, stream.Err())
			assert.Equal(t, stream.ResponseTrailer().Values("X-End"), []string{"done"})
		})
	}
}

func newNativeEarlyHeaderHandler(procedure string, headersRead <-chan struct{}) *Handler {
	return NewServerStreamHandler(procedure, func() any { return &pingv1.CountUpRequest{} },
		func(ctx context.Context, _ *Request, stream *ServerStream) error {
			if err := SendHeader(ctx, http.Header{"x-early": {"1"}}); err != nil {
				return err
			}
			if err := waitForHeadersRead(ctx, headersRead); err != nil {
				return err
			}
			if err := SetTrailer(ctx, http.Header{"X-End": {"done"}}); err != nil {
				return err
			}
			return stream.Send(&pingv1.CountUpResponse{Number: 42})
		})
}

func newCompatEarlyHeaderHandler(procedure string, headersRead <-chan struct{}) *Handler {
	return NewCompatStreamHandler(procedure, nil, StreamTypeServer, func(_ any, stream grpc.ServerStream) error {
		if err := stream.RecvMsg(&pingv1.CountUpRequest{}); err != nil {
			return err
		}
		if err := stream.SetHeader(metadata.Pairs("x-early", "1")); err != nil {
			return err
		}
		if err := stream.SendHeader(metadata.Pairs("x-extra", "a", "x-extra", "b")); err != nil {
			return err
		}
		if err := waitForHeadersRead(stream.Context(), headersRead); err != nil {
			return err
		}
		stream.SetTrailer(metadata.Pairs("x-end", "done"))
		return stream.SendMsg(&pingv1.CountUpResponse{Number: 42})
	})
}

func waitForHeadersRead(ctx context.Context, headersRead <-chan struct{}) error {
	select {
	case <-headersRead:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func runCompatStream(t *testing.T, conn StreamingHandlerConn, interceptor Interceptor, check func(grpc.ServerStream)) {
	t.Helper()
	handle := generateCompatStreamHandlerFunc("Ping", nil, func(_ any, stream grpc.ServerStream) error {
		check(stream)
		return nil
	}, interceptor)
	assert.Nil(t, handle(t.Context(), conn))
}

func TestCompatStreamHeaderAfterInterceptorFlush(t *testing.T) {
	t.Parallel()
	conn := newMockHandlerConn()
	runCompatStream(t, conn, earlyHeaderInterceptor{}, func(stream grpc.ServerStream) {
		late := metadata.Pairs("x-late", "1")
		assert.Equal(t, CodeOf(stream.SetHeader(late)), CodeInternal)
		assert.Equal(t, CodeOf(stream.SendHeader(late)), CodeInternal)
		stream.SetTrailer(metadata.Pairs("x-end", "done"))
	})
	assert.Equal(t, conn.sendCalls, 1)
	assert.Equal(t, len(conn.responseHdr), 0)
	assert.Equal(t, conn.responseTrlr.Get("X-End"), "done")
}

func TestCompatStreamResponseMetadata(t *testing.T) {
	t.Parallel()
	conn := newMockHandlerConn()
	runCompatStream(t, conn, nil, func(stream grpc.ServerStream) {
		assert.Nil(t, stream.SetHeader(metadata.Pairs("x-id", "one", "x-data-bin", "\x00\xff")))
		assert.Nil(t, stream.SetHeader(metadata.Pairs("x-id", "two", "content-type", "ignored")))
		assert.Equal(t, conn.sendCalls, 0)
		assert.Nil(t, stream.SendHeader(metadata.Pairs("x-id", "three")))
		assert.Equal(t, CodeOf(stream.SendHeader(nil)), CodeInternal)
		stream.SetTrailer(metadata.Pairs("x-end", "one", "grpc-status", "13"))
		stream.SetTrailer(metadata.Pairs("x-end", "two"))
	})
	assert.Equal(t, conn.sendCalls, 1)
	assert.Equal(t, conn.responseHdr.Values("X-Id"), []string{"one", "two", "three"})
	assert.Equal(t, conn.responseHdr.Get("X-Data-Bin"), "AP8")
	assert.Equal(t, conn.responseHdr.Get("Content-Type"), "")
	assert.Equal(t, conn.responseTrlr, http.Header{"X-End": {"one", "two"}})
}

func TestCompatStreamHeaderAfterMessage(t *testing.T) {
	t.Parallel()
	conn := newMockHandlerConn()
	runCompatStream(t, conn, nil, func(stream grpc.ServerStream) {
		assert.Nil(t, stream.SendMsg(&pingv1.PingResponse{}))
		// Replacing the application context must not reset the stream's send state.
		stream.(grpc.CtxSetterStream).SetContext(t.Context())
		assert.Equal(t, CodeOf(stream.SetHeader(metadata.Pairs("x-late", "1"))), CodeInternal)
		assert.Equal(t, CodeOf(stream.SendHeader(nil)), CodeInternal)
	})
	assert.Equal(t, conn.sendCalls, 1)
	assert.Equal(t, len(conn.responseHdr), 0)
}

func TestCompatStreamSendHeaderError(t *testing.T) {
	t.Parallel()
	sendErr := errors.New("flush failed")
	conn := &stubHandlerConn{sendErr: sendErr}
	runCompatStream(t, conn, nil, func(stream grpc.ServerStream) {
		assert.ErrorIs(t, stream.SendHeader(nil), sendErr)
		assert.Equal(t, CodeOf(stream.SendHeader(nil)), CodeInternal)
	})
	assert.Equal(t, conn.sent, []any{nil})
}
