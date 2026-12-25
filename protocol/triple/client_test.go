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
	"io"
	"net"
	"net/http"
	"net/http/httptest"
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
	"dubbo.apache.org/dubbo-go/v3/global"
	tri "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol"
	"dubbo.apache.org/dubbo-go/v3/serialization"
	dubbotls "dubbo.apache.org/dubbo-go/v3/tls"
)

func TestClientManager_HTTP2AndHTTP3(t *testing.T) {
	// Test client configuration for simultaneous HTTP/2 and HTTP/3 startup
	url := &common.URL{
		Location: "localhost:20000",
		Path:     "com.example.TestService",
		Methods:  []string{"testMethod"},
	}

	// Configure TLS
	tlsConfig := &global.TLSConfig{
		CACertFile:  "testdata/ca.crt",
		TLSCertFile: "testdata/server.crt",
		TLSKeyFile:  "testdata/server.key",
	}
	url.SetAttribute(constant.TLSConfigKey, tlsConfig)

	// Configure Triple, enable HTTP/3 (now means starting both HTTP/2 and HTTP/3 simultaneously)
	tripleConfig := &global.TripleConfig{
		Http3: &global.Http3Config{
			Enable: true, // Enable HTTP/3 (now means starting both HTTP/2 and HTTP/3 simultaneously)
		},
	}
	url.SetAttribute(constant.TripleConfigKey, tripleConfig)

	// Create client manager
	clientManager, err := newClientManager(url)

	// Since we don't have real certificate files, this should fail
	// But we mainly test the configuration parsing logic
	if err != nil {
		// Expected error due to missing certificate files
		t.Logf("Expected error due to missing certificate files: %v", err)
		return
	}

	// If successfully created, verify the client manager
	assert.NotNil(t, clientManager)
	assert.True(t, clientManager.isIDL)
	assert.NotNil(t, clientManager.triClient)
}

func TestDualTransport(t *testing.T) {
	// Test dualTransport creation
	keepAliveInterval := 30 * time.Second
	keepAliveTimeout := 5 * time.Second

	// Test newDualTransport function
	transport, err := newDualTransport(nil, nil, keepAliveInterval, keepAliveTimeout, 64<<10)
	require.NoError(t, err)
	assert.NotNil(t, transport)

	// Verify that transport implements http.RoundTripper interface
	_, ok := transport.(interface {
		RoundTrip(*http.Request) (*http.Response, error)
	})
	assert.True(t, ok, "transport should implement http.RoundTripper")
}

func TestClientManager_Close(t *testing.T) {
	cm := &clientManager{
		isIDL:     true,
		triClient: tri.NewClient(&http.Client{}, "http://localhost:8080/test"),
	}

	err := cm.close()
	require.NoError(t, err)
}

func TestClientManager_CloseJoinsCodecAndTransportErrors(t *testing.T) {
	codecErr := errors.New("codec close failed")
	transportErr := errors.New("transport close failed")
	var transportClosed bool
	cm := &clientManager{
		releaseCodec: func() error { return codecErr },
		closeTransport: func() error {
			transportClosed = true
			return transportErr
		},
	}

	err := cm.close()
	assert.True(t, transportClosed)
	require.ErrorIs(t, err, codecErr)
	require.ErrorIs(t, err, transportErr)
}

func TestBuildClientTransport_CloseHTTP1(t *testing.T) {
	closed := make(chan struct{}, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			select {
			case closed <- struct{}{}:
			default:
			}
		}
	}
	server.Start()
	defer server.Close()

	transport, closeTransport, opts, err := buildClientTransport(constant.CallHTTP, 1, nil, nil, 30*time.Second, 5*time.Second, 64<<10)
	require.NoError(t, err)
	require.NotNil(t, closeTransport)
	require.Len(t, opts, 1)

	req, err := http.NewRequest(http.MethodGet, server.URL, nil)
	require.NoError(t, err)
	resp, err := transport.RoundTrip(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	select {
	case <-closed:
		t.Fatal("connection closed before closeTransport")
	case <-time.After(50 * time.Millisecond):
	}

	require.NoError(t, closeTransport())

	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for HTTP/1.1 connection to close")
	}
}

type closeNotifyConn struct {
	net.Conn
	onClose func()
}

