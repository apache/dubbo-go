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

package triple

import (
	"context"
	"net"
	"net/http"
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
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/global"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
	tri "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol"
)

func TestResolveRequestCompression(t *testing.T) {
	for _, tc := range []struct {
		name    string
		config  *global.TripleConfig
		want    string
		wantErr bool
	}{
		{"nil configuration", nil, "", false},
		{"unset", &global.TripleConfig{}, "", false},
		{"identity", NewOptions(WithRequestCompression("identity")).Triple, "", false},
		{"gzip", NewOptions(WithRequestCompression("gzip")).Triple, "gzip", false},
		{"unknown", NewOptions(WithRequestCompression("br")).Triple, "", true},
		{"case matters", NewOptions(WithRequestCompression("GZIP")).Triple, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveRequestCompression(tc.config)
			if tc.wantErr {
				require.ErrorContains(t, err, "expected gzip or identity")
				url, urlErr := common.NewURL("tri://127.0.0.1:20000/test.Service", common.WithProtocol(TRIPLE))
				require.NoError(t, urlErr)
				url.SetAttribute(constant.TripleConfigKey, tc.config)
				_, err = newClientManager(url)
				require.ErrorContains(t, err, "expected gzip or identity")
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
	require.Equal(t, "gzip", NewOptions(WithRequestCompression("gzip")).Triple.Clone().RequestCompression)
}

// TestRequestCompressionReachesProvider calls a provider through Refer and
// Invoke and checks the compression of the request on the wire, and that a
// provider answers a compressed request with a compressed response.
func TestRequestCompressionReachesProvider(t *testing.T) {
	for _, tc := range []struct {
		name         string
		tripleConf   *global.TripleConfig
		header       string
		wantEncoding string
	}{
		{"default", nil, "Grpc-Encoding", ""},
		{"identity", &global.TripleConfig{RequestCompression: "identity"}, "Grpc-Encoding", ""},
		{"gzip", &global.TripleConfig{RequestCompression: "gzip"}, "Grpc-Encoding", "gzip"},
		{"gzip without fast path", &global.TripleConfig{RequestCompression: "gzip", UnaryFastPath: boolPtr(false)}, "Grpc-Encoding", "gzip"},
		{"gzip on the triple wire", &global.TripleConfig{RequestCompression: "gzip", WireProtocol: "triple"}, "Content-Encoding", "gzip"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var (
				mu               sync.Mutex
				requestEncoding  string
				responseEncoding string
			)
			handler := tri.NewUnaryHandler(
				"/connect.ping.v1.PingService/Ping",
				func() any { return &wrapperspb.StringValue{} },
				func(_ context.Context, req *tri.Request) (*tri.Response, error) {
					return tri.NewResponse(&wrapperspb.StringValue{Value: req.Any().(*wrapperspb.StringValue).Value}), nil
				},
			)
			// Refer starts a health-check stream on another path; record the
			// Ping calls only.
			wrapped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				handler.ServeHTTP(w, r)
				if !strings.HasPrefix(r.URL.Path, "/grpc.health.v1.Health/") {
					mu.Lock()
					requestEncoding = r.Header.Get(tc.header)
					responseEncoding = w.Header().Get(tc.header)
					mu.Unlock()
				}
			})
			server := &http.Server{Handler: h2c.NewHandler(wrapped, &http2.Server{})}
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			defer server.Close()
			go func() {
				_ = server.Serve(ln)
			}()

			url, err := common.NewURL(
				"tri://"+ln.Addr().String()+"/connect.ping.v1.PingService",
				common.WithMethods([]string{"Ping"}),
				common.WithProtocol(TRIPLE),
				common.WithParamsValue(constant.IDLMode, constant.NONIDL),
			)
			require.NoError(t, err)
			if tc.tripleConf != nil {
				url.SetAttribute(constant.TripleConfigKey, tc.tripleConf)
			}
			invoker := GetProtocol().Refer(url)
			require.NotNil(t, invoker)
			defer invoker.Destroy()

			value := strings.Repeat("compressible ", 100)
			resp := &wrapperspb.StringValue{}
			inv := invocation.NewRPCInvocationWithOptions(
				invocation.WithMethodName("Ping"),
				invocation.WithParameterRawValues([]any{&wrapperspb.StringValue{Value: value}, resp}),
			)
			inv.SetAttribute(constant.CallTypeKey, constant.CallUnary)
			res := invoker.Invoke(context.Background(), inv)
			require.NoError(t, res.Error())
			assert.Equal(t, value, resp.Value)

			mu.Lock()
			defer mu.Unlock()
			assert.Equal(t, tc.wantEncoding, requestEncoding)
			// The provider answers in the compression of the request.
			assert.Equal(t, tc.wantEncoding, responseEncoding)
		})
	}
}
