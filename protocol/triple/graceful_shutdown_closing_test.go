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
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

import (
	"github.com/quic-go/quic-go/http3"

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
	gracefulshutdown "dubbo.apache.org/dubbo-go/v3/graceful_shutdown"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
	"dubbo.apache.org/dubbo-go/v3/protocol/protocolwrapper"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
	tri "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol"
	"dubbo.apache.org/dubbo-go/v3/registry"
	"dubbo.apache.org/dubbo-go/v3/registry/directory"
	"dubbo.apache.org/dubbo-go/v3/remoting"
)

var closingTestGroupSeq atomic.Int64

type tripleTestClosingRemover struct {
	removed []string
}

func (r *tripleTestClosingRemover) RemoveClosingInstance(instanceKey string) bool {
	r.removed = append(r.removed, instanceKey)
	return true
}

func closingOutcomeMethod(outcome string) string {
	switch outcome {
	case "success":
		return "ClosingSuccess"
	case "biz-error":
		return "ClosingBizError"
	case "reject":
		return "ClosingReject"
	default:
		panic("unknown outcome " + outcome)
	}
}

func newClosingTestServer() (*http.ServeMux, map[string]*atomic.Int32, []tri.ClientOption) {
	codec := attachmentJSONCodec{}
	clientOpts, handlerOpts := tri.ConfiguredSerializationOptions(
		codec,
		map[string]tri.Codec{codec.Name(): codec},
		map[string]tri.Codec{},
		true,
		true,
	)
	mux := http.NewServeMux()
	requests := make(map[string]*atomic.Int32)
	for _, isIDL := range []bool{true, false} {
		servicePath := "/test.ServiceIDL"
		if !isIDL {
			servicePath = "/test.ServiceNonIDL"
		}
		for _, outcome := range []string{"success", "biz-error", "reject"} {
			procedure := servicePath + "/" + closingOutcomeMethod(outcome)
			counter := &atomic.Int32{}
			requests[procedure] = counter
			if isIDL {
				mux.Handle(procedure, tri.NewUnaryHandler(
					procedure,
					func() any { return new(emptypb.Empty) },
					func(ctx context.Context, req *tri.Request) (*tri.Response, error) {
						counter.Add(1)
						tri.AppendToOutgoingContext(ctx, constant.GracefulShutdownClosingKey, "true")
						switch outcome {
						case "success":
							return tri.NewResponse(new(emptypb.Empty)), nil
						case "biz-error":
							return nil, tri.NewError(tri.CodeBizError, errors.New("business failure"))
						default:
							return nil, tri.NewError(tri.CodeUnavailable, errors.New("provider is closing"))
						}
					},
				))
				continue
			}
			mux.Handle(procedure, tri.NewUnaryHandler(
				procedure,
				func() any { return []any{new(string)} },
				func(ctx context.Context, req *tri.Request) (*tri.Response, error) {
					counter.Add(1)
					tri.AppendToOutgoingContext(ctx, constant.GracefulShutdownClosingKey, "true")
					switch outcome {
					case "success":
						return tri.NewResponse([]any{"hello " + *req.Any().([]any)[0].(*string)}), nil
					case "biz-error":
						return nil, tri.NewError(tri.CodeBizError, errors.New("business failure"))
					default:
						return nil, tri.NewError(tri.CodeUnavailable, errors.New("provider is closing"))
					}
				},
				handlerOpts...,
			))
		}
	}
	return mux, requests, clientOpts
}

func newNonIDLUnaryInvocation(method string) *invocation.RPCInvocation {
	var reply string
	inv := invocation.NewRPCInvocationWithOptions(
		invocation.WithMethodName(method),
		invocation.WithParameterRawValues([]any{"world", &reply}),
	)
	inv.SetAttribute(constant.CallTypeKey, constant.CallUnary)
	return inv
}

func newClosingTestTLSConfig(t *testing.T) *tls.Config {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &priv.PublicKey, priv)
	require.NoError(t, err)
	return &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: priv}},
	}
}

func newH2TLSClient(t *testing.T) *http.Client {
	t.Helper()
	client := &http.Client{Transport: &http2.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec
	}}
	t.Cleanup(client.CloseIdleConnections)
	return client
}