func (c *closeNotifyConn) Close() error {
	if c.onClose != nil {
		c.onClose()
	}
	return c.Conn.Close()
}

func TestBuildClientTransport_CloseHTTP2(t *testing.T) {
	closed := make(chan struct{}, 1)
	streamStarted := make(chan struct{})
	releaseStream := make(chan struct{})

	server := httptest.NewServer(h2c.NewHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/stream" {
			close(streamStarted)
			<-releaseStream
		}
		w.WriteHeader(http.StatusOK)
	}), &http2.Server{}))
	defer server.Close()

	transport, closeTransport, _, err := buildClientTransport(constant.CallHTTP2, 1, nil, nil, 30*time.Second, 5*time.Second, 128<<10)
	require.NoError(t, err)
	require.NotNil(t, closeTransport)

	pool, ok := transport.(*connectionPool)
	require.True(t, ok)
	require.Len(t, pool.transports, 1)
	h2Transport := pool.transports[0]
	assert.Equal(t, uint32(128<<10), h2Transport.MaxReadFrameSize)
	assert.Equal(t, clientIdleConnTimeout, h2Transport.IdleConnTimeout)
	h2Transport.IdleConnTimeout = 50 * time.Millisecond
	origDial := h2Transport.DialTLSContext
	h2Transport.DialTLSContext = func(ctx context.Context, network, addr string, cfg *tls.Config) (net.Conn, error) {
		conn, dialErr := origDial(ctx, network, addr, cfg)
		if dialErr != nil {
			return nil, dialErr
		}
		return &closeNotifyConn{
			Conn: conn,
			onClose: func() {
				select {
				case closed <- struct{}{}:
				default:
				}
			},
		}, nil
	}

	reqDone := make(chan error, 1)
	go func() {
		req, reqErr := http.NewRequest(http.MethodGet, server.URL+"/stream", nil)
		if reqErr != nil {
			reqDone <- reqErr
			return
		}
		resp, reqErr := h2Transport.RoundTrip(req)
		if reqErr != nil {
			reqDone <- reqErr
			return
		}
		reqDone <- resp.Body.Close()
	}()

	<-streamStarted
	require.NoError(t, closeTransport())
	select {
	case <-closed:
		t.Fatal("connection closed while stream was still active")
	case <-time.After(80 * time.Millisecond):
	}

	close(releaseStream)
	require.NoError(t, <-reqDone)

	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for idle HTTP/2 connection to close after stream finished")
	}
}

func TestBuildClientTransport_CloseHTTP3(t *testing.T) {
	certFile, serverTLS := generateLoopbackTLSConfig(t)
	h3ServerTLS := serverTLS.Clone()
	h3ServerTLS.NextProtos = []string{http3.NextProtoH3}

	udpConn, err := net.ListenPacket("udp", "127.0.0.1:0")
	require.NoError(t, err)
	defer udpConn.Close()

	h3Server := &http3.Server{
		TLSConfig: h3ServerTLS,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}),
	}
	go func() {
		_ = h3Server.Serve(udpConn)
	}()
	defer h3Server.Close()

	clientTLS, err := dubbotls.GetClientTlSConfig(&global.TLSConfig{CACertFile: certFile})
	require.NoError(t, err)

	transport, closeTransport, _, err := buildClientTransport(constant.CallHTTP3, 1, clientTLS, nil, 30*time.Second, 5*time.Second, 64<<10)
	require.NoError(t, err)
	require.NotNil(t, closeTransport)

	req, err := http.NewRequest(http.MethodGet, "https://"+udpConn.LocalAddr().String()+"/", nil)
	require.NoError(t, err)
	resp, err := transport.RoundTrip(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	require.NoError(t, closeTransport())
	require.NoError(t, closeTransport())

	_, err = transport.RoundTrip(req)
	require.ErrorIs(t, err, http3.ErrTransportClosed)
}

func TestNewClientManager_CloseHTTP2AndHTTP3(t *testing.T) {
	certFile, _ := generateLoopbackTLSConfig(t)
	url := common.NewURLWithOptions(
		common.WithLocation("127.0.0.1:20000"),
		common.WithPath("com.example.TestService"),
		common.WithMethods([]string{"TestMethod"}),
	)
	url.SetAttribute(constant.TLSConfigKey, &global.TLSConfig{CACertFile: certFile})
	url.SetAttribute(constant.TripleConfigKey, &global.TripleConfig{
		Http3: &global.Http3Config{Enable: true},
	})

	cm, err := newClientManager(url)
	require.NoError(t, err)
	require.NotNil(t, cm.closeTransport)

	require.NoError(t, cm.close())
}

