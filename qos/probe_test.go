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

package qos

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

import (
	"github.com/dubbogo/gost/log/logger"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/global"
	"dubbo.apache.org/dubbo-go/v3/graceful_shutdown"
	"dubbo.apache.org/dubbo-go/v3/metrics/probe"
)

func freePort(t *testing.T) string {
	t.Helper()
	free, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	_, port, _ := net.SplitHostPort(free.Addr().String())
	require.NoError(t, free.Close())
	return port
}

// probeConfig is metrics.probe enabled on port with the default paths.
func probeConfig(port string) *probe.Config {
	return &probe.Config{
		Enabled:       true,
		Port:          port,
		LivenessPath:  "/live",
		ReadinessPath: "/ready",
		StartupPath:   "/startup",
	}
}

func TestServeProbeIgnoresDisabledProbe(t *testing.T) {
	resetStart(t)
	require.NoError(t, ServeProbe(nil))
	require.NoError(t, ServeProbe(&probe.Config{Port: freePort(t)}))
	assert.False(t, probeAttempted, "a disabled probe starts nothing")
}

func TestServeProbeSharesQosPort(t *testing.T) {
	resetStart(t)
	app := enabledApp("0")
	app.QosAnonymousAccessPermissionLevel = "NONE"
	require.NoError(t, Start(app, true, nil))
	port := strconv.Itoa(running.port())
	probe.UseInternalState()
	probe.SetReady(false)
	require.NoError(t, ServeProbe(&probe.Config{
		Enabled:       true,
		Port:          "0" + port, // compared as a number
		LivenessPath:  "/healthz",
		ReadinessPath: "/ready",
		StartupPath:   "/startup",
	}))
	assert.Nil(t, probeOnly, "the QoS server serves the probe paths, no other listener starts")
	base := "http://" + running.listener.Addr().String()
	code, body := httpGet(t, base+"/healthz")
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, "ok", body, "a probe path answers as on the probe server")
	code, body = httpGet(t, base+"/live")
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, "true", body, "/live is not a probe path here, so the QoS command answers")

	// Probe paths keep the probe server's contract, for every caller, also
	// with anonymous access NONE: its status codes and bodies, GET only, and
	// exact paths.
	foreign := "192.168.1.9"
	rec := serve(running, httptest.NewRequest(http.MethodGet, "/ready", nil), foreign)
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code, "/ready answers by the probe state")
	assert.NotEqual(t, "false", strings.TrimSpace(rec.Body.String()), "the probe handler answers, not the QoS command")
	assert.Empty(t, rec.Header().Get("Connection"), "a probe path keeps the probe server's headers")
	rec = serve(running, httptest.NewRequest(http.MethodPost, "/ready", nil), foreign)
	assert.Equal(t, http.StatusMethodNotAllowed, rec.Code)
	rec = serve(running, httptest.NewRequest(http.MethodGet, "/healthz", nil), foreign)
	assert.Equal(t, http.StatusOK, rec.Code)
	rec = serve(running, httptest.NewRequest(http.MethodGet, "/ready/x", nil), foreign)
	assert.Equal(t, http.StatusForbidden, rec.Code, "a sub-path is not a probe path")
	rec = serve(running, httptest.NewRequest(http.MethodGet, "/live", nil), foreign)
	assert.Equal(t, http.StatusForbidden, rec.Code, "/live is not a probe path in this config")
	rec = serve(running, httptest.NewRequest(http.MethodGet, "/version", nil), foreign)
	assert.Equal(t, http.StatusForbidden, rec.Code)
}

// TestServeProbeServesProbeByKind checks that a probe path runs the probe it
// is configured for, not the QoS command of the same name.
func TestServeProbeServesProbeByKind(t *testing.T) {
	resetStart(t)
	require.NoError(t, Start(enabledApp("0"), true, nil))
	cfg := &probe.Config{Enabled: true, Port: strconv.Itoa(running.port()), LivenessPath: "/ready", UseInternalState: true}
	require.NoError(t, ServeProbe(cfg)) // not ready until the server serves
	probe.SetReady(false)
	rec := serve(running, httptest.NewRequest(http.MethodGet, "/ready", nil), "192.168.1.9")
	assert.Equal(t, http.StatusOK, rec.Code, "the liveness probe answers, although the server is not ready")
	assert.Equal(t, "ok", rec.Body.String())
}

