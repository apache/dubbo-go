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
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"google.golang.org/protobuf/proto"
)

import (
	pingv1 "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol/internal/gen/proto/connect/ping/v1"
)

const (
	shapeUnaryProcedure        = "/shape.v1.ShapeService/Ping"
	shapeHeaderProcedure       = "/shape.v1.ShapeService/PingWithHeader"
	shapeFailProcedure         = "/shape.v1.ShapeService/Fail"
	shapeServerStreamProcedure = "/shape.v1.ShapeService/CountUp"
	shapeStaleMessageProcedure = "/shape.v1.ShapeService/PingWithStaleMessage"
	shapeClientStreamProcedure = "/shape.v1.ShapeService/Sum"
	shapeTrailerProcedure      = "/shape.v1.ShapeService/PingWithTrailer"
)

// writeRecorder counts the writes and flushes a handler makes on its
// response writer.
type writeRecorder struct {
	http.ResponseWriter

	mu      sync.Mutex
	writes  []int
	flushes int
}

func (w *writeRecorder) Write(p []byte) (int, error) {
	w.mu.Lock()
	w.writes = append(w.writes, len(p))
	w.mu.Unlock()
	return w.ResponseWriter.Write(p)
}

func (w *writeRecorder) Flush() {
	w.mu.Lock()
	w.flushes++
	w.mu.Unlock()
	w.ResponseWriter.(http.Flusher).Flush()
}

func (w *writeRecorder) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// writeCounts is what a writeRecorder saw over one call.
type writeCounts struct {
	writes  []int
	flushes int
}

func (w *writeRecorder) counts() writeCounts {
	w.mu.Lock()
	defer w.mu.Unlock()
	return writeCounts{writes: append([]int(nil), w.writes...), flushes: w.flushes}
}

// shapeServer serves the shape procedures and records the writes of the last
// call.
type shapeServer struct {
	server *httptest.Server
	mu     sync.Mutex
	last   writeCounts
}

// recorder returns the writes of the last call. The server stores them when
// the handler returns, before net/http ends the response, so they are complete
// once the client has read the whole response.
func (s *shapeServer) recorder() writeCounts {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.last
}