func TestClientManagerCallUnaryCopiesResponseMetadata(t *testing.T) {
	const (
		responseHeaderKey  = "x-test-response-header"
		responseHeaderVal  = "response-header-value"
		responseTrailerKey = "x-test-response-trailer"
		responseTrailerVal = "response-trailer-value"
	)

	handler := tri.NewUnaryHandler(
		"/test.Service/Check",
		func() any {
			return new(emptypb.Empty)
		},
		func(ctx context.Context, req *tri.Request) (*tri.Response, error) {
			resp := tri.NewResponse(new(emptypb.Empty))
			resp.Header().Set(responseHeaderKey, responseHeaderVal)
			resp.Trailer().Set(responseTrailerKey, responseTrailerVal)
			return resp, nil
		},
	)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	cm := &clientManager{
		isIDL:     true,
		triClient: tri.NewClient(server.Client(), server.URL+"/test.Service", tri.WithTriple()),
	}

	var resp emptypb.Empty
	var responseHeader http.Header
	var responseTrailer http.Header
	err := cm.callUnary(
		context.Background(),
		"Check",
		&emptypb.Empty{},
		&resp,
		&responseHeader,
		&responseTrailer,
	)
	require.NoError(t, err)
	require.Equal(t, responseHeaderVal, responseHeader.Get(responseHeaderKey))
	require.Equal(t, responseTrailerVal, responseTrailer.Get(responseTrailerKey))
}

func TestClientManagerCallUnaryCopiesErrorResponseMetadata(t *testing.T) {
	const (
		responseHeaderKey  = "x-test-error-header"
		responseHeaderVal  = "error-header-value"
		responseTrailerKey = "x-test-error-trailer"
		responseTrailerVal = "error-trailer-value"
	)

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/grpc")
		w.Header().Set(responseHeaderKey, responseHeaderVal)
		w.Header().Set("Trailer", "Grpc-Status, Grpc-Message, "+responseTrailerKey)
		w.WriteHeader(http.StatusOK)
		w.Header().Set("Grpc-Status", "3")
		w.Header().Set("Grpc-Message", "invalid%20test%20request")
		w.Header().Set(responseTrailerKey, responseTrailerVal)
	})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	cm := &clientManager{
		isIDL:     true,
		triClient: tri.NewClient(server.Client(), server.URL+"/test.Service"),
	}

	var resp emptypb.Empty
	var responseHeader http.Header
	var responseTrailer http.Header
	err := cm.callUnary(
		context.Background(),
		"Check",
		&emptypb.Empty{},
		&resp,
		&responseHeader,
		&responseTrailer,
	)
	require.Error(t, err)
	require.Equal(t, tri.CodeInvalidArgument, tri.CodeOf(err))
	require.Equal(t, responseHeaderVal, responseHeader.Get(responseHeaderKey))
	require.Equal(t, responseTrailerVal, responseTrailer.Get(responseTrailerKey))
}

// TestClientManager_CallMethods_MissingClient removed - no longer applicable
// in the service-level client architecture where all methods share a single triClient.

