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
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sync"
	"time"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common/rpcerror"
)

// duplexHTTPCall is a full-duplex stream between the client and server. The
// request body is the stream from client to server, and the response body is
// the reverse.
//
// Be warned: we need to use some lesser-known APIs to do this with net/http.
type duplexHTTPCall struct {
	ctx              context.Context
	httpClient       HTTPClient
	streamType       StreamType
	validateResponse func(*http.Response) *Error

	// We'll use a pipe as the request body. We hand the read side of the pipe to
	// net/http, and we write to the write side (naturally). The two ends are
	// safe to use concurrently. With write buffering, the pipe is a
	// bufferedPipe; otherwise it is an io.Pipe.
	//
	// requestBodyWriter is assigned once here and never reassigned, so it's
	// always non-nil; don't move this allocation into a lazy/first-send path
	// (see connect-go#919 and duplex_http_call_test.go).
	requestBodyReader io.ReadCloser
	requestBodyWriter requestBodyWriter

	sendRequestOnce sync.Once
	// stopCancelWatch stops the watch that resets the stream when ctx ends.
	stopCancelWatch func() bool
	// cancelRequest cancels the request's context, which is derived from
	// ctx. CloseRead uses it to abandon a request still waiting for its
	// response headers; it is also called once the response has ended, to
	// release the context.
	cancelRequest context.CancelFunc
	responseReady chan struct{}
	request       *http.Request
	response      *http.Response

	errMu sync.Mutex
	err   error
}

// requestBodyWriter is the write half of the request body pipe, implemented
// by *io.PipeWriter and *bufferedPipeWriter.
type requestBodyWriter interface {
	io.WriteCloser
	CloseWithError(err error) error
}

func newDuplexHTTPCall(
	ctx context.Context,
	httpClient HTTPClient,
	url *url.URL,
	spec Spec,
	header http.Header,
	writeBuffering bool,
) *duplexHTTPCall {
	// ensure we make a copy of the url before we pass along to the
	// Request. This ensures if a transport out of our control wants
	// to mutate the req.URL, we don't feel the effects of it.
	url = cloneURL(url)
	// Bind the concrete RPC path to the request URL; without this the request
	// lands on the service base path and handlers return 404.
	url.Path = spec.Procedure
	// RawPath must align with Path; clearing avoids stale values.
	url.RawPath = ""
	var pipeReader io.ReadCloser
	var pipeWriter requestBodyWriter
	if writeBuffering {
		pipeReader, pipeWriter = newBufferedPipe()
	} else {
		pipeReader, pipeWriter = io.Pipe()
	}
	requestCtx, cancelRequest := context.WithCancel(ctx)

	// todo(DMwangnima): remove cloneURL logic in WithContext
	// This is mirroring what http.NewRequestContext did, but
	// using an already parsed url.URL object, rather than a string
	// and parsing it again. This is a bit funny with HTTP/1.1
	// explicitly, but this is logic copied over from
	// NewRequestContext and doesn't effect the actual version
	// being transmitted.
	request := (&http.Request{
		Method:     http.MethodPost,
		URL:        url,
		Header:     header,
		Proto:      "HTTP/1.1",
		ProtoMajor: 1,
		ProtoMinor: 1,
		Body:       pipeReader,
		Host:       url.Host,
	}).WithContext(requestCtx)
	d := &duplexHTTPCall{
		ctx:               ctx,
		httpClient:        httpClient,
		streamType:        spec.StreamType,
		requestBodyReader: pipeReader,
		requestBodyWriter: pipeWriter,
		request:           request,
		cancelRequest:     cancelRequest,
		responseReady:     make(chan struct{}),
	}
	// Go's HTTP/2 transport watches the request context only until the
	// response headers arrive. After that, a request body that is still open,
	// or request data waiting for flow control, keeps the stream alive when ctx
	// ends, and the server never sees the cancellation. Fail the request body
	// and release the response so the transport resets the stream.
	d.stopCancelWatch = context.AfterFunc(ctx, d.abortOnContextEnd)
	return d
}

