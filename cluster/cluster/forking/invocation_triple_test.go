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
