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
	"encoding/json"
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

// newAttachmentTestMux serves /test.Service/Check, which returns a value, and
// /test.Service/Fail, which returns an error. Like the Triple provider, both put
// the result attachment X-Mark in the outgoing context, which the handler sends
// as a response trailer, and Check also sets a response header.
func newAttachmentTestMux() *http.ServeMux {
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
	return mux
}

// newH2CClient returns an HTTP/2 cleartext client whose connections are closed
// when the test ends.
func newH2CClient(t *testing.T) *http.Client {
	t.Helper()
	client := &http.Client{Transport: &http2.Transport{
		AllowHTTP: true,
		DialTLSContext: func(ctx context.Context, network, addr string, _ *tls.Config) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
	}}
	t.Cleanup(client.CloseIdleConnections)
	return client
}

// newAttachmentTestInvokers returns IDL invokers for the client protocols of the
// Triple invoker: gRPC by default, and the Triple protocol when configured, over
// HTTP/2 or over HTTP/1.1.
func newAttachmentTestInvokers(t *testing.T) map[string]*TripleInvoker {
	t.Helper()
	h2cServer := httptest.NewServer(h2c.NewHandler(newAttachmentTestMux(), &http2.Server{}))
	t.Cleanup(h2cServer.Close)
	http1Server := httptest.NewServer(newAttachmentTestMux())
	t.Cleanup(http1Server.Close)

	newInvoker := func(httpClient *http.Client, baseURL string, opts ...tri.ClientOption) *TripleInvoker {
		return newTestTripleInvoker(common.NewURLWithOptions(), &clientManager{
			isIDL:     true,
			triClient: tri.NewClient(httpClient, baseURL+"/test.Service", opts...),
		})
	}
	return map[string]*TripleInvoker{
		"grpc":         newInvoker(newH2CClient(t), h2cServer.URL),
		"triple-h2c":   newInvoker(newH2CClient(t), h2cServer.URL, tri.WithTriple()),
		"triple-http1": newInvoker(http1Server.Client(), http1Server.URL, tri.WithTriple()),
	}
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
	for name, ti := range newAttachmentTestInvokers(t) {
		for _, tc := range []struct {
			method  string
			wantErr bool
		}{
			{method: "Check"},
			{method: "Fail", wantErr: true},
		} {
			t.Run(name+"/"+tc.method, func(t *testing.T) {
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

// attachmentJSONCodec is a wrapped non-IDL codec for the test.
type attachmentJSONCodec struct{}

func (attachmentJSONCodec) Name() string                    { return "attachment-json" }
func (attachmentJSONCodec) Marshal(v any) ([]byte, error)   { return json.Marshal(v) }
func (attachmentJSONCodec) Unmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }

// TestTripleInvokerNonIDLAddsResponseTrailersAsAttachments checks the non-IDL
// unary path, which returns before the IDL call types are handled.
func TestTripleInvokerNonIDLAddsResponseTrailersAsAttachments(t *testing.T) {
	codec := attachmentJSONCodec{}
	clientOpts, handlerOpts := tri.ConfiguredSerializationOptions(codec, map[string]tri.Codec{codec.Name(): codec}, map[string]tri.Codec{}, true, true)
	handler := tri.NewUnaryHandler("/test.Service/Echo", func() any { return []any{new(string)} }, func(ctx context.Context, req *tri.Request) (*tri.Response, error) {
		tri.AppendToOutgoingContext(ctx, "X-Mark", "true")
		return tri.NewResponse([]any{"hello " + *req.Any().([]any)[0].(*string)}), nil
	}, handlerOpts...)
	server := httptest.NewServer(h2c.NewHandler(handler, &http2.Server{}))
	t.Cleanup(server.Close)

	ti := newTestTripleInvoker(common.NewURLWithOptions(), &clientManager{
		isIDL:     false,
		triClient: tri.NewClient(newH2CClient(t), server.URL+"/test.Service", clientOpts...),
	})
	var reply string
	inv := invocation.NewRPCInvocationWithOptions(
		invocation.WithMethodName("Echo"),
		invocation.WithParameterRawValues([]any{"world", &reply}),
	)
	inv.SetAttribute(constant.CallTypeKey, constant.CallUnary)

	res := ti.Invoke(context.Background(), inv)
	require.NoError(t, res.Error())
	assert.Equal(t, "hello world", reply)
	assert.Equal(t, []string{"true"}, res.Attachment("x-mark", nil))
}

// TestTripleInvokerFillsRequestedTrailerAndAttachments checks that a trailer
// target passed as an invocation attribute is still filled.
func TestTripleInvokerFillsRequestedTrailerAndAttachments(t *testing.T) {
	ti := newAttachmentTestInvokers(t)["grpc"]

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
	ti := newAttachmentTestInvokers(t)["grpc"]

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
