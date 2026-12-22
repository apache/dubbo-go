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
	"bytes"
	"context"
	"errors"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/global"
	"dubbo.apache.org/dubbo-go/v3/graceful_shutdown"
	"dubbo.apache.org/dubbo-go/v3/internal/probestart"
	"dubbo.apache.org/dubbo-go/v3/metrics/probe"
)

// registerTestCommand adds a command for the duration of the test.
func registerTestCommand(t *testing.T, cmd Command) {
	t.Helper()
	require.NoError(t, RegisterCommand(cmd))
	t.Cleanup(func() {
		commandsMu.Lock()
		defer commandsMu.Unlock()
		delete(commands, cmd.Name)
	})
}

// echoArgs registers a command that answers its arguments joined by "|".
func echoArgs(t *testing.T, name string, level PermissionLevel) {
	registerTestCommand(t, Command{
		Name:  name,
		Level: level,
		Run: func(_ context.Context, req *Request) (Result, error) {
			return Result{Body: strings.Join(req.Args, "|")}, nil
		},
	})
}

func serve(s *server, req *http.Request, remoteIP string) *httptest.ResponseRecorder {
	req.RemoteAddr = net.JoinHostPort(remoteIP, "40000")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

func defaultTestServer(cfg Config) *server {
	if cfg.AnonymousAccessPermissionLevel == 0 {
		cfg.AnonymousAccessPermissionLevel = PermissionPublic
	}
	return newServer(&cfg)
}

func TestDecodeCommand(t *testing.T) {
	echoArgs(t, "qos-test-echo", PermissionPublic)
	s := defaultTestServer(Config{})

	multipartBody := &bytes.Buffer{}
	mw := multipart.NewWriter(multipartBody)
	require.NoError(t, mw.WriteField("b", "first"))
	require.NoError(t, mw.WriteField("a", "second"))
	require.NoError(t, mw.Close())

	for _, test := range []struct {
		name   string
		req    func() *http.Request
		status int
		body   string
	}{
		{"no args", func() *http.Request { return httptest.NewRequest(http.MethodGet, "/qos-test-echo", nil) }, 200, ""},
		{"trailing slash", func() *http.Request { return httptest.NewRequest(http.MethodGet, "/qos-test-echo/", nil) }, 200, ""},
		{"path argument", func() *http.Request { return httptest.NewRequest(http.MethodGet, "/qos-test-echo/app%20one", nil) }, 200, "app one"},
		{"query grouped by first appearance", func() *http.Request {
			return httptest.NewRequest(http.MethodGet, "/qos-test-echo?a=1&b=2&a=3;c=x+y", nil)
		}, 200, "1|3|2|x y"},
		{"query without value", func() *http.Request { return httptest.NewRequest(http.MethodGet, "/qos-test-echo?flag", nil) }, 200, ""},
		{"form in body order", func() *http.Request {
			req := httptest.NewRequest(http.MethodPost, "/qos-test-echo", strings.NewReader("b=2&a=1&b=3"))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			return req
		}, 200, "2|1|3"},
		{"multipart form", func() *http.Request {
			req := httptest.NewRequest(http.MethodPost, "/qos-test-echo", bytes.NewReader(multipartBody.Bytes()))
			req.Header.Set("Content-Type", mw.FormDataContentType())
			return req
		}, 200, "first|second"},
		{"post with path argument", func() *http.Request { return httptest.NewRequest(http.MethodPost, "/qos-test-echo/x", nil) }, 404, ""},
		{"other method", func() *http.Request { return httptest.NewRequest(http.MethodPut, "/qos-test-echo", nil) }, 404, ""},
		{"root", func() *http.Request { return httptest.NewRequest(http.MethodGet, "/", nil) }, 404, ""},
		{"too deep", func() *http.Request { return httptest.NewRequest(http.MethodGet, "/qos-test-echo/a/b", nil) }, 404, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			rec := serve(s, test.req(), "127.0.0.1")
			assert.Equal(t, test.status, rec.Code)
			assert.Equal(t, test.body, rec.Body.String())
		})
	}
}

