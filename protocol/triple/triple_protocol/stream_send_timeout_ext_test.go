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

package triple_protocol_test

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

import (
	"github.com/quic-go/quic-go/http3"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"
)

import (
	triple "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol"
	"dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol/internal/assert"
	pingv1 "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol/internal/gen/proto/connect/ping/v1"
)

const (
	sendTimeoutTestTimeout = 200 * time.Millisecond
	// sendTimeoutTestWait bounds how long a test waits for something the send
	// timeout should cause.
	sendTimeoutTestWait = 5 * time.Second
)

// bigPingText is far larger than an HTTP/2 frame and random, so compression
// cannot shrink it and a few messages fill the peer's flow-control window.
var bigPingText = func() string {
	buf := make([]byte, 128<<10)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}()

// newSendTimeoutServer serves handler on procedure over TLS HTTP/2 ("tls"),
// cleartext HTTP/2 ("h2c") or HTTP/3 ("h3"), and returns a client for the
// service.
func newSendTimeoutServer(t *testing.T, transport, procedure string, handler http.Handler, opts ...triple.ClientOption) *triple.Client {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle(procedure, handler)
	switch transport {
	case "h2c":
		server := httptest.NewServer(h2c.NewHandler(mux, &http2.Server{}))
		t.Cleanup(server.Close)
		h2cClient := &http.Client{Transport: &http2.Transport{
			AllowHTTP: true,
			DialTLSContext: func(ctx context.Context, network, addr string, _ *tls.Config) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, addr)
			},
		}}
		return triple.NewClient(h2cClient, server.URL+"/connect.ping.v1.PingService", opts...)
	case "h3":
		// Borrow httptest's certificate for the QUIC listener.
		certSource := httptest.NewTLSServer(http.NotFoundHandler())
		certs := certSource.TLS.Certificates
		certSource.Close()
		udpConn, err := net.ListenPacket("udp", "127.0.0.1:0")
		assert.Nil(t, err)
		server := &http3.Server{
			Handler:   mux,
			TLSConfig: http3.ConfigureTLSConfig(&tls.Config{Certificates: certs}), //nolint:gosec
			Logger:    slog.New(slog.DiscardHandler),
		}
		go func() { _ = server.Serve(udpConn) }()
		t.Cleanup(func() { _ = server.Close() })
		h3Transport := &http3.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}} //nolint:gosec
		t.Cleanup(func() { _ = h3Transport.Close() })
		return triple.NewClient(&http.Client{Transport: h3Transport}, "https://"+udpConn.LocalAddr().String()+"/connect.ping.v1.PingService", opts...)
	default:
		server := newSendTimeoutTLSServer(t, mux)
		return triple.NewClient(server.Client(), server.URL+"/connect.ping.v1.PingService", opts...)
	}
}

func newSendTimeoutTLSServer(t *testing.T, mux *http.ServeMux) *httptest.Server {
	t.Helper()
	server := httptest.NewUnstartedServer(mux)
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)
	return server
}

// TestHandlerStreamSendTimeout covers a provider streaming to a consumer that
// never reads: with a send timeout, the handler's Send fails with
// deadline_exceeded and the consumer sees the stream end; without one, Send
// keeps waiting.
func TestHandlerStreamSendTimeout(t *testing.T) {
	t.Parallel()
	for _, transport := range []string{"tls", "h2c", "h3"} {
		for _, timeout := range []time.Duration{sendTimeoutTestTimeout, 0} {
			t.Run(transport+"/timeout="+timeout.String(), func(t *testing.T) {
				t.Parallel()
				testHandlerStreamSendTimeout(t, transport, timeout)
			})
		}
	}
}

