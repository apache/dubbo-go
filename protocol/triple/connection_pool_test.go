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
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.uber.org/goleak"

	"google.golang.org/protobuf/types/known/emptypb"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/protocol/triple/internal/transportstat"
	tri "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol"
)

// poolTestServer is a cleartext HTTP/2 server that records the client
// connection of every request and the connections it accepted and closed.
type poolTestServer struct {
	addr     string
	srv      *http.Server
	accepted atomic.Int64
	closed   atomic.Int64

	mu    sync.Mutex
	peers map[string]int
}

func startPoolTestServer(t *testing.T, handler http.Handler, idleTimeout time.Duration) *poolTestServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	s := &poolTestServer{addr: ln.Addr().String(), peers: map[string]int{}}
	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	s.srv = &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s.mu.Lock()
			s.peers[r.RemoteAddr]++
			s.mu.Unlock()
			handler.ServeHTTP(w, r)
		}),
		Protocols:   protocols,
		IdleTimeout: idleTimeout,
	}
	go func() { _ = s.srv.Serve(&poolTestListener{Listener: ln, s: s}) }()
	t.Cleanup(func() { _ = s.srv.Close() })
	return s
}

func (s *poolTestServer) peerCounts() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]int, len(s.peers))
	maps.Copy(out, s.peers)
	return out
}

func (s *poolTestServer) resetPeers() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.peers = map[string]int{}
}

func (s *poolTestServer) open() int64 { return s.accepted.Load() - s.closed.Load() }

type poolTestListener struct {
	net.Listener
	s *poolTestServer
}

func (l *poolTestListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	l.s.accepted.Add(1)
	return &poolTestConn{Conn: conn, s: l.s}, nil
}

type poolTestConn struct {
	net.Conn
	s    *poolTestServer
	once sync.Once
}

func (c *poolTestConn) Close() error {
	c.once.Do(func() { c.s.closed.Add(1) })
	return c.Conn.Close()
}

// Read counts a connection closed by the client as closed.
func (c *poolTestConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if err == io.EOF {
		c.once.Do(func() { c.s.closed.Add(1) })
	}
	return n, err
}

func okHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
}

func doGets(t *testing.T, client *http.Client, url string, n int) {
	t.Helper()
	for range n {
		resp, err := client.Get(url)
		require.NoError(t, err)
		_, _ = io.Copy(io.Discard, resp.Body)
		require.NoError(t, resp.Body.Close())
	}
}

// testMaxFrameSize is the client frame size of the pools in these tests.
const testMaxFrameSize = 64 << 10

func TestResolveConnections(t *testing.T) {
	for value, want := range map[string]int{
		"":     1,
		"1":    1,
		"2":    2,
		"64":   64,
		"65":   64,
		"0":    1,
		"-3":   1,
		"many": 1,
	} {
		opts := []common.Option{common.WithIp("127.0.0.1"), common.WithPort("20000")}
		if value != "" {
			opts = append(opts, common.WithParamsValue(constant.ConnectionsKey, value))
		}
		assert.Equal(t, want, resolveConnections(common.NewURLWithOptions(opts...)), "connections=%q", value)
	}
}

func TestConnectionPoolSpreadsCallsRoundRobin(t *testing.T) {
	for _, n := range []int{1, 2, 4} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			s := startPoolTestServer(t, okHandler(), 0)
			pool := newConnectionPool(n, nil, time.Minute, 5*time.Second, testMaxFrameSize)
			t.Cleanup(pool.Close)
			doGets(t, &http.Client{Transport: pool}, "http://"+s.addr+"/", 40*n)

			peers := s.peerCounts()
			require.Len(t, peers, n)
			for peer, calls := range peers {
				assert.Equal(t, 40, calls, peer)
			}
			assert.Equal(t, int64(n), s.accepted.Load())
			assert.Equal(t, int64(n), pool.open.Value())
		})
	}
}

