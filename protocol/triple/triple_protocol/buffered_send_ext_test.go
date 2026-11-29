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
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

import (
	triple "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol"
	"dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol/internal/assert"
	pingv1 "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol/internal/gen/proto/connect/ping/v1"
	"dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol/internal/gen/proto/connect/ping/v1/pingv1connect"
)

// newSignalingServer starts an HTTP/2 server for handler and returns a client
// for it with write buffering on, the default.
func newSignalingServer(t *testing.T, procedure string, handler http.Handler) *triple.Client {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle(procedure, handler)
	server := httptest.NewUnstartedServer(mux)
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)
	return triple.NewClient(server.Client(), server.URL+"/ping.v1.PingService")
}

// TestClientStreamSendReachesPeerBeforeClose covers a client stream that
// sends a small message and keeps the stream open: the message must reach the
// server before CloseAndReceive.
func TestClientStreamSendReachesPeerBeforeClose(t *testing.T) {
	t.Parallel()
	got := make(chan struct{}, 1)
	client := newSignalingServer(t, "/ping.v1.PingService/Sum", triple.NewClientStreamHandler("/ping.v1.PingService/Sum",
		func(_ context.Context, stream *triple.ClientStream) (*triple.Response, error) {
			var sum int64
			for stream.Receive(&pingv1.SumRequest{}) {
				select {
				case got <- struct{}{}:
				default:
				}
				sum++
			}
			return triple.NewResponse(&pingv1.SumResponse{Sum: sum}), stream.Err()
		}))

	stream, err := client.CallClientStream(t.Context(), "Sum")
	assert.Nil(t, err)
	assert.Nil(t, stream.Send(&pingv1.SumRequest{Number: 1}))
	select {
	case <-got:
	case <-time.After(3 * time.Second):
		t.Fatal("the message stayed on the consumer until CloseAndReceive")
	}
	assert.Nil(t, stream.CloseAndReceive(triple.NewResponse(&pingv1.SumResponse{})))
}

// TestBidiSendReachesPeerWithoutReceive covers a bidi stream that only sends:
// the message must reach the server although nothing waits on the response.
func TestBidiSendReachesPeerWithoutReceive(t *testing.T) {
	t.Parallel()
	got := make(chan struct{}, 1)
	client := newSignalingServer(t, "/ping.v1.PingService/CumSum", triple.NewBidiStreamHandler("/ping.v1.PingService/CumSum",
		func(_ context.Context, stream *triple.BidiStream) error {
			for {
				if err := stream.Receive(&pingv1.CumSumRequest{}); err != nil {
					return nil
				}
				select {
				case got <- struct{}{}:
				default:
				}
			}
		}))

	stream, err := client.CallBidiStream(t.Context(), "CumSum")
	assert.Nil(t, err)
	assert.Nil(t, stream.Send(&pingv1.CumSumRequest{Number: 1}))
	select {
	case <-got:
	case <-time.After(3 * time.Second):
		t.Fatal("the message never reached the server")
	}
	assert.Nil(t, stream.CloseRequest())
	assert.Nil(t, stream.CloseResponse())
}

// TestBidiSendReachesPeerWhileReceiving covers the usual bidi pattern of one
// goroutine receiving while another sends, with write buffering on (the
// default): a Send made while Receive blocks must reach the peer.
func TestBidiSendReachesPeerWhileReceiving(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.Handle(pingv1connect.NewPingServiceHandler(pingServer{}))
	server := httptest.NewUnstartedServer(mux)
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)

	for _, exchangeFirst := range []bool{false, true} {
		name := "receive before first send"
		if exchangeFirst {
			name = "receive after first exchange"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client := pingv1connect.NewPingServiceClient(server.Client(), server.URL)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			stream, err := client.CumSum(ctx)
			assert.Nil(t, err)
			if exchangeFirst {
				assert.Nil(t, stream.Send(&pingv1.CumSumRequest{Number: 1}))
				assert.Nil(t, stream.Receive(&pingv1.CumSumResponse{}))
			}
			received := make(chan error, 1)
			go func() {
				received <- stream.Receive(&pingv1.CumSumResponse{})
			}()
			// Let the receiver block before sending.
			time.Sleep(50 * time.Millisecond)
			assert.Nil(t, stream.Send(&pingv1.CumSumRequest{Number: 2}))
			select {
			case err := <-received:
				assert.Nil(t, err)
			case <-time.After(3 * time.Second):
				// Reset the stream so the server can shut down.
				go func() { _ = stream.CloseResponse() }()
				t.Fatal("the message sent while receiving never reached the peer")
			}
			assert.Nil(t, stream.CloseRequest())
			assert.Nil(t, stream.CloseResponse())
		})
	}
}

// TestBidiReceiveNotHeldUpBySend covers a receive whose response arrives
// while another goroutine's Send is blocked because the server stopped reading
// the request: the receive must return.
func TestBidiReceiveNotHeldUpBySend(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	mux := http.NewServeMux()
	mux.Handle("/ping.v1.PingService/CumSum", triple.NewBidiStreamHandler("/ping.v1.PingService/CumSum",
		func(ctx context.Context, stream *triple.BidiStream) error {
			if err := stream.Receive(&pingv1.CumSumRequest{}); err != nil {
				return err
			}
			// Stop reading the request, so the consumer's large Send blocks,
			// then answer.
			time.Sleep(300 * time.Millisecond)
			if err := stream.Send(&pingv1.CumSumResponse{Sum: 1}); err != nil {
				return err
			}
			// Keep the stream open, and the Send blocked, until the test ends.
			select {
			case <-ctx.Done():
			case <-release:
			}
			return nil
		}))
	server := httptest.NewUnstartedServer(mux)
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })
	client := triple.NewClient(server.Client(), server.URL+"/ping.v1.PingService")

	stream, err := client.CallBidiStream(context.Background(), "CumSum")
	assert.Nil(t, err)
	assert.Nil(t, stream.Send(&pingv1.CumSumRequest{Number: 1}))
	received := make(chan error, 1)
	go func() {
		received <- stream.Receive(&pingv1.CumSumResponse{})
	}()
	time.Sleep(100 * time.Millisecond)
	go func() {
		_ = stream.Send(&pingv1.PingRequest{Text: strings.Repeat("x", 16<<20)})
	}()
	select {
	case err := <-received:
		assert.Nil(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("the receive was held up by the blocked Send")
	}
}
