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
	"sync"
	"testing"
	"time"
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
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	_ "dubbo.apache.org/dubbo-go/v3/filter/graceful_shutdown"
	"dubbo.apache.org/dubbo-go/v3/global"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
	"dubbo.apache.org/dubbo-go/v3/protocol/protocolwrapper"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
	tri "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol"
	"dubbo.apache.org/dubbo-go/v3/registry"
	"dubbo.apache.org/dubbo-go/v3/registry/directory"
	"dubbo.apache.org/dubbo-go/v3/remoting"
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

// newEchoReportInvoker serves /test.Service/Echo, which sends the request headers
// back as trailers, as the reflection proxy invoker or the echo filter does,
// /test.Service/Report, which reports its remaining capacity as the adaptive
// service provider filter does, and /test.Service/ReportFail, which also
// returns a business error.
func newEchoReportInvoker(t *testing.T) *TripleInvoker {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle("/test.Service/Echo", tri.NewUnaryHandler("/test.Service/Echo",
		func() any { return new(emptypb.Empty) },
		func(ctx context.Context, req *tri.Request) (*tri.Response, error) {
			for key, vals := range req.Header() {
				if !tri.IsReservedHeader(key) {
					for _, val := range vals {
						tri.AppendToOutgoingContext(ctx, key, val)
					}
				}
			}
			return tri.NewResponse(new(emptypb.Empty)), nil
		}))
	for _, method := range []string{"Report", "ReportFail"} {
		fail := method == "ReportFail"
		mux.Handle("/test.Service/"+method, tri.NewUnaryHandler("/test.Service/"+method,
			func() any { return new(emptypb.Empty) },
			func(ctx context.Context, req *tri.Request) (*tri.Response, error) {
				tri.AppendToOutgoingContext(ctx, constant.AdaptiveServiceRemainingKey, "7")
				if fail {
					return nil, tri.NewError(tri.CodeBizError, errors.New("business failure"))
				}
				return tri.NewResponse(new(emptypb.Empty)), nil
			}))
	}
	server := httptest.NewServer(h2c.NewHandler(mux, &http2.Server{}))
	t.Cleanup(server.Close)
	return newTestTripleInvoker(common.NewURLWithOptions(), &clientManager{
		isIDL:     true,
		triClient: tri.NewClient(newH2CClient(t), server.URL+"/test.Service"),
	})
}

// TestTripleInvokerIgnoresEchoedAdaptiveRemaining checks that the consumer does
// not send the adaptive service capacity, whether it comes from the invocation
// attachments or the outgoing context, so a provider that echoes the request
// cannot report it, while a provider's own report still arrives.
func TestTripleInvokerIgnoresEchoedAdaptiveRemaining(t *testing.T) {
	ti := newEchoReportInvoker(t)
	sources := map[string]func(*invocation.RPCInvocation) context.Context{
		"invocation attachments": func(inv *invocation.RPCInvocation) context.Context {
			inv.SetAttachment(constant.AdaptiveServiceRemainingKey, "0")
			return context.Background()
		},
		"outgoing context": func(*invocation.RPCInvocation) context.Context {
			return tri.AppendToOutgoingContext(context.Background(), "Adaptive-Service.Remaining", "0")
		},
	}
	for name, setup := range sources {
		t.Run(name, func(t *testing.T) {
			inv := newUnaryInvocation("Echo")
			inv.SetAttachment("x-request", "kept")
			res := ti.Invoke(setup(inv), inv)
			require.NoError(t, res.Error())
			assert.Equal(t, []string{"kept"}, res.Attachment("x-request", nil), "other request attachments are still sent")
			assert.NotContains(t, res.Attachments(), constant.AdaptiveServiceRemainingKey)
		})
	}

	res := ti.Invoke(context.Background(), newUnaryInvocation("Report"))
	require.NoError(t, res.Error())
	assert.Equal(t, []string{"7"}, res.Attachment(constant.AdaptiveServiceRemainingKey, nil))
}

// TestTripleInvokerForwardedErrorDropsAdaptiveRemaining models A calling B, where
// B's handler calls provider C, which reports its capacity with a business error,
// and returns C's error as is. B still reads C's report from its result, but the
// error B returns does not carry it, so A does not take it for B's.
func TestTripleInvokerForwardedErrorDropsAdaptiveRemaining(t *testing.T) {
	ti := newEchoReportInvoker(t)

	var seenByB map[string]any
	b := httptest.NewServer(h2c.NewHandler(tri.NewUnaryHandler("/b.Service/Relay",
		func() any { return new(emptypb.Empty) },
		func(ctx context.Context, req *tri.Request) (*tri.Response, error) {
			res := ti.Invoke(ctx, newUnaryInvocation("ReportFail"))
			seenByB = res.Attachments()
			return nil, res.Error()
		}), &http2.Server{}))
	t.Cleanup(b.Close)

	a := tri.NewClient(newH2CClient(t), b.URL+"/b.Service")
	resp := tri.NewResponse(new(emptypb.Empty))
	err := a.CallUnary(context.Background(), tri.NewRequest(&emptypb.Empty{}), "Relay", resp)

	require.Error(t, err)
	assert.Equal(t, tri.CodeBizError, tri.CodeOf(err))
	assert.Equal(t, []string{"7"}, seenByB[constant.AdaptiveServiceRemainingKey], "B still reads C's report")
	var triErr *tri.Error
	require.ErrorAs(t, err, &triErr)
	assert.Empty(t, triErr.Meta().Values(constant.AdaptiveServiceRemainingKey), "B's response does not carry C's report")
	assert.Empty(t, resp.Trailer().Values(constant.AdaptiveServiceRemainingKey))
}