func TestConnectionPoolCloseWaitsForBusyConnections(t *testing.T) {
	started, release := make(chan struct{}, 1), make(chan struct{})
	s := startPoolTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hold" {
			started <- struct{}{}
			<-release
		}
		w.WriteHeader(http.StatusOK)
	}), 0)
	pool := newConnectionPool(2, nil, time.Minute, 5*time.Second, testMaxFrameSize)
	pool.closeSweep = 10 * time.Millisecond
	client := &http.Client{Transport: pool}
	doGets(t, client, "http://"+s.addr+"/", 4)
	require.Equal(t, int64(2), s.open())

	// One connection carries a held call when the pool closes.
	held := make(chan error, 1)
	go func() {
		resp, err := client.Get("http://" + s.addr + "/hold")
		if err == nil {
			_, err = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
		held <- err
	}()
	<-started
	pool.Close()
	require.Eventually(t, func() bool { return s.open() == 1 }, 5*time.Second, 5*time.Millisecond,
		"the idle connection closes at once")
	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, int64(1), s.open(), "the busy connection stays open")

	close(release)
	require.NoError(t, <-held, "the call in flight finishes")
	require.Eventually(t, func() bool { return s.open() == 0 && pool.open.Value() == 0 }, 5*time.Second,
		5*time.Millisecond, "the busy connection closes once idle")
}

// TestConnectionPoolRedialsAfterGoAway checks that each connection of the
// pool is replaced after the server sends GOAWAY and closes it, here for
// idleness, and that calls spread over the new connections again.
func TestConnectionPoolRedialsAfterGoAway(t *testing.T) {
	// A pause longer than the idle timeout between two calls makes a slot
	// redial early; the checks below allow for that.
	s := startPoolTestServer(t, okHandler(), 500*time.Millisecond)
	pool := newConnectionPool(2, nil, time.Minute, 5*time.Second, testMaxFrameSize)
	t.Cleanup(pool.Close)
	client := &http.Client{Transport: pool}
	doGets(t, client, "http://"+s.addr+"/", 10)
	require.GreaterOrEqual(t, len(s.peerCounts()), 2)

	require.Eventually(t, func() bool { return s.open() == 0 && pool.open.Value() == 0 }, 5*time.Second,
		10*time.Millisecond, "the server closes idle connections")
	firstPhase := s.accepted.Load()
	s.resetPeers()
	doGets(t, client, "http://"+s.addr+"/", 10)
	peers := s.peerCounts()
	require.GreaterOrEqual(t, len(peers), 2, "both slots redial")
	total := 0
	for _, calls := range peers {
		total += calls
	}
	assert.Equal(t, 10, total)
	assert.GreaterOrEqual(t, s.accepted.Load()-firstPhase, int64(2))
	assert.Equal(t, int64(2), pool.open.Value())
}

// TestClientManagerConnections checks the connections URL parameter end to
// end: the client spreads its calls over that many connections, and closing
// the client manager, as destroying its invoker does, closes them.
func TestClientManagerConnections(t *testing.T) {
	handler := tri.NewUnaryHandler("/com.example.PoolService/Check",
		func() any { return new(emptypb.Empty) },
		func(context.Context, *tri.Request) (*tri.Response, error) {
			return tri.NewResponse(new(emptypb.Empty)), nil
		})
	for _, n := range []int{0, 1, 3} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			s := startPoolTestServer(t, handler, 0)
			host, port, err := net.SplitHostPort(s.addr)
			require.NoError(t, err)
			opts := []common.Option{
				common.WithIp(host),
				common.WithPort(port),
				common.WithPath("com.example.PoolService"),
				common.WithMethods([]string{"Check"}),
			}
			if n > 0 {
				opts = append(opts, common.WithParamsValue(constant.ConnectionsKey, strconv.Itoa(n)))
			}
			cm, err := newClientManager(common.NewURLWithOptions(opts...))
			require.NoError(t, err)
			for range 12 {
				require.NoError(t, cm.callUnary(context.Background(), "Check", &emptypb.Empty{}, &emptypb.Empty{}, nil, nil))
			}
			want := max(n, 1)
			assert.Len(t, s.peerCounts(), want)
			assert.Equal(t, int64(want), s.open())

			require.NoError(t, cm.close())
			require.Eventually(t, func() bool { return s.open() == 0 }, 5*time.Second, 10*time.Millisecond)
		})
	}
}

