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
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

import (
	"github.com/dubbogo/gost/log/logger"

	"github.com/dustin/go-humanize"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"

	"golang.org/x/net/http2"

	grpc_health_v1 "google.golang.org/grpc/health/grpc_health_v1"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/global"
	"dubbo.apache.org/dubbo-go/v3/protocol/triple/internal/http3config"
	"dubbo.apache.org/dubbo-go/v3/protocol/triple/internal/transportstat"
	tri "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol"
	"dubbo.apache.org/dubbo-go/v3/serialization"
	dubbotls "dubbo.apache.org/dubbo-go/v3/tls"
)

const (
	httpPrefix  string = "http://"
	httpsPrefix string = "https://"

	// clientMaxReadFrameSize is the largest HTTP/2 frame a Triple client
	// accepts: 64 KiB, so that servers can send a 16 KiB message, with its
	// envelope, in one DATA frame rather than splitting it at the 16 KiB
	// default, while the client's per-connection read buffer, which grows to
	// the largest frame received, stays small.
	clientMaxReadFrameSize = 64 << 10
)

// newHTTP2Transport returns the HTTP/2 transport of a Triple client, over
// TLS when cfg is set and cleartext otherwise. It configures keepalive
// (ReadIdleTimeout/PingTimeout), TLS and the frame size; all other knobs keep
// the http2.Transport defaults.
func newHTTP2Transport(cfg *tls.Config, keepAliveInterval, keepAliveTimeout time.Duration) *http2.Transport {
	return newHTTP2TransportWithDial(cfg, keepAliveInterval, keepAliveTimeout, countedDialContext)
}

// newHTTP2TransportWithDial is newHTTP2Transport using dial for TCP connects.
func newHTTP2TransportWithDial(
	cfg *tls.Config,
	keepAliveInterval, keepAliveTimeout time.Duration,
	dial func(context.Context, string, string) (net.Conn, error),
) *http2.Transport {
	if cfg != nil {
		return &http2.Transport{
			TLSClientConfig:  cfg,
			ReadIdleTimeout:  keepAliveInterval,
			PingTimeout:      keepAliveTimeout,
			MaxReadFrameSize: clientMaxReadFrameSize,
			DialTLSContext: func(ctx context.Context, network, addr string, tlsConfig *tls.Config) (net.Conn, error) {
				return dialTLS(ctx, dial, network, addr, tlsConfig)
			},
		}
	}
	return &http2.Transport{
		DialTLSContext: func(ctx context.Context, network, addr string, _ *tls.Config) (net.Conn, error) {
			return dial(ctx, network, addr)
		},
		AllowHTTP:        true,
		ReadIdleTimeout:  keepAliveInterval,
		PingTimeout:      keepAliveTimeout,
		MaxReadFrameSize: clientMaxReadFrameSize,
	}
}

// clientManager owns the service-level Triple clients used by unary, streaming,
// and health-check calls for a Reference.
type clientManager struct {
	resources    *serialization.Resources
	releaseCodec func() error
	isIDL        bool
	triClient    *tri.Client
	healthClient *tri.Client
	// closeTransport, when set, closes the connections of the transport.
	closeTransport func()
}

func (cm *clientManager) callUnary(ctx context.Context, method string, req, resp any, responseHeader, responseTrailer *http.Header) error {
	triReq := tri.NewRequest(req)
	triResp := tri.NewResponse(resp)
	err := cm.triClient.CallUnary(ctx, triReq, method, triResp)
	if responseHeader != nil {
		*responseHeader = triResp.Header().Clone()
	}
	if responseTrailer != nil {
		// The trailers belong to this call alone, so they are handed over
		// without a copy.
		*responseTrailer = triResp.Trailer()
	}
	return err
}

func (cm *clientManager) callClientStream(ctx context.Context, method string) (any, error) {
	stream, err := cm.triClient.CallClientStream(ctx, method)
	if err != nil {
		return nil, err
	}
	return stream, nil
}

func (cm *clientManager) callServerStream(ctx context.Context, method string, req any) (any, error) {
	triReq := tri.NewRequest(req)
	stream, err := cm.triClient.CallServerStream(ctx, triReq, method)
	if err != nil {
		return nil, err
	}
	return stream, nil
}

func (cm *clientManager) callBidiStream(ctx context.Context, method string) (any, error) {
	stream, err := cm.triClient.CallBidiStream(ctx, method)
	if err != nil {
		return nil, err
	}
	return stream, nil
}

func (cm *clientManager) close() error {
	if cm.closeTransport != nil {
		cm.closeTransport()
	}
	if cm.releaseCodec != nil {
		return cm.releaseCodec()
	}
	return cm.resources.Close()
}

