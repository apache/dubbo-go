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
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.uber.org/goleak"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	pingv1 "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol/internal/gen/proto/connect/ping/v1"
)

// closeWatcher wraps every response body so a test can see when, and from
// which call, it is closed. While hold is open, Close blocks until it closes.
type closeWatcher struct {
	next http.RoundTripper
	hold chan struct{}

	mu     sync.Mutex
	bodies []*watchedBody
}

func (w *closeWatcher) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := w.next.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	body := &watchedBody{ReadCloser: resp.Body, hold: w.hold, closed: make(chan struct{})}
	resp.Body = body
	w.mu.Lock()
	w.bodies = append(w.bodies, body)
	w.mu.Unlock()
	return resp, nil
}

func (w *closeWatcher) last(t *testing.T) *watchedBody {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	require.NotEmpty(t, w.bodies)
	return w.bodies[len(w.bodies)-1]
}

type watchedBody struct {
	io.ReadCloser
	hold   chan struct{}
	once   sync.Once
	closed chan struct{}
}

func (b *watchedBody) Close() error {
	if b.hold != nil {
		<-b.hold
	}
	err := b.ReadCloser.Close()
	b.once.Do(func() { close(b.closed) })
	return err
}

func (b *watchedBody) isClosed() bool {
	select {
	case <-b.closed:
		return true
	default:
		return false
	}
}

// failingUnmarshalCodec fails every Unmarshal, after the response body has
// been read.
type failingUnmarshalCodec struct {
	Codec
	err error
}

func (c failingUnmarshalCodec) Unmarshal([]byte, any) error {
	if c.err != nil {
		return c.err
	}
	return errors.New("broken codec")
}

func startCloseTestServer(t *testing.T) string {
	t.Helper()
	srv, _ := startTestServer(t, constant.CallHTTP2, nil, nil)
	t.Cleanup(func() { _ = srv.Stop() })
	newRequest := func() any { return &pingv1.PingRequest{} }
	srv.mux.Handle("/close.Ping/Ping", NewUnaryHandler("/close.Ping/Ping", newRequest,
		func(_ context.Context, req *Request) (*Response, error) {
			return NewResponse(&pingv1.PingResponse{Text: req.Msg.(*pingv1.PingRequest).Text}), nil
		}))
	srv.mux.Handle("/close.Ping/Fail", NewUnaryHandler("/close.Ping/Fail", newRequest,
		func(context.Context, *Request) (*Response, error) {
			return nil, NewError(CodeFailedPrecondition, errors.New("fail"))
		}))
	srv.mux.Handle("/close.Ping/Slow", NewUnaryHandler("/close.Ping/Slow", newRequest,
		func(ctx context.Context, _ *Request) (*Response, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}))
	srv.mux.Handle("/close.Ping/SlowBody", NewUnaryHandler("/close.Ping/SlowBody", newRequest,
		func(ctx context.Context, _ *Request) (*Response, error) {
			if err := SendHeader(ctx, http.Header{"Slow": []string{"yes"}}); err != nil {
				return nil, err
			}
			<-ctx.Done()
			return nil, ctx.Err()
		}))
	waitForTCPReady(t, srv.addr, 3*time.Second)
	return "http://" + srv.addr + "/close.Ping"
}

func callPing(ctx context.Context, client *Client, method string) error {
	return client.CallUnary(ctx, NewRequest(&pingv1.PingRequest{Text: "ping"}), method,
		NewResponse(&pingv1.PingResponse{}))
}

var closeTestProtocols = []struct {
	name string
	opts []ClientOption
}{
	{"grpc", nil},
	{"triple", []ClientOption{WithTriple()}},
}