func Test_resolveClientKeepAliveOptions(t *testing.T) {
	defaultInterval, _ := time.ParseDuration(constant.DefaultKeepAliveInterval)
	defaultTimeout, _ := time.ParseDuration(constant.DefaultKeepAliveTimeout)

	tests := []struct {
		desc           string
		url            *common.URL
		tripleConf     *global.TripleConfig
		expectOptsLen  int
		expectInterval time.Duration
		expectTimeout  time.Duration
		expectErr      bool
	}{
		{
			desc:           "nil triple config",
			url:            common.NewURLWithOptions(),
			tripleConf:     nil,
			expectOptsLen:  2, // readMaxBytes, sendMaxBytes
			expectInterval: defaultInterval,
			expectTimeout:  defaultTimeout,
			expectErr:      false,
		},
		{
			desc: "url with max msg size",
			url: common.NewURLWithOptions(
				common.WithParamsValue(constant.MaxCallRecvMsgSize, "10MB"),
				common.WithParamsValue(constant.MaxCallSendMsgSize, "10MB"),
			),
			tripleConf:     nil,
			expectOptsLen:  2,
			expectInterval: defaultInterval,
			expectTimeout:  defaultTimeout,
			expectErr:      false,
		},
		{
			desc: "url with keepalive params",
			url: common.NewURLWithOptions(
				common.WithParamsValue(constant.KeepAliveInterval, "60s"),
				common.WithParamsValue(constant.KeepAliveTimeout, "20s"),
			),
			tripleConf:     nil,
			expectOptsLen:  2,
			expectInterval: 60 * time.Second,
			expectTimeout:  20 * time.Second,
			expectErr:      false,
		},
		{
			desc: "triple config with keepalive",
			url:  common.NewURLWithOptions(),
			tripleConf: &global.TripleConfig{
				KeepAliveInterval: "45s",
				KeepAliveTimeout:  "15s",
			},
			expectOptsLen:  2,
			expectInterval: 45 * time.Second,
			expectTimeout:  15 * time.Second,
			expectErr:      false,
		},
		{
			desc: "triple config with invalid interval",
			url:  common.NewURLWithOptions(),
			tripleConf: &global.TripleConfig{
				KeepAliveInterval: "invalid",
			},
			expectErr: true,
		},
		{
			desc: "triple config with invalid timeout",
			url:  common.NewURLWithOptions(),
			tripleConf: &global.TripleConfig{
				KeepAliveTimeout: "invalid",
			},
			expectErr: true,
		},
		{
			desc:           "empty triple config",
			url:            common.NewURLWithOptions(),
			tripleConf:     &global.TripleConfig{},
			expectOptsLen:  2,
			expectInterval: defaultInterval,
			expectTimeout:  defaultTimeout,
			expectErr:      false,
		},
	}

	for _, test := range tests {
		t.Run(test.desc, func(t *testing.T) {
			opts, interval, timeout, err := resolveClientKeepAliveOptions(test.url, test.tripleConf)
			if test.expectErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.Len(t, opts, test.expectOptsLen)
				assert.Equal(t, test.expectInterval, interval)
				assert.Equal(t, test.expectTimeout, timeout)
			}
		})
	}
}

func Test_newClientManager_Serialization(t *testing.T) {
	tests := []struct {
		desc          string
		serialization string
		expectIDL     bool
		expectError   bool
	}{
		{
			desc:          "protobuf serialization",
			serialization: constant.ProtobufSerialization,
			expectIDL:     true,
			expectError:   false,
		},
		{
			desc:          "json serialization",
			serialization: constant.JSONSerialization,
			expectIDL:     true,
			expectError:   false,
		},
		{
			desc:          "hessian2 serialization",
			serialization: constant.Hessian2Serialization,
			expectIDL:     false,
			expectError:   false,
		},
		{
			desc:          "msgpack serialization",
			serialization: constant.MsgpackSerialization,
			expectIDL:     false,
			expectError:   false,
		},
		{
			desc:          "unsupported serialization",
			serialization: "unsupported",
			expectError:   true,
		},
	}

	for _, test := range tests {
		t.Run(test.desc, func(t *testing.T) {
			url := common.NewURLWithOptions(
				common.WithLocation("localhost:20000"),
				common.WithPath("com.example.TestService"),
				common.WithMethods([]string{"TestMethod"}),
				common.WithParamsValue(constant.SerializationKey, test.serialization),
			)

			if test.expectError {
				cm, err := newClientManager(url)
				require.ErrorContains(t, err, "unsupported serialization")
				assert.Nil(t, cm)
			} else {
				cm, err := newClientManager(url)
				require.NoError(t, err)
				assert.NotNil(t, cm)
				assert.Equal(t, test.expectIDL, cm.isIDL)
			}
		})
	}
}

func Test_newClientManager_NoMethods(t *testing.T) {
	// Test when url has no methods - in service-level client architecture,
	// this is valid as the client is created at service level, not method level
	url := common.NewURLWithOptions(
		common.WithLocation("localhost:20000"),
		common.WithPath("com.example.TestService"),
	)

	cm, err := newClientManager(url)
	require.NoError(t, err, "service-level client should be created even without method list")
	assert.NotNil(t, cm)
	assert.NotNil(t, cm.triClient, "triClient should be created at service level")
}