// newClientManager resolves URL and global Triple settings, then builds the
// service and health clients that share one HTTP transport.
func newClientManager(url *common.URL) (*clientManager, error) {
	initialized := false
	codecOpts, isIDL, resources, release, codecErr := acquireClientSerialization(url)
	if codecErr != nil {
		return nil, codecErr
	}
	defer func() {
		if !initialized {
			_ = release()
		}
	}()
	var cliOpts []tri.ClientOption

	cliOpts = append(cliOpts, codecOpts...)

	// Apply the call timeout configured on the reference URL.
	timeout := url.GetParamDuration(constant.TimeoutKey, "")
	cliOpts = append(cliOpts, tri.WithTimeout(timeout))

	// Pass group and version through request headers for service selection.
	group := url.GetParam(constant.GroupKey, "")
	version := url.GetParam(constant.VersionKey, "")
	cliOpts = append(cliOpts, tri.WithGroup(group), tri.WithVersion(version))

	// Observe the end of each client stream for the consumer filters.
	cliOpts = append(cliOpts, tri.WithInterceptors(streamEndInterceptor{}))

	// TODO(DMwangnima): support OpenTracing

	// Resolve TLS first because HTTP/2 and HTTP/3 transport setup depends on it.
	var (
		tlsFlag bool
		tlsConf *global.TLSConfig
		cfg     *tls.Config
		err     error
	)

	tlsConfRaw, ok := url.GetAttribute(constant.TLSConfigKey)
	if ok {
		tlsConf, ok = tlsConfRaw.(*global.TLSConfig)
		if !ok {
			return nil, errors.New("TRIPLE clientManager initialized the TLSConfig configuration failed")
		}
	}
	if dubbotls.IsClientTLSValid(tlsConf) {
		cfg, err = dubbotls.GetClientTlSConfig(tlsConf)
		if err != nil {
			return nil, err
		}
		if cfg != nil {
			logger.Info("[Triple][Client] triple clientManager initialized the TLSConfig configuration")
			tlsFlag = true
		}
	}

	var tripleConf *global.TripleConfig

	tripleConfRaw, ok := url.GetAttribute(constant.TripleConfigKey)
	if ok {
		tripleConf = tripleConfRaw.(*global.TripleConfig)
	}

	if tripleConf != nil {
		switch tripleConf.WireProtocol {
		case "", "grpc":
		case "triple":
			cliOpts = append(cliOpts, tri.WithTriple())
		default:
			return nil, fmt.Errorf("unsupported triple wire protocol %q", tripleConf.WireProtocol)
		}
	}
	// Resolve keepalive and size-limit options before choosing the transport.
	clientKeepAliveOpts, keepAliveInterval, keepAliveTimeout, keepAliveErr := resolveClientKeepAliveOptions(url, tripleConf)
	if keepAliveErr != nil {
		logger.Errorf("[Triple][Client] genKeepAliveOpts failed, err=%v", keepAliveErr)
		return nil, keepAliveErr
	}
	cliOpts = append(cliOpts, clientKeepAliveOpts...)

	// The unary fast path is on by default, so only an explicit opt-out needs
	// an option. It routes unary calls through unaryFastPathCall on both the
	// gRPC and the Triple (connect) wire formats; streaming calls always use
	// duplexHTTPCall.
	// A nil UnaryFastPath means the field was not explicitly set, so the
	// default (enabled) applies.
	if tripleConf != nil && tripleConf.UnaryFastPath != nil && !*tripleConf.UnaryFastPath {
		cliOpts = append(cliOpts, tri.WithoutUnaryFastPath())
	}

	// Write buffering is on by default. It covers every call routed through
	// duplexHTTPCall: streaming calls on both the gRPC and the Triple (connect)
	// wire formats, and unary calls that don't take the fast path.
	// A nil WriteBuffering means the field was not explicitly set, so the
	// default (enabled) applies.
	if tripleConf != nil && tripleConf.WriteBuffering != nil && !*tripleConf.WriteBuffering {
		cliOpts = append(cliOpts, tri.WithoutWriteBuffering())
	}

	requestCompression, err := resolveRequestCompression(tripleConf)
	if err != nil {
		return nil, err
	}
	if requestCompression != "" {
		cliOpts = append(cliOpts, tri.WithSendCompression(requestCompression))
	}

	// Without a stream send timeout, Send waits under backpressure.
	sendTimeout, err := resolveStreamSendTimeout(tripleConf)
	if err != nil {
		return nil, err
	}
	if sendTimeout > 0 {
		cliOpts = append(cliOpts, tri.WithStreamSendTimeout(sendTimeout))
	}

	// Build the HTTP transport used by the Triple client.
	var (
		transport      http.RoundTripper
		closeTransport func()
	)

	var callProtocol string
	if tripleConf != nil && tripleConf.Http3 != nil && tripleConf.Http3.Enable {
		callProtocol = constant.CallHTTP2AndHTTP3
	} else {
		// HTTP default type is HTTP/2.
		callProtocol = constant.CallHTTP2
	}

	switch callProtocol {
	case constant.CallHTTP:
		// Backward compatibility path for callers that still request HTTP/1.1.
		// Triple itself requires HTTP/2 or HTTP/3 trailer support, so HTTP/1.1
		// callers use the Triple (connect) protocol, which does not rely on
		// trailers.
		transport = &http.Transport{
			TLSClientConfig: cfg,
			DialContext:     countedDialContext,
		}
		cliOpts = append(cliOpts, tri.WithTriple())
	case constant.CallHTTP2:
		pool := newConnectionPool(resolveConnections(url), cfg, keepAliveInterval, keepAliveTimeout)
		transport = pool
		closeTransport = pool.Close
	case constant.CallHTTP3:
		if !tlsFlag {
			return nil, fmt.Errorf("TRIPLE http3 client must have TLS config, but TLS config is nil")
		}

		var http3Config *global.Http3Config
		if tripleConf != nil {
			http3Config = tripleConf.Http3
		}
		quicConfig, configErr := http3config.NewQUICConfig(http3Config, &quic.Config{
			KeepAlivePeriod: keepAliveInterval,
			MaxIdleTimeout:  keepAliveTimeout,
		})
		if configErr != nil {
			return nil, configErr
		}

		transport = &http3.Transport{
			TLSClientConfig: cfg,
			QUICConfig:      quicConfig,
		}
		logger.Info("[Triple][Client] triple http3 client transport init successfully")
	case constant.CallHTTP2AndHTTP3:
		if resolveConnections(url) > 1 {
			logger.Warnf("[Triple][Client] %s is not supported with HTTP/3 and is ignored for %s",
				constant.ConnectionsKey, url.Location)
		}
		if !tlsFlag {
			return nil, fmt.Errorf("TRIPLE HTTP/2 and HTTP/3 client must have TLS config, but TLS config is nil")
		}

		var http3Config *global.Http3Config
		if tripleConf != nil {
			http3Config = tripleConf.Http3
		}

		// Dual transport lets the client negotiate HTTP/2 or HTTP/3 with the
		// same URL and keepalive settings.
		dualTransport, configErr := newDualTransport(cfg, http3Config, keepAliveInterval, keepAliveTimeout)
		if configErr != nil {
			return nil, configErr
		}
		transport = dualTransport
		logger.Info("[Triple][Client] triple HTTP/2 and HTTP/3 client transport init successfully")
	default:
		return nil, fmt.Errorf("unsupported http protocol: %s", callProtocol)
	}

	healthTransport := transport
	if dt, ok := transport.(*dualTransport); ok {
		healthTransport = dt.rawHTTP2Transport
	}
	if callProtocol == constant.CallHTTP || callProtocol == constant.CallHTTP2 {
		transport = transportstat.RoundTripper(transport, &transportstat.ConsumerStreams)
	}
	httpClient := &http.Client{
		Transport: transport,
	}
	healthHTTPClient := &http.Client{
		Transport: healthTransport,
	}

	var baseTriURL string
	baseTriURL = strings.TrimPrefix(url.Location, httpPrefix)
	baseTriURL = strings.TrimPrefix(baseTriURL, httpsPrefix)
	if tlsFlag {
		baseTriURL = httpsPrefix + baseTriURL
	} else {
		baseTriURL = httpPrefix + baseTriURL
	}

	triURL, err := joinPath(baseTriURL, url.Interface())
	if err != nil {
		return nil, fmt.Errorf("JoinPath failed for base %s, interface %s", baseTriURL, url.Interface())
	}

	triClient := tri.NewClient(httpClient, triURL, cliOpts...)
	healthURL, err := joinPath(baseTriURL, constant.HealthCheckServiceInterface)
	if err != nil {
		return nil, fmt.Errorf("JoinPath failed for base %s, health interface %s", baseTriURL, constant.HealthCheckServiceInterface)
	}
	healthClient := tri.NewClient(healthHTTPClient, healthURL, tri.WithTimeout(timeout))

	initialized = true
	return &clientManager{
		resources:      resources,
		releaseCodec:   release,
		isIDL:          isIDL,
		triClient:      triClient,
		healthClient:   healthClient,
		closeTransport: closeTransport,
	}, nil
}

