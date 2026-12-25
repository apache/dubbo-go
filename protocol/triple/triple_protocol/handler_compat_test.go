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
	"net/http"
	"strings"
	"testing"
)

import (
	"github.com/dubbogo/grpc-go"
	"github.com/dubbogo/grpc-go/codes"
	"github.com/dubbogo/grpc-go/status"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"google.golang.org/protobuf/types/known/emptypb"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
)

func TestCompatError(t *testing.T) {
	err := status.Error(codes.Code(1234), "user defined")
	triErr, ok := compatError(err)
	assert.True(t, ok)
	assert.Equal(t, Code(1234), triErr.Code())
	assert.Equal(t, "user defined", triErr.Message())
	assert.Len(t, triErr.Details(), 1)
}

func TestCompatUnaryServerInterceptorSkipsUnsupportedAttachmentValue(t *testing.T) {
	t.Parallel()

	interceptor := &tripleCompatInterceptor{procedure: "test.Service/Method"}
	respRaw, err := interceptor.compatUnaryServerInterceptor(
		context.Background(),
		"request",
		nil,
		func(context.Context, any) (any, error) {
			rpcResult := &result.RPCResult{Rest: "response"}
			rpcResult.SetAttachments(map[string]any{
				"String-Value": "ok",
				"List-Value":   []string{"a", "b"},
				"Bool-Value":   true,
			})
			return rpcResult, nil
		},
	)

	require.NoError(t, err)
	resp := respRaw.(*Response)
	assert.Equal(t, []string{"ok"}, resp.Trailer().Values("String-Value"))
	assert.Equal(t, []string{"a", "b"}, resp.Trailer().Values("List-Value"))
	assert.Empty(t, resp.Trailer().Values("Bool-Value"))
}

type compatTestHandlerConn struct {
	header  http.Header
	trailer http.Header
}

func (c *compatTestHandlerConn) Spec() Spec                    { return Spec{StreamType: StreamTypeUnary} }
func (c *compatTestHandlerConn) Peer() Peer                    { return Peer{} }
func (c *compatTestHandlerConn) Receive(any) error             { return nil }
func (c *compatTestHandlerConn) RequestHeader() http.Header    { return http.Header{} }
func (c *compatTestHandlerConn) ExportableHeader() http.Header { return http.Header{} }
func (c *compatTestHandlerConn) Send(any) error                { return nil }
func (c *compatTestHandlerConn) ResponseHeader() http.Header   { return c.header }
func (c *compatTestHandlerConn) ResponseTrailer() http.Header  { return c.trailer }

func headerValuesFold(h http.Header, key string) []string {
	for k, values := range h {
		if strings.EqualFold(k, key) {
			return values
		}
	}
	return nil
}

func TestCompatUnaryHandlerErrorSendsResponseTrailer(t *testing.T) {
	unary := MethodHandler(func(_ any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
		if err := dec(new(emptypb.Empty)); err != nil {
			return nil, err
		}
		return interceptor(ctx, new(emptypb.Empty), &grpc.UnaryServerInfo{FullMethod: "/test.Service/Method"},
			func(context.Context, any) (any, error) {
				rpcResult := &result.RPCResult{
					Rest: new(emptypb.Empty),
					Err:  status.Error(codes.Unavailable, "provider is closing"),
				}
				rpcResult.AddAttachment(constant.GracefulShutdownClosingKey, "true")
				rpcResult.AddAttachment("x-list", []string{"a", "b"})
				return rpcResult, rpcResult.Err
			})
	})

	handler := generateCompatUnaryHandlerFunc("test.Service/Method", "Method", nil, unary, nil)
	conn := &compatTestHandlerConn{header: make(http.Header), trailer: make(http.Header)}
	err := handler(context.Background(), conn)

	require.Error(t, err)
	assert.Equal(t, []string{"true"}, headerValuesFold(conn.trailer, constant.GracefulShutdownClosingKey))
	assert.Equal(t, []string{"a", "b"}, headerValuesFold(conn.trailer, "x-list"))
}
