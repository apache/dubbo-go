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

package harness

import (
	"compress/gzip"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

import (
	collectortracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"

	"google.golang.org/protobuf/proto"
)

// CapturedSpan is a simplified view of an OTLP span received by MockOTLPReceiver.
type CapturedSpan struct {
	ServiceName  string
	TraceID      string
	SpanID       string
	ParentSpanID string
	Name         string
	Attributes   map[string]string
}

// MockOTLPReceiver is a zero-Docker in-process OTLP/HTTP trace receiver for E2E tests.
type MockOTLPReceiver struct {
	server *httptest.Server

	mu    sync.Mutex
	spans []CapturedSpan
}

// StartMockOTLPReceiver starts a local OTLP HTTP server accepting POST /v1/traces.
func StartMockOTLPReceiver(t testing.TB) *MockOTLPReceiver {
	t.Helper()

	r := &MockOTLPReceiver{}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/traces", r.handleTraces)
	r.server = httptest.NewServer(mux)
	t.Cleanup(r.server.Close)
	return r
}

// Endpoint returns host:port suitable for OTLP HTTP exporter configuration.
func (r *MockOTLPReceiver) Endpoint() string {
	return strings.TrimPrefix(r.server.URL, "http://")
}

// URL returns the full base URL (http://127.0.0.1:<port>).
func (r *MockOTLPReceiver) URL() string {
	return r.server.URL
}

// Spans returns a snapshot of all spans captured so far.
func (r *MockOTLPReceiver) Spans() []CapturedSpan {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]CapturedSpan, len(r.spans))
	copy(out, r.spans)
	return out
}

// WaitForSpans polls until at least minCount spans are captured or timeout expires.
func (r *MockOTLPReceiver) WaitForSpans(t testing.TB, minCount int, timeout time.Duration) []CapturedSpan {
	t.Helper()
	var captured []CapturedSpan
	WaitEventually(t, timeout, 100*time.Millisecond, func() error {
		captured = r.Spans()
		if len(captured) < minCount {
			return fmt.Errorf("captured %d spans, want at least %d", len(captured), minCount)
		}
		return nil
	})
	return captured
}

func (r *MockOTLPReceiver) handleTraces(w http.ResponseWriter, req *http.Request) { //NOSONAR
	if req.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	var reader io.Reader = req.Body
	if strings.EqualFold(req.Header.Get("Content-Encoding"), "gzip") {
		gz, err := gzip.NewReader(req.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		defer func() { _ = gz.Close() }()
		reader = gz
	}

	body, err := io.ReadAll(reader)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	var exportReq collectortracepb.ExportTraceServiceRequest
	if err := proto.Unmarshal(body, &exportReq); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	var incoming []CapturedSpan
	for _, rs := range exportReq.GetResourceSpans() {
		svcName := ""
		for _, attr := range rs.GetResource().GetAttributes() {
			if attr.GetKey() == "service.name" {
				svcName = attr.GetValue().GetStringValue()
			}
		}
		for _, ss := range rs.GetScopeSpans() {
			for _, sp := range ss.GetSpans() {
				attrs := make(map[string]string, len(sp.GetAttributes()))
				for _, attr := range sp.GetAttributes() {
					attrs[attr.GetKey()] = attr.GetValue().GetStringValue()
				}
				incoming = append(incoming, CapturedSpan{
					ServiceName:  svcName,
					TraceID:      hex.EncodeToString(sp.GetTraceId()),
					SpanID:       hex.EncodeToString(sp.GetSpanId()),
					ParentSpanID: hex.EncodeToString(sp.GetParentSpanId()),
					Name:         sp.GetName(),
					Attributes:   attrs,
				})
			}
		}
	}

	r.mu.Lock()
	r.spans = append(r.spans, incoming...)
	r.mu.Unlock()

	respBytes, _ := proto.Marshal(&collectortracepb.ExportTraceServiceResponse{})
	w.Header().Set("Content-Type", "application/x-protobuf")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(respBytes)
}