// resolveConnections returns how many HTTP/2 connections the client opens to
// its provider: the connections URL parameter, 1 when it is unset, 0 or
// invalid, and at most maxConnections. Only a negative or non-numeric value
// logs a warning.
func resolveConnections(url *common.URL) int {
	raw := url.GetParam(constant.ConnectionsKey, "")
	if raw == "" {
		return 1
	}
	n, err := strconv.Atoi(raw)
	if err == nil && n == 0 {
		// Dubbo Java's default, a shared connection: one here.
		return 1
	}
	if err != nil || n < 0 {
		logger.Warnf("[Triple][Client] invalid %s=%q for %s, using 1",
			constant.ConnectionsKey, raw, url.Location)
		return 1
	}
	if n > maxConnections {
		logger.Warnf("[Triple][Client] %s=%d for %s is above %d, using %d",
			constant.ConnectionsKey, n, url.Location, maxConnections, maxConnections)
		return maxConnections
	}
	return n
}

func (cm *clientManager) callHealthWatch(ctx context.Context, service string) (*tri.ServerStreamForClient, error) {
	if cm.healthClient == nil {
		return nil, errors.New("triple health client is not initialized")
	}
	req := tri.NewRequest(&grpc_health_v1.HealthCheckRequest{Service: service})
	stream, err := cm.healthClient.CallServerStream(ctx, req, "Watch")
	if err != nil {
		return nil, err
	}
	return stream, nil
}