func TestResponses(t *testing.T) {
	echoArgs(t, "qos-test-private", PermissionPrivate)
	registerTestCommand(t, Command{
		Name:  "qos-test-status",
		Level: PermissionPublic,
		Run: func(context.Context, *Request) (Result, error) {
			return Result{Status: http.StatusAccepted, Body: "accepted"}, nil
		},
	})
	registerTestCommand(t, Command{
		Name:  "qos-test-fail",
		Level: PermissionPublic,
		Run: func(context.Context, *Request) (Result, error) {
			return Result{}, errors.New("broken")
		},
	})
	s := defaultTestServer(Config{})

	rec := serve(s, httptest.NewRequest(http.MethodGet, "/qos-test-private", nil), "127.0.0.1")
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "text/plain; charset=utf-8", rec.Header().Get("Content-Type"))
	assert.Equal(t, "close", rec.Header().Get("Connection"))

	rec = serve(s, httptest.NewRequest(http.MethodGet, "/qos-test-status", nil), "192.168.1.9")
	assert.Equal(t, http.StatusAccepted, rec.Code)
	assert.Equal(t, "accepted", rec.Body.String())

	rec = serve(s, httptest.NewRequest(http.MethodGet, "/qos-test-private", nil), "192.168.1.9")
	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.Empty(t, rec.Body.String())
	assert.Equal(t, "text/plain", rec.Header().Get("Content-Type"))

	// An unknown command is reported before permissions are checked, as in
	// Dubbo Java.
	rec = serve(s, httptest.NewRequest(http.MethodGet, "/qos-test-missing", nil), "192.168.1.9")
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.Empty(t, rec.Body.String())

	rec = serve(s, httptest.NewRequest(http.MethodGet, "/qos-test-fail", nil), "127.0.0.1")
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Equal(t, "broken", rec.Body.String())

	refusing := defaultTestServer(Config{AnonymousAccessPermissionLevel: PermissionNone})
	rec = serve(refusing, httptest.NewRequest(http.MethodGet, "/live", nil), "192.168.1.9")
	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.Equal(t, foreignIPNotPermitted, rec.Body.String())
	rec = serve(refusing, httptest.NewRequest(http.MethodGet, "/qos-test-private", nil), "127.0.0.1")
	assert.Equal(t, http.StatusOK, rec.Code)
}

// TestProbeCommands checks that the probe commands follow the server state
// that the probe package tracks.
func TestProbeCommands(t *testing.T) {
	probe.UseInternalState()
	t.Cleanup(func() {
		probe.SetReady(false)
		probe.SetStartupComplete(false)
	})
	s := defaultTestServer(Config{})
	get := func(path string) (int, string) {
		rec := serve(s, httptest.NewRequest(http.MethodGet, path, nil), "192.168.1.9")
		return rec.Code, rec.Body.String()
	}

	probe.SetStartupComplete(false)
	probe.SetReady(false)
	code, body := get("/live")
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, "true", body)
	code, body = get("/startup")
	assert.Equal(t, http.StatusServiceUnavailable, code)
	assert.Equal(t, "false", body)
	code, _ = get("/ready")
	assert.Equal(t, http.StatusServiceUnavailable, code)

	probe.SetStartupComplete(true)
	probe.SetReady(true)
	code, body = get("/startup")
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, "true", body)
	code, body = get("/ready")
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, "true", body)

	// Graceful shutdown clears readiness first.
	probe.SetReady(false)
	code, body = get("/ready")
	assert.Equal(t, http.StatusServiceUnavailable, code)
	assert.Equal(t, "false", body)
}

