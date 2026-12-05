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
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"
)

import (
	"dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol/internal/assert"
)

// pipeTestTimeout bounds how long a test waits for a pipe operation that is
// expected to complete.
const pipeTestTimeout = 3 * time.Second

func TestBufferedPipeWriteDoesNotWaitForReader(t *testing.T) {
	t.Parallel()
	_, w := newBufferedPipe()
	done := make(chan error, 1)
	go func() {
		_, err := w.Write(make([]byte, 100))
		done <- err
	}()
	select {
	case err := <-done:
		assert.Nil(t, err)
	case <-time.After(pipeTestTimeout):
		t.Fatal("a write that fits in the buffer waited for the reader")
	}
}

func TestBufferedPipeReadTakesEverythingBuffered(t *testing.T) {
	t.Parallel()
	r, w := newBufferedPipe()
	for range 3 {
		_, err := w.Write(make([]byte, 100))
		assert.Nil(t, err)
	}
	n, err := r.Read(make([]byte, 64<<10))
	assert.Nil(t, err)
	assert.Equal(t, n, 300)
}

func TestBufferedPipeZeroLengthWrite(t *testing.T) {
	t.Parallel()
	_, w := newBufferedPipe()
	n, err := w.Write(nil)
	assert.Nil(t, err)
	assert.Equal(t, n, 0)
}

// fillThenWrite fills the pipe's buffer but for one byte and starts a two-byte
// write, which blocks after its first byte until the buffer drains or the pipe
// closes. Its result arrives on the returned channel.
func fillThenWrite(t *testing.T, w *bufferedPipeWriter) <-chan error {
	t.Helper()
	_, err := w.Write(make([]byte, defaultStreamWriteBufSize-1))
	assert.Nil(t, err)
	blocked := make(chan error, 1)
	go func() {
		_, werr := w.Write([]byte{1, 2})
		blocked <- werr
	}()
	return blocked
}

func TestBufferedPipeWriteBlocksWhileFull(t *testing.T) {
	t.Parallel()
	r, w := newBufferedPipe()
	done := fillThenWrite(t, w)
	select {
	case <-done:
		t.Fatal("a write into a full buffer did not block")
	case <-time.After(50 * time.Millisecond):
	}
	_, err := r.Read(make([]byte, 1))
	assert.Nil(t, err)
	select {
	case werr := <-done:
		assert.Nil(t, werr)
	case <-time.After(pipeTestTimeout):
		t.Fatal("a blocked write was not released by a read")
	}
}

func TestBufferedPipeLargeWriteArrivesInOrder(t *testing.T) {
	t.Parallel()
	r, w := newBufferedPipe()
	small := bytes.Repeat([]byte{'a'}, 100)
	large := make([]byte, 3*defaultStreamWriteBufSize+7)
	for i := range large {
		large[i] = byte(i)
	}
	go func() {
		_, _ = w.Write(small)
		_, _ = w.Write(large)
		_ = w.Close()
	}()
	got := readAllWithin(t, r)
	assert.True(t, bytes.Equal(got, append(append([]byte{}, small...), large...)))
}

func TestBufferedPipeConcurrentWritesDoNotInterleave(t *testing.T) {
	t.Parallel()
	r, w := newBufferedPipe()
	const (
		writers = 8
		size    = defaultStreamWriteBufSize * 3 / 4 // below the hand-off size, so writes are split across buffer fills
	)
	var wg sync.WaitGroup
	for i := range writers {
		wg.Go(func() {
			_, _ = w.Write(bytes.Repeat([]byte{byte('a' + i)}, size))
		})
	}
	go func() {
		wg.Wait()
		_ = w.Close()
	}()
	got := readAllWithin(t, r)
	assert.Equal(t, len(got), writers*size)
	for off := 0; off < len(got); off += size {
		assert.True(t, bytes.Equal(got[off:off+size], bytes.Repeat(got[off:off+1], size)),
			assert.Sprintf("the write at offset %d was interleaved with another", off))
	}
}