func newShapeServer(t *testing.T, http2Only bool) *shapeServer {
	t.Helper()
	options := []HandlerOption{WithCompressMinBytes(64)}
	ping := func(_ context.Context, req *Request) (*Response, error) {
		msg, _ := req.Any().(*pingv1.PingRequest)
		return NewResponse(&pingv1.PingResponse{Number: msg.GetNumber(), Text: msg.GetText()}), nil
	}
	mux := http.NewServeMux()
	mux.Handle(shapeUnaryProcedure, NewUnaryHandler(shapeUnaryProcedure, func() any { return &pingv1.PingRequest{} }, ping, options...))
	mux.Handle(shapeHeaderProcedure, NewUnaryHandler(shapeHeaderProcedure, func() any { return &pingv1.PingRequest{} },
		func(ctx context.Context, req *Request) (*Response, error) {
			if err := SendHeader(ctx, http.Header{"Shape": []string{"early"}}); err != nil {
				return nil, err
			}
			return ping(ctx, req)
		}, options...))
	mux.Handle(shapeFailProcedure, NewUnaryHandler(shapeFailProcedure, func() any { return &pingv1.PingRequest{} },
		func(context.Context, *Request) (*Response, error) {
			return nil, NewError(CodeResourceExhausted, errors.New("shape: too much"))
		}, options...))
	mux.Handle(shapeStaleMessageProcedure, NewUnaryHandler(shapeStaleMessageProcedure, func() any { return &pingv1.PingRequest{} },
		func(ctx context.Context, req *Request) (*Response, error) {
			resp, err := ping(ctx, req)
			// As if forwarded from another response.
			resp.Trailer().Set("Grpc-Message", "previous")
			return resp, err
		}, options...))
	mux.Handle(shapeTrailerProcedure, NewUnaryHandler(shapeTrailerProcedure, func() any { return &pingv1.PingRequest{} },
		func(ctx context.Context, req *Request) (*Response, error) {
			resp, err := ping(ctx, req)
			resp.Trailer().Set("Shape-Trailer", "late")
			return resp, err
		}, options...))
	mux.Handle(shapeClientStreamProcedure, NewClientStreamHandler(shapeClientStreamProcedure,
		func(_ context.Context, stream *ClientStream) (*Response, error) {
			var sum int64
			var text strings.Builder
			for stream.Receive(&pingv1.PingRequest{}) {
				msg, _ := stream.Msg().(*pingv1.PingRequest)
				sum += msg.GetNumber()
				text.WriteString(msg.GetText())
			}
			if err := stream.Err(); err != nil {
				return nil, err
			}
			return NewResponse(&pingv1.PingResponse{Number: sum, Text: text.String()}), nil
		}, options...))
	mux.Handle(shapeServerStreamProcedure, NewServerStreamHandler(shapeServerStreamProcedure, func() any { return &pingv1.CountUpRequest{} },
		func(_ context.Context, req *Request, stream *ServerStream) error {
			msg, _ := req.Any().(*pingv1.CountUpRequest)
			for i := int64(1); i <= msg.GetNumber(); i++ {
				if err := stream.Send(&pingv1.CountUpResponse{Number: i}); err != nil {
					return err
				}
			}
			return nil
		}, options...))
	s := &shapeServer{}
	s.server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &writeRecorder{ResponseWriter: w}
		mux.ServeHTTP(rec, r)
		counts := rec.counts()
		s.mu.Lock()
		s.last = counts
		s.mu.Unlock()
	}))
	if http2Only {
		protocols := new(http.Protocols)
		protocols.SetHTTP1(true)
		protocols.SetUnencryptedHTTP2(true)
		s.server.Config.Protocols = protocols
	}
	s.server.Start()
	t.Cleanup(s.server.Close)
	return s
}

// grpcFrame envelopes msg, gzipped when compressed is set.
func grpcFrame(t *testing.T, msg proto.Message, compressed bool) []byte {
	t.Helper()
	data, err := proto.Marshal(msg)
	require.NoError(t, err)
	flags := byte(0)
	if compressed {
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		_, err = zw.Write(data)
		require.NoError(t, err)
		require.NoError(t, zw.Close())
		data = buf.Bytes()
		flags = flagEnvelopeCompressed
	}
	frame := make([]byte, 5+len(data))
	frame[0] = flags
	binary.BigEndian.PutUint32(frame[1:5], uint32(len(data)))
	copy(frame[5:], data)
	return frame
}

type shapeResponse struct {
	header  http.Header
	trailer http.Header
	frames  [][]byte // each message with its prefix
}

// callShape sends one gRPC request that accepts gzip responses and reads the
// whole response.
func callShape(t *testing.T, client *http.Client, url string, msg proto.Message, compressRequest bool) shapeResponse {
	t.Helper()
	return callShapeAccepting(t, client, url, msg, compressRequest, true)
}

// callShapeAccepting is callShape, with gzip responses accepted or not.
func callShapeAccepting(t *testing.T, client *http.Client, url string, msg proto.Message, compressRequest, acceptGzip bool) shapeResponse {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(grpcFrame(t, msg, compressRequest)))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/grpc+proto")
	req.Header.Set("Te", "trailers")
	if acceptGzip {
		req.Header.Set("Grpc-Accept-Encoding", "gzip")
	}
	if compressRequest {
		req.Header.Set("Grpc-Encoding", "gzip")
	}
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	out := shapeResponse{header: resp.Header, trailer: resp.Trailer}
	for len(body) >= 5 {
		size := int(binary.BigEndian.Uint32(body[1:5]))
		require.LessOrEqual(t, 5+size, len(body))
		out.frames = append(out.frames, body[:5+size])
		body = body[5+size:]
	}
	require.Empty(t, body)
	return out
}

