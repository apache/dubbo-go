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
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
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

	healthRelease := make(chan struct{})
	bizRelease := make(chan struct{})
	server := tri.NewServer(addr, nil)
	require.NoError(t, server.RegisterServerStreamHandler(
		"/grpc.health.v1.Health/Watch",
		func() any { return new(grpc_health_v1.HealthCheckRequest) },
		func(ctx context.Context, _ *tri.Request, stream *tri.ServerStream) error {
			tri.UntrackStream(ctx)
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
	cm, err := newClientManager(url)
	require.NoError(t, err)
	defer func() { _ = cm.close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Background health watch opens the shared HTTP/2 connection without
	// counting as an active stream on either side.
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

	// A business stream on the same connection is counted while open and
	// drops back to zero once it finishes, even while health watch stays open.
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
	// Ending the health watch stream keeps the connection open and must not
	// underflow the active stream gauges.
	require.Eventually(t, func() bool { return readTransportCounts() == healthOpen }, 3*time.Second, 20*time.Millisecond, "want %+v now %+v", healthOpen, readTransportCounts())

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
