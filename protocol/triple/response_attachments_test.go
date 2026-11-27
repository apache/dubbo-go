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
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"

	"google.golang.org/protobuf/types/known/emptypb"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
	tri "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol"
)

// newAttachmentTestServer serves /test.Service/Check, which returns a value,
// and /test.Service/Fail, which returns an error. Like the Triple provider, both
// put the result attachment X-Mark in the outgoing context, which the handler
// sends as a response trailer, and Check also sets a response header.
func newAttachmentTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	for _, method := range []string{"Check", "Fail"} {
		fail := method == "Fail"
		mux.Handle("/test.Service/"+method, tri.NewUnaryHandler(
			"/test.Service/"+method,
			func() any { return new(emptypb.Empty) },
			func(ctx context.Context, req *tri.Request) (*tri.Response, error) {
				tri.AppendToOutgoingContext(ctx, "X-Mark", "true")
				if fail {
					return nil, tri.NewError(tri.CodeInternal, errors.New("check failed"))
				}
				resp := tri.NewResponse(new(emptypb.Empty))
				resp.Header().Set("X-Header", "header-value")
				return resp, nil
			},
		))
	}
	server := httptest.NewUnstartedServer(h2c.NewHandler(mux, &http2.Server{}))
	server.Start()
	t.Cleanup(server.Close)
	return server
}

// attachmentTestClients are the client protocols of the Triple invoker: gRPC by
// default, and the Triple protocol when configured or over HTTP/1.1.
var attachmentTestClients = []struct {
	name string
	opts []tri.ClientOption
}{
	{name: "grpc"},
	{name: "triple", opts: []tri.ClientOption{tri.WithTriple()}},
}

func newAttachmentTestInvoker(server *httptest.Server, opts ...tri.ClientOption) *TripleInvoker {
	httpClient := &http.Client{Transport: &http2.Transport{
		AllowHTTP: true,
		DialTLSContext: func(ctx context.Context, network, addr string, _ *tls.Config) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
	}}
	return newTestTripleInvoker(common.NewURLWithOptions(), &clientManager{
		isIDL:     true,
		triClient: tri.NewClient(httpClient, server.URL+"/test.Service", opts...),
	})
}

func newUnaryInvocation(method string) *invocation.RPCInvocation {
	inv := invocation.NewRPCInvocationWithOptions(
		invocation.WithMethodName(method),
		invocation.WithParameterRawValues([]any{&emptypb.Empty{}, &emptypb.Empty{}}),
	)
	inv.SetAttribute(constant.CallTypeKey, constant.CallUnary)
	return inv
}

// TestTripleInvokerAddsResponseTrailersAsAttachments checks that the response
// trailers of a unary call, successful or not, become the result attachments
// with lowercase keys and []string values, without response headers or
// reserved headers.
func TestTripleInvokerAddsResponseTrailersAsAttachments(t *testing.T) {
	server := newAttachmentTestServer(t)

	for _, client := range attachmentTestClients {
		ti := newAttachmentTestInvoker(server, client.opts...)
		for _, tc := range []struct {
			method  string
			wantErr bool
		}{
			{method: "Check"},
			{method: "Fail", wantErr: true},
		} {
			t.Run(client.name+"/"+tc.method, func(t *testing.T) {
				res := ti.Invoke(context.Background(), newUnaryInvocation(tc.method))
				if tc.wantErr {
					require.Error(t, res.Error())
				} else {
					require.NoError(t, res.Error())
				}
				assert.Equal(t, []string{"true"}, res.Attachment("x-mark", nil))
				for key := range res.Attachments() {
					assert.NotEqual(t, "x-header", key, "response headers are not attachments")
					assert.False(t, tri.IsReservedHeader(key), "reserved header %s", key)
				}
			})
		}
	}
}

// TestTripleInvokerFillsRequestedTrailerAndAttachments checks that a trailer
// target passed as an invocation attribute is still filled.
func TestTripleInvokerFillsRequestedTrailerAndAttachments(t *testing.T) {
	server := newAttachmentTestServer(t)
	ti := newAttachmentTestInvoker(server)

	inv := newUnaryInvocation("Check")
	var trailer http.Header
	inv.SetAttribute(constant.ResponseTrailerKey, &trailer)

	res := ti.Invoke(context.Background(), inv)
	require.NoError(t, res.Error())
	assert.Equal(t, "true", trailer.Get("X-Mark"))
	assert.Equal(t, []string{"true"}, res.Attachment("x-mark", nil))
}

// TestTripleInvokerAttachmentsIgnoreEnclosingRequest calls the invoker inside a
// server handler, as a provider that calls another service does. The result
// attachments hold the downstream response trailers, never the request headers
// the enclosing server received.
func TestTripleInvokerAttachmentsIgnoreEnclosingRequest(t *testing.T) {
	downstream := newAttachmentTestServer(t)
	ti := newAttachmentTestInvoker(downstream)

	var got map[string]any
	upstream := httptest.NewServer(tri.NewUnaryHandler(
		"/upstream.Service/Relay",
		func() any { return new(emptypb.Empty) },
		func(ctx context.Context, req *tri.Request) (*tri.Response, error) {
			res := ti.Invoke(ctx, newUnaryInvocation("Check"))
			if err := res.Error(); err != nil {
				return nil, err
			}
			got = res.Attachments()
			return tri.NewResponse(new(emptypb.Empty)), nil
		},
	))
	t.Cleanup(upstream.Close)

	client := tri.NewClient(upstream.Client(), upstream.URL+"/upstream.Service", tri.WithTriple())
	ctx := tri.AppendToOutgoingContext(context.Background(), "X-Upstream", "from-client")
	require.NoError(t, client.CallUnary(ctx, tri.NewRequest(&emptypb.Empty{}), "Relay", tri.NewResponse(new(emptypb.Empty))))

	assert.Equal(t, []string{"true"}, got["x-mark"])
	assert.NotContains(t, got, "x-upstream")
	assert.NotContains(t, got, "X-Upstream")
}

var _ base.Invoker = (*TripleInvoker)(nil)
