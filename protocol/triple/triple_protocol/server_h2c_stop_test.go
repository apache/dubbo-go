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
	"net"
	"net/http"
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
)

// newPriorKnowledgeClient talks HTTP/2 over cleartext TCP, as Triple
// consumers do.
func newPriorKnowledgeClient() *http.Client {
	return &http.Client{Timeout: 5 * time.Second, Transport: &http2.Transport{
		AllowHTTP: true,
		DialTLSContext: func(ctx context.Context, network, addr string, _ *tls.Config) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
	}}
}

// startHoldServer serves /hold, which blocks until release is closed or the
// request ends, on a cleartext HTTP/2 Triple server.
func startHoldServer(t *testing.T, release <-chan struct{}) (*Server, chan error, chan struct{}) {
	t.Helper()
	srv, errCh := startTestServer(t, constant.CallHTTP2, nil, nil)
	started := make(chan struct{}, 4)
	srv.mux.Handle("/hold", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		select {
		case <-release:
			w.WriteHeader(http.StatusOK)
		case <-r.Context().Done():
		}
	}))
	srv.mux.Handle("/watch", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		started <- struct{}{}
		select {
		case <-ServerStopping(r.Context()):
		case <-r.Context().Done():
		}
	}))
	waitForTCPReady(t, srv.addr, 3*time.Second)
	return srv, errCh, started
}

func waitStarted(t *testing.T, started <-chan struct{}) {
	t.Helper()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("the handler did not start")
	}
}

func get(client *http.Client, addr string) error {
	resp, err := client.Get("http://" + addr + "/hold")
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

func TestServer_HTTP2_StopClosesCleartextConnections(t *testing.T) {
	srv, errCh, started := startHoldServer(t, make(chan struct{}))
	client := newPriorKnowledgeClient()

	inflight := make(chan error, 1)
	go func() { inflight <- get(client, srv.addr) }()
	waitStarted(t, started)

	require.NoError(t, srv.Stop())
	require.NoError(t, waitForServerExit(t, errCh, 5*time.Second))
	select {
	case err := <-inflight:
		require.Error(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("the in-flight request outlived Stop")
	}
	assert.Error(t, get(client, srv.addr), "a stopped server served a request on an existing connection")
}

func TestServer_HTTP2_GracefulStopDrainsCleartextConnections(t *testing.T) {
	release := make(chan struct{})
	srv, errCh, started := startHoldServer(t, release)
	client := newPriorKnowledgeClient()

	inflight := make(chan error, 1)
	go func() { inflight <- get(client, srv.addr) }()
	waitStarted(t, started)

	stopped := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		stopped <- srv.GracefulStop(ctx)
	}()
	select {
	case <-stopped:
		t.Fatal("GracefulStop returned before the in-flight request finished")
	case <-time.After(300 * time.Millisecond):
	}
	require.Error(t, get(client, srv.addr), "a stopping server accepted a new request")

	close(release)
	require.NoError(t, <-inflight)
	select {
	case err := <-stopped:
		require.NoError(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("GracefulStop did not return after the request finished")
	}
	require.NoError(t, waitForServerExit(t, errCh, 5*time.Second))
}

func TestServer_HTTP2_GracefulStopEndsWatchingHandlers(t *testing.T) {
	srv, errCh, started := startHoldServer(t, make(chan struct{}))
	client := newPriorKnowledgeClient()
	client.Timeout = 0

	resp, err := client.Get("http://" + srv.addr + "/watch")
	require.NoError(t, err)
	defer resp.Body.Close()
	waitStarted(t, started)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// A watch that never ended would hold GracefulStop until ctx expires.
	require.NoError(t, srv.GracefulStop(ctx))
	require.NoError(t, waitForServerExit(t, errCh, 5*time.Second))
}