// Write to the request body. Returns an error wrapping io.EOF after SetError
// is called.
func (d *duplexHTTPCall) Write(data []byte) (int, error) {
	// ensure stream has been initialized
	d.ensureRequestMade()
	// Before we send any data, check if the context has been canceled.
	if err := d.ctx.Err(); err != nil {
		d.SetError(err)
		return 0, wrapIfContextError(err)
	}
	// It's safe to write to this side of the pipe while net/http concurrently
	// reads from the other side.
	bytesWritten, err := d.requestBodyWriter.Write(data)
	if err != nil && errors.Is(err, io.ErrClosedPipe) && d.ctx.Err() != nil {
		// The write was cut off because ctx ended.
		return bytesWritten, wrapIfContextError(d.ctx.Err())
	}
	if err != nil && errors.Is(err, io.ErrClosedPipe) {
		// Signal that the stream is closed with the more-typical io.EOF instead of
		// io.ErrClosedPipe. This makes it easier for protocol-specific wrappers to
		// match grpc-go's behavior.
		return bytesWritten, io.EOF
	}
	return bytesWritten, err
}

// CloseWrite closes the request body. Callers *must* call CloseWrite before Read when
// using HTTP/1.x.
func (d *duplexHTTPCall) CloseWrite() error {
	// Even if Write was never called, we need to make an HTTP request. This
	// ensures that we've sent any headers to the server and that we have an HTTP
	// response to read from.
	d.ensureRequestMade()
	// The user calls CloseWrite to indicate that they're done sending data. It's
	// safe to close the write side of the pipe while net/http is reading from
	// it.
	//
	// Because triple also supports some RPC types over HTTP/1.1, we need to be
	// careful how we expose this method to users. HTTP/1.1 doesn't support
	// bidirectional streaming - the write side of the stream (aka request body)
	// must be closed before we start reading the response or we'll just block
	// forever. To make sure users don't have to worry about this, the generated
	// code for unary, client streaming, and server streaming RPCs must call
	// CloseWrite automatically rather than requiring the user to do it.
	if err := d.ctx.Err(); err != nil {
		// A clean close would end the request normally, so the server would
		// see the stream finish before it sees the cancellation. Fail the
		// request body instead, which makes the transport reset the stream.
		err = wrapIfContextError(err)
		_ = d.requestBodyWriter.CloseWithError(err)
		return err
	}
	return d.requestBodyWriter.Close()
}

// Header returns the HTTP request headers.
func (d *duplexHTTPCall) Header() http.Header {
	return d.request.Header
}

// Trailer returns the HTTP request trailers.
func (d *duplexHTTPCall) Trailer() http.Header {
	return d.request.Trailer
}

// URL returns the URL for the request.
func (d *duplexHTTPCall) URL() *url.URL {
	return d.request.URL
}

// SetMethod changes the method of the request before it is sent.
func (d *duplexHTTPCall) SetMethod(method string) {
	d.request.Method = method
}

// Read from the response body. Returns the first error passed to SetError.
func (d *duplexHTTPCall) Read(data []byte) (int, error) {
	// For sure that server-to-client stream has been initialized
	// First, we wait until we've gotten the response headers and established the
	// server-to-client side of the stream.
	d.BlockUntilResponseReady()
	if err := d.getError(); err != nil {
		// The stream is already closed or corrupted.
		return 0, err
	}
	// Before we read, check if the context has been canceled.
	if err := d.ctx.Err(); err != nil {
		d.SetError(err)
		return 0, wrapIfContextError(err)
	}
	if d.response == nil {
		return 0, fmt.Errorf("nil response from %v", d.request.URL)
	}
	n, err := d.response.Body.Read(data)
	if err != nil {
		// The response has ended or failed; the stream no longer needs the
		// watch, and the request context is released.
		d.stopWatchingCancel()
		d.cancelRequest()
		if !errors.Is(err, io.EOF) {
			if ctxErr := d.ctx.Err(); ctxErr != nil {
				return n, wrapIfContextError(ctxErr)
			}
			if setErr := d.getError(); setErr != nil {
				// The call was aborted while this read was in progress.
				return n, setErr
			}
		}
	}
	return n, wrapIfRSTError(err)
}