// TestUnaryFastPathClosesReadBodyInBackground checks that a successful unary
// call returns while the close of its fully read response body is still
// blocked, and that the body is closed afterwards.
func TestUnaryFastPathClosesReadBodyInBackground(t *testing.T) {
	t.Parallel()
	baseURL := startCloseTestServer(t)
	for _, proto := range closeTestProtocols {
		t.Run(proto.name, func(t *testing.T) {
			httpClient := newPriorKnowledgeClient()
			watcher := &closeWatcher{next: httpClient.Transport, hold: make(chan struct{})}
			httpClient.Transport = watcher
			client := NewClient(httpClient, baseURL, proto.opts...)

			done := make(chan error, 1)
			go func() { done <- callPing(context.Background(), client, "Ping") }()
			select {
			case err := <-done:
				require.NoError(t, err)
			case <-time.After(5 * time.Second):
				close(watcher.hold)
				t.Fatal("the call waited for its response body to close")
			}
			body := watcher.last(t)
			assert.False(t, body.isClosed())
			close(watcher.hold)
			select {
			case <-body.closed:
			case <-time.After(5 * time.Second):
				t.Fatal("the response body was never closed")
			}
		})
	}
}

// TestUnaryFastPathClosesSynchronouslyOnError checks that a call that fails,
// or does not read its response body to the end, has closed the body by the
// time it returns.
func TestUnaryFastPathClosesSynchronouslyOnError(t *testing.T) {
	t.Parallel()
	baseURL := startCloseTestServer(t)
	for _, proto := range closeTestProtocols {
		t.Run(proto.name, func(t *testing.T) {
			httpClient := newPriorKnowledgeClient()
			watcher := &closeWatcher{next: httpClient.Transport}
			httpClient.Transport = watcher

			client := NewClient(httpClient, baseURL, proto.opts...)
			err := callPing(context.Background(), client, "Fail")
			assert.Equal(t, CodeFailedPrecondition, CodeOf(err))
			assert.True(t, watcher.last(t).isClosed(), "after an error response")

			opts := append([]ClientOption{WithCodec(failingUnmarshalCodec{Codec: &protoBinaryCodec{}})}, proto.opts...)
			broken := NewClient(httpClient, baseURL, opts...)
			require.Error(t, callPing(context.Background(), broken, "Ping"))
			assert.True(t, watcher.last(t).isClosed(), "after a codec error")

			// A codec Unmarshal error wrapping io.EOF must also close synchronously.
			eofOpts := append([]ClientOption{WithCodec(failingUnmarshalCodec{Codec: &protoBinaryCodec{}, err: io.EOF})}, proto.opts...)
			eofBroken := NewClient(httpClient, baseURL, eofOpts...)
			require.Error(t, callPing(context.Background(), eofBroken, "Ping"))
			assert.True(t, watcher.last(t).isClosed(), "after a codec io.EOF error")

			// A deadline before the response headers: no body to close.
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()
			start := time.Now()
			err = callPing(ctx, client, "Slow")
			assert.Equal(t, CodeDeadlineExceeded, CodeOf(err), "%v", err)
			assert.Less(t, time.Since(start), 3*time.Second)

			// A deadline while the body is pending. The code it maps to
			// depends on where the read stops, so only the error is checked.
			ctx, cancel = context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()
			start = time.Now()
			require.Error(t, callPing(ctx, client, "SlowBody"))
			assert.Less(t, time.Since(start), 3*time.Second)
			assert.True(t, watcher.last(t).isClosed(), "after a deadline")
		})
	}
}

// TestUnaryFastPathCancelAfterReturn checks that canceling the call context
// right after a call returns, as a deferred cancel does, races with the
// background close without failing calls or resetting streams early.
func TestUnaryFastPathCancelAfterReturn(t *testing.T) {
	t.Parallel()
	baseURL := startCloseTestServer(t)
	for _, proto := range closeTestProtocols {
		t.Run(proto.name, func(t *testing.T) {
			client := NewClient(newPriorKnowledgeClient(), baseURL, proto.opts...)
			var wg sync.WaitGroup
			var failed atomic.Int64
			for range 8 {
				wg.Go(func() {
					for range 100 {
						ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
						if err := callPing(ctx, client, "Ping"); err != nil {
							failed.Add(1)
						}
						cancel()
					}
				})
			}
			wg.Wait()
			assert.Zero(t, failed.Load())
		})
	}
}