func TestHelpAndVersion(t *testing.T) {
	s := defaultTestServer(Config{})
	get := func(path string) string {
		rec := serve(s, httptest.NewRequest(http.MethodGet, path, nil), "127.0.0.1")
		require.Equal(t, http.StatusOK, rec.Code, path)
		return rec.Body.String()
	}

	assert.Regexp(t, `^dubbo version "[^"]+"$`, get("/version"))

	main := get("/help")
	for _, name := range []string{"help", "version", "live", "ready", "startup"} {
		assert.Regexp(t, `(?m)^\| +`+name+` \| `, main, "help lists %s", name)
	}

	sep := "+--------------+" + strings.Repeat("-", 82) + "+\n"
	want := sep +
		"| COMMAND NAME | version" + strings.Repeat(" ", 73) + " |\n" +
		sep +
		"|      EXAMPLE | version" + strings.Repeat(" ", 73) + " |\n" +
		sep
	assert.Equal(t, want, get("/help/version"))
	assert.Equal(t, "no such command:nope", get("/help/nope"))

	// help itself needs PROTECTED, so a foreign caller is refused.
	rec := serve(s, httptest.NewRequest(http.MethodGet, "/help", nil), "192.168.1.9")
	assert.Equal(t, http.StatusForbidden, rec.Code)
}

func TestRenderTableWrapsLongCells(t *testing.T) {
	table := renderTable([][2]string{{"a", strings.Repeat("x", 85)}})
	lines := strings.Split(strings.TrimSuffix(table, "\n"), "\n")
	require.Len(t, lines, 4)
	assert.Equal(t, "| a | "+strings.Repeat("x", 80)+" |", lines[1])
	assert.Equal(t, "|   | xxxxx"+strings.Repeat(" ", 75)+" |", lines[2])
}

// resetStart lets a test start the process-wide server again.
func resetStart(t *testing.T) {
	t.Helper()
	stop := func() {
		startMu.Lock()
		defer startMu.Unlock()
		for _, s := range []*server{running, probeOnly} {
			if s != nil {
				_ = s.stop(context.Background())
			}
		}
		attempted, running = false, nil
		probeOnly, serverState = nil, false
		probestart.Reset()
	}
	stop()
	t.Cleanup(stop)
}

func enabledApp(port string) *global.ApplicationConfig {
	enabled := true
	return &global.ApplicationConfig{QosEnable: &enabled, QosPort: port}
}

func httpGet(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := http.Get(url)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(body)
}

func TestStart(t *testing.T) {
	resetStart(t)
	disabled := false
	require.NoError(t, Start(&global.ApplicationConfig{QosEnable: &disabled}, true, nil))
	require.NoError(t, Start(nil, true, nil))
	assert.Nil(t, running, "disabled QoS starts nothing")

	require.NoError(t, Start(enabledApp("0"), false, nil))
	require.NotNil(t, running)
	first := running
	require.NoError(t, Start(enabledApp("0"), true, nil))
	assert.Same(t, first, running, "the server starts once per process")

	code, body := httpGet(t, "http://"+running.listener.Addr().String()+"/live")
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, "true", body)
}

func TestStartBindFailure(t *testing.T) {
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer occupied.Close()
	_, port, _ := net.SplitHostPort(occupied.Addr().String())

	resetStart(t)
	app := enabledApp(port)
	app.QosHost = "127.0.0.1"
	require.NoError(t, Start(app, true, nil), "without qos-check a bind failure is only logged")
	assert.Nil(t, running)
	require.NoError(t, Start(app, true, nil), "without qos-check the start is not retried")

	resetStart(t)
	check := true
	app.QosCheck = &check
	require.NoError(t, Start(app, false, nil), "a client only logs the failure")
	err = Start(app, true, nil)
	require.Error(t, err, "with qos-check a server retries and fails")
	assert.Contains(t, err.Error(), port)
	require.Error(t, Start(app, true, nil), "and so does every later server")

	require.NoError(t, occupied.Close())
	require.NoError(t, Start(app, true, nil), "the port is free again")
	assert.NotNil(t, running)
}

// TestStartCheckAfterFailureWithoutCheck covers two applications with
// different qos-check settings in one process: a failed start without
// qos-check does not keep a later call with qos-check from trying again.
func TestStartCheckAfterFailureWithoutCheck(t *testing.T) {
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer occupied.Close()
	_, port, _ := net.SplitHostPort(occupied.Addr().String())

	resetStart(t)
	unchecked := enabledApp(port)
	unchecked.QosHost = "127.0.0.1"
	require.NoError(t, Start(unchecked, false, nil), "without qos-check a bind failure is only logged")

	check := true
	checked := enabledApp(port)
	checked.QosHost = "127.0.0.1"
	checked.QosCheck = &check
	err = Start(checked, true, nil)
	require.Error(t, err, "a server with qos-check tries again and fails")
	assert.Contains(t, err.Error(), port)

	require.NoError(t, occupied.Close())
	require.NoError(t, Start(checked, true, nil), "the port is free again")
	require.NotNil(t, running)
	first := running
	require.NoError(t, Start(checked, true, nil))
	assert.Same(t, first, running, "a running server is not started again")
}

