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

package triple_protocol_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

import (
	triple "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol"
	"dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol/internal/assert"
	pingv1 "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol/internal/gen/proto/connect/ping/v1"
	"dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol/internal/gen/proto/connect/ping/v1/pingv1connect"
)

// encodingRecorder records the compression headers of the last request and
// response that went through it.
type encodingRecorder struct {
	base http.RoundTripper
	// header and acceptHeader are the compression headers of the wire in use.
	header, acceptHeader string

	mu       sync.Mutex
	request  string
	accept   string
	response string
}

// newEncodingRecorder wraps the server's transport with transparent
// decompression turned off, so a gzipped response keeps its Content-Encoding
// and net/http adds no Accept-Encoding of its own.
func newEncodingRecorder(t *testing.T, server *httptest.Server, header, acceptHeader string) *encodingRecorder {
	t.Helper()
	transport, ok := server.Client().Transport.(*http.Transport)
	assert.True(t, ok)
	transport = transport.Clone()
	transport.DisableCompression = true
	return &encodingRecorder{base: transport, header: header, acceptHeader: acceptHeader}
}

func (r *encodingRecorder) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := r.base.RoundTrip(request)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	r.request = request.Header.Get(r.header)
	r.accept = request.Header.Get(r.acceptHeader)
	r.response = response.Header.Get(r.header)
	r.mu.Unlock()
	return response, nil
}

func (r *encodingRecorder) encodings() (request, accept, response string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.request, r.accept, r.response
}

func newResponseCompressionServer(t *testing.T, options ...triple.HandlerOption) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle(pingv1connect.NewPingServiceHandler(pingServer{}, options...))
	server := httptest.NewUnstartedServer(mux)
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)
	return server
}

// TestResponseCompressionFollowsRequest checks which responses are compressed
// on each wire: a response uses the compression of its request unless the
// handler compresses accepted responses.
func TestResponseCompressionFollowsRequest(t *testing.T) {
	t.Parallel()
	dropGzip := triple.WithAcceptCompression("gzip", nil, nil)
	grpcWire := []string{"Grpc-Encoding", "Grpc-Accept-Encoding"}
	tripleWire := []string{"Content-Encoding", "Accept-Encoding"}
	for _, tc := range []struct {
		name           string
		handlerOptions []triple.HandlerOption
		clientOptions  []triple.ClientOption
		headers        []string
		wantRequest    string
		wantAccept     string
		wantResponse   string
	}{
		{"grpc/uncompressed request", nil, nil, grpcWire, "", "gzip", ""},
		{"grpc/gzip request", nil, []triple.ClientOption{triple.WithSendGzip()}, grpcWire, "gzip", "gzip", "gzip"},
		{"grpc/compress accepted", []triple.HandlerOption{triple.WithCompressAcceptedResponses()}, nil, grpcWire, "", "gzip", "gzip"},
		{"grpc/compress accepted, client accepts none", []triple.HandlerOption{triple.WithCompressAcceptedResponses()}, []triple.ClientOption{dropGzip}, grpcWire, "", "", ""},
		{"grpc/compress accepted, gzip request", []triple.HandlerOption{triple.WithCompressAcceptedResponses()}, []triple.ClientOption{triple.WithSendGzip()}, grpcWire, "gzip", "gzip", "gzip"},
		{"triple/uncompressed request", nil, []triple.ClientOption{triple.WithTriple()}, tripleWire, "", "gzip", ""},
		{"triple/gzip request", nil, []triple.ClientOption{triple.WithTriple(), triple.WithSendGzip()}, tripleWire, "gzip", "gzip", "gzip"},
		{"triple/compress accepted", []triple.HandlerOption{triple.WithCompressAcceptedResponses()}, []triple.ClientOption{triple.WithTriple()}, tripleWire, "", "gzip", "gzip"},
		{"triple/compress accepted, client accepts none", []triple.HandlerOption{triple.WithCompressAcceptedResponses()}, []triple.ClientOption{triple.WithTriple(), dropGzip}, tripleWire, "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := newResponseCompressionServer(t, tc.handlerOptions...)
			recorder := newEncodingRecorder(t, server, tc.headers[0], tc.headers[1])
			client := pingv1connect.NewPingServiceClient(&http.Client{Transport: recorder}, server.URL, tc.clientOptions...)
			text := strings.Repeat("compressible ", 200)
			response := triple.NewResponse(&pingv1.PingResponse{})
			err := client.Ping(context.Background(), triple.NewRequest(&pingv1.PingRequest{Number: 7, Text: text}), response)
			assert.Nil(t, err)
			assert.Equal(t, response.Msg.(*pingv1.PingResponse).GetText(), text)
			request, accept, responseEncoding := recorder.encodings()
			assert.Equal(t, request, tc.wantRequest)
			assert.Equal(t, accept, tc.wantAccept)
			assert.Equal(t, responseEncoding, tc.wantResponse)
		})
	}
}

// TestStreamResponseCompressionFollowsRequest checks the same rule for a
// server stream, whose responses share the compression the stream negotiated.
func TestStreamResponseCompressionFollowsRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		handlerOptions []triple.HandlerOption
		clientOptions  []triple.ClientOption
		wantResponse   string
	}{
		{"uncompressed request", nil, nil, ""},
		{"gzip request", nil, []triple.ClientOption{triple.WithSendGzip()}, "gzip"},
		{"compress accepted", []triple.HandlerOption{triple.WithCompressAcceptedResponses()}, nil, "gzip"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := newResponseCompressionServer(t, tc.handlerOptions...)
			recorder := newEncodingRecorder(t, server, "Grpc-Encoding", "Grpc-Accept-Encoding")
			client := pingv1connect.NewPingServiceClient(&http.Client{Transport: recorder}, server.URL, tc.clientOptions...)
			stream, err := client.CountUp(context.Background(), triple.NewRequest(&pingv1.CountUpRequest{Number: 3}))
			assert.Nil(t, err)
			var got []int64
			for stream.Receive(&pingv1.CountUpResponse{}) {
				got = append(got, stream.Msg().(*pingv1.CountUpResponse).GetNumber())
			}
			assert.Nil(t, stream.Err())
			assert.Nil(t, stream.Close())
			assert.Equal(t, got, []int64{1, 2, 3})
			_, _, responseEncoding := recorder.encodings()
			assert.Equal(t, responseEncoding, tc.wantResponse)
		})
	}
}
