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

package forking_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"

	"google.golang.org/protobuf/types/known/wrapperspb"
)

import (
	_ "dubbo.apache.org/dubbo-go/v3/cluster/cluster/forking"
	"dubbo.apache.org/dubbo-go/v3/cluster/directory/static"
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
	"dubbo.apache.org/dubbo-go/v3/protocol/triple"
	tri "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol"
)

func TestForkingTripleConcurrentCallsIsolated(t *testing.T) {
	var (
		mu                  sync.Mutex
		tokenBads           []string
		seenCount           = map[string]int{}
		startTripleProvider = func(name, token string) (*triple.TripleInvoker, func()) {
			mux := http.NewServeMux()
			mux.Handle("/test.Service/Echo", tri.NewUnaryHandler(
				"/test.Service/Echo",
				func() any { return new(wrapperspb.StringValue) },
				func(ctx context.Context, req *tri.Request) (*tri.Response, error) {
					gotToken := req.Header().Get(constant.TokenKey)
					mu.Lock()
					seenCount[name]++
					if gotToken != token {
						tokenBads = append(tokenBads, name+":"+gotToken)
					}
					mu.Unlock()
					resp := tri.NewResponse(wrapperspb.String(name))
					resp.Header().Set("X-Provider", name)
					resp.Trailer().Set("X-Trailer", name)
					return resp, nil
				},
			))
			srv := httptest.NewUnstartedServer(h2c.NewHandler(mux, &http2.Server{}))
			srv.Start()
			t.Cleanup(srv.Close)

			addr := strings.TrimPrefix(srv.URL, "http://")
			url, err := common.NewURL("tri://" + addr + "/test.Service?forks=-1&timeout=3s&serialization=protobuf&token=" + token + "&interface=test.Service")
			require.NoError(t, err)
			inv, err := triple.NewTripleInvoker(url)
			require.NoError(t, err)
			return inv, inv.Destroy
		}
	)

	invA, destroyA := startTripleProvider("a", "token-a")
	defer destroyA()
	invB, destroyB := startTripleProvider("b", "token-b")
	defer destroyB()

	forkingCluster, err := extension.GetCluster(constant.ClusterKeyForking)
	require.NoError(t, err)
	clusterInvoker := forkingCluster.Join(static.NewDirectory([]base.Invoker{invA, invB}))

	for range 30 {
		reply := new(wrapperspb.StringValue)
		var respHeader, respTrailer http.Header
		inv := invocation.NewRPCInvocationWithOptions(
			invocation.WithMethodName("Echo"),
			invocation.WithParameterRawValues([]any{wrapperspb.String("hello"), reply}),
			invocation.WithReply(reply),
			invocation.WithAttachments(map[string]any{"x-req": "ok"}),
		)
		inv.SetAttribute(constant.CallTypeKey, constant.CallUnary)
		inv.SetAttribute(constant.ResponseHeaderKey, &respHeader)
		inv.SetAttribute(constant.ResponseTrailerKey, &respTrailer)

		res := clusterInvoker.Invoke(t.Context(), inv)
		require.NoError(t, res.Error())

		body := reply.GetValue()
		assert.Contains(t, []string{"a", "b"}, body)
		assert.Equal(t, body, respHeader.Get("X-Provider"))
		assert.Equal(t, body, respTrailer.Get("X-Trailer"))
		assert.Equal(t, []string{body}, res.Attachment("x-trailer", nil))
		_, hasToken := inv.GetAttachment(constant.TokenKey)
		assert.False(t, hasToken)
	}

	mu.Lock()
	defer mu.Unlock()
	assert.Empty(t, tokenBads, "providers must only see their own URL token")
	assert.Positive(t, seenCount["a"])
	assert.Positive(t, seenCount["b"])
}

func TestForkingTripleStreamAfterInvoke(t *testing.T) {
	mux := http.NewServeMux()
	mux.Handle("/test.Service/Chat", tri.NewBidiStreamHandler("/test.Service/Chat",
		func(_ context.Context, stream *tri.BidiStream) error {
			msg := new(wrapperspb.StringValue)
			if err := stream.Receive(msg); err != nil {
				return err
			}
			return stream.Send(msg)
		}))
	mux.Handle("/test.Service/Upload", tri.NewClientStreamHandler("/test.Service/Upload",
		func(_ context.Context, stream *tri.ClientStream) (*tri.Response, error) {
			msg := new(wrapperspb.StringValue)
			if !stream.Receive(msg) {
				return nil, stream.Err()
			}
			return tri.NewResponse(msg), nil
		}))
	mux.Handle("/test.Service/Download", tri.NewServerStreamHandler("/test.Service/Download",
		func() any { return new(wrapperspb.StringValue) },
		func(_ context.Context, req *tri.Request, stream *tri.ServerStream) error {
			return stream.Send(req.Any())
		}))

	srv := httptest.NewServer(h2c.NewHandler(mux, &http2.Server{}))
	t.Cleanup(srv.Close)
	url, err := common.NewURL("tri://" + strings.TrimPrefix(srv.URL, "http://") +
		"/test.Service?forks=-1&timeout=3s&serialization=protobuf&interface=test.Service")
	require.NoError(t, err)
	provider, err := triple.NewTripleInvoker(url)
	require.NoError(t, err)
	t.Cleanup(provider.Destroy)
	cluster, err := extension.GetCluster(constant.ClusterKeyForking)
	require.NoError(t, err)
	forking := cluster.Join(static.NewDirectory([]base.Invoker{provider}))

	open := func(t *testing.T, method, callType string, args ...any) any {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		t.Cleanup(cancel)
		inv := invocation.NewRPCInvocationWithOptions(
			invocation.WithMethodName(method), invocation.WithParameterRawValues(args))
		inv.SetAttribute(constant.CallTypeKey, callType)
		res := forking.Invoke(ctx, inv)
		require.NoError(t, res.Error())
		require.NoError(t, ctx.Err())
		return res.Result()
	}

	t.Run("bidi", func(t *testing.T) {
		stream := open(t, "Chat", constant.CallBidiStream).(*tri.BidiStreamForClient)
		defer stream.CloseResponse()
		require.NoError(t, stream.Send(wrapperspb.String("hello")))
		require.NoError(t, stream.CloseRequest())
		reply := new(wrapperspb.StringValue)
		require.NoError(t, stream.Receive(reply))
		require.Equal(t, "hello", reply.Value)
	})

	t.Run("client", func(t *testing.T) {
		stream := open(t, "Upload", constant.CallClientStream).(*tri.ClientStreamForClient)
		if err := stream.Send(wrapperspb.String("hello")); err != nil {
			// CloseAndReceive normally closes the response.
			if conn, connErr := stream.Conn(); connErr == nil {
				_ = conn.CloseResponse()
			}
			t.Fatal(err)
		}
		reply := new(wrapperspb.StringValue)
		require.NoError(t, stream.CloseAndReceive(tri.NewResponse(reply)))
		require.Equal(t, "hello", reply.Value)
	})

	t.Run("server", func(t *testing.T) {
		stream := open(t, "Download", constant.CallServerStream, wrapperspb.String("hello")).(*tri.ServerStreamForClient)
		defer stream.Close()
		reply := new(wrapperspb.StringValue)
		require.True(t, stream.Receive(reply), "receive failed: %v", stream.Err())
		require.Equal(t, "hello", reply.Value)
		require.False(t, stream.Receive(reply))
		require.NoError(t, stream.Err())
	})
}
