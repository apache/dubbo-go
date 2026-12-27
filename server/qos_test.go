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

package server

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

import (
	gostlogger "github.com/dubbogo/gost/log/logger"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/client"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/global"
	"dubbo.apache.org/dubbo-go/v3/graceful_shutdown"
	"dubbo.apache.org/dubbo-go/v3/metrics/probe"
	"dubbo.apache.org/dubbo-go/v3/qos"
)

// freeTestPorts returns n distinct ports that were free on every interface.
// They are held until all are picked, so no two are the same.
func freeTestPorts(t *testing.T, n int) []string {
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

func getTestPath(t *testing.T, port, path string) (int, string) {
	t.Helper()
	resp, err := http.Get("http://127.0.0.1:" + port + path)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(body)
}

func qosApp(port string) *global.ApplicationConfig {
	enabled := true
	app := global.DefaultApplicationConfig()
	app.QosEnable, app.QosPort = &enabled, port
	return app
}

func probeMetrics(probeCfg *global.ProbeConfig) *global.MetricsConfig {
	enabled := true
	probeCfg.Enabled = &enabled
	metrics := global.DefaultMetricsConfig()
	metrics.Probe = probeCfg
	return metrics
}

// captureErrorLogger records the errors logged during a test.
type captureErrorLogger struct {
	gostlogger.Logger
	mu     sync.Mutex
	errors []string
}

func (l *captureErrorLogger) Errorf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.errors = append(l.errors, format)
}

func (l *captureErrorLogger) bindErrors() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var found []string
	for _, e := range l.errors {
		if strings.Contains(e, "probe server stopped") {
			found = append(found, e)
		}
	}
	return found
}

func captureErrors(t *testing.T) *captureErrorLogger {
	t.Helper()
	prev := gostlogger.GetLogger()
	capture := &captureErrorLogger{Logger: prev}
	gostlogger.SetLogger(capture)
	t.Cleanup(func() { gostlogger.SetLogger(prev) })
	return capture
}

func listening(port string) bool {
	conn, err := net.DialTimeout("tcp", "127.0.0.1:"+port, 200*time.Millisecond)
	if err == nil {
		_ = conn.Close()
	}
	return err == nil
}

// userProbeInit starts the probe server as a user calling probe.Init does,
// and waits for it when it starts.
func userProbeInit(t *testing.T, port string, useInternalState bool, wantListening bool) {
	t.Helper()
	probe.Init(&probe.Config{
		Enabled:          true,
		Port:             port,
		LivenessPath:     "/live",
		ReadinessPath:    "/ready",
		StartupPath:      "/startup",
		UseInternalState: useInternalState,
	})
	if wantListening {
		require.Eventually(t, func() bool { return listening(port) }, 5*time.Second, 10*time.Millisecond)
	} else {
		time.Sleep(100 * time.Millisecond)
		require.False(t, listening(port), "probe.Init starts nothing after metrics.probe")
	}
}