func testHandlerStreamSendTimeout(t *testing.T, transport string, timeout time.Duration) {
	sendErr := make(chan error, 1)
	handler := triple.NewServerStreamHandler("/connect.ping.v1.PingService/CountUp",
		func() any { return &pingv1.PingRequest{} },
		func(ctx context.Context, _ *triple.Request, stream *triple.ServerStream) error {
			err := floodStream(stream)
			sendErr <- err
			return err
		},
		triple.WithStreamSendTimeout(timeout),
		// Compressing every message would slow the handler down enough on a
		// loaded machine to delay filling the window.
		triple.WithCompressMinBytes(math.MaxInt32))
	client := newSendTimeoutServer(t, transport, "/connect.ping.v1.PingService/CountUp", handler)

	stream, err := client.CallServerStream(t.Context(), triple.NewRequest(&pingv1.PingRequest{}), "CountUp")
	assert.Nil(t, err)

	if timeout == 0 {
		select {
		case err := <-sendErr:
			t.Fatalf("Send returned %v while the consumer was not reading", err)
		case <-time.After(5 * sendTimeoutTestTimeout):
		}
		return
	}
	select {
	case err := <-sendErr:
		assert.Equal(t, triple.CodeOf(err), triple.CodeDeadlineExceeded, assert.Sprintf("handler Send error: %v", err))
	case <-time.After(sendTimeoutTestWait):
		t.Fatal("the handler's Send did not time out")
	}
	assertStreamReset(t, stream)
}

// floodStream sends large messages until Send fails or 400 are sent.
func floodStream(stream *triple.ServerStream) error {
	for range 400 {
		if err := stream.Send(&pingv1.PingResponse{Text: bigPingText}); err != nil {
			return err
		}
	}
	return nil
}

// assertStreamReset drains stream and checks that it ended with a reset,
// rather than with a cut-off message.
func assertStreamReset(t *testing.T, stream *triple.ServerStreamForClient) {
	t.Helper()
	received := make(chan struct{})
	go func() {
		for stream.Receive(&pingv1.PingResponse{}) {
		}
		close(received)
	}()
	select {
	case <-received:
		assert.NotNil(t, stream.Err())
		assert.True(t, strings.Contains(stream.Err().Error(), "INTERNAL_ERROR"),
			assert.Sprintf("consumer error %v does not report a stream reset", stream.Err()))
	case <-time.After(sendTimeoutTestWait):
		t.Fatal("the consumer did not see the stream end")
	}
}

// TestHandlerStreamSendTimeoutKeepsOtherErrors covers a handler Send that
// fails after its deadline for a reason other than the deadline: the error
// keeps its own code instead of becoming deadline_exceeded.
func TestHandlerStreamSendTimeoutKeepsOtherErrors(t *testing.T) {
	t.Parallel()
	for _, transport := range []string{"tls", "h2c", "h3"} {
		t.Run(transport, func(t *testing.T) {
			t.Parallel()
			sendErr := make(chan error, 1)
			handler := triple.NewServerStreamHandler("/connect.ping.v1.PingService/CountUp",
				func() any { return &pingv1.PingRequest{} },
				func(ctx context.Context, _ *triple.Request, stream *triple.ServerStream) error {
					err := stream.Send(&pingv1.PingResponse{Text: bigPingText})
					sendErr <- err
					return err
				},
				// The deadline passes before the message is encoded, and the
				// encoder rejects the message before anything is written.
				triple.WithStreamSendTimeout(time.Nanosecond),
				triple.WithSendMaxBytes(1024),
				triple.WithCompressMinBytes(math.MaxInt32))
			client := newSendTimeoutServer(t, transport, "/connect.ping.v1.PingService/CountUp", handler)

			stream, err := client.CallServerStream(t.Context(), triple.NewRequest(&pingv1.PingRequest{}), "CountUp")
			assert.Nil(t, err)
			go func() {
				for stream.Receive(&pingv1.PingResponse{}) {
				}
			}()
			select {
			case err := <-sendErr:
				assert.Equal(t, triple.CodeOf(err), triple.CodeResourceExhausted, assert.Sprintf("handler Send error: %v", err))
			case <-time.After(sendTimeoutTestWait):
				t.Fatal("the handler's Send did not return")
			}
		})
	}
}

// TestClientStreamSendTimeout covers a consumer uploading to a provider that
// never reads: with a send timeout, Send fails with deadline_exceeded and the
// provider's handler is canceled.
func TestClientStreamSendTimeout(t *testing.T) {
	t.Parallel()
	for _, buffering := range []bool{true, false} {
		name := "buffered"
		if !buffering {
			name = "unbuffered"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testClientStreamSendTimeout(t, buffering)
		})
	}
}