func startClosingTestH3Server(t *testing.T, handler http.Handler) (string, *http.Client) {
	t.Helper()
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0})
	require.NoError(t, err)
	server := &http3.Server{
		Handler:   handler,
		TLSConfig: http3.ConfigureTLSConfig(newClosingTestTLSConfig(t)),
		Logger:    slog.Default(),
	}
	go func() {
		_ = server.Serve(conn)
	}()
	t.Cleanup(func() {
		_ = server.Close()
		_ = conn.Close()
	})
	transport := &http3.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec
	}
	t.Cleanup(func() { _ = transport.Close() })
	return "https://" + conn.LocalAddr().String(), &http.Client{Transport: transport}
}

func TestTripleUnaryClosingTrailerMarksConsumerInvoker(t *testing.T) {
	mux, requests, nonIDLClientOpts := newClosingTestServer()
	h2cServer := httptest.NewServer(h2c.NewHandler(mux, &http2.Server{}))
	t.Cleanup(h2cServer.Close)
	http1Server := httptest.NewServer(mux)
	t.Cleanup(http1Server.Close)
	tlsServer := httptest.NewUnstartedServer(mux)
	tlsServer.EnableHTTP2 = true
	tlsServer.StartTLS()
	t.Cleanup(tlsServer.Close)
	h3URL, h3Client := startClosingTestH3Server(t, mux)

	type transport struct {
		name       string
		baseURL    string
		httpClient *http.Client
		triple     bool
	}
	transports := []transport{
		{name: "grpc", baseURL: h2cServer.URL, httpClient: newH2CClient(t)},
		{name: "triple-h2c", baseURL: h2cServer.URL, httpClient: newH2CClient(t), triple: true},
		{name: "triple-http1", baseURL: http1Server.URL, httpClient: http1Server.Client(), triple: true},
		{name: "grpc-tls", baseURL: tlsServer.URL, httpClient: newH2TLSClient(t)},
		{name: "triple-tls", baseURL: tlsServer.URL, httpClient: newH2TLSClient(t), triple: true},
		{name: "triple-h3", baseURL: h3URL, httpClient: h3Client, triple: true},
	}

	consumerFilter, ok := extension.GetFilter(constant.GracefulShutdownConsumerFilterKey)
	require.True(t, ok)
	for _, tr := range transports {
		for _, isIDL := range []bool{true, false} {
			servicePath := "/test.ServiceIDL"
			mode := "idl"
			if !isIDL {
				servicePath = "/test.ServiceNonIDL"
				mode = "non-idl"
			}
			for _, outcome := range []string{"success", "biz-error", "reject"} {
				t.Run(tr.name+"/"+mode+"/"+outcome, func(t *testing.T) {
					method := closingOutcomeMethod(outcome)
					procedure := servicePath + "/" + method
					host := strings.TrimPrefix(strings.TrimPrefix(tr.baseURL, "http://"), "https://")
					group := fmt.Sprintf("closing-%s-%s-%s-%d", tr.name, mode, outcome, closingTestGroupSeq.Add(1))
					u, err := common.NewURL(fmt.Sprintf(
						"tri://%s%s?interface=test.Service&group=%s&version=1.0.0",
						host, servicePath, url.QueryEscape(group),
					))
					require.NoError(t, err)
					var clientOpts []tri.ClientOption
					if tr.triple {
						clientOpts = append(clientOpts, tri.WithTriple())
					}
					if !isIDL {
						clientOpts = append(clientOpts, nonIDLClientOpts...)
					}
					ti := newTestTripleInvoker(u, &clientManager{
						isIDL:     isIDL,
						triClient: tri.NewClient(tr.httpClient, tr.baseURL+servicePath, clientOpts...),
					})
					remover := &tripleTestClosingRemover{}
					gracefulshutdown.DefaultClosingDirectoryRegistry().Register(u.ServiceKey(), remover)
					t.Cleanup(func() {
						gracefulshutdown.DefaultClosingDirectoryRegistry().Unregister(u.ServiceKey(), remover)
					})

					inv := newUnaryInvocation(method)
					if !isIDL {
						inv = newNonIDLUnaryInvocation(method)
					}
					before := requests[procedure].Load()
					res := consumerFilter.Invoke(context.Background(), ti, inv)
					consumerFilter.OnResponse(context.Background(), res, ti, inv)
					switch outcome {
					case "success":
						require.NoError(t, res.Error())
					case "biz-error":
						require.Error(t, res.Error())
						assert.Equal(t, tri.CodeBizError, tri.CodeOf(res.Error()))
					case "reject":
						require.Error(t, res.Error())
						assert.Equal(t, tri.CodeUnavailable, tri.CodeOf(res.Error()))
					}
					assert.Equal(t, before+1, requests[procedure].Load())
					assert.False(t, ti.IsAvailable())
					assert.Contains(t, remover.removed, u.GetCacheInvokerMapKey())

					next := consumerFilter.Invoke(context.Background(), ti, inv)
					require.Error(t, next.Error())
					assert.Equal(t, "provider is closing", next.Error().Error())
					assert.Equal(t, before+1, requests[procedure].Load(), "closing invoker is not called again")
				})
			}
		}
	}
}