// TestNewServerQosAndProbeCombinations checks what a server serves for each
// combination of QoS and metrics.probe. Each runs in a child process, since
// QoS, the probe listener, internal state and graceful shutdown are once per
// process.
func TestNewServerQosAndProbeCombinations(t *testing.T) {
	cases := map[string]func(t *testing.T){
		"both off": func(t *testing.T) {
			_, err := NewServer()
			require.NoError(t, err)
			assert.False(t, qos.Running())
		},
		"qos only": func(t *testing.T) {
			port := freeTestPorts(t, 1)[0]
			_, err := NewServer(SetServerApplication(qosApp(port)))
			require.NoError(t, err)
			code, body := getTestPath(t, port, "/ready")
			assert.Equal(t, http.StatusServiceUnavailable, code, "not ready before the server serves")
			assert.Equal(t, "false", body)
			code, body = getTestPath(t, port, "/live")
			assert.Equal(t, http.StatusOK, code)
			assert.Equal(t, "true", body)
		},
		"probe only": func(t *testing.T) {
			port := freeTestPorts(t, 1)[0]
			_, err := NewServer(SetServerMetrics(probeMetrics(&global.ProbeConfig{Port: port})))
			require.NoError(t, err)
			assert.False(t, qos.Running(), "metrics.probe does not turn the QoS commands on")
			code, body := getTestPath(t, port, "/live")
			assert.Equal(t, http.StatusOK, code)
			assert.Equal(t, "ok", body)
			code, _ = getTestPath(t, port, "/ready")
			assert.Equal(t, http.StatusServiceUnavailable, code, "not ready before the server serves")
			code, _ = getTestPath(t, port, "/startup")
			assert.Equal(t, http.StatusServiceUnavailable, code, "not started before the server serves")
			code, body = getTestPath(t, port, "/version")
			assert.Equal(t, http.StatusNotFound, code)
			assert.Equal(t, "404 page not found\n", body, "the probe port answers other paths as before")
		},
		"qos and probe on the same port": func(t *testing.T) {
			port := freeTestPorts(t, 1)[0]
			_, err := NewServer(SetServerApplication(qosApp(port)),
				SetServerMetrics(probeMetrics(&global.ProbeConfig{Port: port, LivenessPath: "/healthz"})))
			require.NoError(t, err)
			code, body := getTestPath(t, port, "/healthz")
			assert.Equal(t, http.StatusOK, code)
			assert.Equal(t, "ok", body, "the probe path is served on the QoS port")
			code, body = getTestPath(t, port, "/ready")
			assert.Equal(t, http.StatusServiceUnavailable, code, "not ready before the server serves")
			assert.NotEqual(t, "false", body, "answered by the probe handler, as on the probe server")
			code, body = getTestPath(t, port, "/live")
			assert.Equal(t, http.StatusOK, code)
			assert.Equal(t, "true", body, "/live is not a probe path here, so the QoS command answers")
			code, _ = getTestPath(t, port, "/version")
			assert.Equal(t, http.StatusOK, code)
		},
		"qos and probe on different ports": func(t *testing.T) {
			ports := freeTestPorts(t, 2)
			qosPort, probePort := ports[0], ports[1]
			_, err := NewServer(SetServerApplication(qosApp(qosPort)),
				SetServerMetrics(probeMetrics(&global.ProbeConfig{Port: probePort})))
			require.NoError(t, err)
			code, body := getTestPath(t, qosPort, "/live")
			assert.Equal(t, http.StatusOK, code)
			assert.Equal(t, "true", body, "the QoS port answers with the QoS command")
			code, _ = getTestPath(t, qosPort, "/version")
			assert.Equal(t, http.StatusOK, code)
			code, body = getTestPath(t, probePort, "/live")
			assert.Equal(t, http.StatusOK, code)
			assert.Equal(t, "ok", body, "the probe port answers as before")
			code, _ = getTestPath(t, probePort, "/version")
			assert.Equal(t, http.StatusNotFound, code, "the probe port serves no QoS command")
		},
		// A QoS server a client starts reports the server's state, while the
		// server's own configuration leaves QoS off, whichever starts first.
		"client qos before server": func(t *testing.T) {
			port := freeTestPorts(t, 1)[0]
			_, err := client.NewClient(client.SetClientApplication(qosApp(port)))
			require.NoError(t, err)
			_, err = NewServer()
			require.NoError(t, err)
			code, body := getTestPath(t, port, "/ready")
			assert.Equal(t, http.StatusServiceUnavailable, code, "not ready before the server serves")
			assert.Equal(t, "false", body)
		},
		"client qos after server": func(t *testing.T) {
			port := freeTestPorts(t, 1)[0]
			_, err := NewServer()
			require.NoError(t, err)
			_, err = client.NewClient(client.SetClientApplication(qosApp(port)))
			require.NoError(t, err)
			require.True(t, qos.Running())
			code, body := getTestPath(t, port, "/ready")
			assert.Equal(t, http.StatusServiceUnavailable, code, "not ready before the server serves")
			assert.Equal(t, "false", body)
			code, body = getTestPath(t, port, "/startup")
			assert.Equal(t, http.StatusServiceUnavailable, code, "not started before the server serves")
			assert.Equal(t, "false", body)
		},
		"client qos after server without internal state": func(t *testing.T) {
			port := freeTestPorts(t, 1)[0]
			internal := false
			metrics := global.DefaultMetricsConfig()
			metrics.Probe = &global.ProbeConfig{UseInternalState: &internal}
			_, err := NewServer(SetServerMetrics(metrics))
			require.NoError(t, err)
			_, err = client.NewClient(client.SetClientApplication(qosApp(port)))
			require.NoError(t, err)
			code, body := getTestPath(t, port, "/ready")
			assert.Equal(t, http.StatusOK, code, "use-internal-state false leaves only the registered checks")
			assert.Equal(t, "true", body)
		},
		// A user who calls probe.Init and also enables metrics.probe: the
		// first decides the port, the paths and use-internal-state, as in
		// the release, with no second listener and no bind error.
		"user probe.Init before NewServer on the same port": func(t *testing.T) {
			capture := captureErrors(t)
			port := freeTestPorts(t, 1)[0]
			userProbeInit(t, port, true, true)
			_, err := NewServer(SetServerMetrics(probeMetrics(&global.ProbeConfig{Port: port, LivenessPath: "/healthz"})))
			require.NoError(t, err)
			code, body := getTestPath(t, port, "/live")
			assert.Equal(t, http.StatusOK, code, "the user's paths are served")
			assert.Equal(t, "ok", body)
			code, _ = getTestPath(t, port, "/healthz")
			assert.Equal(t, http.StatusNotFound, code, "metrics.probe's paths are not")
			assert.Empty(t, capture.bindErrors())
		},
		"user probe.Init before NewServer on another port": func(t *testing.T) {
			capture := captureErrors(t)
			ports := freeTestPorts(t, 2)
			userProbeInit(t, ports[0], true, true)
			_, err := NewServer(SetServerMetrics(probeMetrics(&global.ProbeConfig{Port: ports[1]})))
			require.NoError(t, err)
			assert.False(t, listening(ports[1]), "metrics.probe opens no second port")
			code, _ := getTestPath(t, ports[0], "/live")
			assert.Equal(t, http.StatusOK, code)
			assert.Empty(t, capture.bindErrors())
		},
		"user probe.Init after NewServer on another port": func(t *testing.T) {
			capture := captureErrors(t)
			ports := freeTestPorts(t, 2)
			_, err := NewServer(SetServerMetrics(probeMetrics(&global.ProbeConfig{Port: ports[1]})))
			require.NoError(t, err)
			userProbeInit(t, ports[0], true, false)
			code, body := getTestPath(t, ports[1], "/live")
			assert.Equal(t, http.StatusOK, code)
			assert.Equal(t, "ok", body)
			assert.Empty(t, capture.bindErrors())
		},
		"user probe.Init without internal state, metrics.probe with it": func(t *testing.T) {
			capture := captureErrors(t)
			port := freeTestPorts(t, 1)[0]
			userProbeInit(t, port, false, true)
			_, err := NewServer(SetServerMetrics(probeMetrics(&global.ProbeConfig{Port: port})))
			require.NoError(t, err)
			for _, path := range []string{"/ready", "/startup"} {
				code, body := getTestPath(t, port, path)
				assert.Equal(t, http.StatusOK, code, "%s follows the user's use-internal-state false", path)
				assert.Equal(t, "ok", body)
			}
			assert.Empty(t, capture.bindErrors())
		},
		"user probe.Init with internal state, metrics.probe without it": func(t *testing.T) {
			capture := captureErrors(t)
			port := freeTestPorts(t, 1)[0]
			userProbeInit(t, port, true, true)
			internal := false
			_, err := NewServer(SetServerMetrics(probeMetrics(&global.ProbeConfig{Port: port, UseInternalState: &internal})))
			require.NoError(t, err)
			for _, path := range []string{"/ready", "/startup"} {
				code, _ := getTestPath(t, port, path)
				assert.Equal(t, http.StatusServiceUnavailable, code, "%s follows the user's use-internal-state true", path)
			}
			assert.Empty(t, capture.bindErrors())
		},
		"same path for two probes": func(t *testing.T) {
			port := freeTestPorts(t, 1)[0]
			_, err := NewServer(SetServerMetrics(probeMetrics(&global.ProbeConfig{
				Port: port, LivenessPath: "/health", ReadinessPath: "/health",
			})))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "metrics.probe.liveness-path and metrics.probe.readiness-path are both /health")
			assert.False(t, listening(port), "nothing listens")
		},
		"same path for two probes on the qos port": func(t *testing.T) {
			port := freeTestPorts(t, 1)[0]
			_, err := NewServer(SetServerApplication(qosApp(port)), SetServerMetrics(probeMetrics(&global.ProbeConfig{
				Port: port, ReadinessPath: "/health", StartupPath: "/health",
			})))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "metrics.probe.readiness-path and metrics.probe.startup-path are both /health")
			assert.False(t, listening(port), "the QoS server is not started")
		},
		// ServeContext turns ready on after export; canceling its context runs
		// graceful shutdown, which turns readiness off while it drains.
		"serve and cancel": func(t *testing.T) {
			ports := freeTestPorts(t, 2)
			qosPort, probePort := ports[0], ports[1]
			draining := map[string]int{}
			// Registered first, so it runs before the listeners stop.
			extension.AddCustomShutdownCallback(func() {
				for _, port := range ports {
					resp, err := http.Get("http://127.0.0.1:" + port + "/ready")
					if err != nil {
						draining[port] = -1
						continue
					}
					_ = resp.Body.Close()
					draining[port] = resp.StatusCode
				}
			})
			srv, err := NewServer(
				SetServerApplication(qosApp(qosPort)),
				SetServerMetrics(probeMetrics(&global.ProbeConfig{Port: probePort})),
				SetServerShutdown(&global.ShutdownConfig{ConsumerUpdateWaitTime: "0s", StepTimeout: "1s"}),
			)
			require.NoError(t, err)
			for _, port := range ports {
				code, _ := getTestPath(t, port, "/ready")
				require.Equal(t, http.StatusServiceUnavailable, code, "not ready before Serve")
			}

			ctx, cancel := context.WithCancel(context.Background())
			served := make(chan error, 1)
			go func() { served <- srv.ServeContext(ctx) }()
			require.Eventually(t, func() bool {
				for _, port := range ports {
					if code, _ := getTestPath(t, port, "/ready"); code != http.StatusOK {
						return false
					}
				}
				return true
			}, 10*time.Second, 20*time.Millisecond, "ready once Serve exported")

			cancel()
			select {
			case err := <-served:
				require.True(t, err == nil || errors.Is(err, context.Canceled), "ServeContext returned %v", err)
			case <-time.After(30 * time.Second):
				t.Fatal("ServeContext did not return")
			}
			shutdownCtx, stop := context.WithTimeout(context.Background(), 30*time.Second)
			defer stop()
			require.NoError(t, graceful_shutdown.Shutdown(shutdownCtx))
			assert.Equal(t, map[string]int{qosPort: http.StatusServiceUnavailable, probePort: http.StatusServiceUnavailable}, draining,
				"both ports answer not ready while the shutdown drains")
			for _, port := range ports {
				_, err := net.DialTimeout("tcp", "127.0.0.1:"+port, time.Second)
				require.Error(t, err, "port %s stops with graceful shutdown", port)
			}
		},
	}
	if name := os.Getenv("QOS_TEST_COMBINATION"); name != "" {
		cases[name](t)
		return
	}
	for name := range cases {
		t.Run(name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestNewServerQosAndProbeCombinations$", "-test.count=1")
			cmd.Env = append(os.Environ(), "QOS_TEST_COMBINATION="+name)
			out, err := cmd.CombinedOutput()
			require.NoError(t, err, "child process:\n%s", out)
		})
	}
}