func Test_newClientManager_WithMethods(t *testing.T) {
	url := common.NewURLWithOptions(
		common.WithLocation("localhost:20000"),
		common.WithPath("com.example.TestService"),
		common.WithMethods([]string{"Method1", "Method2", "Method3"}),
	)

	cm, err := newClientManager(url)
	require.NoError(t, err)
	assert.NotNil(t, cm)
	assert.NotNil(t, cm.triClient, "triClient should be created")
}

func Test_newClientManager_WithGroupAndVersion(t *testing.T) {
	url := common.NewURLWithOptions(
		common.WithLocation("localhost:20000"),
		common.WithPath("com.example.TestService"),
		common.WithMethods([]string{"TestMethod"}),
		common.WithParamsValue(constant.GroupKey, "testGroup"),
		common.WithParamsValue(constant.VersionKey, "1.0.0"),
	)

	cm, err := newClientManager(url)
	require.NoError(t, err)
	assert.NotNil(t, cm)
}

func Test_newClientManager_WithTimeout(t *testing.T) {
	url := common.NewURLWithOptions(
		common.WithLocation("localhost:20000"),
		common.WithPath("com.example.TestService"),
		common.WithMethods([]string{"TestMethod"}),
		common.WithParamsValue(constant.TimeoutKey, "5s"),
	)

	cm, err := newClientManager(url)
	require.NoError(t, err)
	assert.NotNil(t, cm)
}

func Test_newClientManager_InvalidTLSConfig(t *testing.T) {
	url := common.NewURLWithOptions(
		common.WithLocation("localhost:20000"),
		common.WithPath("com.example.TestService"),
		common.WithMethods([]string{"TestMethod"}),
	)
	// Set invalid TLS config type
	url.SetAttribute(constant.TLSConfigKey, "invalid-type")

	cm, err := newClientManager(url)
	require.Error(t, err)
	assert.Nil(t, cm)
	assert.Contains(t, err.Error(), "TLSConfig configuration failed")
}

func Test_newClientManager_HTTP3WithoutTLS(t *testing.T) {
	url := common.NewURLWithOptions(
		common.WithLocation("localhost:20000"),
		common.WithPath("com.example.TestService"),
		common.WithMethods([]string{"TestMethod"}),
	)
	// Enable HTTP/3 without TLS config
	tripleConfig := &global.TripleConfig{
		Http3: &global.Http3Config{
			Enable: true,
		},
	}
	url.SetAttribute(constant.TripleConfigKey, tripleConfig)

	cm, err := newClientManager(url)
	require.Error(t, err)
	assert.Nil(t, cm)
	assert.Contains(t, err.Error(), "must have TLS config")
}

// mockService is a mock service for testing reflection-based client creation
type mockService struct{}

func (m *mockService) Reference() string {
	return "mockService"
}

func (m *mockService) TestMethod1(ctx context.Context, req string) (string, error) {
	return req, nil
}

func (m *mockService) TestMethod2(ctx context.Context, req int) (int, error) {
	return req, nil
}

func Test_newClientManager_WithRpcService(t *testing.T) {
	url := common.NewURLWithOptions(
		common.WithLocation("localhost:20000"),
		common.WithPath("com.example.TestService"),
		// No methods specified, will use reflection
	)
	url.SetAttribute(constant.RpcServiceKey, &mockService{})

	cm, err := newClientManager(url)
	require.NoError(t, err)
	assert.NotNil(t, cm)
	// In service-level client architecture, a single triClient is created
	assert.NotNil(t, cm.triClient, "triClient should be created for non-IDL mode")
}

func TestDualTransport_Structure(t *testing.T) {
	keepAliveInterval := 30 * time.Second
	keepAliveTimeout := 5 * time.Second

	transport, err := newDualTransport(nil, nil, keepAliveInterval, keepAliveTimeout, 128<<10)
	require.NoError(t, err)
	assert.NotNil(t, transport)

	dt, ok := transport.(*dualTransport)
	assert.True(t, ok)
	assert.NotNil(t, dt.http2Transport)
	assert.NotNil(t, dt.http3Transport)
	assert.NotNil(t, dt.altSvcCache)
	raw, ok := dt.rawHTTP2Transport.(*http2.Transport)
	require.True(t, ok)
	assert.Equal(t, uint32(128<<10), raw.MaxReadFrameSize)
	assert.Equal(t, clientIdleConnTimeout, raw.IdleConnTimeout)
}