func testClientStreamSendTimeout(t *testing.T, buffering bool) {
	stream, handlerEnded := startBlockedUpload(t, buffering)
	sendErr := make(chan error, 1)
	go func() {
		for range 400 {
			if err := stream.Send(&pingv1.PingRequest{Text: bigPingText}); err != nil {
				sendErr <- err
				return
			}
		}
		sendErr <- nil
	}()
	select {
	case err := <-sendErr:
		assert.Equal(t, triple.CodeOf(err), triple.CodeDeadlineExceeded, assert.Sprintf("Send error: %v", err))
	case <-time.After(sendTimeoutTestWait):
		t.Fatal("Send did not time out")
	}
	select {
	case err := <-handlerEnded:
		assert.ErrorIs(t, err, context.Canceled)
	case <-time.After(sendTimeoutTestWait):
		t.Fatal("the provider's handler was not canceled")
	}
}

// startBlockedUpload opens a stream to a handler that never reads the request.
func startBlockedUpload(t *testing.T, buffering bool) (*triple.ClientStreamForClient, <-chan error) {
	t.Helper()
	handlerStarted := make(chan struct{})
	handlerEnded := make(chan error, 1)
	const procedure = "/connect.ping.v1.PingService/Sum"
	handler := triple.NewClientStreamHandler(procedure,
		func(ctx context.Context, _ *triple.ClientStream) (*triple.Response, error) {
			close(handlerStarted)
			<-ctx.Done()
			handlerEnded <- ctx.Err()
			return nil, ctx.Err()
		})
	opts := []triple.ClientOption{triple.WithStreamSendTimeout(sendTimeoutTestTimeout)}
	if !buffering {
		opts = append(opts, triple.WithoutWriteBuffering())
	}
	mux := http.NewServeMux()
	mux.Handle(procedure, handler)
	server := newSendTimeoutTLSServer(t, mux)
	warmUpHTTP2(t, server)
	client := triple.NewClient(server.Client(), server.URL+"/connect.ping.v1.PingService", opts...)

	// Canceling the test context releases a stream left open by a
	// failure, so the server can shut down.
	stream, err := client.CallClientStream(t.Context(), "Sum")
	assert.Nil(t, err)

	// Start the RPC with just the headers. Only fill the flow-control
	// window once there is a running handler to cancel.
	assert.Nil(t, stream.Send(nil))
	select {
	case <-handlerStarted:
	case <-time.After(sendTimeoutTestWait):
		t.Fatal("the provider's handler did not start")
	}
	return stream, handlerEnded
}

// The first Send includes dialing and TLS negotiation, which can outlast the
// send timeout on a busy runner. HEAD / establishes the connection without
// starting the RPC or consuming any of its flow-control window.
func warmUpHTTP2(t *testing.T, server *httptest.Server) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), sendTimeoutTestWait)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, server.URL, nil)
	assert.Nil(t, err)
	resp, err := server.Client().Do(req)
	assert.Nil(t, err)
	assert.Nil(t, resp.Body.Close())
	assert.Equal(t, resp.ProtoMajor, 2)
}

// TestStreamSendTimeoutIgnoresGapsBetweenSends verifies that only time spent
// waiting in Send counts: both sides pause between messages for longer than
// the timeout, and the stream completes.
func TestStreamSendTimeoutIgnoresGapsBetweenSends(t *testing.T) {
	t.Parallel()
	const messages = 3
	pause := 2 * sendTimeoutTestTimeout
	handler := triple.NewBidiStreamHandler("/connect.ping.v1.PingService/CumSum",
		func(ctx context.Context, stream *triple.BidiStream) error {
			for range messages {
				if err := stream.Receive(&pingv1.PingRequest{}); err != nil {
					return err
				}
				time.Sleep(pause)
				if err := stream.Send(&pingv1.PingResponse{Text: "pong"}); err != nil {
					return err
				}
			}
			return nil
		},
		triple.WithStreamSendTimeout(sendTimeoutTestTimeout))
	client := newSendTimeoutServer(t, "tls", "/connect.ping.v1.PingService/CumSum", handler,
		triple.WithStreamSendTimeout(sendTimeoutTestTimeout))

	stream, err := client.CallBidiStream(context.Background(), "CumSum")
	assert.Nil(t, err)
	for i := range messages {
		if i > 0 {
			time.Sleep(pause)
		}
		assert.Nil(t, stream.Send(&pingv1.PingRequest{Text: "ping"}))
		assert.Nil(t, stream.Receive(&pingv1.PingResponse{}))
	}
	assert.Nil(t, stream.CloseRequest())
	assert.Nil(t, stream.CloseResponse())
}

