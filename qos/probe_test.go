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
	"errors"
	"fmt"
	"io"
	"maps"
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
	"dubbo.apache.org/dubbo-go/v3/internal/probestart"
	"dubbo.apache.org/dubbo-go/v3/metrics/probe"
)

// freePorts returns n distinct ports that were free on every interface. They
// are held until all are picked, so no two are the same.
func freePorts(t *testing.T, n int) []string {
	t.Helper()
	ports := make([]string, 0, n)
	for range n {
		free, err := net.Listen("tcp", ":0")
		require.NoError(t, err)
		defer free.Close()
		ports = append(ports, strconv.Itoa(free.Addr().(*net.TCPAddr).Port))
	}
	return ports
}

func freePort(t *testing.T) string {
	t.Helper()
	return freePorts(t, 1)[0]
}

// inChildren runs test in a child process for each mode, since QoS, the
// probe listener, internal state and graceful shutdown are once per process.
// In the child it returns the mode to run; in the parent it returns "".
func inChildren(t *testing.T, modes ...string) string {
	t.Helper()
	const env = "QOS_TEST_CHILD"
	name := t.Name()
	if value := os.Getenv(env); value != "" {
		test, mode, _ := strings.Cut(value, ":")
		require.Equal(t, name, test)
		return mode
	}
	for _, mode := range modes {
		t.Run(mode, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^"+name+"$", "-test.count=1")
			cmd.Env = append(os.Environ(), env+"="+name+":"+mode)
			out, err := cmd.CombinedOutput()
			require.NoError(t, err, "child process:\n%s", out)
		})
	}
	return ""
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

// failingLiveness registers a liveness check that fails while the returned
// flag is set.
func failingLiveness(t *testing.T) *atomic.Bool {
	t.Helper()
	failing := &atomic.Bool{}
	probe.RegisterLiveness("qos-test-"+t.Name(), func(context.Context) error {
		if failing.Load() {
			return errors.New("broken")
		}
		return nil
	})
	t.Cleanup(func() { failing.Store(false) })
	return failing
}

func TestServeProbeIgnoresDisabledProbe(t *testing.T) {
	resetStart(t)
	require.NoError(t, ServeProbe(nil))
	require.NoError(t, ServeProbe(&probe.Config{Port: freePort(t)}))
	assert.True(t, probestart.Do(func() {}), "a disabled probe starts nothing")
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

	failing := failingLiveness(t)
	failing.Store(true)
	code, body = httpGet(t, base+"/healthz")
	assert.Equal(t, http.StatusServiceUnavailable, code, "a registered check drives the probe path")
	assert.Contains(t, body, "broken")
	code, body = httpGet(t, base+"/live")
	assert.Equal(t, http.StatusServiceUnavailable, code, "and the QoS command on the same port")
	assert.Equal(t, "false", body)
	failing.Store(false)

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
	require.NoError(t, ServeProbe(cfg))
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

// TestServeProbeWithoutQos covers metrics.probe with QoS off: a listener
// serves the probe paths alone, and no QoS command is reachable.
func TestServeProbeWithoutQos(t *testing.T) {
	resetStart(t)
	ports := freePorts(t, 2)
	require.NoError(t, ServeProbe(probeConfig(ports[0])))
	require.NotNil(t, probeOnly)
	assert.Nil(t, running, "the QoS server stays off")
	base := "http://127.0.0.1:" + ports[0]

	code, body := httpGet(t, base+"/live")
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, "ok", body)
	for _, path := range []string{"/version", "/help", "/ready/x", "/"} {
		code, body = httpGet(t, base+path)
		assert.Equal(t, http.StatusNotFound, code, path)
		assert.Equal(t, "404 page not found\n", body, "%s answers the probe server's 404", path)
	}

	first := probeOnly
	require.NoError(t, ServeProbe(probeConfig(ports[1])))
	assert.Same(t, first, probeOnly, "the probe listener starts once per process, as the probe server did")
}

