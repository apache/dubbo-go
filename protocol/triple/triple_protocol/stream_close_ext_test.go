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
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

import (
	triple "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol"
	"dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol/internal/assert"
	pingv1 "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol/internal/gen/proto/connect/ping/v1"
	"dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol/internal/gen/proto/connect/ping/v1/pingv1connect"
)

const closeTestTimeout = time.Second

// TestServerStreamCloseDoesNotDrainResponse verifies that Close returns
// promptly after the client stops reading a server-streaming response.
//
// The server sends one message and then keeps the stream open. Close should
// release the response body without waiting for the stream to reach EOF.
func TestServerStreamCloseDoesNotDrainResponse(t *testing.T) {
	release, unblock := newCloseRelease()
	t.Cleanup(unblock)
	sent := make(chan struct{})
	client := newCloseLifecyclePingClient(t, &pluggablePingServer{
		countUp: func(ctx context.Context, req *triple.Request, stream *triple.ServerStream) error {
			if err := stream.Send(&pingv1.CountUpResponse{Number: 1}); err != nil {
				return err
			}
			close(sent)
			<-release
			return nil
		},
	})

	stream, err := client.CountUp(context.Background(), triple.NewRequest(&pingv1.CountUpRequest{}))
	assert.Nil(t, err)

	select {
	case <-sent:
	case <-time.After(closeTestTimeout):
		t.Fatal("server did not send the first response before close verification")
	}

	if !stream.Receive(&pingv1.CountUpResponse{}) {
		t.Fatalf("failed to receive first response before close verification: %v", stream.Err())
	}
	msg := stream.Msg().(*pingv1.CountUpResponse)
	assert.Equal(t, msg.Number, int64(1))

	done := make(chan error, 1)
	go func() {
		done <- stream.Close()
	}()
	assert.Nil(t, assertCloseReturnsPromptly(t, done, unblock, "ServerStreamForClient.Close blocked while draining the response"))
}

// TestBidiStreamCloseResponseDoesNotDrainResponse verifies that CloseResponse
// does not wait for EOF on a bidi response stream.
//
// After one successful receive, the server keeps the response side open.
// Closing the client receive side should still return promptly.
func TestBidiStreamCloseResponseDoesNotDrainResponse(t *testing.T) {
	release, unblock := newCloseRelease()
	t.Cleanup(unblock)
	received := make(chan struct{})
	sent := make(chan struct{})
	// This test drives the stream into a known in-flight state through a handler
	// signal rather than through Receive, and a bidi client never closes its own
	// request side. With write buffering on, the setup message would sit in the
	// buffer and the server would never see it, so the test runs on the
	// unbuffered write path. CloseResponse semantics are what it covers; the
	// buffered path has its own coverage in write_buffering_bidi_ext_test.go.
	client := newCloseLifecyclePingClient(t, &pluggablePingServer{
		cumSum: func(ctx context.Context, stream *triple.BidiStream) error {
			req := &pingv1.CumSumRequest{}
			if err := stream.Receive(req); err != nil {
				return err
			}
			close(received)
			if err := stream.Send(&pingv1.CumSumResponse{Sum: req.Number}); err != nil {
				return err
			}
			close(sent)
			<-release
			return nil
		},
	}, triple.WithoutWriteBuffering())

	stream, err := client.CumSum(context.Background())
	assert.Nil(t, err)
	if err := stream.Send(&pingv1.CumSumRequest{Number: 2}); err != nil {
		t.Fatalf("failed to send setup request before close verification: %v", err)
	}

	select {
	case <-received:
	case <-time.After(closeTestTimeout):
		t.Fatal("server did not receive the setup request before close verification")
	}
	select {
	case <-sent:
	case <-time.After(closeTestTimeout):
		t.Fatal("server did not send the setup response before close verification")
	}

	res := &pingv1.CumSumResponse{}
	if err := stream.Receive(res); err != nil {
		t.Fatalf("failed to receive setup response before close verification: %v", err)
	}
	assert.Equal(t, res.Sum, int64(2))

	done := make(chan error, 1)
	go func() {
		done <- stream.CloseResponse()
	}()
	assert.Nil(t, assertCloseReturnsPromptly(t, done, unblock, "BidiStreamForClient.CloseResponse blocked while draining the response"))
	assert.Nil(t, stream.CloseRequest())
}

