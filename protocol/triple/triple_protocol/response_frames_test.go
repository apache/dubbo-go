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
	"net"
	"net/url"
	"strings"
	"testing"
	"time"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"

	"google.golang.org/protobuf/proto"
)

import (
	pingv1 "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol/internal/gen/proto/connect/ping/v1"
)

// responseDataFrames makes one uncompressed unary gRPC call over a raw HTTP/2
// connection that advertises maxFrameSize, and returns the sizes of the DATA
// frames of the response.
func responseDataFrames(t *testing.T, addr, procedure string, msg proto.Message, maxFrameSize uint32) []int {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	require.NoError(t, err)
	defer conn.Close()
	require.NoError(t, conn.SetDeadline(time.Now().Add(5*time.Second)))
	_, err = conn.Write([]byte(http2.ClientPreface))
	require.NoError(t, err)
	framer := http2.NewFramer(conn, conn)
	framer.SetMaxReadFrameSize(maxFrameSize)
	require.NoError(t, framer.WriteSettings(http2.Setting{ID: http2.SettingMaxFrameSize, Val: maxFrameSize}))

	var block bytes.Buffer
	encoder := hpack.NewEncoder(&block)
	for _, field := range []hpack.HeaderField{
		{Name: ":method", Value: "POST"},
		{Name: ":scheme", Value: "http"},
		{Name: ":authority", Value: addr},
		{Name: ":path", Value: procedure},
		{Name: "content-type", Value: "application/grpc+proto"},
		{Name: "te", Value: "trailers"},
	} {
		require.NoError(t, encoder.WriteField(field))
	}
	require.NoError(t, framer.WriteHeaders(http2.HeadersFrameParam{StreamID: 1, BlockFragment: block.Bytes(), EndHeaders: true}))
	require.NoError(t, framer.WriteData(1, true, grpcFrame(t, msg, false)))

	var sizes []int
	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		switch f := frame.(type) {
		case *http2.SettingsFrame:
			if !f.IsAck() {
				require.NoError(t, framer.WriteSettingsAck())
			}
		case *http2.DataFrame:
			if f.StreamID == 1 && len(f.Data()) > 0 {
				sizes = append(sizes, len(f.Data()))
			}
		case *http2.HeadersFrame:
			if f.StreamID == 1 && f.StreamEnded() {
				return sizes
			}
		case *http2.RSTStreamFrame:
			t.Fatalf("stream reset: %v", f.ErrCode)
		case *http2.GoAwayFrame:
			t.Fatalf("connection closed: %v", f.ErrCode)
		}
	}
}

// TestUnaryResponseDataFramesHTTP2 checks the DATA frames that carry an
// uncompressed 16 KiB response: one frame for a client that accepts frames of
// 64 KiB, as a Triple client does, and frames of at most 16 KiB for a client
// that keeps the HTTP/2 default.
func TestUnaryResponseDataFramesHTTP2(t *testing.T) {
	t.Parallel()
	srv := newShapeServer(t, true)
	serverURL, err := url.Parse(srv.server.URL)
	require.NoError(t, err)
	msg := &pingv1.PingRequest{Text: strings.Repeat("x", 16<<10)}
	envelope := envelopePrefixSize + proto.Size(&pingv1.PingResponse{Text: msg.GetText()})

	frames := responseDataFrames(t, serverURL.Host, shapeUnaryProcedure, msg, 64<<10)
	assert.Equal(t, []int{envelope}, frames)

	frames = responseDataFrames(t, serverURL.Host, shapeUnaryProcedure, msg, 16<<10)
	assert.Equal(t, []int{16 << 10, envelope - 16<<10}, frames)
}