func attachmentHasClosing(attachments map[string]any) bool {
	for key := range attachments {
		if strings.EqualFold(key, constant.GracefulShutdownClosingKey) {
			return true
		}
	}
	return false
}

func headerHasClosing(header http.Header) bool {
	for key := range header {
		if strings.EqualFold(key, constant.GracefulShutdownClosingKey) {
			return true
		}
	}
	return false
}

func TestTripleInvokerIgnoresEchoedClosing(t *testing.T) {
	ti := newEchoReportInvoker(t)
	sources := map[string]func(*invocation.RPCInvocation) context.Context{
		"invocation attachments": func(inv *invocation.RPCInvocation) context.Context {
			inv.SetAttachment("Closing", "true")
			inv.SetAttachment(constant.GracefulShutdownClosingKey, "true")
			return context.Background()
		},
		"outgoing context": func(*invocation.RPCInvocation) context.Context {
			return tri.AppendToOutgoingContext(context.Background(), "Closing", "true")
		},
	}
	for name, setup := range sources {
		t.Run(name, func(t *testing.T) {
			inv := newUnaryInvocation("Echo")
			inv.SetAttachment("x-request", "kept")
			res := ti.Invoke(setup(inv), inv)
			require.NoError(t, res.Error())
			assert.Equal(t, []string{"kept"}, res.Attachment("x-request", nil), "other request attachments are still sent")
			assert.False(t, attachmentHasClosing(res.Attachments()), "closing must not be sent to or echoed by a healthy provider")
		})
	}
}

func TestTripleInvokerForwardedErrorDropsClosing(t *testing.T) {
	cMux := http.NewServeMux()
	cMux.Handle("/c.Service/ReportFail", tri.NewUnaryHandler(
		"/c.Service/ReportFail",
		func() any { return new(emptypb.Empty) },
		func(ctx context.Context, req *tri.Request) (*tri.Response, error) {
			tri.AppendToOutgoingContext(ctx, constant.GracefulShutdownClosingKey, "true")
			return nil, tri.NewError(tri.CodeBizError, errors.New("business failure"))
		},
	))
	cServer := httptest.NewServer(h2c.NewHandler(cMux, &http2.Server{}))
	t.Cleanup(cServer.Close)
	tiC := newTestTripleInvoker(common.NewURLWithOptions(), &clientManager{
		isIDL:     true,
		triClient: tri.NewClient(newH2CClient(t), cServer.URL+"/c.Service"),
	})

	var seenByB map[string]any
	bServer := httptest.NewServer(h2c.NewHandler(tri.NewUnaryHandler(
		"/b.Service/Relay",
		func() any { return new(emptypb.Empty) },
		func(ctx context.Context, req *tri.Request) (*tri.Response, error) {
			res := tiC.Invoke(ctx, newUnaryInvocation("ReportFail"))
			seenByB = res.Attachments()
			var errC *tri.Error
			if errors.As(res.Error(), &errC) {
				assert.False(t, headerHasClosing(errC.Meta()), "B's view of C's error drops C's closing meta")
			}
			return nil, res.Error()
		},
	), &http2.Server{}))
	t.Cleanup(bServer.Close)
	bURL, err := common.NewURL(fmt.Sprintf(
		"tri://%s/b.Service?interface=b.Service&group=closing-relay-%d&version=1.0.0",
		strings.TrimPrefix(bServer.URL, "http://"), closingTestGroupSeq.Add(1),
	))
	require.NoError(t, err)
	tiB := newTestTripleInvoker(bURL, &clientManager{
		isIDL:     true,
		triClient: tri.NewClient(newH2CClient(t), bServer.URL+"/b.Service"),
	})
	consumerFilter, ok := extension.GetFilter(constant.GracefulShutdownConsumerFilterKey)
	require.True(t, ok)

	inv := newUnaryInvocation("Relay")
	res := consumerFilter.Invoke(context.Background(), tiB, inv)
	consumerFilter.OnResponse(context.Background(), res, tiB, inv)
	require.Error(t, res.Error())
	assert.Equal(t, tri.CodeBizError, tri.CodeOf(res.Error()))
	assert.Equal(t, []string{"true"}, seenByB[constant.GracefulShutdownClosingKey], "B still sees C's closing flag")
	assert.False(t, attachmentHasClosing(res.Attachments()), "A must not see C's closing flag as B's")
	assert.True(t, tiB.IsAvailable(), "healthy relay B is not marked closing")
	var triErr *tri.Error
	require.ErrorAs(t, res.Error(), &triErr)
	assert.False(t, headerHasClosing(triErr.Meta()), "B's error must not carry C's closing meta")
}