func TestServeProbeRejectsQosBoundToOneAddress(t *testing.T) {
	resetStart(t)
	app := enabledApp("0")
	app.QosHost = "127.0.0.1"
	require.NoError(t, Start(app, true, nil))
	port := strconv.Itoa(running.port())
	err := ServeProbe(&probe.Config{Enabled: true, Port: port, LivenessPath: "/healthz"})
	require.Error(t, err, "a QoS server bound to one address would hide the probes, and the probe port is taken")
	assert.Contains(t, err.Error(), "qos-host 127.0.0.1")
	assert.Nil(t, probeOnly)

	other := freePort(t)
	require.NoError(t, ServeProbe(probeConfig(other)), "a probe on another port is fine")
	require.NotNil(t, probeOnly)
	code, body := httpGet(t, "http://127.0.0.1:"+other+"/live")
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, "ok", body)
}

// TestServeProbeWithoutQos covers metrics.probe with QoS off: a QoS server
// serves the probe paths alone, and no QoS command is reachable.
func TestServeProbeWithoutQos(t *testing.T) {
	resetStart(t)
	port := freePort(t)
	require.NoError(t, ServeProbe(probeConfig(port)))
	require.NotNil(t, probeOnly)
	assert.Nil(t, running, "the QoS server stays off")
	base := "http://127.0.0.1:" + port

	code, body := httpGet(t, base+"/live")
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, "ok", body)
	for _, path := range []string{"/version", "/help", "/ready/x", "/"} {
		code, body = httpGet(t, base+path)
		assert.Equal(t, http.StatusNotFound, code, path)
		assert.Equal(t, "404 page not found\n", body, "%s answers the probe server's 404", path)
	}

	first := probeOnly
	require.NoError(t, ServeProbe(probeConfig(freePort(t))))
	assert.Same(t, first, probeOnly, "the probe listener starts once per process, as the probe server did")
}

// TestServeProbeOnOtherPortThanQos covers QoS and metrics.probe on different
// ports: each port keeps its own contract.
func TestServeProbeOnOtherPortThanQos(t *testing.T) {
	resetStart(t)
	require.NoError(t, Start(enabledApp("0"), true, nil))
	probePort := freePort(t)
	require.NoError(t, ServeProbe(probeConfig(probePort)))
	require.NotNil(t, probeOnly)
	qosBase := "http://" + running.listener.Addr().String()
	probeBase := "http://127.0.0.1:" + probePort

	code, body := httpGet(t, qosBase+"/live")
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, "true", body, "the QoS port answers with the QoS command")
	code, _ = httpGet(t, qosBase+"/version")
	assert.Equal(t, http.StatusOK, code)

	code, body = httpGet(t, probeBase+"/live")
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, "ok", body, "the probe port answers as the probe server")
	code, _ = httpGet(t, probeBase+"/version")
	assert.Equal(t, http.StatusNotFound, code, "the probe port serves no QoS command")
}

func TestServeProbeBindFailureIsLogged(t *testing.T) {
	occupied, err := net.Listen("tcp", ":0")
	require.NoError(t, err)
	defer occupied.Close()
	_, port, _ := net.SplitHostPort(occupied.Addr().String())

	resetStart(t)
	require.NoError(t, ServeProbe(probeConfig(port)), "as on the probe server, a busy port does not fail the server")
	assert.Nil(t, probeOnly)
}

// TestServeProbeMatchesProbeServer sends the same requests to the standalone
// probe server and to the QoS listener that replaces it, and expects the same
// answers. It runs in a child process, since the probe server starts once per
// process.
func TestServeProbeMatchesProbeServer(t *testing.T) {
	if os.Getenv("QOS_TEST_PROBE_MATCH_CHILD") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestServeProbeMatchesProbeServer$", "-test.count=1")
		cmd.Env = append(os.Environ(), "QOS_TEST_PROBE_MATCH_CHILD=1")
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "child process:\n%s", out)
		return
	}
	cfg := func(port string) *probe.Config {
		return &probe.Config{
			Enabled:          true,
			Port:             port,
			LivenessPath:     "/healthz",
			ReadinessPath:    "/readyz",
			StartupPath:      "/startup",
			UseInternalState: true,
		}
	}
	legacyPort, qosPort := freePort(t), freePort(t)
	probe.Init(cfg(legacyPort))
	require.NoError(t, ServeProbe(cfg(qosPort)))
	require.Eventually(t, func() bool {
		conn, err := net.Dial("tcp", "127.0.0.1:"+legacyPort)
		if err == nil {
			_ = conn.Close()
		}
		return err == nil
	}, 5*time.Second, 10*time.Millisecond, "the probe server listens")

	var failing atomic.Bool
	probe.RegisterLiveness("qos-test-match", func(context.Context) error {
		if failing.Load() {
			return fmt.Errorf("broken")
		}
		return nil
	})

	answer := func(port, method, path string) string {
		req, err := http.NewRequest(method, "http://127.0.0.1:"+port+path, nil)
		require.NoError(t, err)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return strings.Join([]string{resp.Status, resp.Header.Get("Content-Type"), resp.Header.Get("X-Content-Type-Options"),
			resp.Header.Get("Connection"), resp.Header.Get("Content-Length"), string(body)}, "|")
	}
	compare := func(state string) {
		for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost} {
			for _, path := range []string{"/healthz", "/readyz", "/startup", "/live", "/ready", "/readyz/x", "/healthz?verbose", "/"} {
				assert.Equal(t, answer(legacyPort, method, path), answer(qosPort, method, path), "%s: %s %s", state, method, path)
			}
		}
	}

	probe.SetStartupComplete(false)
	probe.SetReady(false)
	compare("starting")
	probe.SetStartupComplete(true)
	probe.SetReady(true)
	compare("ready")
	failing.Store(true)
	compare("liveness failing")
	failing.Store(false)
	probe.SetReady(false)
	compare("shutting down")
}

