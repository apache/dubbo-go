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
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"golang.org/x/net/http2"

	grpc_health_v1 "google.golang.org/grpc/health/grpc_health_v1"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/global"
	"dubbo.apache.org/dubbo-go/v3/metrics"
	"dubbo.apache.org/dubbo-go/v3/protocol/triple/internal/transportstat"
	tri "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol"
)

type transportCounts struct {
	consumerConns, consumerStreams, providerConns, providerStreams int64
}

func readTransportCounts() transportCounts {
	return transportCounts{
		consumerConns:   transportstat.ConsumerConnections.Value(),
		consumerStreams: transportstat.ConsumerStreams.Value(),
		providerConns:   transportstat.ProviderConnections.Value(),
		providerStreams: transportstat.ProviderStreams.Value(),
	}
}

// The transport gauges are process-wide and other tests in this package leave
// connections and streams behind, so the check runs in a fresh process.
func TestTripleTransportCountsConnectionsAndStreams(t *testing.T) {
	if os.Getenv("TRIPLE_TRANSPORT_COUNTS_CHILD") == "1" {
		checkTransportCounts(t)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestTripleTransportCountsConnectionsAndStreams$", "-test.count=1")
	cmd.Env = append(os.Environ(), "TRIPLE_TRANSPORT_COUNTS_CHILD=1")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
}

func checkTransportCounts(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := listener.Addr().String()
	_ = listener.Close()

	healthStarted := make(chan string, 1)
	healthRelease := make(chan struct{})
	bizRelease := make(chan struct{})
	server := tri.NewServer(addr, nil)
	require.NoError(t, server.RegisterServerStreamHandler(
		"/grpc.health.v1.Health/Watch",
		func() any { return new(grpc_health_v1.HealthCheckRequest) },
		func(ctx context.Context, _ *tri.Request, stream *tri.ServerStream) error {
			defer tri.PauseStream(ctx)()
			select {
			case healthStarted <- stream.Conn().Spec().Procedure:
			default:
			}
			if sendErr := stream.Send(&grpc_health_v1.HealthCheckResponse{Status: grpc_health_v1.HealthCheckResponse_SERVING}); sendErr != nil {
				return sendErr
			}
			select {
			case <-healthRelease:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	))
	require.NoError(t, server.RegisterServerStreamHandler(
		"/test.TransportMetrics/Watch",
		func() any { return new(grpc_health_v1.HealthCheckRequest) },
		func(ctx context.Context, _ *tri.Request, stream *tri.ServerStream) error {
			if sendErr := stream.Send(&grpc_health_v1.HealthCheckResponse{Status: grpc_health_v1.HealthCheckResponse_SERVING}); sendErr != nil {
				return sendErr
			}
			select {
			case <-bizRelease:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	))
	server.Start(constant.CallHTTP2, nil)
	defer func() { _ = server.Stop() }()
	require.Eventually(t, func() bool {
		conn, dialErr := net.DialTimeout("tcp", addr, 100*time.Millisecond)
		if dialErr != nil {
			return false
		}
		_ = conn.Close()
		return true
	}, 3*time.Second, 20*time.Millisecond)

	// This process runs nothing else, so every count returns to zero once the
	// provider sees the readiness probe close.
	var base transportCounts
	require.Eventually(t, func() bool { return readTransportCounts() == base }, 3*time.Second, 20*time.Millisecond)

	url, err := common.NewURL(fmt.Sprintf("tri://%s/test.TransportMetrics?interface=test.TransportMetrics&timeout=3s", addr))
	require.NoError(t, err)

	// NewTripleInvoker automatically starts the consumer's background
	// Health/Watch stream on the shared HTTP/2 connection.
	invoker, err := NewTripleInvoker(url)
	require.NoError(t, err)
	defer invoker.Destroy()

	select {
	case gotProc := <-healthStarted:
		assert.Equal(t, "/grpc.health.v1.Health/Watch", gotProc)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for TripleInvoker background health watch")
	}

	healthOpen := transportCounts{
		consumerConns:   base.consumerConns + 1,
		consumerStreams: base.consumerStreams,
		providerConns:   base.providerConns + 1,
		providerStreams: base.providerStreams,
	}
	require.Eventually(t, func() bool { return readTransportCounts() == healthOpen }, 3*time.Second, 20*time.Millisecond, "want %+v now %+v", healthOpen, readTransportCounts())

	// A business stream on the same invoker connection is counted while open
	// and drops back to zero once it finishes, even while health watch stays open.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cm := invoker.getClientManager()
	require.NotNil(t, cm)
	bizStream, err := cm.triClient.CallServerStream(ctx, tri.NewRequest(&grpc_health_v1.HealthCheckRequest{}), "Watch")
	require.NoError(t, err)
	require.True(t, bizStream.Receive(&grpc_health_v1.HealthCheckResponse{}))

	bizOpen := healthOpen
	bizOpen.consumerStreams++
	bizOpen.providerStreams++
	require.Eventually(t, func() bool { return readTransportCounts() == bizOpen }, 3*time.Second, 20*time.Millisecond, "want %+v now %+v", bizOpen, readTransportCounts())

	close(bizRelease)
	for bizStream.Receive(&grpc_health_v1.HealthCheckResponse{}) {
	}
	require.NoError(t, bizStream.Close())
	require.Eventually(t, func() bool { return readTransportCounts() == healthOpen }, 3*time.Second, 20*time.Millisecond, "want %+v now %+v", healthOpen, readTransportCounts())

	close(healthRelease)
	invoker.Destroy()
	// Ending the health watch stream must not underflow either active-stream gauge.
	require.Eventually(t, func() bool {
		counts := readTransportCounts()
		return counts.consumerStreams == base.consumerStreams && counts.providerStreams == base.providerStreams
	}, 3*time.Second, 20*time.Millisecond)
}

func TestTripleDualTransportHealthWatchNotCounted(t *testing.T) {
	if os.Getenv("TRIPLE_DUAL_TRANSPORT_COUNTS_CHILD") == "1" {
		checkDualTransportHealthWatchCounts(t)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestTripleDualTransportHealthWatchNotCounted$", "-test.count=1")
	cmd.Env = append(os.Environ(), "TRIPLE_DUAL_TRANSPORT_COUNTS_CHILD=1")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
}

func checkDualTransportHealthWatchCounts(t *testing.T) {
	certFile, serverTLS := generateLoopbackTLSConfig(t)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := listener.Addr().String()
	_ = listener.Close()

	healthRelease := make(chan struct{})
	bizRelease := make(chan struct{})
	tripleConf := &global.TripleConfig{
		Http3: &global.Http3Config{Enable: true},
	}
	server := tri.NewServer(addr, tripleConf)
	require.NoError(t, server.RegisterServerStreamHandler(
		"/grpc.health.v1.Health/Watch",
		func() any { return new(grpc_health_v1.HealthCheckRequest) },
		func(ctx context.Context, _ *tri.Request, stream *tri.ServerStream) error {
			defer tri.PauseStream(ctx)()
			if sendErr := stream.Send(&grpc_health_v1.HealthCheckResponse{Status: grpc_health_v1.HealthCheckResponse_SERVING}); sendErr != nil {
				return sendErr
			}
			select {
			case <-healthRelease:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	))
	require.NoError(t, server.RegisterServerStreamHandler(
		"/test.TransportMetrics/Watch",
		func() any { return new(grpc_health_v1.HealthCheckRequest) },
		func(ctx context.Context, _ *tri.Request, stream *tri.ServerStream) error {
			if sendErr := stream.Send(&grpc_health_v1.HealthCheckResponse{Status: grpc_health_v1.HealthCheckResponse_SERVING}); sendErr != nil {
				return sendErr
			}
			select {
			case <-bizRelease:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	))
	server.Start(constant.CallHTTP2AndHTTP3, serverTLS)
	defer func() { _ = server.Stop() }()
	require.Eventually(t, func() bool {
		conn, dialErr := net.DialTimeout("tcp", addr, 100*time.Millisecond)
		if dialErr != nil {
			return false
		}
		_ = conn.Close()
		return true
	}, 3*time.Second, 20*time.Millisecond)

	var base transportCounts
	require.Eventually(t, func() bool { return readTransportCounts() == base }, 3*time.Second, 20*time.Millisecond)

	url, err := common.NewURL(fmt.Sprintf("tri://%s/test.TransportMetrics?interface=test.TransportMetrics&timeout=3s", addr))
	require.NoError(t, err)
	url.SetAttribute(constant.TLSConfigKey, &global.TLSConfig{CACertFile: certFile})
	url.SetAttribute(constant.TripleConfigKey, tripleConf)

	cm, err := newClientManager(url)
	require.NoError(t, err)
	defer func() { _ = cm.close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// On CallHTTP2AndHTTP3 (dualTransport), healthClient uses the unwrapped
	// HTTP/2 transport so it shares the TLS connection without counting streams.
	healthStream, err := cm.callHealthWatch(ctx, "")
	require.NoError(t, err)
	require.True(t, healthStream.Receive(&grpc_health_v1.HealthCheckResponse{}))

	healthOpen := transportCounts{
		consumerConns:   base.consumerConns + 1,
		consumerStreams: base.consumerStreams,
		providerConns:   base.providerConns + 1,
		providerStreams: base.providerStreams,
	}
	require.Eventually(t, func() bool { return readTransportCounts() == healthOpen }, 3*time.Second, 20*time.Millisecond, "want %+v now %+v", healthOpen, readTransportCounts())

	bizStream, err := cm.triClient.CallServerStream(ctx, tri.NewRequest(&grpc_health_v1.HealthCheckRequest{}), "Watch")
	require.NoError(t, err)
	require.True(t, bizStream.Receive(&grpc_health_v1.HealthCheckResponse{}))

	bizOpen := healthOpen
	bizOpen.consumerStreams++
	bizOpen.providerStreams++
	require.Eventually(t, func() bool { return readTransportCounts() == bizOpen }, 3*time.Second, 20*time.Millisecond, "want %+v now %+v", bizOpen, readTransportCounts())

	close(bizRelease)
	for bizStream.Receive(&grpc_health_v1.HealthCheckResponse{}) {
	}
	require.NoError(t, bizStream.Close())
	require.Eventually(t, func() bool { return readTransportCounts() == healthOpen }, 3*time.Second, 20*time.Millisecond, "want %+v now %+v", healthOpen, readTransportCounts())

	close(healthRelease)
	for healthStream.Receive(&grpc_health_v1.HealthCheckResponse{}) {
	}
	require.NoError(t, healthStream.Close())
	require.Eventually(t, func() bool { return readTransportCounts() == healthOpen }, 3*time.Second, 20*time.Millisecond, "want %+v now %+v", healthOpen, readTransportCounts())
}

func generateLoopbackTLSConfig(t *testing.T) (string, *tls.Config) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalECPrivateKey(key)
	require.NoError(t, err)
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})

	certFile := filepath.Join(t.TempDir(), "ca.crt")
	require.NoError(t, os.WriteFile(certFile, certPEM, 0o600))

	tlsCert, err := tls.X509KeyPair(certPEM, keyPEM)
	require.NoError(t, err)
	return certFile, &tls.Config{
		Certificates: []tls.Certificate{tlsCert},
		NextProtos:   []string{http2.NextProtoTLS},
		MinVersion:   tls.VersionTLS12,
	}
}

type gaugeFuncRecorder struct {
	metrics.MetricRegistry
	gauges map[string]func() float64
	labels map[string]map[string]string
}

func (r *gaugeFuncRecorder) GaugeFunc(id *metrics.MetricId, value func() float64) {
	r.gauges[id.Name] = value
	r.labels[id.Name] = id.Tags
}

func TestRegisterTransportGauges(t *testing.T) {
	r := &gaugeFuncRecorder{gauges: map[string]func() float64{}, labels: map[string]map[string]string{}}
	registerTransportGauges(r, nil)

	require.Len(t, r.gauges, 4)
	before := r.gauges["dubbo_provider_triple_streams_active"]()
	h := transportstat.Handler(nopHandler{check: func() {
		assert.InDelta(t, before+1, r.gauges["dubbo_provider_triple_streams_active"](), 0)
	}}, &transportstat.ProviderStreams)
	h.ServeHTTP(nil, nil)
	for _, name := range []string{
		"dubbo_consumer_triple_connections_active",
		"dubbo_consumer_triple_streams_active",
		"dubbo_provider_triple_connections_active",
		"dubbo_provider_triple_streams_active",
	} {
		require.Contains(t, r.gauges, name)
		assert.Contains(t, r.labels[name], constant.TagApplicationName)
	}
}

type nopHandler struct{ check func() }

func (h nopHandler) ServeHTTP(http.ResponseWriter, *http.Request) { h.check() }

func TestDialHTTP2TLSRejectsOtherALPN(t *testing.T) {
	server := httptest.NewUnstartedServer(http.NotFoundHandler())
	server.StartTLS() // HTTP/1.1 only
	defer server.Close()

	before := transportstat.ConsumerConnections.Value()
	cfg := server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	cfg.NextProtos = []string{http2.NextProtoTLS, "http/1.1"}
	cfg.ServerName = "example.com" // set by the HTTP/2 transport; the test certificate covers it
	_, err := dialHTTP2TLS(context.Background(), "tcp", server.Listener.Addr().String(), cfg)
	require.ErrorContains(t, err, "unexpected ALPN protocol")
	assert.Equal(t, before, transportstat.ConsumerConnections.Value())
}