// TestServeProbeOnOtherPortThanQos covers QoS and metrics.probe on different
// ports: each port keeps its own contract, and registered checks drive both.
func TestServeProbeOnOtherPortThanQos(t *testing.T) {
	resetStart(t)
	require.NoError(t, Start(enabledApp("0"), true, nil))
	probePort := freePort(t) // picked while QoS holds its port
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

	failingLiveness(t).Store(true)
	code, body = httpGet(t, qosBase+"/live")
	assert.Equal(t, http.StatusServiceUnavailable, code, "a registered check drives the QoS command")
	assert.Equal(t, "false", body)
	code, body = httpGet(t, probeBase+"/live")
	assert.Equal(t, http.StatusServiceUnavailable, code, "and the probe path")
	assert.Equal(t, "probe qos-test-"+t.Name()+": broken\n", body)
}

func TestServeProbeBindFailureIsLogged(t *testing.T) {
	occupied, err := net.Listen("tcp", ":0")
	require.NoError(t, err)
	defer occupied.Close()
	_, port, _ := net.SplitHostPort(occupied.Addr().String())

	resetStart(t)
	rec := recordLogs(t)
	require.NoError(t, ServeProbe(probeConfig(port)), "as on the probe server, a busy port does not fail the server")
	assert.Nil(t, probeOnly)
	errs := rec.snapshot()
	require.Len(t, errs.errors, 1)
	assert.Contains(t, errs.errors[0], "[Metrics][Probe] probe server stopped")
	assert.Contains(t, errs.errors[0], port)
}

// TestServeProbeMatchesProbeServer sends the same requests to the standalone
// probe server and to the listener that replaces it, and expects the same
// answers.
func TestServeProbeMatchesProbeServer(t *testing.T) {
	if inChildren(t, "compare") == "" {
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
	ports := freePorts(t, 2)
	legacyPort, qosPort := ports[0], ports[1]
	probe.Init(cfg(legacyPort))
	probestart.Reset() // the listener replacing the probe server starts too
	require.NoError(t, ServeProbe(cfg(qosPort)))
	require.Eventually(t, func() bool {
		conn, err := net.Dial("tcp", "127.0.0.1:"+legacyPort)
		if err == nil {
			_ = conn.Close()
		}
		return err == nil
	}, 5*time.Second, 10*time.Millisecond, "the probe server listens")
	failing := failingLiveness(t)

	answer := func(port, method, path string, header http.Header) string {
		req, err := http.NewRequest(method, "http://127.0.0.1:"+port+path, nil)
		require.NoError(t, err)
		maps.Copy(req.Header, header)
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
				assert.Equal(t, answer(legacyPort, method, path, nil), answer(qosPort, method, path, nil), "%s: %s %s", state, method, path)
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

	// The listener keeps the probe server's HTTP limits: a probe with large
	// headers is answered, not refused with 431.
	for _, size := range []int{16 << 10, 100 << 10, 900 << 10} {
		header := http.Header{"X-Probe-Padding": {strings.Repeat("x", size)}}
		legacy := answer(legacyPort, http.MethodGet, "/healthz", header)
		assert.True(t, strings.HasPrefix(legacy, "200 OK|"), "%d bytes of headers: %s", size, legacy)
		assert.Equal(t, legacy, answer(qosPort, http.MethodGet, "/healthz", header), "%d bytes of headers", size)
	}

	probe.SetReady(false)
	compare("shutting down")
}

type logRecorder struct {
	logger.Logger
	mu     sync.Mutex
	warns  []string
	errors []string
}

func (r *logRecorder) Warnf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.warns = append(r.warns, fmt.Sprintf(format, args...))
}

func (r *logRecorder) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

type recordedLogs struct{ warns, errors []string }

func (r *logRecorder) snapshot() recordedLogs {
	r.mu.Lock()
	defer r.mu.Unlock()
	return recordedLogs{warns: append([]string{}, r.warns...), errors: append([]string{}, r.errors...)}
}

func recordLogs(t *testing.T) *logRecorder {
	t.Helper()
	prev := logger.GetLogger()
	rec := &logRecorder{Logger: prev}
	logger.SetLogger(rec)
	t.Cleanup(func() { logger.SetLogger(prev) })
	return rec
}

func TestServeProbeWarnsDeprecationOnce(t *testing.T) {
	resetStart(t)
	rec := recordLogs(t)

	ports := freePorts(t, 2)
	require.NoError(t, ServeProbe(nil))
	require.NoError(t, ServeProbe(probeConfig(ports[0])))
	require.NoError(t, ServeProbe(probeConfig(ports[1])))

	var deprecations []string
	for _, w := range rec.snapshot().warns {
		if strings.Contains(w, "metrics.probe is deprecated") {
			deprecations = append(deprecations, w)
		}
	}
	require.Len(t, deprecations, 1)
	assert.True(t, strings.HasPrefix(deprecations[0], "[Metrics][Probe] "))
	for _, hint := range []string{"dubbo.application.qos-enable", "dubbo.WithQos(qos.WithEnabled())", `"true" or "false"`, "custom paths"} {
		assert.Contains(t, deprecations[0], hint)
	}
}

// TestUseServerState checks that the QoS commands report the server's state
// whether QoS starts before or after a server asks for it.
func TestUseServerState(t *testing.T) {
	mode := inChildren(t, "qos first", "server first")
	if mode == "" {
		return
	}
	if mode == "server first" {
		UseServerState()
	}
	require.NoError(t, Start(enabledApp("0"), false, nil))
	if mode == "qos first" {
		UseServerState()
	}
	base := "http://" + running.listener.Addr().String()
	for _, path := range []string{"/ready", "/startup"} {
		code, body := httpGet(t, base+path)
		assert.Equal(t, http.StatusServiceUnavailable, code, "%s before the server serves", path)
		assert.Equal(t, "false", body)
	}
	probe.SetStartupComplete(true)
	probe.SetReady(true)
	code, body := httpGet(t, base+"/ready")
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, "true", body)
}