func TestBufferedPipeCloseDrainsThenEOF(t *testing.T) {
	t.Parallel()
	r, w := newBufferedPipe()
	_, err := w.Write([]byte("pending"))
	assert.Nil(t, err)
	assert.Nil(t, w.Close())

	_, err = w.Write([]byte("late"))
	assert.ErrorIs(t, err, io.ErrClosedPipe)
	got, err := io.ReadAll(r)
	assert.Nil(t, err)
	assert.Equal(t, string(got), "pending")
}

// waitForPipe waits until cond holds for the pipe's state.
func waitForPipe(t *testing.T, r *bufferedPipeReader, cond func(*bufferedPipe) bool) {
	t.Helper()
	deadline := time.Now().Add(pipeTestTimeout)
	for {
		r.p.mu.Lock()
		ok := cond(r.p)
		r.p.mu.Unlock()
		if ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the pipe never reached the expected state")
		}
		time.Sleep(time.Millisecond)
	}
}

// readAllWithin reads r to the end, failing the test if that takes too long.
func readAllWithin(t *testing.T, r io.Reader) []byte {
	t.Helper()
	type result struct {
		data []byte
		err  error
	}
	done := make(chan result, 1)
	go func() {
		data, err := io.ReadAll(r)
		done <- result{data, err}
	}()
	select {
	case res := <-done:
		assert.Nil(t, res.err)
		return res.data
	case <-time.After(pipeTestTimeout):
		t.Fatal("reading the pipe did not finish")
		return nil
	}
}

func TestBufferedPipeLargeWriteIsReadDirectly(t *testing.T) {
	t.Parallel()
	r, w := newBufferedPipe()
	payload := make([]byte, 4*defaultStreamWriteBufSize)
	done := make(chan error, 1)
	go func() {
		_, err := w.Write(payload)
		done <- err
	}()
	n, err := r.Read(make([]byte, len(payload)))
	assert.Nil(t, err)
	assert.Equal(t, n, len(payload))
	assert.Nil(t, <-done)
	assert.Nil(t, r.p.buf, assert.Sprintf("a large write went through the buffer"))
}

func TestBufferedPipeLargeWriteReportsPartialRead(t *testing.T) {
	t.Parallel()
	r, w := newBufferedPipe()
	payload := make([]byte, 2*defaultStreamWriteBufSize)
	type result struct {
		n   int
		err error
	}
	done := make(chan result, 1)
	go func() {
		n, err := w.Write(payload)
		done <- result{n, err}
	}()
	_, err := r.Read(make([]byte, 100))
	assert.Nil(t, err)
	assert.Nil(t, r.Close())
	res := <-done
	assert.Equal(t, res.n, 100)
	assert.ErrorIs(t, res.err, io.ErrClosedPipe)
}

func TestBufferedPipeCloseWaitsForWriteInProgress(t *testing.T) {
	t.Parallel()
	r, w := newBufferedPipe()
	payload := make([]byte, 2*defaultStreamWriteBufSize)
	go func() { _, _ = w.Write(payload) }()
	waitForPipe(t, r, func(p *bufferedPipe) bool { return p.direct != nil })
	go func() { _ = w.Close() }()
	got := readAllWithin(t, r)
	assert.Equal(t, len(got), len(payload))
}

func TestBufferedPipeCloseWithError(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	r, w := newBufferedPipe()
	blocked := fillThenWrite(t, w)
	time.Sleep(50 * time.Millisecond)

	assert.Nil(t, w.CloseWithError(boom))
	select {
	case werr := <-blocked:
		assert.ErrorIs(t, werr, io.ErrClosedPipe)
	case <-time.After(pipeTestTimeout):
		t.Fatal("CloseWithError did not release a blocked write")
	}
	_, err := r.Read(make([]byte, 1))
	assert.ErrorIs(t, err, boom)
}

func TestBufferedPipeReaderCloseFailsWrites(t *testing.T) {
	t.Parallel()
	r, w := newBufferedPipe()
	blocked := fillThenWrite(t, w)
	time.Sleep(50 * time.Millisecond)

	assert.Nil(t, r.Close())
	select {
	case werr := <-blocked:
		assert.ErrorIs(t, werr, io.ErrClosedPipe)
	case <-time.After(pipeTestTimeout):
		t.Fatal("closing the reader did not release a blocked write")
	}
	_, err := w.Write([]byte{1})
	assert.ErrorIs(t, err, io.ErrClosedPipe)
	_, err = r.Read(make([]byte, 1))
	assert.ErrorIs(t, err, io.ErrClosedPipe)
}