// TestBidiStreamCloseResponseAfterServerStopsReading covers the case where the
// server returns an error before consuming the rest of the request stream.
//
// Once the client has received that error, CloseResponse should be local cleanup
// and should not wait for the server to continue the stream.
func TestBidiStreamCloseResponseAfterServerStopsReading(t *testing.T) {
	serverReceived := make(chan struct{})
	serverReturn := make(chan struct{})
	// Same reason as TestBidiStreamCloseResponseDoesNotDrainResponse: the setup
	// request is sequenced by a handler signal, so it needs the unbuffered write
	// path to reach the server before the close verification starts.
	client := newCloseLifecyclePingClient(t, &pluggablePingServer{
		cumSum: func(ctx context.Context, stream *triple.BidiStream) error {
			req := &pingv1.CumSumRequest{}
			if err := stream.Receive(req); err != nil {
				return err
			}
			close(serverReceived)
			<-serverReturn
			return triple.NewError(triple.CodeUnavailable, errors.New("server stopped reading"))
		},
	}, triple.WithoutWriteBuffering())

	stream, err := client.CumSum(context.Background())
	assert.Nil(t, err)
	if sendErr := stream.Send(&pingv1.CumSumRequest{Number: 1}); sendErr != nil {
		t.Fatalf("failed to send setup request before close verification: %v", sendErr)
	}

	select {
	case <-serverReceived:
	case <-time.After(closeTestTimeout):
		t.Fatal("server did not receive the setup request before close verification")
	}
	close(serverReturn)

	err = stream.Receive(&pingv1.CumSumResponse{})
	assert.NotNil(t, err)
	assert.Equal(t, triple.CodeOf(err), triple.CodeUnavailable)

	done := make(chan error, 1)
	go func() {
		done <- stream.CloseResponse()
	}()
	assert.Nil(t, assertCloseReturnsPromptly(t, done, nil, "BidiStreamForClient.CloseResponse blocked after server stopped reading"))
	assert.Nil(t, stream.CloseRequest())
}

// TestClientStreamCloseAndReceiveAfterServerReturnsError covers a client-stream
// RPC where the server returns an error before the client finishes sending all
// messages. CloseAndReceive should surface the server error and finish cleanup
// without hanging in CloseResponse.
func TestClientStreamCloseAndReceiveAfterServerReturnsError(t *testing.T) {
	client := newCloseLifecyclePingClient(t, &pluggablePingServer{
		sum: func(ctx context.Context, stream *triple.ClientStream) (*triple.Response, error) {
			return nil, triple.NewError(triple.CodeUnavailable, errors.New("server returned early"))
		},
	})

	stream, err := client.Sum(context.Background())
	assert.Nil(t, err)
	if err = stream.Send(&pingv1.SumRequest{Number: 1}); err != nil {
		assert.ErrorIs(t, err, io.EOF)
	}

	done := make(chan error, 1)
	go func() {
		done <- stream.CloseAndReceive(triple.NewResponse(&pingv1.SumResponse{}))
	}()
	err = assertCloseReturnsPromptly(t, done, nil, "ClientStreamForClient.CloseAndReceive blocked after server returned early")
	assert.NotNil(t, err)
	assert.Equal(t, triple.CodeOf(err), triple.CodeUnavailable)
}

func newCloseLifecyclePingClient(t *testing.T, pingServer pingv1connect.PingServiceHandler, opts ...triple.ClientOption) pingv1connect.PingServiceClient {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle(pingv1connect.NewPingServiceHandler(pingServer))
	server := httptest.NewUnstartedServer(mux)
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)
	return pingv1connect.NewPingServiceClient(server.Client(), server.URL, opts...)
}

// newCloseRelease returns a channel that lets tests keep the server handler
// alive until the client-side close call has completed. The unblock function is
// idempotent so cleanup can safely release the handler after failures.
func newCloseRelease() (<-chan struct{}, func()) {
	release := make(chan struct{})
	var once sync.Once
	return release, func() {
		once.Do(func() {
			close(release)
		})
	}
}

// assertCloseReturnsPromptly treats a timeout as evidence that close attempted
// to drain the response stream. On failure it releases the server first so the
// goroutine running the close call can finish before the test exits.
func assertCloseReturnsPromptly(t *testing.T, done <-chan error, unblock func(), failure string) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(closeTestTimeout):
		if unblock != nil {
			unblock()
			err := <-done
			assert.Nil(t, err)
		}
		t.Fatal(failure)
		return nil
	}
}