func TestBuildClientTransport_ThreadsMaxFrameSizeAndIdleTimeout(t *testing.T) {
	const customFrameSize uint32 = 128 << 10

	h2PoolTransport, closeH2, _, err := buildClientTransport(constant.CallHTTP2, 2, nil, nil, 30*time.Second, 5*time.Second, customFrameSize)
	require.NoError(t, err)
	defer func() { _ = closeH2() }()
	pool, ok := h2PoolTransport.(*connectionPool)
	require.True(t, ok)
	require.Len(t, pool.transports, 2)
	for _, tr := range pool.transports {
		assert.Equal(t, customFrameSize, tr.MaxReadFrameSize)
		assert.Equal(t, clientIdleConnTimeout, tr.IdleConnTimeout)
	}

	dualTransportRaw, closeDual, _, err := buildClientTransport(
		constant.CallHTTP2AndHTTP3,
		1,
		&tls.Config{MinVersion: tls.VersionTLS12},
		nil,
		30*time.Second,
		5*time.Second,
		customFrameSize,
	)
	require.NoError(t, err)
	defer func() { _ = closeDual() }()
	dt, ok := dualTransportRaw.(*dualTransport)
	require.True(t, ok)
	rawH2, ok := dt.rawHTTP2Transport.(*http2.Transport)
	require.True(t, ok)
	assert.Equal(t, customFrameSize, rawH2.MaxReadFrameSize)
	assert.Equal(t, clientIdleConnTimeout, rawH2.IdleConnTimeout)
}

func TestClientHTTP2MaxFrameSize(t *testing.T) {
	for _, size := range []int64{-1, 0, 16383, 1 << 24, 1<<32 + 16384} {
		url := &common.URL{Location: "localhost:20000"}
		url.SetAttribute(constant.TripleConfigKey, NewOptions(WithMaxFrameSize(size)).Triple)
		_, err := newClientManager(url)
		require.ErrorContains(t, err, "max-frame-size")
		require.ErrorContains(t, err, "16384 to 16777215")
	}
	for _, tc := range []struct {
		name string
		cfg  *global.TripleConfig
		want uint32
	}{
		{"default", global.DefaultTripleConfig(), 64 << 10},
		{"minimum", NewOptions(WithMaxFrameSize(16384)).Triple, 16384},
		{"maximum", NewOptions(WithMaxFrameSize(16777215)).Triple, 16777215},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ln, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
			require.NoError(t, err)
			defer ln.Close()
			deadline := time.Now().Add(5 * time.Second)
			require.NoError(t, ln.SetDeadline(deadline))
			url := &common.URL{Location: ln.Addr().String(), Path: "com.example.TestService"}
			url.SetAttribute(constant.TripleConfigKey, tc.cfg)
			cm, err := newClientManager(url)
			require.NoError(t, err)
			defer cm.close()

			ctx, cancel := context.WithDeadline(t.Context(), deadline)
			done := make(chan struct{})
			go func() {
				defer close(done)
				_ = cm.triClient.CallUnary(ctx, tri.NewRequest(&emptypb.Empty{}), "Ping", tri.NewResponse(&emptypb.Empty{}))
			}()
			defer func() {
				cancel()
				<-done
			}()

			conn, err := ln.Accept()
			require.NoError(t, err)
			defer conn.Close()
			require.NoError(t, conn.SetDeadline(deadline))
			preface := make([]byte, len(http2.ClientPreface))
			_, err = io.ReadFull(conn, preface)
			require.NoError(t, err)
			require.Equal(t, http2.ClientPreface, string(preface))
			frame, err := http2.NewFramer(conn, conn).ReadFrame()
			require.NoError(t, err)
			settings, ok := frame.(*http2.SettingsFrame)
			require.True(t, ok)
			size, ok := settings.Value(http2.SettingMaxFrameSize)
			require.True(t, ok)
			require.Equal(t, tc.want, size)
		})
	}
}