// newH2BodyServer starts an HTTP/2 server whose handler passes every chunk of
// the request body it reads to chunks, then replies once the body ends.
func newH2BodyServer(t *testing.T) (*httptest.Server, <-chan []byte, *url.URL) {
	t.Helper()
	chunks := make(chan []byte, 1024)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, 64<<10)
		for {
			n, err := r.Body.Read(buf)
			if n > 0 {
				chunks <- append([]byte(nil), buf[:n]...)
			}
			if err != nil {
				break
			}
		}
		w.WriteHeader(http.StatusOK)
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)
	serverURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatalf("parse server URL: %v", err)
	}
	return server, chunks, serverURL
}

func newBufferedTestCall(ctx context.Context, client HTTPClient, serverURL *url.URL) *duplexHTTPCall {
	call := newDuplexHTTPCall(ctx, client, serverURL,
		Spec{StreamType: StreamTypeBidi, Procedure: "/triple.test.v1.RaceService/Sum"},
		http.Header{}, true)
	call.SetValidateResponse(func(*http.Response) *Error { return nil })
	return call
}

// TestWriteBufferingSendsWithoutWaitingForClose covers a stream that sends a
// small message and then neither closes the request nor waits on the
// response: the message must still reach the server.
func TestWriteBufferingSendsWithoutWaitingForClose(t *testing.T) {
	t.Parallel()
	server, chunks, serverURL := newH2BodyServer(t)
	call := newBufferedTestCall(t.Context(), server.Client(), serverURL)
	t.Cleanup(func() {
		_ = call.CloseWrite()
		_ = call.CloseRead()
	})

	_, err := call.Write([]byte("first"))
	assert.Nil(t, err)
	select {
	case chunk := <-chunks:
		assert.Equal(t, string(chunk), "first")
	case <-time.After(pipeTestTimeout):
		t.Fatal("a buffered message never reached the server")
	}
}

// TestWriteBufferingDeliversEveryByte sends far more than the buffer holds
// and checks that the server gets every byte, including the tail written just
// before CloseWrite.
func TestWriteBufferingDeliversEveryByte(t *testing.T) {
	t.Parallel()
	server, chunks, serverURL := newH2BodyServer(t)
	call := newBufferedTestCall(t.Context(), server.Client(), serverURL)

	const (
		msgCount = 1000
		msgSize  = 100
	)
	msg := make([]byte, msgSize)
	for i := range msgCount {
		_, err := call.Write(msg)
		assert.Nil(t, err, assert.Sprintf("send %d", i))
	}
	assert.Nil(t, call.CloseWrite())
	// The handler replies only after reading the whole body, so once the
	// response is in, every chunk has been reported.
	call.BlockUntilResponseReady()
	_ = call.CloseRead()

	received, reads := 0, 0
	for len(chunks) > 0 {
		received += len(<-chunks)
		reads++
	}
	assert.Equal(t, received, msgCount*msgSize)
	t.Logf("%d messages arrived in %d server reads", msgCount, reads)
}

func TestWriteBufferingChecksContextBeforeWrite(t *testing.T) {
	t.Parallel()
	server, _, serverURL := newH2BodyServer(t)
	ctx, cancel := context.WithCancel(t.Context())
	call := newBufferedTestCall(ctx, server.Client(), serverURL)

	cancel()
	_, err := call.Write([]byte("late"))
	tripleErr, ok := asError(err)
	assert.True(t, ok && tripleErr.Code() == CodeCanceled, assert.Sprintf("write after cancellation = %v, want CodeCanceled", err))
	_, err = call.Read(make([]byte, 1))
	tripleErr, ok = asError(err)
	assert.True(t, ok && tripleErr.Code() == CodeCanceled, assert.Sprintf("read after cancellation = %v, want CodeCanceled", err))
}