// newShutdownTestInvoker serves the unary methods of service and returns their
// invoker, and the same invoker behind the consumer graceful-shutdown filter.
func newShutdownTestInvoker(t *testing.T, service string, methods map[string]func(context.Context) error) (*TripleInvoker, base.Invoker) {
	t.Helper()
	mux := http.NewServeMux()
	for method, handle := range methods {
		mux.Handle("/"+service+"/"+method, tri.NewUnaryHandler("/"+service+"/"+method,
			func() any { return new(emptypb.Empty) },
			func(ctx context.Context, _ *tri.Request) (*tri.Response, error) {
				return tri.NewResponse(new(emptypb.Empty)), handle(ctx)
			}))
	}
	server := httptest.NewServer(h2c.NewHandler(mux, &http2.Server{}))
	t.Cleanup(server.Close)
	// The filter keeps closing marks by URL, and a later server can get the same
	// port, so the timestamp makes the URL unique.
	url, err := common.NewURL("tri://"+server.Listener.Addr().String()+"/"+service,
		common.WithInterface(service),
		common.WithParamsValue(constant.TimestampKey, time.Now().Format(time.RFC3339Nano)),
		common.WithParamsValue(constant.ReferenceFilterKey, constant.GracefulShutdownConsumerFilterKey))
	require.NoError(t, err)
	ti := newTestTripleInvoker(url, &clientManager{
		isIDL:        true,
		triClient:    tri.NewClient(newH2CClient(t), server.URL+"/"+service),
		releaseCodec: func() error { return nil },
	})
	return ti, protocolwrapper.BuildInvokerChain(ti, constant.ReferenceFilterKey)
}

// TestTripleInvokerForwardedErrorDropsClosing checks that a provider that
// returns a closing provider's error is not marked as closing, while the closing
// provider is, whether its call succeeds or fails.
func TestTripleInvokerForwardedErrorDropsClosing(t *testing.T) {
	report := func(err error) func(context.Context) error {
		return func(ctx context.Context) error {
			tri.AppendToOutgoingContext(ctx, constant.GracefulShutdownClosingKey, "true")
			return err
		}
	}
	ti, closing := newShutdownTestInvoker(t, "closing.Succeeds", map[string]func(context.Context) error{"Call": report(nil)})
	require.NoError(t, closing.Invoke(context.Background(), newUnaryInvocation("Call")).Error())
	assert.False(t, ti.IsAvailable())

	ti, closing = newShutdownTestInvoker(t, "closing.Fails", map[string]func(context.Context) error{
		"Call": report(tri.NewError(tri.CodeBizError, errors.New("business failure"))),
	})
	relayTi, relay := newShutdownTestInvoker(t, "healthy.Relay", map[string]func(context.Context) error{
		"Call": func(ctx context.Context) error {
			return closing.Invoke(ctx, newUnaryInvocation("Call")).Error()
		},
	})
	res := relay.Invoke(context.Background(), newUnaryInvocation("Call"))
	assert.Equal(t, tri.CodeBizError, tri.CodeOf(res.Error()))
	assert.False(t, ti.IsAvailable())
	assert.True(t, relayTi.IsAvailable())
}

// fixedProtocol refers every URL to invoker.
type fixedProtocol struct {
	base.Protocol
	invoker base.Invoker
}

func (p fixedProtocol) Refer(*common.URL) base.Invoker { return p.invoker }

// waitForPendingDestroy returns once Destroy of ti waits for a call in flight.
func waitForPendingDestroy(t *testing.T, ti *TripleInvoker) {
	t.Helper()
	require.Eventually(t, func() bool {
		if ti.clientGuard.TryRLock() {
			ti.clientGuard.RUnlock()
			return false
		}
		return true
	}, 5*time.Second, time.Millisecond, "Destroy waits for the open call")
}