func TestProbePathWinsOverCommand(t *testing.T) {
	s := defaultTestServer(Config{})
	s.serveProbes(map[string]http.HandlerFunc{
		"/version":       func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "probe") },
		"/qos-test-late": func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "probe") },
	})
	rec := serve(s, httptest.NewRequest(http.MethodGet, "/version", nil), "192.168.1.9")
	assert.Equal(t, http.StatusOK, rec.Code, "a configured probe path is open, as on the probe server")
	assert.Equal(t, "probe", rec.Body.String())

	echoArgs(t, "qos-test-late", PermissionPublic)
	rec = serve(s, httptest.NewRequest(http.MethodGet, "/qos-test-late", nil), "127.0.0.1")
	assert.Equal(t, "probe", rec.Body.String(), "a command registered later keeps off the probe path")
	rec = serve(s, httptest.NewRequest(http.MethodGet, "/qos-test-late/cmd", nil), "127.0.0.1")
	assert.Equal(t, "cmd", rec.Body.String(), "the command answers its other paths")
}

func TestRequestFailures(t *testing.T) {
	echoArgs(t, "qos-test-echo", PermissionPublic)
	echoArgs(t, "qos-test-private", PermissionPrivate)
	registerTestCommand(t, Command{
		Name:  "qos-test-panic",
		Level: PermissionPublic,
		Run: func(context.Context, *Request) (Result, error) {
			panic("broken command")
		},
	})
	s := defaultTestServer(Config{})
	post := func(path string, body io.Reader, contentType string) *http.Request {
		req := httptest.NewRequest(http.MethodPost, path, body)
		req.Header.Set("Content-Type", contentType)
		return req
	}
	form := "application/x-www-form-urlencoded"
	big := strings.Repeat("a", maxFormBytes+1)

	rec := serve(s, post("/qos-test-echo", strings.NewReader("x="+big), form), "127.0.0.1")
	assert.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)

	rec = serve(s, post("/qos-test-echo", strings.NewReader("--x\r\nContent-Disposition: form-data; name=\"a\"\r\n\r\ntruncated"), "multipart/form-data; boundary=x"), "127.0.0.1")
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	// The body is read only after the permission check.
	rec = serve(s, post("/qos-test-private", strings.NewReader("x="+big), form), "192.168.1.9")
	assert.Equal(t, http.StatusForbidden, rec.Code)

	rec = serve(s, httptest.NewRequest(http.MethodGet, "/qos-test-panic", nil), "127.0.0.1")
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Equal(t, "command failed", rec.Body.String(), "the panic value is not shown")

	rec = serve(s, httptest.NewRequest(http.MethodGet, "/Ready", nil), "127.0.0.1")
	assert.Equal(t, http.StatusNotFound, rec.Code, "command names are case-sensitive")
}

func TestRegisterCommandValidates(t *testing.T) {
	run := func(context.Context, *Request) (Result, error) { return Result{}, nil }
	require.Error(t, RegisterCommand(Command{Run: run}))
	require.Error(t, RegisterCommand(Command{Name: "a/b", Run: run}))
	require.Error(t, RegisterCommand(Command{Name: "qos-test-norun"}))
	require.Error(t, RegisterCommand(Command{Name: "qos-test-none", Level: PermissionNone, Run: run}))
	require.Error(t, RegisterCommand(Command{Name: "qos-test-seven", Level: 7, Run: run}))

	registerTestCommand(t, Command{Name: "qos-test-default", Run: run})
	cmd, ok := lookupCommand("qos-test-default")
	require.True(t, ok)
	assert.Equal(t, PermissionProtected, cmd.Level)
}

