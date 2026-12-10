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

package integration_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

import (
	prom "github.com/prometheus/client_golang/prometheus"

	dto "github.com/prometheus/client_model/go"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

import (
	"dubbo.apache.org/dubbo-go/v3/client"
	_ "dubbo.apache.org/dubbo-go/v3/cluster/cluster/failover"
	_ "dubbo.apache.org/dubbo-go/v3/cluster/loadbalance/random"
	_ "dubbo.apache.org/dubbo-go/v3/cluster/router/tag"
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	_ "dubbo.apache.org/dubbo-go/v3/filter/accesslog"
	_ "dubbo.apache.org/dubbo-go/v3/filter/echo"
	_ "dubbo.apache.org/dubbo-go/v3/filter/exec_limit"
	_ "dubbo.apache.org/dubbo-go/v3/filter/generic"
	_ "dubbo.apache.org/dubbo-go/v3/filter/graceful_shutdown"
	_ "dubbo.apache.org/dubbo-go/v3/filter/metrics"
	_ "dubbo.apache.org/dubbo-go/v3/filter/token"
	_ "dubbo.apache.org/dubbo-go/v3/filter/tps"
	"dubbo.apache.org/dubbo-go/v3/global"
	"dubbo.apache.org/dubbo-go/v3/metrics"
	metricsProm "dubbo.apache.org/dubbo-go/v3/metrics/prometheus"
	_ "dubbo.apache.org/dubbo-go/v3/metrics/rpc"
	"dubbo.apache.org/dubbo-go/v3/protocol"
	_ "dubbo.apache.org/dubbo-go/v3/protocol/protocolwrapper"
	_ "dubbo.apache.org/dubbo-go/v3/protocol/triple"
	_ "dubbo.apache.org/dubbo-go/v3/protocol/triple/health"
	tri "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol"
	_ "dubbo.apache.org/dubbo-go/v3/proxy/proxy_factory"
	_ "dubbo.apache.org/dubbo-go/v3/registry/protocol"
	"dubbo.apache.org/dubbo-go/v3/server"
)

const healthWatchTestInterface = "com.example.HealthWatchMetricsService"

type HealthWatchTestService struct {
	entered chan struct{}
	release chan struct{}
}

func (s *HealthWatchTestService) Ping(ctx context.Context, _ *emptypb.Empty) (*wrapperspb.StringValue, error) {
	close(s.entered)
	select {
	case <-s.release:
		return wrapperspb.String("pong"), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// TestTripleHealthWatchNotCountedInFlight verifies end to end that a connected
// Triple consumer's background grpc.health.v1.Health/Watch stream does not
// appear in provider RPC in-flight counts or Triple active-stream gauges,
// while real business calls are counted normally.
func TestTripleHealthWatchNotCountedInFlight(t *testing.T) {
	if os.Getenv("DUBBO_HEALTH_WATCH_METRICS_CHILD") == "1" {
		runTripleHealthWatchNotCountedInFlight(t)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestTripleHealthWatchNotCountedInFlight$", "-test.count=1")
	cmd.Env = append(os.Environ(), "DUBBO_HEALTH_WATCH_METRICS_CHILD=1")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
}

func runTripleHealthWatchNotCountedInFlight(t *testing.T) {
	reg := prom.NewRegistry()
	metrics.SetRegistry("health-watch-test", func(url *common.URL) metrics.MetricRegistry {
		return metricsProm.NewPromMetricRegistry(reg, url)
	})
	metricURL, err := common.NewURL("health-watch-test://127.0.0.1?rpc.enabled=true")
	require.NoError(t, err)
	metrics.Init(metricURL)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := ln.Addr().(*net.TCPAddr).Port
	addr := ln.Addr().String()
	require.NoError(t, ln.Close())

	svc := &HealthWatchTestService{
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	var releaseOnce sync.Once
	releasePing := func() {
		releaseOnce.Do(func() { close(svc.release) })
	}

	svcInfo := &server.ServiceInfo{
		InterfaceName: healthWatchTestInterface,
		ServiceType:   (*HealthWatchTestService)(nil),
		Methods: []server.MethodInfo{
			{
				Name: "Ping",
				Type: constant.CallUnary,
				ReqInitFunc: func() any {
					return new(emptypb.Empty)
				},
				MethodFunc: func(ctx context.Context, args []any, handler any) (any, error) {
					res, callErr := handler.(*HealthWatchTestService).Ping(ctx, args[0].(*emptypb.Empty))
					if callErr != nil {
						return nil, callErr
					}
					return tri.NewResponse(res), nil
				},
			},
		},
	}

	enabled := true
	srv, err := server.NewServer(
		server.WithServerProtocol(
			protocol.WithTriple(),
			protocol.WithPort(port),
		),
		server.SetServerMetrics(&global.MetricsConfig{Enable: &enabled}),
	)
	require.NoError(t, err)
	require.NoError(t, srv.Register(svc, svcInfo))

	serveCtx, stopServe := context.WithCancel(context.Background())
	serveDone := make(chan struct{})
	var serveErr error
	go func() {
		defer close(serveDone)
		serveErr = srv.ServeContext(serveCtx)
	}()
	t.Cleanup(func() {
		releasePing()
		stopServe()
		select {
		case <-serveDone:
			if serveErr != nil && !errors.Is(serveErr, context.Canceled) {
				t.Errorf("server exited with unexpected error: %v", serveErr)
			}
		case <-time.After(10 * time.Second):
			t.Error("timed out waiting for server to stop")
		}
	})

	// Wait until the internal grpc.health.v1.Health service itself responds to
	// Check, ensuring both business and internal services are exported before
	// the consumer opens its background Health/Watch stream.
	probeClient := &http.Client{
		Timeout:   200 * time.Millisecond,
		Transport: &http.Transport{DisableKeepAlives: true},
	}
	healthCheckURL := "http://" + addr + "/grpc.health.v1.Health/Check"
	readyDeadline := time.Now().Add(5 * time.Second)
	ready := false
	for !ready && time.Now().Before(readyDeadline) {
		select {
		case <-serveDone:
			t.Fatalf("server exited early before becoming ready: %v", serveErr)
		default:
		}
		resp, reqErr := probeClient.Post(healthCheckURL, "application/json", strings.NewReader(`{"service":""}`))
		if reqErr == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				ready = true
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	require.True(t, ready, "timed out waiting for internal health check service to become ready")

	// Wait for the readiness probe connection to finish closing on the provider.
	require.Eventually(t, func() bool {
		v, gatherErr := gatherGauge(reg, "dubbo_provider_triple_connections_active")
		return gatherErr == nil && v == 0
	}, 3*time.Second, 20*time.Millisecond)

	cli, err := client.NewClient(client.WithClientURL("tri://" + addr))
	require.NoError(t, err)
	conn, err := cli.DialWithInfo(healthWatchTestInterface, &client.ClientInfo{
		InterfaceName: healthWatchTestInterface,
		MethodNames:   []string{"Ping"},
	})
	require.NoError(t, err)

	// NewTripleInvoker starts a background Health/Watch stream on the shared
	// HTTP/2 connection. Once connected, connections are active while both
	// stream gauges and provider in-flight RPC counts stay at zero.
	require.Eventually(t, func() bool {
		providerConns, pErr := gatherGauge(reg, "dubbo_provider_triple_connections_active")
		consumerConns, cErr := gatherGauge(reg, "dubbo_consumer_triple_connections_active")
		return pErr == nil && cErr == nil && providerConns == 1 && consumerConns == 1
	}, 5*time.Second, 20*time.Millisecond)

	assert.Zero(t, mustGatherGauge(t, reg, "dubbo_provider_triple_streams_active"))
	assert.Zero(t, mustGatherGauge(t, reg, "dubbo_consumer_triple_streams_active"))
	assertNoHealthRPCSeries(t, reg)
	assert.Zero(t, mustGatherProviderProcessing(t, reg, healthWatchTestInterface, "Ping"))

	// A real business call is counted while in flight and returns to zero once
	// done, even though the consumer's Health/Watch stream remains open.
	callDone := make(chan error, 1)
	resp := new(wrapperspb.StringValue)
	go func() {
		callCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		callDone <- conn.CallUnary(callCtx, []any{&emptypb.Empty{}}, resp, "Ping")
	}()

	select {
	case <-svc.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Ping handler")
	}

	require.Eventually(t, func() bool {
		processing, procErr := gatherProviderProcessing(reg, healthWatchTestInterface, "Ping")
		providerStreams, psErr := gatherGauge(reg, "dubbo_provider_triple_streams_active")
		consumerStreams, csErr := gatherGauge(reg, "dubbo_consumer_triple_streams_active")
		return procErr == nil && psErr == nil && csErr == nil &&
			processing == 1 && providerStreams == 1 && consumerStreams == 1
	}, 3*time.Second, 20*time.Millisecond)
	assertNoHealthRPCSeries(t, reg)

	releasePing()
	require.NoError(t, <-callDone)
	assert.Equal(t, "pong", resp.GetValue())

	require.Eventually(t, func() bool {
		processing, procErr := gatherProviderProcessing(reg, healthWatchTestInterface, "Ping")
		providerStreams, psErr := gatherGauge(reg, "dubbo_provider_triple_streams_active")
		consumerStreams, csErr := gatherGauge(reg, "dubbo_consumer_triple_streams_active")
		return procErr == nil && psErr == nil && csErr == nil &&
			processing == 0 && providerStreams == 0 && consumerStreams == 0
	}, 3*time.Second, 20*time.Millisecond)
	assertNoHealthRPCSeries(t, reg)
	assert.InDelta(t, 1.0, mustGatherGauge(t, reg, "dubbo_provider_triple_connections_active"), 0)
	assert.InDelta(t, 1.0, mustGatherGauge(t, reg, "dubbo_consumer_triple_connections_active"), 0)
}

func mustGatherGauge(t *testing.T, reg *prom.Registry, name string) float64 {
	t.Helper()
	v, err := gatherGauge(reg, name)
	require.NoError(t, err)
	return v
}

func gatherGauge(reg *prom.Registry, name string) (float64, error) {
	families, err := reg.Gather()
	if err != nil {
		return 0, err
	}
	for _, family := range families {
		if family.GetName() == name {
			var sum float64
			for _, m := range family.GetMetric() {
				if m.GetGauge() != nil {
					sum += m.GetGauge().GetValue()
				}
			}
			return sum, nil
		}
	}
	return 0, nil
}

func mustGatherProviderProcessing(t *testing.T, reg *prom.Registry, iface, method string) float64 {
	t.Helper()
	v, err := gatherProviderProcessing(reg, iface, method)
	require.NoError(t, err)
	return v
}

func gatherProviderProcessing(reg *prom.Registry, iface, method string) (float64, error) {
	families, err := reg.Gather()
	if err != nil {
		return 0, err
	}
	for _, family := range families {
		if family.GetName() != "dubbo_provider_requests_processing_total" {
			continue
		}
		for _, m := range family.GetMetric() {
			if hasLabel(m, "interface", iface) && hasLabel(m, "method", method) {
				return m.GetGauge().GetValue(), nil
			}
		}
	}
	return 0, nil
}

func assertNoHealthRPCSeries(t *testing.T, reg *prom.Registry) {
	t.Helper()
	families, err := reg.Gather()
	require.NoError(t, err)
	for _, family := range families {
		if family.GetName() != "dubbo_provider_requests_processing_total" && family.GetName() != "dubbo_provider_requests_total" {
			continue
		}
		for _, m := range family.GetMetric() {
			assert.False(t, hasLabel(m, "interface", constant.HealthCheckServiceInterface),
				"unexpected provider RPC metric %s for %s", family.GetName(), constant.HealthCheckServiceInterface)
		}
	}
}

func hasLabel(m *dto.Metric, name, want string) bool {
	for _, lp := range m.GetLabel() {
		if lp.GetName() == name && lp.GetValue() == want {
			return true
		}
	}
	return false
}
