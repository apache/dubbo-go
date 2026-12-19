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
	"net/http"
	"sync"
	"testing"
	"time"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/protocol/triple/internal/transportstat"
	pingv1 "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol/internal/gen/proto/connect/ping/v1"
)

// panickingUnmarshalCodec panics on Unmarshal, as a broken custom codec may.
type panickingUnmarshalCodec struct{ Codec }

func (panickingUnmarshalCodec) Unmarshal([]byte, any) error { panic("unmarshal") }

// headersSeen closes ready once a response to path has arrived.
type headersSeen struct {
	next  http.RoundTripper
	path  string
	ready chan struct{}
	once  sync.Once
}

func (h *headersSeen) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := h.next.RoundTrip(req)
	if err == nil && req.URL.Path == h.path {
		h.once.Do(func() { close(h.ready) })
	}
	return resp, err
}

// TestUnaryFastPathReleasesStreamGauge checks that the unary fast path, which
// does not let the transport metrics watch the request context, releases the
// stream it counts after a success, an error response, a call canceled once
// its response headers arrived, and a codec panic.
func TestUnaryFastPathReleasesStreamGauge(t *testing.T) {
	t.Parallel()
	srv, _ := startTestServer(t, constant.CallHTTP2, nil, nil)
	t.Cleanup(func() { _ = srv.Stop() })
	newRequest := func() any { return &pingv1.PingRequest{} }
	srv.mux.Handle("/gauge.Ping/Ping", NewUnaryHandler("/gauge.Ping/Ping", newRequest,
		func(context.Context, *Request) (*Response, error) {
			return NewResponse(&pingv1.PingResponse{Text: "pong"}), nil
		}))
	srv.mux.Handle("/gauge.Ping/Fail", NewUnaryHandler("/gauge.Ping/Fail", newRequest,
		func(context.Context, *Request) (*Response, error) {
			return nil, NewError(CodeFailedPrecondition, errors.New("fail"))
		}))
	srv.mux.Handle("/gauge.Ping/Hold", NewUnaryHandler("/gauge.Ping/Hold", newRequest,
		func(ctx context.Context, _ *Request) (*Response, error) {
			if err := SendHeader(ctx, http.Header{"Gauge": []string{"held"}}); err != nil {
				return nil, err
			}
			<-ctx.Done()
			return nil, ctx.Err()
		}))
	waitForTCPReady(t, srv.addr, 3*time.Second)

	var gauge transportstat.Gauge
	httpClient := newPriorKnowledgeClient()
	seen := &headersSeen{next: httpClient.Transport, path: "/gauge.Ping/Hold", ready: make(chan struct{})}
	httpClient.Transport = transportstat.RoundTripper(seen, &gauge)
	baseURL := "http://" + srv.addr + "/gauge.Ping"
	call := func(ctx context.Context, client *Client, method string) error {
		return client.CallUnary(ctx, NewRequest(&pingv1.PingRequest{Text: "ping"}), method,
			NewResponse(&pingv1.PingResponse{}))
	}
	client := NewClient(httpClient, baseURL)

	require.NoError(t, call(context.Background(), client, "Ping"))
	assert.Equal(t, int64(0), gauge.Value(), "after a success")

	err := call(context.Background(), client, "Fail")
	assert.Equal(t, CodeFailedPrecondition, CodeOf(err))
	assert.Equal(t, int64(0), gauge.Value(), "after an error response")

	// Cancel the call once its response is counted, while the handler holds
	// the body. The code depends on where the cancellation reaches the read,
	// so only the error is checked.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-seen.ready
		cancel()
	}()
	require.Error(t, call(ctx, client, "Hold"))
	select {
	case <-seen.ready:
	default:
		t.Fatal("the call ended before its response headers arrived")
	}
	assert.Equal(t, int64(0), gauge.Value(), "after a canceled call")

	panicking := NewClient(httpClient, baseURL, WithCodec(panickingUnmarshalCodec{&protoBinaryCodec{}}))
	assert.PanicsWithValue(t, "unmarshal", func() { _ = call(context.Background(), panicking, "Ping") })
	assert.Equal(t, int64(0), gauge.Value(), "after a codec panic")
}
