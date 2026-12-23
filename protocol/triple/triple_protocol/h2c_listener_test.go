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
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"golang.org/x/net/http2"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/global"
	pingv1 "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol/internal/gen/proto/connect/ping/v1"
)

// chunkConn returns its data in the given chunks, one per Read.
type chunkConn struct {
	net.Conn
	chunks []string
	reads  int
}

func (c *chunkConn) Read(p []byte) (int, error) {
	c.reads++
	if len(c.chunks) == 0 {
		return 0, io.EOF
	}
	n := copy(p, c.chunks[0])
	c.chunks[0] = c.chunks[0][n:]
	if c.chunks[0] == "" {
		c.chunks = c.chunks[1:]
	}
	return n, nil
}

func TestH2CBufferedConn(t *testing.T) {
	t.Parallel()
	frames := strings.Repeat("f", 100)
	for _, tc := range []struct {
		name     string
		chunks   []string
		buffered bool
	}{
		{name: "preface in one read", chunks: []string{http2ClientPreface, frames}, buffered: true},
		{name: "preface in pieces", chunks: []string{http2ClientPreface[:14], http2ClientPreface[14:], frames}, buffered: true},
		{name: "HTTP/1.1", chunks: []string{"POST /x HTTP/1.1\r\n\r\n", frames}},
		{name: "read past the preface", chunks: []string{http2ClientPreface + frames}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := &chunkConn{chunks: append([]string(nil), tc.chunks...)}
			conn := &h2cBufferedConn{Conn: raw, size: 4096}
			// Read the start as net/http does, one chunk at a time, leaving
			// the last chunk unread.
			head := tc.chunks[:max(len(tc.chunks)-1, 1)]
			for _, chunk := range head {
				require.Nil(t, conn.reader)
				_, err := io.ReadFull(conn, make([]byte, len(chunk)))
				require.NoError(t, err)
			}
			require.Equal(t, tc.buffered, conn.reader != nil)
			if tc.buffered {
				assert.Equal(t, 4096, conn.reader.Size())
			}
			// The rest reads back intact in small reads, which a buffered
			// connection serves from one read of the underlying connection.
			readsBefore := raw.reads
			var rest strings.Builder
			small := make([]byte, 9)
			for {
				n, err := conn.Read(small)
				rest.Write(small[:n])
				if err != nil {
					break
				}
			}
			assert.Equal(t, strings.Join(tc.chunks[len(head):], ""), rest.String())
			if tc.buffered {
				assert.Equal(t, 2, raw.reads-readsBefore, "one read for the frames and one for EOF")
			}
		})
	}
}

// TestH2CServerServesBothProtocols checks that a cleartext Triple server, which
// buffers HTTP/2 reads, still serves HTTP/1.1 on the same port, and that a TLS
// server serves HTTP/2.
func TestH2CServerServesBothProtocols(t *testing.T) {
	t.Parallel()
	hello := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_, _ = w.Write([]byte(r.Proto + " " + string(body)))
	})

	srv, _ := startTestServer(t, constant.CallHTTP2, nil, nil)
	t.Cleanup(func() { _ = srv.Stop() })
	srv.mux.Handle("/hello", hello)
	waitForTCPReady(t, srv.addr, 3*time.Second)
	payload := strings.Repeat("p", 100<<10)

	h2c := newPriorKnowledgeClient()
	resp, err := h2c.Post("http://"+srv.addr+"/hello", "text/plain", strings.NewReader(payload))
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, "HTTP/2.0 "+payload, string(body))

	h1 := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{}}
	resp, err = h1.Post("http://"+srv.addr+"/hello", "text/plain", strings.NewReader("one"))
	require.NoError(t, err)
	body, err = io.ReadAll(resp.Body)
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, "HTTP/1.1 one", string(body))

	tlsConf := newTestTLSConfig(t)
	tlsSrv, _ := startTestServer(t, constant.CallHTTP2, nil, tlsConf)
	t.Cleanup(func() { _ = tlsSrv.Stop() })
	tlsSrv.mux.Handle("/hello", hello)
	waitForTCPReady(t, tlsSrv.addr, 3*time.Second)
	h2 := &http.Client{Timeout: 5 * time.Second, Transport: &http2.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec
	}}
	resp, err = h2.Post("https://"+tlsSrv.addr+"/hello", "text/plain", strings.NewReader("two"))
	require.NoError(t, err)
	body, err = io.ReadAll(resp.Body)
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, "HTTP/2.0 two", string(body))
}

// readCountingListener counts the reads made on the connections it accepts.
type readCountingListener struct {
	net.Listener
	reads atomic.Int64
}

func (l *readCountingListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &readCountingConn{Conn: conn, reads: &l.reads}, nil
}

type readCountingConn struct {
	net.Conn
	reads *atomic.Int64
}

func (c *readCountingConn) Read(p []byte) (int, error) {
	c.reads.Add(1)
	return c.Conn.Read(p)
}

// TestH2CServerBuffersReads checks that a cleartext Triple server reads its
// HTTP/2 connections through a buffer. Unbuffered, net/http reads every frame
// header and every frame payload separately, at least four socket reads for
// a unary call; buffered, concurrent calls share their reads. It replaces
// netListen, so it does not run in parallel.
func TestH2CServerBuffersReads(t *testing.T) {
	zero := int64(0)
	t.Run("default", func(t *testing.T) {
		assert.Less(t, h2cReadsPerCall(t, nil), 2.0)
	})
	t.Run("disabled", func(t *testing.T) {
		assert.GreaterOrEqual(t, h2cReadsPerCall(t, &global.TripleConfig{H2CReadBufferSize: &zero}), 4.0)
	})
}

func h2cReadsPerCall(t *testing.T, cfg *global.TripleConfig) float64 {
	t.Helper()
	// The server listens on its own goroutine.
	var listener atomic.Pointer[readCountingListener]
	oldListen := netListen
	netListen = func(network, addr string) (net.Listener, error) {
		ln, err := oldListen(network, addr)
		if err != nil {
			return nil, err
		}
		counter := &readCountingListener{Listener: ln}
		listener.Store(counter)
		return counter, nil
	}
	t.Cleanup(func() { netListen = oldListen })

	srv, _ := startTestServer(t, constant.CallHTTP2, cfg, nil)
	t.Cleanup(func() { _ = srv.Stop() })
	const procedure = "/h2c.Ping/Ping"
	srv.mux.Handle(procedure, NewUnaryHandler(procedure, func() any { return &pingv1.PingRequest{} },
		func(_ context.Context, req *Request) (*Response, error) {
			msg, _ := req.Any().(*pingv1.PingRequest)
			return NewResponse(&pingv1.PingResponse{Text: msg.GetText()}), nil
		}))
	waitForTCPReady(t, srv.addr, 3*time.Second)
	counter := listener.Load()
	require.NotNil(t, counter)

	client := NewClient(newPriorKnowledgeClient(), "http://"+srv.addr+"/h2c.Ping")
	text := strings.Repeat("x", 128)
	call := func() error {
		return client.CallUnary(context.Background(), NewRequest(&pingv1.PingRequest{Text: text}), "Ping",
			NewResponse(&pingv1.PingResponse{}))
	}
	// Warm up so the connection and its settings exchange are not counted.
	require.NoError(t, call())

	const calls, concurrency = 1000, 20
	before := counter.reads.Load()
	var next atomic.Int64
	var wg sync.WaitGroup
	errs := make(chan error, concurrency)
	for range concurrency {
		wg.Go(func() {
			for next.Add(1) <= calls {
				if err := call(); err != nil {
					errs <- err
					return
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	return float64(counter.reads.Load()-before) / calls
}