// TestUnaryFastPathBackgroundCloseNoLeak checks that the background closes
// end: after many calls and the shutdown of the client's connections and the
// server, no goroutine is left. It does not run in parallel, so goroutines of
// other tests do not count.
func TestUnaryFastPathBackgroundCloseNoLeak(t *testing.T) {
	ignore := goleak.IgnoreCurrent()
	srv, _ := startTestServer(t, constant.CallHTTP2, nil, nil)
	newRequest := func() any { return &pingv1.PingRequest{} }
	srv.mux.Handle("/close.Ping/Ping", NewUnaryHandler("/close.Ping/Ping", newRequest,
		func(context.Context, *Request) (*Response, error) {
			return NewResponse(&pingv1.PingResponse{Text: "pong"}), nil
		}))
	waitForTCPReady(t, srv.addr, 3*time.Second)
	baseURL := "http://" + srv.addr + "/close.Ping"

	for _, proto := range closeTestProtocols {
		httpClient := newPriorKnowledgeClient()
		client := NewClient(httpClient, baseURL, proto.opts...)
		var wg sync.WaitGroup
		for range 10 {
			wg.Go(func() {
				for range 200 {
					assert.NoError(t, callPing(context.Background(), client, "Ping"))
				}
			})
		}
		wg.Wait()
		httpClient.CloseIdleConnections()
	}
	require.NoError(t, srv.Stop())
	goleak.VerifyNone(t, ignore)
}

type countingCloser struct {
	io.Reader
	closes atomic.Int32
}

func (c *countingCloser) Close() error {
	c.closes.Add(1)
	return nil
}

// TestUnaryFastPathCloseReadScopesHTTP2AndIdempotent verifies that HTTP/1.1
// responses close synchronously even after EOF, and duplicate CloseRead calls
// only close the underlying body once.
func TestUnaryFastPathCloseReadScopesHTTP2AndIdempotent(t *testing.T) {
	t.Parallel()
	target, err := url.Parse("http://127.0.0.1/test.Ping/Ping")
	require.NoError(t, err)

	makeCall := func(protoMajor int, body io.ReadCloser) *unaryFastPathCall {
		c := newUnaryFastPathCall(context.Background(), nil, target, Spec{StreamType: StreamTypeUnary}, http.Header{}, newBufferPool())
		c.response = &http.Response{ProtoMajor: protoMajor, Body: body}
		// Mark the request as sent, as makeRequest does.
		c.sendOnce.Do(func() {
			c.bodySent = true
			close(c.responseReady)
		})
		return c
	}

	// HTTP/1.1 body read to EOF still closes synchronously, and a second
	// CloseRead does not close the body again.
	h1Body := &countingCloser{Reader: bytes.NewReader(nil)}
	h1Call := makeCall(1, h1Body)
	_, err = h1Call.Read(make([]byte, 8))
	require.ErrorIs(t, err, io.EOF)
	require.NoError(t, h1Call.CloseRead())
	assert.Equal(t, int32(1), h1Body.closes.Load(), "HTTP/1.1 closes synchronously")
	require.NoError(t, h1Call.CloseRead())
	assert.Equal(t, int32(1), h1Body.closes.Load(), "duplicate CloseRead is a no-op")

	// HTTP/2 body closed in background is still closed at most once on duplicate
	// CloseRead calls.
	h2Body := &countingCloser{Reader: bytes.NewReader(nil)}
	h2Call := makeCall(2, h2Body)
	_, err = h2Call.Read(make([]byte, 8))
	require.ErrorIs(t, err, io.EOF)
	require.NoError(t, h2Call.CloseRead())
	require.NoError(t, h2Call.CloseRead())
	require.Eventually(t, func() bool { return h2Body.closes.Load() == 1 }, 5*time.Second, 5*time.Millisecond)
	time.Sleep(20 * time.Millisecond)
	assert.Equal(t, int32(1), h2Body.closes.Load(), "HTTP/2 duplicate CloseRead closes once")

	// http.NoBody on HTTP/2 does not panic and succeeds synchronously.
	noBodyCall := makeCall(2, http.NoBody)
	noBodyCall.readEOF.Store(true)
	require.NoError(t, noBodyCall.CloseRead())
}