func longText() string {
	return strings.Repeat("shape", 64)
}

func TestUnaryResponseShapeHTTP2(t *testing.T) {
	t.Parallel()
	srv := newShapeServer(t, true)
	client := newPriorKnowledgeClient()

	t.Run("small", func(t *testing.T) {
		resp := callShape(t, client, srv.server.URL+shapeUnaryProcedure, &pingv1.PingRequest{Number: 7}, true)
		// net/http's Date and Content-Length are left out, and so is the
		// compression the small message does not use.
		assert.NotContains(t, resp.header, "Date")
		assert.NotContains(t, resp.header, "Content-Length")
		assert.NotContains(t, resp.header, "Grpc-Encoding")
		assert.Equal(t, "gzip", resp.header.Get("Grpc-Accept-Encoding"))
		assert.Equal(t, http.Header{"Grpc-Status": []string{"0"}}, resp.trailer)
		require.Len(t, resp.frames, 1)
		assert.Equal(t, byte(0), resp.frames[0][0])
		rec := srv.recorder()
		assert.Equal(t, 0, rec.flushes, "a unary response is sent when the handler returns")
		assert.Equal(t, []int{len(resp.frames[0])}, rec.writes, "the prefix and message go out in one write")
	})

	t.Run("compressed", func(t *testing.T) {
		resp := callShape(t, client, srv.server.URL+shapeUnaryProcedure, &pingv1.PingRequest{Text: longText()}, true)
		assert.Equal(t, "gzip", resp.header.Get("Grpc-Encoding"))
		require.Len(t, resp.frames, 1)
		assert.Equal(t, byte(flagEnvelopeCompressed), resp.frames[0][0])
		assert.Equal(t, http.Header{"Grpc-Status": []string{"0"}}, resp.trailer)
		rec := srv.recorder()
		assert.Equal(t, 0, rec.flushes)
		assert.Equal(t, []int{len(resp.frames[0])}, rec.writes)
	})

	t.Run("send header", func(t *testing.T) {
		resp := callShape(t, client, srv.server.URL+shapeHeaderProcedure, &pingv1.PingRequest{Number: 7}, true)
		// The headers leave before the message, so they announce the
		// compression the message may use.
		assert.Equal(t, "early", resp.header.Get("Shape"))
		assert.Equal(t, "gzip", resp.header.Get("Grpc-Encoding"))
		assert.Equal(t, http.Header{"Grpc-Status": []string{"0"}}, resp.trailer)
		assert.Equal(t, 1, srv.recorder().flushes)
	})

	t.Run("error", func(t *testing.T) {
		resp := callShape(t, client, srv.server.URL+shapeFailProcedure, &pingv1.PingRequest{}, false)
		assert.Empty(t, resp.frames)
		assert.NotContains(t, resp.header, "Content-Length")
		assert.Equal(t, "8", resp.trailer.Get("Grpc-Status"))
		assert.Equal(t, "shape: too much", resp.trailer.Get("Grpc-Message"))
		assert.NotEmpty(t, resp.trailer.Get("Grpc-Status-Details-Bin"))
	})

	t.Run("uncompressed 16 KiB message in one write", func(t *testing.T) {
		text := strings.Repeat("x", 16<<10)
		resp := callShapeAccepting(t, client, srv.server.URL+shapeUnaryProcedure, &pingv1.PingRequest{Text: text}, false, false)
		require.Len(t, resp.frames, 1)
		assert.Equal(t, byte(0), resp.frames[0][0])
		assert.Greater(t, len(resp.frames[0]), 16<<10)
		assert.Equal(t, []int{len(resp.frames[0])}, srv.recorder().writes, "the prefix and message go out in one write")
	})

	t.Run("forwarded Grpc-Message dropped on success", func(t *testing.T) {
		resp := callShape(t, client, srv.server.URL+shapeStaleMessageProcedure, &pingv1.PingRequest{Number: 7}, false)
		require.Len(t, resp.frames, 1)
		assert.Equal(t, http.Header{"Grpc-Status": []string{"0"}}, resp.trailer)
	})
}