// TestConnectionPoolFrameSize checks that every transport of the pool reads
// frames up to the configured max-frame-size, and that a client manager with
// both settings serves calls and closes its connections.
func TestConnectionPoolFrameSize(t *testing.T) {
	for name, cfg := range map[string]*tls.Config{"cleartext": nil, "tls": {MinVersion: tls.VersionTLS12}} {
		pool := newConnectionPool(3, cfg, time.Minute, 5*time.Second, 128<<10)
		for _, transport := range pool.transports {
			assert.Equal(t, uint32(128<<10), transport.MaxReadFrameSize, name)
		}
		pool.Close()
	}

	handler := tri.NewUnaryHandler("/com.example.PoolService/Check",
		func() any { return new(emptypb.Empty) },
		func(context.Context, *tri.Request) (*tri.Response, error) {
			return tri.NewResponse(new(emptypb.Empty)), nil
		})
	s := startPoolTestServer(t, handler, 0)
	host, port, err := net.SplitHostPort(s.addr)
	require.NoError(t, err)
	url := common.NewURLWithOptions(
		common.WithIp(host),
		common.WithPort(port),
		common.WithPath("com.example.PoolService"),
		common.WithMethods([]string{"Check"}),
		common.WithParamsValue(constant.ConnectionsKey, "2"),
	)
	url.SetAttribute(constant.TripleConfigKey, NewOptions(WithMaxFrameSize(128<<10)).Triple)
	cm, err := newClientManager(url)
	require.NoError(t, err)
	for range 4 {
		require.NoError(t, cm.callUnary(context.Background(), "Check", &emptypb.Empty{}, &emptypb.Empty{}, nil, nil))
	}
	assert.Equal(t, int64(2), s.open())
	require.NoError(t, cm.close())
	require.Eventually(t, func() bool { return s.open() == 0 }, 5*time.Second, 10*time.Millisecond)
}

// TestConnectionPoolCloseRacesInFlightDial checks that a dial already in
// flight when Close runs is still swept once its stream finishes, while new
// dials started after Close are rejected, with no leaked goroutines.
func TestConnectionPoolCloseRacesInFlightDial(t *testing.T) {
	ignore := goleak.IgnoreCurrent()
	s := startPoolTestServer(t, okHandler(), 0)
	dialEntered, releaseDial := make(chan struct{}), make(chan struct{})
	var firstDial atomic.Bool
	pool := newConnectionPoolWithDial(2, nil, time.Minute, 5*time.Second, testMaxFrameSize,
		func(ctx context.Context, network, addr string) (net.Conn, error) {
			if firstDial.CompareAndSwap(false, true) {
				close(dialEntered)
				<-releaseDial
			}
			return countedDialContext(ctx, network, addr)
		})
	pool.closeSweep = 10 * time.Millisecond
	pool.closeDeadline = 5 * time.Second

	client := &http.Client{Transport: pool}
	done := make(chan error, 1)
	go func() {
		resp, err := client.Get("http://" + s.addr + "/")
		if err == nil {
			_, err = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
		done <- err
	}()
	<-dialEntered
	// Close runs while open == 0 and one dial is paused in flight.
	pool.Close()
	close(releaseDial)

	require.NoError(t, <-done, "in-flight dial call finishes")
	require.Eventually(t, func() bool { return s.open() == 0 && pool.open.Value() == 0 }, 5*time.Second,
		10*time.Millisecond, "in-flight dialed connection is swept and closed")

	// A new call after Close cannot open another connection.
	_, err := client.Get("http://" + s.addr + "/")
	require.ErrorIs(t, err, errConnectionPoolClosed)
	assert.Zero(t, pool.open.Value())
	require.NoError(t, s.srv.Close())
	goleak.VerifyNone(t, ignore)
}

// TestConnectionPoolClosesConnectionBusyPastDeadline checks that a
// connection whose stream outlives closeDeadline still closes by itself once
// the stream ends, and that the sweep then stops.
func TestConnectionPoolClosesConnectionBusyPastDeadline(t *testing.T) {
	ignore := goleak.IgnoreCurrent()
	started, release := make(chan struct{}, 1), make(chan struct{})
	s := startPoolTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		started <- struct{}{}
		<-release
		w.WriteHeader(http.StatusOK)
	}), 0)
	pool := newConnectionPool(1, nil, time.Minute, 5*time.Second, testMaxFrameSize)
	pool.closeSweep = 10 * time.Millisecond
	pool.closeDeadline = 50 * time.Millisecond
	pool.closeSweepMax = 40 * time.Millisecond

	client := &http.Client{Transport: pool}
	held := make(chan error, 1)
	go func() {
		resp, err := client.Get("http://" + s.addr + "/")
		if err == nil {
			_, err = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
		held <- err
	}()
	<-started
	pool.Close()
	// The stream outlives closeDeadline, so the sweep is backing off by now.
	time.Sleep(200 * time.Millisecond)
	assert.Equal(t, int64(1), s.open(), "the busy connection stays open")

	close(release)
	require.NoError(t, <-held)
	require.Eventually(t, func() bool { return s.open() == 0 && pool.open.Value() == 0 }, 5*time.Second,
		10*time.Millisecond, "the connection closes by itself once its stream ends")
	require.NoError(t, s.srv.Close())
	goleak.VerifyNone(t, ignore)
}