func TestServerBoundsRequests(t *testing.T) {
	s := newServer(&Config{AnonymousAccessPermissionLevel: PermissionPublic})
	assert.Positive(t, s.http.ReadTimeout, "a slow body cannot hold a connection forever")
	assert.Positive(t, s.http.ReadHeaderTimeout)
	assert.Positive(t, s.http.MaxHeaderBytes)
	assert.NotNil(t, s.http.ErrorLog)
}

func TestCommandArgumentCount(t *testing.T) {
	registerTestCommand(t, Command{
		Name:  "qos-test-argc",
		Level: PermissionPublic,
		Run: func(_ context.Context, req *Request) (Result, error) {
			return Result{Body: strconv.Itoa(len(req.Args))}, nil
		},
	})
	s := defaultTestServer(Config{})
	rec := serve(s, httptest.NewRequest(http.MethodGet, "/qos-test-argc", nil), "127.0.0.1")
	assert.Equal(t, "0", rec.Body.String())
	rec = serve(s, httptest.NewRequest(http.MethodGet, "/qos-test-argc?flag", nil), "127.0.0.1")
	assert.Equal(t, "1", rec.Body.String(), "a query key without a value is one empty argument, as in Java")
}

func TestCommandInvalidStatusAnswers500(t *testing.T) {
	for _, status := range []int{42, 101, 1000} {
		registerTestCommand(t, Command{
			Name:  "qos-test-status",
			Level: PermissionPublic,
			Run: func(context.Context, *Request) (Result, error) {
				return Result{Status: status, Body: "x"}, nil
			},
		})
		rec := serve(defaultTestServer(Config{}), httptest.NewRequest(http.MethodGet, "/qos-test-status", nil), "127.0.0.1")
		assert.Equal(t, http.StatusInternalServerError, rec.Code, "status %d", status)
	}
}

func TestStartRejectsProbeConflictBeforeBinding(t *testing.T) {
	free, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	_, port, _ := net.SplitHostPort(free.Addr().String())
	require.NoError(t, free.Close())

	resetStart(t)
	app := enabledApp(port)
	app.QosHost = "127.0.0.1"
	err = Start(app, true, &probe.Config{Enabled: true, Port: port})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "qos-host 127.0.0.1")
	assert.Nil(t, running, "the QoS server is not left running")

	require.NoError(t, Start(app, true, &probe.Config{Enabled: true, Port: "1"}), "a probe on another port is fine")
	assert.NotNil(t, running)
}

// TestNoStartAfterShutdown runs a real graceful shutdown, which happens once
// per process, in a child process: the QoS server stops with it, and a later
// start does not bring it back, since nothing would stop it again.
func TestNoStartAfterShutdown(t *testing.T) {
	if os.Getenv("QOS_TEST_SHUTDOWN_CHILD") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestNoStartAfterShutdown$", "-test.count=1")
		cmd.Env = append(os.Environ(), "QOS_TEST_SHUTDOWN_CHILD=1")
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "child process:\n%s", out)
		return
	}
	graceful_shutdown.Init(graceful_shutdown.WithoutInternalSignal(), graceful_shutdown.SetShutdownConfig(&global.ShutdownConfig{
		ConsumerUpdateWaitTime: "0s",
		StepTimeout:            "1s",
	}))
	require.NoError(t, Start(enabledApp("0"), true, nil))
	addr := running.listener.Addr().String()
	code, _ := httpGet(t, "http://"+addr+"/version")
	require.Equal(t, http.StatusOK, code)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	require.NoError(t, graceful_shutdown.Shutdown(ctx))
	_, err := net.DialTimeout("tcp", addr, time.Second)
	require.Error(t, err, "the QoS server stops with graceful shutdown")

	free, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	_, port, _ := net.SplitHostPort(free.Addr().String())
	require.NoError(t, free.Close())
	require.NoError(t, Start(enabledApp(port), true, nil))
	_, err = net.DialTimeout("tcp", "127.0.0.1:"+port, time.Second)
	assert.Error(t, err, "a start after shutdown binds nothing")
}