type warnRecorder struct {
	logger.Logger
	mu    sync.Mutex
	warns []string
}

func (r *warnRecorder) Warnf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.warns = append(r.warns, fmt.Sprintf(format, args...))
}

func TestServeProbeWarnsDeprecationOnce(t *testing.T) {
	resetStart(t)
	probeDeprecation = sync.Once{}
	prev := logger.GetLogger()
	rec := &warnRecorder{Logger: prev}
	logger.SetLogger(rec)
	t.Cleanup(func() { logger.SetLogger(prev) })

	require.NoError(t, ServeProbe(nil))
	require.NoError(t, ServeProbe(probeConfig(freePort(t))))
	require.NoError(t, ServeProbe(probeConfig(freePort(t))))

	rec.mu.Lock()
	defer rec.mu.Unlock()
	var deprecations int
	for _, w := range rec.warns {
		if strings.Contains(w, "metrics.probe is deprecated") {
			deprecations++
		}
	}
	assert.Equal(t, 1, deprecations, "warnings: %q", rec.warns)
}

// TestShutdownFlipsReadiness runs a real graceful shutdown, once per process,
// in a child process: with QoS and metrics.probe on different ports, both
// answer not ready while the shutdown drains, and both listeners stop at its
// end.
func TestShutdownFlipsReadiness(t *testing.T) {
	if os.Getenv("QOS_TEST_PROBE_SHUTDOWN_CHILD") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestShutdownFlipsReadiness$", "-test.count=1")
		cmd.Env = append(os.Environ(), "QOS_TEST_PROBE_SHUTDOWN_CHILD=1")
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "child process:\n%s", out)
		return
	}
	graceful_shutdown.Init(graceful_shutdown.WithoutInternalSignal(), graceful_shutdown.SetShutdownConfig(&global.ShutdownConfig{
		ConsumerUpdateWaitTime: "0s",
		StepTimeout:            "1s",
	}))
	probePort := freePort(t)
	qosBase, probeBase := "", "http://127.0.0.1:"+probePort
	var draining []string
	// Registered first, so it runs before the listeners stop.
	extension.AddCustomShutdownCallback(func() {
		for _, url := range []string{qosBase + "/ready", probeBase + "/ready", qosBase + "/startup"} {
			resp, err := http.Get(url)
			if err != nil {
				draining = append(draining, err.Error())
				continue
			}
			_ = resp.Body.Close()
			draining = append(draining, resp.Status)
		}
	})
	require.NoError(t, Start(enabledApp("0"), true, nil))
	qosBase = "http://" + running.listener.Addr().String()
	cfg := probeConfig(probePort)
	cfg.UseInternalState = true
	require.NoError(t, ServeProbe(cfg))
	probe.SetStartupComplete(true)
	probe.SetReady(true)
	code, _ := httpGet(t, qosBase+"/ready")
	require.Equal(t, http.StatusOK, code)
	code, _ = httpGet(t, probeBase+"/ready")
	require.Equal(t, http.StatusOK, code)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	require.NoError(t, graceful_shutdown.Shutdown(ctx))
	assert.Equal(t, []string{"503 Service Unavailable", "503 Service Unavailable", "200 OK"}, draining,
		"readiness turns false at the start of the shutdown, startup stays complete")
	for _, addr := range []string{running.listener.Addr().String(), "127.0.0.1:" + probePort} {
		_, err := net.DialTimeout("tcp", addr, time.Second)
		require.Error(t, err, "%s stops with graceful shutdown", addr)
	}

	probeAttempted, probeOnly = false, nil
	port := freePort(t)
	require.NoError(t, ServeProbe(probeConfig(port)))
	assert.Nil(t, probeOnly, "a probe listener started after shutdown would never stop, so none starts")
	_, err := net.DialTimeout("tcp", "127.0.0.1:"+port, time.Second)
	assert.Error(t, err)
}
