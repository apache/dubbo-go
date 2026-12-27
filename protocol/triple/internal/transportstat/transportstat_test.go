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

package transportstat

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConnCountsUntilFirstClose(t *testing.T) {
	var g Gauge
	client, server := net.Pipe()
	defer server.Close()

	conn := Conn(client, &g)
	assert.EqualValues(t, 1, g.Value())
	require.NoError(t, conn.Close())
	_ = conn.Close()
	assert.EqualValues(t, 0, g.Value())
}

func TestConnKeepsCloseWrite(t *testing.T) {
	var g Gauge
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer raw.Close()
	dialed, err := net.Dial("tcp", raw.Addr().String())
	require.NoError(t, err)

	conn := Conn(dialed, &g)
	defer conn.Close()
	cw, ok := conn.(interface{ CloseWrite() error })
	require.True(t, ok)
	assert.NoError(t, cw.CloseWrite())
}

func TestListenerCountsAcceptedConns(t *testing.T) {
	var g Gauge
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	ln := Listener(raw, &g)
	defer ln.Close()

	dialed, err := net.Dial("tcp", ln.Addr().String())
	require.NoError(t, err)
	defer dialed.Close()
	accepted, err := ln.Accept()
	require.NoError(t, err)
	assert.EqualValues(t, 1, g.Value())
	require.NoError(t, accepted.Close())
	assert.EqualValues(t, 0, g.Value())
}

func TestHandlerCountsServingRequests(t *testing.T) {
	var g Gauge
	var during int64
	h := Handler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		during = g.Value()
	}), &g)

	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", nil))
	assert.EqualValues(t, 1, during)
	assert.EqualValues(t, 0, g.Value())
}

func TestPauseRequestRestoresOnce(t *testing.T) {
	// Outside a bound context, PauseRequest is a no-op and never underflows.
	var g Gauge
	restoreNoop := PauseRequest(context.Background())
	assert.Equal(t, int64(0), g.Value())
	restoreNoop()
	assert.Equal(t, int64(0), g.Value())

	var before, paused, restored, restoredAgain int64
	h := Handler(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		before = g.Value()
		restore := PauseRequest(r.Context())
		paused = g.Value()
		restore()
		restored = g.Value()
		restore()
		restoredAgain = g.Value()
	}), &g)

	req := httptest.NewRequest(http.MethodPost, "/", nil).WithContext(WithGauge(context.Background(), &g))
	h.ServeHTTP(httptest.NewRecorder(), req)
	assert.Equal(t, int64(1), before)
	assert.Equal(t, int64(0), paused)
	assert.Equal(t, int64(1), restored)
	assert.Equal(t, int64(1), restoredAgain)
	assert.Equal(t, int64(0), g.Value())
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestRoundTripperCountsUntilBodyClose(t *testing.T) {
	var g Gauge
	rt := RoundTripper(roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{Body: io.NopCloser(strings.NewReader("ok"))}, nil
	}), &g)

	resp, err := rt.RoundTrip(httptest.NewRequest(http.MethodPost, "/", nil).WithContext(context.Background()))
	require.NoError(t, err)
	assert.EqualValues(t, 1, g.Value())
	require.NoError(t, resp.Body.Close())
	_ = resp.Body.Close()
	assert.EqualValues(t, 0, g.Value())
}

func TestRoundTripperReleasesFailedRequests(t *testing.T) {
	var g Gauge
	rt := RoundTripper(roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("dial failed")
	}), &g)

	_, err := rt.RoundTrip(httptest.NewRequest(http.MethodPost, "/", nil))
	require.Error(t, err)
	assert.EqualValues(t, 0, g.Value())
}

func TestRoundTripperEndsAtBodyEOF(t *testing.T) {
	var g Gauge
	rt := RoundTripper(roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{Body: io.NopCloser(strings.NewReader("ok"))}, nil
	}), &g)

	resp, err := rt.RoundTrip(httptest.NewRequest(http.MethodPost, "/", nil))
	require.NoError(t, err)
	_, err = io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.EqualValues(t, 0, g.Value())
	require.NoError(t, resp.Body.Close())
	assert.EqualValues(t, 0, g.Value())
}

func TestRoundTripperEndsWithRequestContext(t *testing.T) {
	var g Gauge
	rt := RoundTripper(roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{Body: io.NopCloser(strings.NewReader("ok"))}, nil
	}), &g)

	ctx, cancel := context.WithCancel(context.Background())
	resp, err := rt.RoundTrip(httptest.NewRequest(http.MethodPost, "/", nil).WithContext(ctx))
	require.NoError(t, err)
	assert.EqualValues(t, 1, g.Value())
	cancel()
	assert.Eventually(t, func() bool { return g.Value() == 0 }, time.Second, 5*time.Millisecond)
	require.NoError(t, resp.Body.Close())
	assert.EqualValues(t, 0, g.Value())
}

func TestRoundTripperWithDoneRequestContext(t *testing.T) {
	var g Gauge
	rt := RoundTripper(roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{Body: io.NopCloser(strings.NewReader("ok"))}, nil
	}), &g)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	resp, err := rt.RoundTrip(httptest.NewRequest(http.MethodPost, "/", nil).WithContext(ctx))
	require.NoError(t, err)
	assert.Eventually(t, func() bool { return g.Value() == 0 }, time.Second, 5*time.Millisecond)
	require.NoError(t, resp.Body.Close())
	assert.EqualValues(t, 0, g.Value())
}

// closingBody marks a request whose sender always closes the response body.
type closingBody struct {
	io.ReadCloser
}

func (closingBody) ClosesResponse() {}

func TestRoundTripperCountsResponseCloserUntilBodyClose(t *testing.T) {
	var g Gauge
	rt := RoundTripper(roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{Body: io.NopCloser(strings.NewReader("ok"))}, nil
	}), &g)

	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodPost, "/", nil).WithContext(ctx)
	req.Body = closingBody{ReadCloser: io.NopCloser(strings.NewReader("req"))}
	resp, err := rt.RoundTrip(req)
	require.NoError(t, err)
	// The end of the request context is not watched.
	cancel()
	assert.EqualValues(t, 1, g.Value())
	require.NoError(t, resp.Body.Close())
	assert.EqualValues(t, 0, g.Value())
}
