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
	"errors"
	"net/http"
	"testing"
	"time"
)

import (
	"github.com/quic-go/quic-go/http3"

	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/global"
	pingv1 "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol/internal/gen/proto/connect/ping/v1"
)

// TestServerHTTP3SurvivesPeerReset covers a consumer that cancels an HTTP/3
// stream before the handler returns: writing the trailers then fails, and the
// server must keep serving.
func TestServerHTTP3SurvivesPeerReset(t *testing.T) {
	for _, protocol := range []string{constant.CallHTTP3, constant.CallHTTP2AndHTTP3} {
		t.Run(protocol, func(t *testing.T) {
			testServerHTTP3SurvivesPeerReset(t, protocol)
		})
	}
}

func testServerHTTP3SurvivesPeerReset(t *testing.T, protocol string) {
	cfg := &global.TripleConfig{Http3: &global.Http3Config{Enable: true}}
	srv := NewServer(getFreeAddr(t), cfg)
	handlerDone := make(chan error, 1)
	require.NoError(t, srv.RegisterServerStreamHandler("/connect.ping.v1.PingService/CountUp",
		func() any { return &pingv1.CountUpRequest{} },
		func(ctx context.Context, _ *Request, stream *ServerStream) error {
			if err := stream.Send(&pingv1.CountUpResponse{Number: 1}); err != nil {
				return err
			}
			// Return once the consumer has gone, so the trailers cannot be
			// written.
			select {
			case <-ctx.Done():
				handlerDone <- nil
			case <-time.After(5 * time.Second):
				handlerDone <- errors.New("the consumer's reset never reached the handler")
			}
			return nil
		}))
	require.NoError(t, srv.RegisterUnaryHandler("/connect.ping.v1.PingService/Ping",
		func() any { return &pingv1.PingRequest{} },
		func(_ context.Context, req *Request) (*Response, error) {
			return NewResponse(&pingv1.PingResponse{Number: req.Msg.(*pingv1.PingRequest).Number}), nil
		}))
	errCh := runServer(srv, protocol, newTestTLSConfig(t))
	waitForHTTP3Stored(t, srv)
	require.NotNil(t, srv.http3Srv.Load().Logger)
	t.Cleanup(func() {
		_ = srv.Stop()
		_ = waitForServerExit(t, errCh, 5*time.Second)
	})

	transport := &http3.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}} //nolint:gosec
	t.Cleanup(func() { _ = transport.Close() })
	client := NewClient(&http.Client{Transport: transport}, "https://"+srv.addr+"/connect.ping.v1.PingService")

	ctx, cancel := context.WithCancel(context.Background())
	stream, err := client.CallServerStream(ctx, NewRequest(&pingv1.CountUpRequest{}), "CountUp")
	require.NoError(t, err)
	require.True(t, stream.Receive(&pingv1.CountUpResponse{}), "first response: %v", stream.Err())
	cancel()
	_ = stream.Close()
	require.NoError(t, <-handlerDone)
	// Give the server time to fail writing the trailers after the handler
	// returned.
	time.Sleep(200 * time.Millisecond)

	response := &pingv1.PingResponse{}
	require.NoError(t, client.CallUnary(context.Background(), NewRequest(&pingv1.PingRequest{Number: 7}), "Ping", NewResponse(response)))
	require.Equal(t, int64(7), response.Number)
}