func TestHTTP2TransportFrameSize(t *testing.T) {
	for name, cfg := range map[string]*tls.Config{"cleartext": nil, "tls": {MinVersion: tls.VersionTLS12}} {
		transport := newHTTP2Transport(cfg, 30*time.Second, 5*time.Second, 128<<10)
		assert.Equal(t, uint32(128<<10), transport.MaxReadFrameSize, name)
		assert.Equal(t, clientIdleConnTimeout, transport.IdleConnTimeout, name)
		assert.Equal(t, cfg == nil, transport.AllowHTTP, name)
	}
}

func TestDualTransport_HTTP3ConfigOverridesKeepAliveDefaults(t *testing.T) {
	transport, err := newDualTransport(nil, &global.Http3Config{
		KeepAlivePeriod:       "45s",
		MaxIdleTimeout:        "6s",
		MaxIncomingStreams:    11,
		MaxIncomingUniStreams: 12,
	}, 30*time.Second, 5*time.Second, 64<<10)
	require.NoError(t, err)

	dt, ok := transport.(*dualTransport)
	require.True(t, ok)

	http3Transport, ok := dt.http3Transport.(*http3.Transport)
	require.True(t, ok)
	require.NotNil(t, http3Transport.QUICConfig)
	assert.Equal(t, 45*time.Second, http3Transport.QUICConfig.KeepAlivePeriod)
	assert.Equal(t, 6*time.Second, http3Transport.QUICConfig.MaxIdleTimeout)
	assert.Equal(t, int64(11), http3Transport.QUICConfig.MaxIncomingStreams)
	assert.Equal(t, int64(12), http3Transport.QUICConfig.MaxIncomingUniStreams)
}

func Test_newClientManager_HTTP2WithTLS(t *testing.T) {
	// This test requires valid TLS config files
	// Skip if files don't exist
	url := common.NewURLWithOptions(
		common.WithLocation("localhost:20000"),
		common.WithPath("com.example.TestService"),
		common.WithMethods([]string{"TestMethod"}),
	)

	// Set a valid TLS config structure but with non-existent files
	// This will test the TLS config parsing path
	tlsConfig := &global.TLSConfig{
		CACertFile:  "non-existent-ca.crt",
		TLSCertFile: "non-existent-server.crt",
		TLSKeyFile:  "non-existent-server.key",
	}
	url.SetAttribute(constant.TLSConfigKey, tlsConfig)

	// Should fail due to missing cert files, but tests the TLS path
	cm, err := newClientManager(url)
	// Either succeeds (if TLS validation is lenient) or fails with TLS error
	if err != nil {
		// Expected - TLS files don't exist
		t.Logf("Expected TLS error: %v", err)
	} else {
		assert.NotNil(t, cm)
	}
}

func Test_newClientManager_URLPrefixHandling(t *testing.T) {
	tests := []struct {
		desc     string
		location string
	}{
		{
			desc:     "location without prefix",
			location: "localhost:20000",
		},
		{
			desc:     "location with http prefix",
			location: "http://localhost:20000",
		},
		{
			desc:     "location with https prefix",
			location: "https://localhost:20000",
		},
	}

	for _, test := range tests {
		t.Run(test.desc, func(t *testing.T) {
			url := common.NewURLWithOptions(
				common.WithLocation(test.location),
				common.WithPath("com.example.TestService"),
				common.WithMethods([]string{"TestMethod"}),
			)

			cm, err := newClientManager(url)
			require.NoError(t, err)
			assert.NotNil(t, cm)
			assert.NotNil(t, cm.triClient, "triClient should be created")
		})
	}
}

func Test_newClientManager_KeepAliveError(t *testing.T) {
	url := common.NewURLWithOptions(
		common.WithLocation("localhost:20000"),
		common.WithPath("com.example.TestService"),
		common.WithMethods([]string{"TestMethod"}),
	)

	// Set triple config with invalid keepalive that will cause error
	tripleConfig := &global.TripleConfig{
		KeepAliveInterval: "invalid-duration",
	}
	url.SetAttribute(constant.TripleConfigKey, tripleConfig)

	cm, err := newClientManager(url)
	require.Error(t, err)
	assert.Nil(t, cm)
}