// TestConnectionPoolCloseReleasesConsumerConnections checks that the global
// consumer connection gauge, which counts every connection once next to the
// pool's own count, returns to its baseline after Close.
func TestConnectionPoolCloseReleasesConsumerConnections(t *testing.T) {
	before := transportstat.ConsumerConnections.Value()
	s := startPoolTestServer(t, okHandler(), 0)
	pool := newConnectionPool(3, nil, time.Minute, 5*time.Second, testMaxFrameSize)
	doGets(t, &http.Client{Transport: pool}, "http://"+s.addr+"/", 9)
	assert.Equal(t, before+3, transportstat.ConsumerConnections.Value())

	pool.Close()
	require.Eventually(t, func() bool {
		return pool.open.Value() == 0 && transportstat.ConsumerConnections.Value() == before
	}, 5*time.Second, 10*time.Millisecond)
}

// TestTripleInvokerDestroyClosesConnections checks Destroy end to end: the
// invoker's health watch holds a stream on its pool, and Destroy cancels the
// watch and closes the pool, so every connection closes within a sweep.
func TestTripleInvokerDestroyClosesConnections(t *testing.T) {
	watching, watchEnded := make(chan struct{}, 1), make(chan struct{}, 1)
	unary := tri.NewUnaryHandler("/com.example.PoolService/Check",
		func() any { return new(emptypb.Empty) },
		func(context.Context, *tri.Request) (*tri.Response, error) {
			return tri.NewResponse(new(emptypb.Empty)), nil
		})
	s := startPoolTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/Watch") {
			w.Header().Set("Content-Type", "application/grpc")
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			watching <- struct{}{}
			<-r.Context().Done()
			watchEnded <- struct{}{}
			return
		}
		unary.ServeHTTP(w, r)
	}), 0)
	host, port, err := net.SplitHostPort(s.addr)
	require.NoError(t, err)
	url := common.NewURLWithOptions(
		common.WithIp(host),
		common.WithPort(port),
		common.WithPath("com.example.PoolService"),
		common.WithInterface("com.example.PoolService"),
		common.WithMethods([]string{"Check"}),
		common.WithParamsValue(constant.ConnectionsKey, "2"),
	)
	ti, err := NewTripleInvoker(url)
	require.NoError(t, err)
	select {
	case <-watching:
	case <-time.After(5 * time.Second):
		t.Fatal("the health watch did not start")
	}
	cm := ti.getClientManager()
	for range 4 {
		require.NoError(t, cm.callUnary(context.Background(), "Check", &emptypb.Empty{}, &emptypb.Empty{}, nil, nil))
	}
	require.Equal(t, int64(2), s.open())

	ti.Destroy()
	select {
	case <-watchEnded:
	case <-time.After(5 * time.Second):
		t.Fatal("Destroy did not end the health watch")
	}
	require.Eventually(t, func() bool { return s.open() == 0 }, 5*time.Second, 10*time.Millisecond,
		"Destroy closes every connection")
}

// TestConnectionPoolTLS exercises the TLS branch of connectionPool, verifying
// round-robin spread over multiple TLS HTTP/2 connections and clean Close.
func TestConnectionPoolTLS(t *testing.T) {
	var mu sync.Mutex
	peers := map[string]int{}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		peers[r.RemoteAddr]++
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)

	tlsCfg := &tls.Config{
		InsecureSkipVerify: true, //nolint:gosec // self-signed httptest certificate
		NextProtos:         []string{"h2"},
	}
	pool := newConnectionPool(2, tlsCfg, time.Minute, 5*time.Second, testMaxFrameSize)
	pool.closeSweep = 10 * time.Millisecond
	doGets(t, &http.Client{Transport: pool}, srv.URL+"/", 20)

	mu.Lock()
	require.Len(t, peers, 2)
	for peer, calls := range peers {
		assert.Equal(t, 10, calls, peer)
	}
	mu.Unlock()
	assert.Equal(t, int64(2), pool.open.Value())

	pool.Close()
	require.Eventually(t, func() bool { return pool.open.Value() == 0 }, 5*time.Second, 10*time.Millisecond)
}