func TestTripleInvokerNestedCallDropsInheritedClosing(t *testing.T) {
	ti := newEchoReportInvoker(t)
	var bReceivedClosing bool
	var seenByB map[string]any
	bServer := httptest.NewServer(h2c.NewHandler(tri.NewUnaryHandler(
		"/b.Service/Relay",
		func() any { return new(emptypb.Empty) },
		func(ctx context.Context, req *tri.Request) (*tri.Response, error) {
			bReceivedClosing = headerHasClosing(req.Header())
			inv := newUnaryInvocation("Echo")
			inv.SetAttachment("x-request", "kept")
			for key, vals := range req.Header() {
				if strings.EqualFold(key, constant.GracefulShutdownClosingKey) {
					inv.SetAttachment(key, vals)
				}
			}
			res := ti.Invoke(ctx, inv)
			seenByB = res.Attachments()
			if err := res.Error(); err != nil {
				return nil, err
			}
			return tri.NewResponse(new(emptypb.Empty)), nil
		},
	), &http2.Server{}))
	t.Cleanup(bServer.Close)

	client := tri.NewClient(newH2CClient(t), bServer.URL+"/b.Service", tri.WithTriple())
	ctx := tri.AppendToOutgoingContext(context.Background(), "Closing", "true")
	require.NoError(t, client.CallUnary(ctx, tri.NewRequest(&emptypb.Empty{}), "Relay", tri.NewResponse(new(emptypb.Empty))))

	assert.True(t, bReceivedClosing)
	assert.Equal(t, []string{"kept"}, seenByB["x-request"])
	assert.False(t, attachmentHasClosing(seenByB), "nested call must not send inherited closing back to the provider")
}

func TestDubbo3OutgoingMetadataDropsClosing(t *testing.T) {
	md := dubbo3OutgoingMetadata(map[string]any{
		"Closing":                           []string{"true"},
		constant.GracefulShutdownClosingKey: "true",
		"x-request":                         "kept",
	})
	assert.Len(t, md, 1)
	assert.Equal(t, []string{"kept"}, md.Get("x-request"))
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
	u, err := common.NewURL("tri://"+server.Listener.Addr().String()+"/"+service,
		common.WithInterface(service),
		common.WithParamsValue(constant.TimestampKey, time.Now().Format(time.RFC3339Nano)),
		common.WithParamsValue(constant.ReferenceFilterKey, constant.GracefulShutdownConsumerFilterKey))
	require.NoError(t, err)
	ti := newTestTripleInvoker(u, &clientManager{
		isIDL:        true,
		triClient:    tri.NewClient(newH2CClient(t), server.URL+"/"+service),
		releaseCodec: func() error { return nil },
	})
	return ti, protocolwrapper.BuildInvokerChain(ti, constant.ReferenceFilterKey)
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
	destroyed := make(chan struct{})
	go func() {
		ti.Destroy()
		close(destroyed)
	}()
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
	<-destroyed
}