// TestWriteBufferingEmptyStreamStillSendsRequest verifies that a stream which
// never sent a message still issues the HTTP request when the request side
// closes.
func TestWriteBufferingEmptyStreamStillSendsRequest(t *testing.T) {
	t.Parallel()
	reached := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached <- struct{}{}
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	serverURL, err := url.Parse(server.URL)
	assert.Nil(t, err)
	conn := &grpcClientConn{call: newBufferedTestCall(t.Context(), server.Client(), serverURL)}

	assert.Nil(t, conn.CloseRequest())
	select {
	case <-reached:
	case <-time.After(pipeTestTimeout):
		t.Fatal("an empty buffered stream must still send the request on CloseRequest")
	}
}

// newBufferingParams builds the minimal protocolClientParams NewConn needs to
// assemble a client conn. CompressionPools must be non-nil because NewConn
// consults it when building the marshaler even when compression is disabled.
func newBufferingParams(buffering, unaryFastPath bool) protocolClientParams {
	return protocolClientParams{
		HTTPClient:       &http.Client{},
		URL:              &url.URL{Scheme: "http", Host: "example.com"},
		BufferPool:       newBufferPool(),
		Codec:            &protoBinaryCodec{},
		CompressionPools: newReadOnlyCompressionPools(map[string]*compressionPool{}, nil),
		UnaryFastPath:    unaryFastPath,
		WriteBuffering:   buffering,
	}
}

// connBuffersWrites reports whether conn's request body is a bufferedPipe.
func connBuffersWrites(t *testing.T, conn StreamingClientConn) bool {
	t.Helper()
	translated, ok := conn.(*errorTranslatingClientConn)
	assert.True(t, ok, assert.Sprintf("unexpected conn wrapper %T", conn))
	var call unaryClientCall
	switch typed := translated.StreamingClientConn.(type) {
	case *grpcClientConn:
		call = typed.call
	case *tripleUnaryClientConn:
		call = typed.call
	default:
		t.Fatalf("unexpected conn %T", translated.StreamingClientConn)
	}
	duplex, ok := call.(*duplexHTTPCall)
	if !ok {
		return false
	}
	_, buffered := duplex.requestBodyReader.(*bufferedPipeReader)
	return buffered
}

// TestWriteBufferingIsWiredIntoConns verifies that write buffering reaches
// every call that runs over duplexHTTPCall on both wire formats, and that the
// unary fast path stays unbuffered.
func TestWriteBufferingIsWiredIntoConns(t *testing.T) {
	t.Parallel()
	unarySpec := Spec{StreamType: StreamTypeUnary, Procedure: "/connect.ping.v1.PingService/Ping"}
	streamSpec := Spec{StreamType: StreamTypeBidi, Procedure: "/connect.ping.v1.PingService/Ping"}
	newConns := map[string]func(protocolClientParams, Spec) StreamingClientConn{
		"grpc": func(params protocolClientParams, spec Spec) StreamingClientConn {
			return (&grpcClient{protocolClientParams: params}).NewConn(context.Background(), spec, make(http.Header))
		},
		"triple": func(params protocolClientParams, spec Spec) StreamingClientConn {
			return (&tripleClient{protocolClientParams: params}).NewConn(context.Background(), spec, make(http.Header))
		},
	}
	for name, newConn := range newConns {
		assert.True(t, connBuffersWrites(t, newConn(newBufferingParams(true, true), streamSpec)), assert.Sprintf("%s stream", name))
		assert.False(t, connBuffersWrites(t, newConn(newBufferingParams(false, true), streamSpec)), assert.Sprintf("%s unbuffered stream", name))
		assert.True(t, connBuffersWrites(t, newConn(newBufferingParams(true, false), unarySpec)), assert.Sprintf("%s unary without fast path", name))
		assert.False(t, connBuffersWrites(t, newConn(newBufferingParams(true, true), unarySpec)), assert.Sprintf("%s unary fast path", name))
	}
}

// TestWriteBufferingEnabledByDefault pins the default that the benchmark arms
// and callers rely on.
func TestWriteBufferingEnabledByDefault(t *testing.T) {
	config, confErr := newClientConfig("http://example.com/connect.ping.v1.PingService/Ping", nil)
	if confErr != nil {
		t.Fatalf("newClientConfig returned an error: %v", confErr)
	}
	if !config.WriteBuffering {
		t.Fatal("write buffering is off by default, want on")
	}
}