// TestClosingCallsDoNotWaitForOpenCall holds a call open while its provider
// closes. Calls that finish with the closing flag return meanwhile, both the one
// that removes the invoker from the directory and one that finds its Destroy
// waiting for the open call.
func TestClosingCallsDoNotWaitForOpenCall(t *testing.T) {
	entered := make(chan struct{}, 3)
	release := map[string]func(){}
	methods := map[string]func(context.Context) error{}
	for _, method := range []string{"Open", "First", "Second"} {
		gate := make(chan struct{})
		release[method] = sync.OnceFunc(func() { close(gate) })
		methods[method] = func(ctx context.Context) error {
			entered <- struct{}{}
			<-gate
			tri.AppendToOutgoingContext(ctx, constant.GracefulShutdownClosingKey, "true")
			return nil
		}
	}
	ti, invoker := newShutdownTestInvoker(t, "closing.Drain", methods)
	extension.SetProtocol(protocolwrapper.FILTER, func() base.Protocol { return fixedProtocol{invoker: invoker} })
	t.Cleanup(func() { extension.SetProtocol(protocolwrapper.FILTER, protocolwrapper.GetProtocol) })
	registryURL := common.NewURLWithOptions(common.WithProtocol("mock"))
	registryURL.SubURL = ti.GetURL().Clone()
	mockRegistry, err := registry.NewMockRegistry(registryURL)
	require.NoError(t, err)
	dir, err := directory.NewRegistryDirectory(registryURL, mockRegistry)
	require.NoError(t, err)
	t.Cleanup(func() {
		for _, open := range release {
			open()
		}
		dir.Destroy()
	})
	dir.(*directory.RegistryDirectory).Notify(&registry.ServiceEvent{Action: remoting.EventTypeAdd, Service: ti.GetURL().Clone()})

	done := map[string]chan result.Result{}
	for method := range methods {
		results := make(chan result.Result, 1)
		done[method] = results
		go func() { results <- invoker.Invoke(context.Background(), newUnaryInvocation(method)) }()
	}
	for range methods {
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			require.Fail(t, "a call did not reach the provider")
		}
	}
	finish := func(method string) {
		select {
		case res := <-done[method]:
			require.NoError(t, res.Error())
		case <-time.After(5 * time.Second):
			require.Fail(t, method+" waits for the open call")
		}
	}

	release["First"]()
	finish("First")
	waitForPendingDestroy(t, ti)
	release["Second"]()
	finish("Second")

	release["Open"]()
	finish("Open")
}

// TestExpiredClosingMarkDoesNotWaitForOpenCall lets a closing mark expire while
// Destroy waits for an open call. The next call through the filter, here to
// another provider, sweeps the mark: it returns before the open call does, and
// leaves the destroyed invoker unavailable.
func TestExpiredClosingMarkDoesNotWaitForOpenCall(t *testing.T) {
	const expire = time.Millisecond
	shutdownFilter, ok := extension.GetFilter(constant.GracefulShutdownConsumerFilterKey)
	require.True(t, ok)
	setConfig := func(conf *global.ShutdownConfig) {
		shutdownFilter.(interface{ Set(string, any) }).Set(constant.GracefulShutdownFilterShutdownConfig, conf)
	}
	setConfig(&global.ShutdownConfig{ClosingInvokerExpireTime: expire.String()})
	t.Cleanup(func() { setConfig(nil) })

	entered, gate := make(chan struct{}, 1), make(chan struct{})
	ti, closing := newShutdownTestInvoker(t, "closing.Expires", map[string]func(context.Context) error{
		"Open": func(context.Context) error {
			entered <- struct{}{}
			<-gate
			return nil
		},
		"Flagged": func(ctx context.Context) error {
			tri.AppendToOutgoingContext(ctx, constant.GracefulShutdownClosingKey, "true")
			return nil
		},
	})
	release := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	_, other := newShutdownTestInvoker(t, "healthy.Other", map[string]func(context.Context) error{
		"Call": func(context.Context) error { return nil },
	})
	call := func(invoker base.Invoker, method string) <-chan result.Result {
		done := make(chan result.Result, 1)
		go func() { done <- invoker.Invoke(context.Background(), newUnaryInvocation(method)) }()
		return done
	}

	open := call(closing, "Open")
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		require.Fail(t, "the open call did not reach the provider")
	}
	require.NoError(t, closing.Invoke(context.Background(), newUnaryInvocation("Flagged")).Error())
	go ti.Destroy()
	waitForPendingDestroy(t, ti)
	time.Sleep(2 * expire) // the mark has expired

	select {
	case res := <-call(other, "Call"):
		require.NoError(t, res.Error())
	case <-time.After(5 * time.Second):
		require.Fail(t, "a call to another provider waits for the open call")
	}
	assert.False(t, ti.BaseInvoker.IsAvailable())

	release()
	require.NoError(t, (<-open).Error())
}

// TestDubbo3OutgoingMetadataDropsAdaptiveRemaining checks the request metadata of
// the legacy Triple invoker.
func TestDubbo3OutgoingMetadataDropsAdaptiveRemaining(t *testing.T) {
	md := dubbo3OutgoingMetadata(map[string]any{
		"Adaptive-Service.Remaining": []string{"0"},
		"x-request":                  "kept",
		"x-list":                     []string{"a", "b"},
	})
	assert.Equal(t, []string{"kept"}, md.Get("x-request"))
	assert.Equal(t, []string{"a", "b"}, md.Get("x-list"))
	assert.Empty(t, md.Get(constant.AdaptiveServiceRemainingKey))
}

var _ base.Invoker = (*TripleInvoker)(nil)