func resolveClientKeepAliveOptions(url *common.URL, tripleConf *global.TripleConfig) ([]tri.ClientOption, time.Duration, time.Duration, error) {
	var clientKeepAliveOpts []tri.ClientOption

	// Apply client message-size limits from URL compatibility parameters.
	maxCallRecvMsgSize := constant.DefaultMaxCallRecvMsgSize
	if recvMsgSize, err := humanize.ParseBytes(url.GetParam(constant.MaxCallRecvMsgSize, "")); err == nil && recvMsgSize > 0 {
		maxCallRecvMsgSize = int(recvMsgSize)
	}
	clientKeepAliveOpts = append(clientKeepAliveOpts, tri.WithReadMaxBytes(maxCallRecvMsgSize))
	maxCallSendMsgSize := constant.DefaultMaxCallSendMsgSize
	if sendMsgSize, err := humanize.ParseBytes(url.GetParam(constant.MaxCallSendMsgSize, "")); err == nil && sendMsgSize > 0 {
		maxCallSendMsgSize = int(sendMsgSize)
	}
	clientKeepAliveOpts = append(clientKeepAliveOpts, tri.WithSendMaxBytes(maxCallSendMsgSize))

	// Set keepalive interval and keepalive timeout
	// Compatibility: read the legacy URL keepalive parameters.
	// TODO: remove KeepAliveInterval and KeepAliveTimeout in version 4.0.0.
	keepAliveInterval := url.GetParamDuration(constant.KeepAliveInterval, constant.DefaultKeepAliveInterval)
	keepAliveTimeout := url.GetParamDuration(constant.KeepAliveTimeout, constant.DefaultKeepAliveTimeout)

	if tripleConf == nil {
		return clientKeepAliveOpts, keepAliveInterval, keepAliveTimeout, nil
	}

	var parseErr error

	if tripleConf.KeepAliveInterval != "" {
		keepAliveInterval, parseErr = time.ParseDuration(tripleConf.KeepAliveInterval)
		if parseErr != nil {
			return nil, 0, 0, parseErr
		}
	}
	if tripleConf.KeepAliveTimeout != "" {
		keepAliveTimeout, parseErr = time.ParseDuration(tripleConf.KeepAliveTimeout)
		if parseErr != nil {
			return nil, 0, 0, parseErr
		}
	}

	return clientKeepAliveOpts, keepAliveInterval, keepAliveTimeout, nil
}

// resolveRequestCompression returns the algorithm that compresses request
// messages, or "" to send them uncompressed. Only the algorithms every Triple
// client registers are accepted, so a typo fails when the client is created
// rather than on the first call.
func resolveRequestCompression(tripleConf *global.TripleConfig) (string, error) {
	if tripleConf == nil {
		return "", nil
	}
	switch name := tripleConf.RequestCompression; name {
	case "", "identity":
		return "", nil
	case "gzip":
		return name, nil
	default:
		return "", fmt.Errorf("unsupported triple request-compression %q: expected gzip or identity", name)
	}
}

// countedDialContext dials a TCP connection counted as an open consumer
// connection until it is closed.
func countedDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	return transportstat.Conn(conn, &transportstat.ConsumerConnections), nil
}

// countedDialTLSContext dials a TLS connection whose TCP connection is counted
// as an open consumer connection until it is closed.
func countedDialTLSContext(ctx context.Context, network, addr string, tlsConfig *tls.Config) (net.Conn, error) {
	return dialTLS(ctx, countedDialContext, network, addr, tlsConfig)
}

// dialTLS dials a TCP connection with dial and runs the TLS handshake on it.
func dialTLS(ctx context.Context, dial func(context.Context, string, string) (net.Conn, error),
	network, addr string, tlsConfig *tls.Config,
) (net.Conn, error) {
	conn, err := dial(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	tlsConn := tls.Client(conn, tlsConfig)
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return tlsConn, nil
}
