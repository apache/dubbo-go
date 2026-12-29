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
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

import (
	"golang.org/x/net/http2"
)

import (
	"dubbo.apache.org/dubbo-go/v3/protocol/triple/internal/transportstat"
)

// maxConnections bounds the connections setting.
const maxConnections = 64

// How a closed connectionPool closes the connections that were still busy:
// it tries every defaultPoolCloseSweep for defaultPoolCloseDeadline, then
// backs off, doubling the interval up to defaultPoolCloseSweepMax, until no
// connection is left.
const (
	defaultPoolCloseSweep    = time.Second
	defaultPoolCloseDeadline = time.Minute
	defaultPoolCloseSweepMax = 30 * time.Second
)

var errConnectionPoolClosed = errors.New("triple: connection pool closed")

// connectionPool is the HTTP/2 transport of a Triple client. It holds one
// http2.Transport per connection to the provider and spreads calls over them
// round-robin. Round-robin costs one atomic add per call; picking the
// transport with the fewest active streams would also mean wrapping every
// response body to see when its stream ends, and for unary calls of similar
// cost round-robin already keeps the streams even. Each transport keeps its
// own connection, so it redials on its own after a GOAWAY or a broken
// connection, as a single transport does.
type connectionPool struct {
	transports    []*http2.Transport
	next          atomic.Uint64
	dialFn        func(context.Context, string, string) (net.Conn, error)
	closeSweep    time.Duration
	closeDeadline time.Duration
	closeSweepMax time.Duration
	// open counts the connections dialed by the pool that are not closed yet.
	open   transportstat.Gauge
	closed atomic.Bool

	sweepMu    sync.Mutex
	sweeping   bool
	closeUntil time.Time
}

// newConnectionPool returns a pool of n HTTP/2 transports, over TLS when cfg
// is set and cleartext otherwise. n below 1 counts as 1.
func newConnectionPool(n int, cfg *tls.Config, keepAliveInterval, keepAliveTimeout time.Duration, maxFrameSize uint32) *connectionPool {
	return newConnectionPoolWithDial(n, cfg, keepAliveInterval, keepAliveTimeout, maxFrameSize, countedDialContext)
}

func newConnectionPoolWithDial(
	n int,
	cfg *tls.Config,
	keepAliveInterval, keepAliveTimeout time.Duration,
	maxFrameSize uint32,
	dialFn func(context.Context, string, string) (net.Conn, error),
) *connectionPool {
	n = max(1, n)
	p := &connectionPool{
		transports:    make([]*http2.Transport, n),
		dialFn:        dialFn,
		closeSweep:    defaultPoolCloseSweep,
		closeDeadline: defaultPoolCloseDeadline,
		closeSweepMax: defaultPoolCloseSweepMax,
	}
	for i := range p.transports {
		p.transports[i] = newHTTP2TransportWithDial(cfg, keepAliveInterval, keepAliveTimeout, maxFrameSize, p.dialContext)
	}
	return p
}

func (p *connectionPool) dialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if p.closed.Load() {
		return nil, errConnectionPoolClosed
	}
	conn, err := p.dialFn(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	conn = transportstat.Conn(conn, &p.open)
	// If Close ran while this dial was in flight, ensure a sweep closes the
	// connection once its streams finish.
	if p.closed.Load() {
		p.ensureSweep()
	}
	return conn, nil
}

func (p *connectionPool) RoundTrip(req *http.Request) (*http.Response, error) {
	if len(p.transports) == 1 {
		return p.transports[0].RoundTrip(req)
	}
	i := p.next.Add(1) % uint64(len(p.transports))
	return p.transports[i].RoundTrip(req)
}

// CloseIdleConnections closes the connections that carry no stream.
func (p *connectionPool) CloseIdleConnections() {
	for _, t := range p.transports {
		t.CloseIdleConnections()
	}
}

// Close closes the idle connections now, and the busy ones once their
// streams end: every closeSweep for closeDeadline, then with a backoff up to
// closeSweepMax for as long as a connection stays open. Calls and streams in
// flight finish. A new call or stream still rides on a connection that is
// open, so a stream started on a closed pool works while a busy connection
// is left on its transport; once none is left, new calls fail with
// errConnectionPoolClosed, since the pool dials no new connection.
func (p *connectionPool) Close() {
	p.closed.Store(true)
	p.CloseIdleConnections()
	if p.open.Value() > 0 {
		p.ensureSweep()
	}
}

// ensureSweep starts the sweep goroutine unless one is running.
func (p *connectionPool) ensureSweep() {
	p.sweepMu.Lock()
	defer p.sweepMu.Unlock()
	if p.sweeping {
		return
	}
	if p.closeUntil.IsZero() {
		p.closeUntil = time.Now().Add(p.closeDeadline)
	}
	p.sweeping = true
	go p.sweep(p.closeUntil)
}

func (p *connectionPool) sweep(backoffAfter time.Time) {
	interval := p.closeSweep
	for {
		time.Sleep(interval)
		p.CloseIdleConnections()
		p.sweepMu.Lock()
		// A dial that adds a connection after this check finds sweeping false
		// and starts a new sweep.
		if p.open.Value() == 0 {
			p.sweeping = false
			p.sweepMu.Unlock()
			return
		}
		p.sweepMu.Unlock()
		if !time.Now().Before(backoffAfter) {
			interval = min(2*interval, max(p.closeSweepMax, p.closeSweep))
		}
	}
}