// TestServerStreamCloseBeforeFirstResponse verifies that Close returns at once
// while the server has not sent anything, and that the server sees the call
// canceled.
func TestServerStreamCloseBeforeFirstResponse(t *testing.T) {
	started := make(chan struct{})
	ended := make(chan error, 1)
	client := newCloseLifecyclePingClient(t, &pluggablePingServer{
		countUp: func(ctx context.Context, req *triple.Request, stream *triple.ServerStream) error {
			close(started)
			<-ctx.Done()
			ended <- ctx.Err()
			return ctx.Err()
		},
	})

	// Canceling ctx releases a Close that blocks, so a failure ends promptly.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream, err := client.CountUp(ctx, triple.NewRequest(&pingv1.CountUpRequest{}))
	assert.Nil(t, err)
	select {
	case <-started:
	case <-time.After(closeTestTimeout):
		t.Fatal("the server handler never started")
	}

	done := make(chan error, 1)
	go func() {
		done <- stream.Close()
	}()
	assert.Nil(t, assertCloseReturnsPromptly(t, done, cancel, "ServerStreamForClient.Close waited for the first response"))
	select {
	case err := <-ended:
		assert.ErrorIs(t, err, context.Canceled)
	case <-time.After(closeTestTimeout):
		t.Fatal("the server handler was not canceled")
	}
}

// TestBidiStreamCloseResponseBeforeFirstResponse verifies that CloseResponse
// returns at once while the server has not sent anything, and that the server
// sees the call canceled. The setup message must reach the server before
// CloseResponse, so the test runs on the unbuffered write path.
func TestBidiStreamCloseResponseBeforeFirstResponse(t *testing.T) {
	received := make(chan struct{})
	ended := make(chan error, 1)
	client := newCloseLifecyclePingClient(t, &pluggablePingServer{
		cumSum: func(ctx context.Context, stream *triple.BidiStream) error {
			if err := stream.Receive(&pingv1.CumSumRequest{}); err != nil {
				return err
			}
			close(received)
			<-ctx.Done()
			ended <- ctx.Err()
			return ctx.Err()
		},
	}, triple.WithoutWriteBuffering())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream, err := client.CumSum(ctx)
	assert.Nil(t, err)
	assert.Nil(t, stream.Send(&pingv1.CumSumRequest{Number: 1}))
	select {
	case <-received:
	case <-time.After(closeTestTimeout):
		t.Fatal("the server never received the setup message")
	}

	done := make(chan error, 1)
	go func() {
		done <- stream.CloseResponse()
	}()
	assert.Nil(t, assertCloseReturnsPromptly(t, done, cancel, "BidiStreamForClient.CloseResponse waited for the first response"))
	select {
	case err := <-ended:
		assert.ErrorIs(t, err, context.Canceled)
	case <-time.After(closeTestTimeout):
		t.Fatal("the server handler was not canceled")
	}
}

// TestBidiStreamCloseResponseWithoutSend verifies that CloseResponse on a bidi
// stream that never sent anything returns instead of waiting for a response to
// a request that was never made.
func TestBidiStreamCloseResponseWithoutSend(t *testing.T) {
	client := newCloseLifecyclePingClient(t, &pluggablePingServer{
		cumSum: func(ctx context.Context, stream *triple.BidiStream) error {
			<-ctx.Done()
			return ctx.Err()
		},
	})

	stream, err := client.CumSum(context.Background())
	assert.Nil(t, err)
	done := make(chan error, 1)
	go func() {
		done <- stream.CloseResponse()
	}()
	// Nothing can release a CloseResponse that blocks here, so the failure is
	// reported without waiting for it.
	assert.Nil(t, assertCloseReturnsPromptly(t, done, nil, "BidiStreamForClient.CloseResponse waited on a stream that never sent"))
}

// TestBidiStreamCloseResponseWhileSendBlocked verifies that CloseResponse
// returns while another goroutine's Send is blocked because the server does
// not read the request, and that it releases that Send.
func TestBidiStreamCloseResponseWhileSendBlocked(t *testing.T) {
	mux := http.NewServeMux()
	mux.Handle(pingv1connect.NewPingServiceHandler(&pluggablePingServer{
		cumSum: func(ctx context.Context, stream *triple.BidiStream) error {
			<-ctx.Done()
			return ctx.Err()
		},
	}))
	server := httptest.NewUnstartedServer(mux)
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)
	client := triple.NewClient(server.Client(), server.URL+"/connect.ping.v1.PingService")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream, err := client.CallBidiStream(ctx, "CumSum")
	assert.Nil(t, err)
	sent := make(chan error, 1)
	go func() {
		// Far more than the HTTP/2 flow-control window, so this Send blocks.
		sent <- stream.Send(&pingv1.PingRequest{Text: strings.Repeat("x", 16<<20)})
	}()
	time.Sleep(100 * time.Millisecond)

	done := make(chan error, 1)
	go func() {
		done <- stream.CloseResponse()
	}()
	assert.Nil(t, assertCloseReturnsPromptly(t, done, cancel, "BidiStreamForClient.CloseResponse waited for a blocked Send"))
	select {
	case err := <-sent:
		assert.NotNil(t, err)
	case <-time.After(closeTestTimeout):
		t.Fatal("CloseResponse did not release the blocked Send")
	}
}