func (d *duplexHTTPCall) CloseRead() error {
	defer d.cancelRequest()
	select {
	case <-d.responseReady:
	default:
		d.abandonRequest()
	}
	d.stopWatchingCancel()
	if d.response == nil {
		return nil
	}
	// Do not read the response body here. CloseRead must return even when the
	// peer leaves a streaming response open; callers that need trailers should
	// read to EOF before closing.
	return wrapIfRSTError(d.response.Body.Close())
}

// abandonRequest ends a call whose response headers have not arrived. A
// Triple provider sends them with its first message, so waiting for them
// could take as long as the provider likes.
func (d *duplexHTTPCall) abandonRequest() {
	// Canceling the request makes the transport reset the stream and return
	// from the round trip; failing the request body keeps the transport from
	// waiting on further writes.
	d.cancelRequest()
	_ = d.requestBodyReader.Close()
	// A request that has not started is never handed to the HTTP client.
	d.sendRequestOnce.Do(func() {
		d.SetError(context.Canceled)
		close(d.responseReady)
	})
	d.BlockUntilResponseReady()
}

// sendWithin runs send and aborts the call if send has not returned within
// timeout, which unblocks it. The caller and later reads then get a
// CodeDeadlineExceeded error. A timeout of 0 or less waits for send.
func (d *duplexHTTPCall) sendWithin(timeout time.Duration, send func() *Error) *Error {
	if timeout <= 0 {
		return send()
	}
	timedOut := errorf(CodeDeadlineExceeded, "stream send timed out after %v", timeout)
	aborted := make(chan struct{})
	timer := time.AfterFunc(timeout, func() {
		d.abort(timedOut)
		close(aborted)
	})
	err := send()
	if !timer.Stop() {
		// The timer fired, possibly as send returned. Report the timeout once
		// the call is marked aborted, so later calls see it too.
		<-aborted
		return timedOut
	}
	return err
}

// abort ends the call with err and resets the stream: it fails the request
// body, cancels a request still waiting for its response headers and
// releases a response that has arrived.
func (d *duplexHTTPCall) abort(err error) {
	d.SetError(err)
	d.cancelRequest()
	select {
	case <-d.responseReady:
		if d.response != nil {
			_ = d.response.Body.Close()
		}
	default:
	}
}

// ResponseStatusCode is the response's HTTP status code.
func (d *duplexHTTPCall) ResponseStatusCode() (int, error) {
	d.BlockUntilResponseReady()
	if d.response == nil {
		return 0, fmt.Errorf("nil response from %v", d.request.URL)
	}
	return d.response.StatusCode, nil
}

// ResponseHeader returns the response HTTP headers.
func (d *duplexHTTPCall) ResponseHeader() http.Header {
	d.BlockUntilResponseReady()
	if d.response != nil {
		return d.response.Header
	}
	return make(http.Header)
}

// ResponseTrailer returns the response HTTP trailers.
func (d *duplexHTTPCall) ResponseTrailer() http.Header {
	d.BlockUntilResponseReady()
	if d.response != nil {
		return d.response.Trailer
	}
	return make(http.Header)
}

// SetError stores any error encountered processing the response. All
// subsequent calls to Read return this error, and all subsequent calls to
// Write return an error wrapping io.EOF. It's safe to call concurrently with
// any other method.
func (d *duplexHTTPCall) SetError(err error) {
	d.errMu.Lock()
	if d.err == nil {
		d.err = wrapIfContextError(err)
	}
	// Closing the read side of the request body pipe acquires an internal lock,
	// so we want to scope errMu's usage narrowly and avoid defer.
	d.errMu.Unlock()

	d.stopWatchingCancel()

	// We've already hit an error, so we should stop writing to the request body.
	// It's safe to call Close more than once and/or concurrently (calls after
	// the first are no-ops), so it's okay for us to call this even though
	// net/http sometimes closes the reader too.
	//
	// It's safe to ignore the returned error here. Under the hood, Close calls
	// CloseWithError, which is documented to always return nil.
	_ = d.requestBodyReader.Close()
}

