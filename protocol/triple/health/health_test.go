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

package health

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	_ "google.golang.org/grpc/health/grpc_health_v1"
)

import (
	healthpb "dubbo.apache.org/dubbo-go/v3/protocol/triple/health/triple_health"
	"dubbo.apache.org/dubbo-go/v3/protocol/triple/internal/transportstat"
	tri "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol"
)

const testService = "testService"

// If there is a conflict between the healthCheck of Dubbo and the healthCheck of gRPC, an error will occur.

func TestSetServingStatus(t *testing.T) {
	s := NewServer()
	s.SetServingStatus(testService, healthpb.HealthCheckResponse_SERVING)

	status := s.statusMap[testService]
	assert.Equal(t, healthpb.HealthCheckResponse_SERVING, status, "status for %s is %v, want %v", testService, status, healthpb.HealthCheckResponse_SERVING)

	s.SetServingStatus(testService, healthpb.HealthCheckResponse_NOT_SERVING)
	status = s.statusMap[testService]
	assert.Equal(t, healthpb.HealthCheckResponse_NOT_SERVING, status, "status for %s is %v, want %v", testService, status, healthpb.HealthCheckResponse_NOT_SERVING)
}

func TestShutdown(t *testing.T) {
	s := NewServer()
	s.SetServingStatus(testService, healthpb.HealthCheckResponse_SERVING)
	var wg sync.WaitGroup
	wg.Add(2)
	// Run SetServingStatus and Shutdown in parallel.
	go func() {
		for range 1000 {
			s.SetServingStatus(testService, healthpb.HealthCheckResponse_SERVING)
			time.Sleep(time.Microsecond)
		}
		wg.Done()
	}()
	go func() {
		time.Sleep(300 * time.Microsecond)
		s.Shutdown()
		wg.Done()
	}()
	wg.Wait()

	s.mu.Lock()
	status := s.statusMap[testService]
	s.mu.Unlock()
	assert.Equal(t, healthpb.HealthCheckResponse_NOT_SERVING, status, "status for %s is %v, want %v", testService, status, healthpb.HealthCheckResponse_NOT_SERVING)
}

func TestResume(t *testing.T) {
	s := NewServer()
	s.SetServingStatus(testService, healthpb.HealthCheckResponse_SERVING)
	s.Shutdown()
	status := s.statusMap[testService]
	assert.Equal(t, healthpb.HealthCheckResponse_NOT_SERVING, status, "status for %s is %v, want %v", testService, status, healthpb.HealthCheckResponse_NOT_SERVING)
	s.Resume()
	status = s.statusMap[testService]
	assert.Equal(t, healthpb.HealthCheckResponse_SERVING, status, "status for %s is %v, want %v", testService, status, healthpb.HealthCheckResponse_SERVING)
}

type stubWatchServer struct {
	sent chan *healthpb.HealthCheckResponse
}

func (s *stubWatchServer) Send(msg *healthpb.HealthCheckResponse) error {
	s.sent <- msg
	return nil
}

func (s *stubWatchServer) ResponseHeader() http.Header    { return http.Header{} }
func (s *stubWatchServer) ResponseTrailer() http.Header   { return http.Header{} }
func (s *stubWatchServer) Conn() tri.StreamingHandlerConn { return nil }

func TestHealthWatchUntracksProviderStream(t *testing.T) {
	s := NewServer()
	s.SetServingStatus(testService, healthpb.HealthCheckResponse_SERVING)

	var g transportstat.Gauge
	watchStream := &stubWatchServer{sent: make(chan *healthpb.HealthCheckResponse, 1)}
	ctx, cancel := context.WithCancel(transportstat.WithGauge(context.Background(), &g))
	defer cancel()

	done := make(chan struct{})
	go func() {
		defer close(done)
		h := transportstat.Handler(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			_ = s.Watch(r.Context(), &healthpb.HealthCheckRequest{Service: testService}, watchStream)
		}), &g)
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, healthpb.HealthWatchProcedure, nil).WithContext(ctx))
	}()

	select {
	case msg := <-watchStream.sent:
		require.Equal(t, healthpb.HealthCheckResponse_SERVING, msg.GetStatus())
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for initial health watch status")
	}

	assert.Equal(t, int64(0), g.Value())

	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for health watch to exit")
	}
	assert.Equal(t, int64(0), g.Value())

	// Without a bound TCP gauge (e.g. HTTP/3 or direct call), Watch must not underflow.
	uncountedStream := &stubWatchServer{sent: make(chan *healthpb.HealthCheckResponse, 1)}
	uncountedCtx, cancelUncounted := context.WithCancel(context.Background())
	defer cancelUncounted()
	uncountedDone := make(chan struct{})
	go func() {
		defer close(uncountedDone)
		_ = s.Watch(uncountedCtx, &healthpb.HealthCheckRequest{Service: testService}, uncountedStream)
	}()
	select {
	case msg := <-uncountedStream.sent:
		require.Equal(t, healthpb.HealthCheckResponse_SERVING, msg.GetStatus())
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for uncounted health watch status")
	}
	assert.Equal(t, int64(0), g.Value())
	cancelUncounted()
	select {
	case <-uncountedDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for uncounted health watch to exit")
	}
	assert.Equal(t, int64(0), g.Value())

	// Check remains counted while serving.
	var (
		checkDuring int64
		checkResp   *healthpb.HealthCheckResponse
		checkErr    error
	)
	checkHandler := transportstat.Handler(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		checkResp, checkErr = s.Check(r.Context(), &healthpb.HealthCheckRequest{Service: testService})
		checkDuring = g.Value()
	}), &g)
	checkHandler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, healthpb.HealthCheckProcedure, nil).WithContext(transportstat.WithGauge(context.Background(), &g)))
	require.NoError(t, checkErr)
	require.Equal(t, healthpb.HealthCheckResponse_SERVING, checkResp.GetStatus())
	assert.Equal(t, int64(1), checkDuring)
	assert.Equal(t, int64(0), g.Value())
}