func Test_newClientManager_DefaultProtocol(t *testing.T) {
	// Test default HTTP/2 protocol selection
	url := common.NewURLWithOptions(
		common.WithLocation("localhost:20000"),
		common.WithPath("com.example.TestService"),
		common.WithMethods([]string{"TestMethod"}),
	)

	cm, err := newClientManager(url)
	require.NoError(t, err)
	assert.NotNil(t, cm)
}

func Test_newClientManager_EmptyTripleConfig(t *testing.T) {
	url := common.NewURLWithOptions(
		common.WithLocation("localhost:20000"),
		common.WithPath("com.example.TestService"),
		common.WithMethods([]string{"TestMethod"}),
	)

	// Set empty triple config (Http3 is nil)
	tripleConfig := &global.TripleConfig{}
	url.SetAttribute(constant.TripleConfigKey, tripleConfig)

	cm, err := newClientManager(url)
	require.NoError(t, err)
	assert.NotNil(t, cm)
}

func Test_newClientManager_Http3Disabled(t *testing.T) {
	url := common.NewURLWithOptions(
		common.WithLocation("localhost:20000"),
		common.WithPath("com.example.TestService"),
		common.WithMethods([]string{"TestMethod"}),
	)

	// Set triple config with Http3 disabled
	tripleConfig := &global.TripleConfig{
		Http3: &global.Http3Config{
			Enable: false,
		},
	}
	url.SetAttribute(constant.TripleConfigKey, tripleConfig)

	cm, err := newClientManager(url)
	require.NoError(t, err)
	assert.NotNil(t, cm)
}

func Test_newClientManager_MultipleMethods(t *testing.T) {
	methods := []string{"Method1", "Method2", "Method3", "Method4", "Method5"}
	url := common.NewURLWithOptions(
		common.WithLocation("localhost:20000"),
		common.WithPath("com.example.TestService"),
		common.WithMethods(methods),
	)

	cm, err := newClientManager(url)
	require.NoError(t, err)
	assert.NotNil(t, cm)
	// In service-level client architecture, a single triClient handles all methods
	assert.NotNil(t, cm.triClient, "triClient should be created to handle all methods")
}

func Test_newClientManager_InterfaceName(t *testing.T) {
	url := common.NewURLWithOptions(
		common.WithLocation("localhost:20000"),
		common.WithPath("com.example.TestService"),
		common.WithInterface("com.example.ITestService"),
		common.WithMethods([]string{"TestMethod"}),
	)

	cm, err := newClientManager(url)
	require.NoError(t, err)
	assert.NotNil(t, cm)
}

func TestCodecClientInitializationRollback(t *testing.T) {
	for _, test := range []struct {
		name     string
		mode     serialization.Mode
		accepted string
		wire     string
	}{
		{"codec-invalid-wire", serialization.WrappedObjectMode, "codec-invalid-wire", "invalid"},
		{"codec-disabled-response", serialization.MessageMode, "", "grpc"},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := &codecEpochProbe{name: test.name}
			wireName := "proto"
			if test.mode == serialization.MessageMode {
				wireName = test.name
			}
			extension.MustRegisterSerialization(serialization.Registration{Protocol: "triple", Name: test.name, Mode: test.mode, WireName: wireName, New: func(serialization.Options) (serialization.Codec, error) { return c, nil }})
			url := common.NewURLWithOptions(common.WithProtocol("tri"), common.WithLocation("127.0.0.1:1"), common.WithParamsValue("serialization", test.name), common.WithParamsValue("accepted-serializations", test.accepted), common.WithAttribute(constant.TripleConfigKey, &global.TripleConfig{WireProtocol: test.wire}))
			if test.mode == serialization.MessageMode {
				_, _, _, err := SerializationOptions(url, "consumer")
				require.ErrorContains(t, err, "disabled")
			} else {
				require.NoError(t, (&TripleProtocol{}).PrepareCodec(url, "consumer"))
				_, err := newClientManager(url)
				require.ErrorContains(t, err, "unsupported triple wire")
				require.NoError(t, (&TripleProtocol{}).ReleaseCodec(url, "consumer"))
			}
			require.EqualValues(t, 1, c.closes.Load())
		})
	}
}