// SetValidateResponse sets the response validation function. The function runs
// in a background goroutine.
func (d *duplexHTTPCall) SetValidateResponse(validate func(*http.Response) *Error) {
	d.validateResponse = validate
}

func (d *duplexHTTPCall) BlockUntilResponseReady() {
	<-d.responseReady
}

// stopWatchingCancel is called once the stream has ended or the response is
// released; the stream then no longer needs the watch.
func (d *duplexHTTPCall) stopWatchingCancel() {
	if d.stopCancelWatch != nil {
		d.stopCancelWatch()
	}
}

// abortOnContextEnd resets the stream once ctx has ended. Releasing the
// response makes Go's HTTP/2 transport reset the stream, even while it waits
// for flow control, and close the request body. Failing the request body as
// well wakes a blocked writer on transports that do not close it. Before the
// response arrives the transport watches ctx itself.
func (d *duplexHTTPCall) abortOnContextEnd() {
	_ = d.requestBodyWriter.CloseWithError(wrapIfContextError(d.ctx.Err()))
	select {
	case <-d.responseReady:
		if d.response != nil {
			_ = d.response.Body.Close()
		}
	default:
	}
}

func (d *duplexHTTPCall) ensureRequestMade() {
	d.sendRequestOnce.Do(func() {
		go d.makeRequest()
	})
}

func (d *duplexHTTPCall) makeRequest() {
	// This runs concurrently with Write and CloseWrite. Read and CloseRead wait
	// on d.responseReady, so we can't race with them.
	defer close(d.responseReady)

	// Once we send a message to the server, they send a message back and
	// establish the receive side of the stream.
	response, err := d.httpClient.Do(d.request) //nolint:bodyclose
	if err != nil {
		// stream knowledge
		err = wrapIfContextError(err)
		err = wrapIfLikelyH2CNotConfiguredError(d.request, err)
		err = wrapIfLikelyWithGRPCNotUsedError(err)
		err = wrapIfRSTError(err)
		err = rpcerror.FromNetworkOperation(err)
		if _, ok := asError(err); !ok {
			err = NewError(CodeUnavailable, err)
		}
		d.SetError(err)
		d.cancelRequest()
		return
	}
	d.response = response
	if d.ctx.Err() != nil {
		// ctx ended while the response was arriving, before the watch could
		// see it.
		_ = response.Body.Close()
	}
	if err := d.validateResponse(response); err != nil {
		// The request context stays live until the read side closes: the peer
		// may still be ending the response, for example with trailers after a
		// 404, and canceling now would reset a stream it is about to close.
		d.SetError(err)
		return
	}
	if (d.streamType&StreamTypeBidi) == StreamTypeBidi && response.ProtoMajor < 2 {
		// If we somehow dialed an HTTP/1.x server, fail with an explicit message
		// rather than returning a more cryptic error later on.
		d.SetError(errorf(
			CodeUnimplemented,
			"response from %v is HTTP/%d.%d: bidi streams require at least HTTP/2",
			d.request.URL,
			response.ProtoMajor,
			response.ProtoMinor,
		))
	}
}

func (d *duplexHTTPCall) getError() error {
	d.errMu.Lock()
	defer d.errMu.Unlock()
	return d.err
}

// See: https://cs.opensource.google/go/go/+/refs/tags/go1.20.1:src/net/http/clone.go;l=22-33
func cloneURL(oldURL *url.URL) *url.URL {
	if oldURL == nil {
		return nil
	}
	newURL := new(url.URL)
	*newURL = *oldURL
	if oldURL.User != nil {
		newURL.User = new(url.Userinfo)
		*newURL.User = *oldURL.User
	}
	return newURL
}