// TestStreamTimeoutSemantics pins how timeouts bound a stream: the client's
// configured request timeout applies to unary calls only, while a deadline on
// the call's context bounds the whole stream, on both sides.
func TestStreamTimeoutSemantics(t *testing.T) {
	t.Parallel()
	const pause = 400 * time.Millisecond
	handlerEnded := make(chan error, 2)
	handlerDeadline := make(chan bool, 2)
	handler := triple.NewServerStreamHandler("/connect.ping.v1.PingService/CountUp",
		func() any { return &pingv1.PingRequest{} },
		func(ctx context.Context, _ *triple.Request, stream *triple.ServerStream) error {
			_, hasDeadline := ctx.Deadline()
			handlerDeadline <- hasDeadline
			for range 4 {
				if err := stream.Send(&pingv1.PingResponse{Text: "tick"}); err != nil {
					handlerEnded <- err
					return err
				}
				select {
				case <-ctx.Done():
					handlerEnded <- ctx.Err()
					return ctx.Err()
				case <-time.After(pause):
				}
			}
			handlerEnded <- nil
			return nil
		})

	t.Run("request timeout", func(t *testing.T) {
		client := newSendTimeoutServer(t, "h2c", "/connect.ping.v1.PingService/CountUp", handler,
			triple.WithTimeout(pause/2))
		stream, err := client.CallServerStream(context.Background(), triple.NewRequest(&pingv1.PingRequest{}), "CountUp")
		assert.Nil(t, err)
		received := 0
		for stream.Receive(&pingv1.PingResponse{}) {
			received++
		}
		assert.Nil(t, stream.Err())
		assert.Equal(t, received, 4)
		assert.False(t, <-handlerDeadline, assert.Sprintf("the request timeout reached the provider"))
		assert.Nil(t, <-handlerEnded)
	})

	t.Run("context deadline", func(t *testing.T) {
		client := newSendTimeoutServer(t, "h2c", "/connect.ping.v1.PingService/CountUp", handler)
		ctx, cancel := context.WithTimeout(context.Background(), pause+pause/2)
		defer cancel()
		stream, err := client.CallServerStream(ctx, triple.NewRequest(&pingv1.PingRequest{}), "CountUp")
		assert.Nil(t, err)
		received := 0
		for stream.Receive(&pingv1.PingResponse{}) {
			received++
		}
		assert.True(t, received >= 1 && received < 4, assert.Sprintf("received %d messages", received))
		assert.NotNil(t, stream.Err())
		assert.True(t, <-handlerDeadline, assert.Sprintf("the provider did not receive the deadline"))
		select {
		case err := <-handlerEnded:
			assert.NotNil(t, err, assert.Sprintf("the provider's stream outlived the deadline"))
		case <-time.After(sendTimeoutTestWait):
			t.Fatal("the provider's stream was not ended by the deadline")
		}
	})
}

// TestStreamSendTimeoutLeavesUnaryCallsAlone verifies that the stream send
// timeout does not apply to unary calls, which have their own deadline: a
// timeout far too short for a large message lets the call complete, on the
// client's duplex path and on the handler.
func TestStreamSendTimeoutLeavesUnaryCallsAlone(t *testing.T) {
	t.Parallel()
	handler := triple.NewUnaryHandler("/connect.ping.v1.PingService/Ping",
		func() any { return &pingv1.PingRequest{} },
		func(_ context.Context, req *triple.Request) (*triple.Response, error) {
			return triple.NewResponse(&pingv1.PingResponse{Text: req.Msg.(*pingv1.PingRequest).Text}), nil
		},
		triple.WithStreamSendTimeout(time.Nanosecond))
	client := newSendTimeoutServer(t, "tls", "/connect.ping.v1.PingService/Ping", handler,
		triple.WithStreamSendTimeout(time.Nanosecond), triple.WithoutUnaryFastPath())

	response := &pingv1.PingResponse{}
	err := client.CallUnary(context.Background(), triple.NewRequest(&pingv1.PingRequest{Text: bigPingText}), "Ping", triple.NewResponse(response))
	assert.Nil(t, err)
	assert.Equal(t, len(response.Text), len(bigPingText))
}