// TestShutdownFlipsReadiness runs a real graceful shutdown in each mode that
// serves the probe paths: both QoS and the probe paths answer not ready while
// the shutdown drains, and every listener stops at its end.
func TestShutdownFlipsReadiness(t *testing.T) {
	mode := inChildren(t, "probe only", "shared port", "different ports")
	if mode == "" {
		return
	}
	graceful_shutdown.Init(graceful_shutdown.WithoutInternalSignal(), graceful_shutdown.SetShutdownConfig(&global.ShutdownConfig{
		ConsumerUpdateWaitTime: "0s",
		StepTimeout:            "1s",
	}))
	// probes are the paths to check while draining, with the expected status.
	probes := map[string]int{}
	draining := map[string]int{}
	// Registered first, so it runs before the listeners stop.
	extension.AddCustomShutdownCallback(func() {
		for url := range probes {
			resp, err := http.Get(url)
			if err != nil {
				draining[url] = -1
				continue
			}
			_ = resp.Body.Close()
			draining[url] = resp.StatusCode
		}
	})

	var addrs []string
	cfg := &probe.Config{Enabled: true, LivenessPath: "/healthz", ReadinessPath: "/readyz", StartupPath: "/startupz", UseInternalState: true}
	switch mode {
	case "probe only":
		cfg.Port = freePort(t)
	case "shared port":
		require.NoError(t, Start(enabledApp("0"), true, nil))
		UseServerState()
		cfg.Port = strconv.Itoa(running.port())
	case "different ports":
		require.NoError(t, Start(enabledApp("0"), true, nil))
		UseServerState()
		cfg.Port = freePort(t) // picked while QoS holds its port
	}
	require.NoError(t, ServeProbe(cfg))
	probeBase := "http://127.0.0.1:" + cfg.Port
	addrs = append(addrs, "127.0.0.1:"+cfg.Port)
	probes[probeBase+"/readyz"] = http.StatusServiceUnavailable
	probes[probeBase+"/healthz"] = http.StatusOK
	probes[probeBase+"/startupz"] = http.StatusOK
	if running != nil {
		qosBase := "http://" + running.listener.Addr().String()
		addrs = append(addrs, running.listener.Addr().String())
		probes[qosBase+"/ready"] = http.StatusServiceUnavailable
		probes[qosBase+"/live"] = http.StatusOK
		probes[qosBase+"/startup"] = http.StatusOK
	}
	assert.Equal(t, mode == "probe only" || mode == "different ports", probeOnly != nil)

	probe.SetStartupComplete(true)
	probe.SetReady(true)
	for url := range probes {
		code, _ := httpGet(t, url)
		require.Equal(t, http.StatusOK, code, "%s before the shutdown", url)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	require.NoError(t, graceful_shutdown.Shutdown(ctx))
	assert.Equal(t, probes, draining, "readiness turns false at the start of the shutdown, liveness and startup stay")
	for _, addr := range addrs {
		_, err := net.DialTimeout("tcp", addr, time.Second)
		require.Error(t, err, "%s stops with graceful shutdown", addr)
	}

	probeOnly = nil
	probestart.Reset()
	port := freePort(t)
	require.NoError(t, ServeProbe(probeConfig(port)))
	assert.Nil(t, probeOnly, "a probe listener started after shutdown would never stop, so none starts")
	_, err := net.DialTimeout("tcp", "127.0.0.1:"+port, time.Second)
	assert.Error(t, err)
}

// TestServeProbeRejectsSamePathForTwoProbes covers two probes on one path,
// which the probe server could not serve either: the server fails with an
// error, on the probe-only listener and on the QoS port, and nothing starts.
func TestServeProbeRejectsSamePathForTwoProbes(t *testing.T) {
	samePath := func(port string) *probe.Config {
		return &probe.Config{Enabled: true, Port: port, LivenessPath: "/health", ReadinessPath: "/health", StartupPath: "/startup"}
	}
	const want = "metrics.probe.liveness-path and metrics.probe.readiness-path are both /health"

	resetStart(t)
	err := ServeProbe(samePath(freePort(t)))
	require.Error(t, err)
	assert.Contains(t, err.Error(), want)
	assert.Nil(t, probeOnly, "no probe-only listener starts")

	require.NoError(t, Start(enabledApp("0"), true, nil))
	port := strconv.Itoa(running.port())
	err = ServeProbe(samePath(port))
	require.Error(t, err)
	assert.Contains(t, err.Error(), want)
	code, body := httpGet(t, "http://127.0.0.1:"+port+"/health")
	assert.Equal(t, http.StatusNotFound, code, "the QoS port serves no probe path")
	assert.Empty(t, body)

	resetStart(t)
	port = freePort(t)
	err = Start(enabledApp(port), true, samePath(port))
	require.Error(t, err, "a server fails before the QoS port is bound")
	assert.Contains(t, err.Error(), want)
	assert.Nil(t, running)
	require.NoError(t, Start(enabledApp(port), false, samePath(port)), "a client does not serve the probe paths")
	assert.NotNil(t, running)
}

// TestServeProbeSharesStartWithInit covers a user who calls probe.Init and
// also enables metrics.probe: the first decides, the later one does nothing,
// and the deprecation is logged once.
func TestServeProbeSharesStartWithInit(t *testing.T) {
	mode := inChildren(t, "init first", "serve first")
	if mode == "" {
		return
	}
	rec := recordLogs(t)
	ports := freePorts(t, 2)
	initPort, servePort := ports[0], ports[1]
	userCfg := probeConfig(initPort)
	userCfg.LivenessPath = "/user-live"
	listening := func(port string) bool {
		conn, err := net.DialTimeout("tcp", "127.0.0.1:"+port, 200*time.Millisecond)
		if err == nil {
			_ = conn.Close()
		}
		return err == nil
	}

	if mode == "init first" {
		probe.Init(userCfg)
		require.Eventually(t, func() bool { return listening(initPort) }, 5*time.Second, 10*time.Millisecond)
		require.NoError(t, ServeProbe(probeConfig(servePort)))
		assert.Nil(t, probeOnly, "metrics.probe starts nothing after probe.Init")
		assert.False(t, listening(servePort))
		code, body := httpGet(t, "http://127.0.0.1:"+initPort+"/user-live")
		assert.Equal(t, http.StatusOK, code, "probe.Init's paths are served")
		assert.Equal(t, "ok", body)
	} else {
		require.NoError(t, ServeProbe(probeConfig(servePort)))
		require.NotNil(t, probeOnly)
		probe.Init(userCfg)
		time.Sleep(100 * time.Millisecond)
		assert.False(t, listening(initPort), "probe.Init starts nothing after metrics.probe")
		code, _ := httpGet(t, "http://127.0.0.1:"+servePort+"/live")
		assert.Equal(t, http.StatusOK, code)
	}

	logs := rec.snapshot()
	assert.Empty(t, logs.errors, "no listener fails to bind")
	var deprecations int
	for _, w := range logs.warns {
		if strings.Contains(w, "metrics.probe is deprecated") {
			deprecations++
		}
	}
	assert.Equal(t, 1, deprecations, "the deprecation is logged once for both")
}
