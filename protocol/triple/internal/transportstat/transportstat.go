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

// Package transportstat counts the open connections and in-flight streams of
// the Triple TCP transports (HTTP/2, and HTTP/1.1 served on the same port), on
// the consumer and on the provider side.
package transportstat

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
)

type gaugeKey struct{}

// WithGauge binds gauge to ctx so long-lived handlers served under a counted
// transport can temporarily exclude themselves via PauseRequest without adding
// per-request overhead to Handler. Bind it once in http.Server.BaseContext.
func WithGauge(ctx context.Context, gauge *Gauge) context.Context {
	if ctx == nil || gauge == nil {
		return ctx
	}
	return context.WithValue(ctx, gaugeKey{}, gauge)
}

// PauseRequest subtracts 1 from the gauge bound to ctx via WithGauge and
// returns a restore function that adds 1 back once. Outside a bound server
// request it returns a no-op so uncounted transports never underflow.
func PauseRequest(ctx context.Context) func() {
	if ctx == nil {
		return func() {}
	}
	gauge, ok := ctx.Value(gaugeKey{}).(*Gauge)
	if !ok || gauge == nil {
		return func() {}
	}
	gauge.n.Add(-1)
	var once sync.Once
	return func() { once.Do(func() { gauge.n.Add(1) }) }
}

// Gauge is a live count read by the metrics collector.
type Gauge struct {
	n atomic.Int64
}

// Value returns the current count.
func (g *Gauge) Value() int64 {
	return g.n.Load()
}

var (
	ConsumerConnections Gauge
	ConsumerStreams     Gauge
	ProviderConnections Gauge
	ProviderStreams     Gauge
)

// countedConn decrements its gauge once, on the first Close.
type countedConn struct {
	net.Conn
	gauge *Gauge
	once  sync.Once
}

func (c *countedConn) Close() error {
	c.once.Do(func() { c.gauge.n.Add(-1) })
	return c.Conn.Close()
}

// CloseWrite half-closes the connection when the underlying one supports it,
// as net/http does for TCP connections.
func (c *countedConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return errors.ErrUnsupported
}

// Conn counts conn on gauge until it is closed. Wrap the TCP connection, under
// any TLS layer, so the TLS connection keeps its concrete type.
func Conn(conn net.Conn, gauge *Gauge) net.Conn {
	gauge.n.Add(1)
	return &countedConn{Conn: conn, gauge: gauge}
}

type listener struct {
	net.Listener
	gauge *Gauge
}

func (l *listener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return Conn(conn, l.gauge), nil
}

// Listener counts every connection accepted by ln on gauge until it is closed.
func Listener(ln net.Listener, gauge *Gauge) net.Listener {
	return &listener{Listener: ln, gauge: gauge}
}

// Handler counts the requests h is serving on gauge.
func Handler(h http.Handler, gauge *Gauge) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gauge.n.Add(1)
		defer gauge.n.Add(-1)
		h.ServeHTTP(w, r)
	})
}

type roundTripper struct {
	next  http.RoundTripper
	gauge *Gauge
}

// RoundTripper counts the requests sent through next on gauge, from the start
// of the round trip until the response body is closed or fully read, or the
// request context ends, which also ends the HTTP/2 stream. A request whose
// body implements ResponseCloser is counted until its response body is closed
// or fully read only.
func RoundTripper(next http.RoundTripper, gauge *Gauge) http.RoundTripper {
	return &roundTripper{next: next, gauge: gauge}
}

// ResponseCloser is implemented by the body of a request whose sender always
// closes the response body, so that RoundTripper does not watch the request
// context for the end of the request. A response body left open stays
// counted, even after the request context ends.
type ResponseCloser interface {
	ClosesResponse()
}

func (rt *roundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	rt.gauge.n.Add(1)
	resp, err := rt.next.RoundTrip(req)
	if err != nil {
		rt.gauge.n.Add(-1)
		return nil, err
	}
	body := &countedBody{ReadCloser: resp.Body, gauge: rt.gauge}
	if _, ok := req.Body.(ResponseCloser); !ok {
		// The callback may run before AfterFunc returns when the context is
		// done.
		stop := context.AfterFunc(req.Context(), body.release)
		body.stop.Store(&stop)
	}
	resp.Body = body
	return resp, nil
}

// CloseIdleConnections lets http.Client release idle connections of next.
func (rt *roundTripper) CloseIdleConnections() {
	if c, ok := rt.next.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}

type countedBody struct {
	io.ReadCloser
	gauge *Gauge
	once  sync.Once
	stop  atomic.Pointer[func() bool]
}

// Read ends the count at the end of the body or on a read error, for callers
// that stop at the end of a stream without closing it.
func (b *countedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		b.release()
	}
	return n, err
}

func (b *countedBody) Close() error {
	b.release()
	return b.ReadCloser.Close()
}

func (b *countedBody) release() {
	b.once.Do(func() {
		b.gauge.n.Add(-1)
		if stop := b.stop.Load(); stop != nil {
			(*stop)()
		}
	})
}
