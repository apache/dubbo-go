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

// Package qos serves operations commands over HTTP on the QoS port, with the
// paths, responses and permission model of Dubbo Java's QoS.
package qos

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

import (
	"github.com/dubbogo/gost/log/logger"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/global"
	"dubbo.apache.org/dubbo-go/v3/graceful_shutdown"
	"dubbo.apache.org/dubbo-go/v3/metrics/probe"
)

const (
	// readTimeout bounds reading a whole request, body included.
	readTimeout    = 10 * time.Second
	maxHeaderBytes = 16 << 10
	stopTimeout    = 5 * time.Second
	// maxFormBytes bounds a POST body; commands take a few short arguments.
	maxFormBytes = 64 << 10

	foreignIPNotPermitted = "Foreign Ip Not Permitted, Consider Config It In Whitelist."
)

// server is a QoS server. When the probe server shares its port, it also
// serves the probe paths, through the probe server's own handlers and outside
// the permission model, so they answer exactly as on the probe server.
type server struct {
	cfg      *Config
	policy   *accessPolicy
	listener net.Listener
	http     *http.Server

	probes atomic.Pointer[http.ServeMux]
}

const contentTypeHeader = "Content-Type"

func newServer(cfg *Config) *server {
	s := &server{
		cfg:    cfg,
		policy: newAccessPolicy(cfg),
	}
	s.http = &http.Server{
		Handler:           s,
		ReadHeaderTimeout: constant.ProbeReadHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      constant.ProbeWriteTimeout,
		IdleTimeout:       constant.ProbeIdleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
		ErrorLog:          log.New(errorLogWriter{}, "", 0),
	}
	return s
}

// start binds the port and serves in the background.
func (s *server) start() error {
	listener, err := net.Listen("tcp", net.JoinHostPort(s.cfg.Host, s.cfg.Port))
	if err != nil {
		return err
	}
	s.listener = listener
	go func() {
		if err := s.http.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Errorf("[QoS] server stopped, err=%v", err)
		}
	}()
	return nil
}

func (s *server) stop(ctx context.Context) error {
	return s.http.Shutdown(ctx)
}

// port is the port the server listens on.
func (s *server) port() int {
	return s.listener.Addr().(*net.TCPAddr).Port
}

// listensOnAllInterfaces reports whether host listens where the probe server
// would, on every interface.
func listensOnAllInterfaces(host string) bool {
	if host == "" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsUnspecified()
}

// probeConflict returns an error when the probe server is configured on the
// QoS port while QoS listens on one address only: the probe server could not
// bind the port next to it.
func probeConflict(probeCfg *probe.Config, qosPort int, qosHost string) error {
	if probeCfg == nil || listensOnAllInterfaces(qosHost) {
		return nil
	}
	if port, err := strconv.Atoi(probeCfg.Port); err != nil || port != qosPort {
		return nil
	}
	return fmt.Errorf("metrics.probe.port %s is also the QoS port, and qos-host %s binds the QoS server "+
		"to one address, so the probe server cannot share the port; leave qos-host empty or use another probe port",
		probeCfg.Port, qosHost)
}

// serveProbes serves the probe paths in handlers on this server, matched as
// the probe server matches them.
func (s *server) serveProbes(handlers map[string]http.HandlerFunc) {
	mux := http.NewServeMux()
	for path, handler := range handlers {
		mux.HandleFunc(path, handler)
	}
	s.probes.Store(mux)
}

// probeHandler returns the probe handler for r, if r is for a probe path.
func (s *server) probeHandler(r *http.Request) (http.Handler, bool) {
	mux := s.probes.Load()
	if mux == nil {
		return nil, false
	}
	handler, pattern := mux.Handler(r)
	return handler, pattern != ""
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Probe paths answer exactly as on the probe server, open to every caller.
	if probe, ok := s.probeHandler(r); ok {
		probe.ServeHTTP(w, r)
		return
	}
	name, arg, isPath := commandPath(r.URL.Path)
	var cmd Command
	isCommand := false
	if isPath {
		cmd, isCommand = lookupCommand(name)
	}

	// Dubbo Java answers each request on its own connection.
	w.Header().Set("Connection", "close")
	ip := parseRemoteIP(r.RemoteAddr)
	if !s.policy.admits(ip) {
		logger.Warnf("[QoS] refused a foreign caller %s", r.RemoteAddr)
		writeText(w, http.StatusForbidden, foreignIPNotPermitted)
		return
	}
	if !isCommand {
		logger.Debugf("[QoS] no such command %q from %s", r.URL.Path, r.RemoteAddr)
		writeEmpty(w, http.StatusNotFound)
		return
	}
	if !s.policy.permits(ip, name, cmd.Level) {
		logger.Warnf("[QoS] refused command %q from %s, required level %s", name, r.RemoteAddr, cmd.Level)
		writeEmpty(w, http.StatusForbidden)
		return
	}
	// The arguments are read only for a command the caller may run.
	args, status := decodeArgs(r, arg)
	if status != 0 {
		writeEmpty(w, status)
		return
	}
	result, err := runCommand(r.Context(), cmd, &Request{
		Args:        args,
		RemoteAddr:  r.RemoteAddr,
		Application: s.cfg.Application,
	})
	if err != nil {
		logger.Errorf("[QoS] command %q from %s failed, err=%v", name, r.RemoteAddr, err)
		writeText(w, http.StatusInternalServerError, err.Error())
		return
	}
	status = result.Status
	if status == 0 {
		status = http.StatusOK
	}
	if status < http.StatusOK || status > 999 {
		logger.Errorf("[QoS] command %q from %s returned invalid status %d", name, r.RemoteAddr, status)
		writeText(w, http.StatusInternalServerError, fmt.Sprintf("invalid status %d", status))
		return
	}
	writeText(w, status, result.Body)
}