func TestUnaryResponseWithTrailerShapeHTTP2(t *testing.T) {
	t.Parallel()
	srv := newShapeServer(t, true)
	resp := callShape(t, newPriorKnowledgeClient(), srv.server.URL+shapeTrailerProcedure, &pingv1.PingRequest{Number: 7}, true)
	// A user trailer takes the general path of Close, still without a flush.
	assert.NotContains(t, resp.header, "Grpc-Encoding")
	assert.Equal(t, http.Header{"Grpc-Status": []string{"0"}, "Shape-Trailer": []string{"late"}}, resp.trailer)
	require.Len(t, resp.frames, 1)
	rec := srv.recorder()
	assert.Equal(t, 0, rec.flushes)
	assert.Equal(t, []int{len(resp.frames[0])}, rec.writes)
}

func TestClientStreamResponseShapeHTTP2(t *testing.T) {
	t.Parallel()
	srv := newShapeServer(t, true)
	client := newPriorKnowledgeClient()
	for _, tc := range []struct {
		name       string
		text       string
		compressed bool
	}{
		{name: "small", text: "s"},
		{name: "compressed", text: longText(), compressed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := callShape(t, client, srv.server.URL+shapeClientStreamProcedure, &pingv1.PingRequest{Number: 3, Text: tc.text}, true)
			// Like unary, a client stream has one response message, sent when
			// the handler returns, and announces only the compression it uses.
			if tc.compressed {
				assert.Equal(t, "gzip", resp.header.Get("Grpc-Encoding"))
			} else {
				assert.NotContains(t, resp.header, "Grpc-Encoding")
			}
			assert.NotContains(t, resp.header, "Date")
			assert.Equal(t, http.Header{"Grpc-Status": []string{"0"}}, resp.trailer)
			require.Len(t, resp.frames, 1)
			rec := srv.recorder()
			assert.Equal(t, 0, rec.flushes)
			assert.Equal(t, []int{len(resp.frames[0])}, rec.writes)
		})
	}
}

func TestServerStreamResponseShapeHTTP2(t *testing.T) {
	t.Parallel()
	srv := newShapeServer(t, true)
	resp := callShape(t, newPriorKnowledgeClient(), srv.server.URL+shapeServerStreamProcedure, &pingv1.CountUpRequest{Number: 3}, true)
	// A stream may compress a later message after its headers are sent, so it
	// announces the compression upfront and flushes every message.
	assert.Equal(t, "gzip", resp.header.Get("Grpc-Encoding"))
	assert.NotContains(t, resp.header, "Date")
	assert.Len(t, resp.frames, 3)
	assert.Equal(t, http.Header{"Grpc-Status": []string{"0"}}, resp.trailer)
	assert.GreaterOrEqual(t, srv.recorder().flushes, 3)
}

func TestUnaryResponseShapeHTTP1(t *testing.T) {
	t.Parallel()
	srv := newShapeServer(t, false)
	client := srv.server.Client()
	resp := callShape(t, client, srv.server.URL+shapeUnaryProcedure, &pingv1.PingRequest{Number: 7}, false)
	// HTTP/1.1 sends trailers only after a flushed, chunked body, so the
	// response is flushed as before and keeps its Date.
	assert.NotEmpty(t, resp.header.Get("Date"))
	assert.Equal(t, http.Header{"Grpc-Status": []string{"0"}}, resp.trailer)
	require.Len(t, resp.frames, 1)
	assert.GreaterOrEqual(t, srv.recorder().flushes, 1)

	// The flush sends the headers before the message, so they announce the
	// compression the message may use.
	resp = callShape(t, client, srv.server.URL+shapeUnaryProcedure, &pingv1.PingRequest{Number: 7}, true)
	assert.Equal(t, "gzip", resp.header.Get("Grpc-Encoding"))
	assert.Equal(t, http.Header{"Grpc-Status": []string{"0"}}, resp.trailer)
}