// runCommand runs a command and turns a panic into an error, so the caller
// gets a 500 instead of a dropped connection.
func runCommand(ctx context.Context, cmd Command, req *Request) (result Result, err error) {
	defer func() {
		if p := recover(); p != nil {
			logger.Errorf("[QoS] command %q panicked: %v\n%s", cmd.Name, p, debug.Stack())
			result, err = Result{}, errCommandPanicked
		}
	}()
	return cmd.Run(ctx, req)
}

var errCommandPanicked = errors.New("command failed")

// errorLogWriter sends the errors of net/http to the dubbo logger.
type errorLogWriter struct{}

func (errorLogWriter) Write(p []byte) (int, error) {
	logger.Warnf("[QoS] %s", strings.TrimSpace(string(p)))
	return len(p), nil
}

// writeText answers body with a Content-Length, as Dubbo Java does.
func writeText(w http.ResponseWriter, status int, body string) {
	w.Header().Set(contentTypeHeader, "text/plain; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func writeEmpty(w http.ResponseWriter, status int) {
	w.Header().Set(contentTypeHeader, "text/plain")
	w.Header().Set("Content-Length", "0")
	w.WriteHeader(status)
}

// commandPath splits a path the way Dubbo Java does: "/<cmd>" or
// "/<cmd>/<arg>", ignoring trailing slashes.
func commandPath(path string) (name string, arg string, ok bool) {
	parts := strings.Split(path, "/")
	for len(parts) > 0 && parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	switch len(parts) {
	case 2:
		return parts[1], "", true
	case 3:
		return parts[1], parts[2], true
	}
	return "", "", false
}

// decodeArgs reads the arguments of a command as Dubbo Java does:
//   - GET /<cmd>?a=x&b=y takes the query values, grouped by name in the order
//     the names first appear; the names themselves are ignored;
//   - POST /<cmd> takes the form values in body order;
//   - GET /<cmd>/<arg> takes arg as the only argument.
//
// It returns a non-zero status when the request cannot be served: 404 for
// other forms, as in Java, 413 for a body over the limit, 400 for a body that
// cannot be read.
func decodeArgs(r *http.Request, arg string) ([]string, int) {
	if arg != "" {
		if r.Method != http.MethodGet {
			return nil, http.StatusNotFound
		}
		return []string{arg}, 0
	}
	switch r.Method {
	case http.MethodGet:
		return queryValues(r.URL.RawQuery), 0
	case http.MethodPost:
		args, err := formValues(r)
		var tooLarge *http.MaxBytesError
		switch {
		case errors.As(err, &tooLarge):
			return nil, http.StatusRequestEntityTooLarge
		case err != nil:
			return nil, http.StatusBadRequest
		}
		return args, 0
	}
	return nil, http.StatusNotFound
}

// queryValues returns the values of a query string grouped by parameter in
// first-appearance order, like the parameter map of Netty's
// QueryStringDecoder.
func queryValues(rawQuery string) []string {
	var order []string
	grouped := make(map[string][]string)
	for _, pair := range strings.FieldsFunc(rawQuery, func(r rune) bool { return r == '&' || r == ';' }) {
		key, value, _ := strings.Cut(pair, "=")
		key, value = unescape(key), unescape(value)
		if _, seen := grouped[key]; !seen {
			order = append(order, key)
		}
		grouped[key] = append(grouped[key], value)
	}
	var values []string
	for _, key := range order {
		values = append(values, grouped[key]...)
	}
	return values
}

func formValues(r *http.Request) ([]string, error) {
	body := http.MaxBytesReader(nil, r.Body, maxFormBytes)
	mediaType, params, _ := mime.ParseMediaType(r.Header.Get(contentTypeHeader))
	if strings.HasPrefix(mediaType, "multipart/") {
		reader := multipart.NewReader(body, params["boundary"])
		var values []string
		for {
			part, err := reader.NextPart()
			if errors.Is(err, io.EOF) {
				return values, nil
			}
			if err != nil {
				return nil, err
			}
			if part.FileName() == "" {
				value, err := io.ReadAll(part)
				if err != nil {
					return nil, err
				}
				values = append(values, string(value))
			}
		}
	}
	raw, err := io.ReadAll(body)
	if err != nil {
		return nil, err
	}
	var values []string
	for pair := range strings.SplitSeq(string(raw), "&") {
		if pair == "" {
			continue
		}
		_, value, _ := strings.Cut(pair, "=")
		values = append(values, unescape(value))
	}
	return values, nil
}

func unescape(s string) string {
	if v, err := url.QueryUnescape(s); err == nil {
		return v
	}
	return s
}

var (
	startMu sync.Mutex
	// attempted is set once a start was tried, so the server starts at most
	// once per process, with the configuration of the first server or client
	// that enables it. A call with qos-check set tries again while no server
	// runs.
	attempted bool
	running   *server
)

// Start starts the QoS server if app enables it. Servers call it with
// isServer set and clients without, when they initialize, as Dubbo Java starts
// QoS on the first export or refer; only the first call that enables QoS
// starts it.
//
// A port that cannot be bound is logged as a warning. A call with qos-check
// set tries again while no server runs, and a server call returns the error,
// as in Java. After a failure with qos-check set, the next call of either kind
// tries again.
//
// A server passes its probe configuration, so a probe server that could not
// share the QoS port fails the start before the port is bound.
func Start(app *global.ApplicationConfig, isServer bool, probeCfg *probe.Config) error {
	cfg := BuildConfig(app)
	if cfg == nil || graceful_shutdown.IsDone() {
		return nil
	}
	if port, err := strconv.Atoi(cfg.Port); err == nil {
		if err := probeConflict(probeCfg, port, cfg.Host); err != nil {
			return err
		}
	}
	startMu.Lock()
	defer startMu.Unlock()
	if running != nil || (attempted && !cfg.Check) {
		return nil
	}
	attempted = true
	s := newServer(cfg)
	if err := s.start(); err != nil {
		logger.Warnf("[QoS] failed to start the QoS server on port %s, err=%v", cfg.Port, err)
		if cfg.Check {
			attempted = false
			if isServer {
				return fmt.Errorf("start the QoS server on port %s: %w", cfg.Port, err)
			}
		}
		return nil
	}
	running = s
	logger.Infof("[QoS] server listening on %s", s.listener.Addr())
	// Custom callbacks run at the end of graceful shutdown, so the probe
	// commands keep answering, with ready already false, while it drains.
	extension.AddCustomShutdownCallback(func() {
		ctx, cancel := context.WithTimeout(context.Background(), stopTimeout)
		defer cancel()
		if err := s.stop(ctx); err != nil {
			logger.Errorf("[QoS] server shutdown failed, err=%v", err)
		}
		// The server stays recorded as running: graceful shutdown runs once
		// per process, so a server started after it would never be stopped.
	})
	return nil
}

// Running reports whether a QoS server was started in this process, by a
// server or a client.
func Running() bool {
	startMu.Lock()
	defer startMu.Unlock()
	return running != nil
}

// ShareProbe serves the probe paths on the QoS server when the probe server
// is configured on the port QoS listens on, and reports whether it did; the
// probe server must then not bind. The probe paths are served by the probe
// server's handlers, so they answer as before: same paths, methods, status
// codes and bodies, open to every caller. The QoS commands of the same names
// stay reachable on paths that are not probe paths.
//
// The QoS server takes the probe paths over only when it listens on all
// interfaces, as the probe server does. Bound to one address, the probe
// server could not bind the port next to it, so the configuration is rejected
// with an error.
func ShareProbe(cfg *probe.Config) (bool, error) {
	startMu.Lock()
	s := running
	startMu.Unlock()
	if s == nil || cfg == nil {
		return false, nil
	}
	if port, err := strconv.Atoi(cfg.Port); err != nil || port != s.port() {
		return false, nil
	}
	if err := probeConflict(cfg, s.port(), s.cfg.Host); err != nil {
		return false, err
	}
	s.serveProbes(probe.Handlers(cfg))
	return true, nil
}
