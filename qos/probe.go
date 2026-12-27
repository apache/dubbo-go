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
	"net/http"
	"strconv"
)

import (
	"github.com/dubbogo/gost/log/logger"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/graceful_shutdown"
	"dubbo.apache.org/dubbo-go/v3/internal/probestart"
	"dubbo.apache.org/dubbo-go/v3/metrics/probe"
)

var (
	// probeOnly is the probe-only listener, recorded so tests can reach and
	// stop it.
	probeOnly *server
	// serverState is set once a server lets the QoS probe commands report
	// its state.
	serverState bool
)

// UseServerState makes the QoS commands ready and startup report the
// server's state, as the probe paths do: not started and not ready until the
// server serves, not ready once graceful shutdown starts. A server calls it
// when metrics.probe.use-internal-state allows it, which is the default. It
// takes effect once a QoS server runs, whichever of a server or a client
// starts it, and before or after this call.
func UseServerState() {
	startMu.Lock()
	defer startMu.Unlock()
	serverState = true
	if running != nil {
		probe.UseInternalState()
	}
}

// ServeProbe serves the probe paths of metrics.probe. The probe paths answer
// exactly as on the probe server: same paths, methods, status codes, bodies
// and HTTP server limits, open to every caller. Two probes configured on one
// path are rejected with an error.
//
// Call it after Start, so a QoS server configured on the probe port is
// already running: that server then serves the probe paths next to its
// commands. A QoS server bound to one address is rejected with an error
// there, since the probe server listens on all interfaces. On any other port,
// a listener starts that serves only the probe paths and answers every other
// path with the probe server's 404, without the QoS commands, so enabling
// metrics.probe exposes nothing new. A port that cannot be bound is logged,
// as the probe server did.
//
// ServeProbe shares one start per process with probe.Init, as the server's
// call of probe.Init did: whichever comes first decides the port, the paths
// and use-internal-state, and a later one does nothing. It logs the
// deprecation of metrics.probe once per process.
//
// Deprecated: ServeProbe serves only the deprecated metrics.probe listener
// configuration and will be removed with it in the next major version.
func ServeProbe(cfg *probe.Config) error {
	if cfg == nil || !cfg.Enabled {
		return nil
	}
	probestart.WarnDeprecated()
	handlers, err := probe.Handlers(cfg)
	if err != nil {
		return err
	}
	if err := conflictWithRunning(cfg); err != nil {
		return err
	}
	if graceful_shutdown.IsDone() {
		return nil
	}
	probestart.Do(func() { serveProbe(cfg, handlers) })
	return nil
}

// sharedServer returns the running QoS server when it listens on the probe
// port of cfg. The caller holds startMu.
func sharedServer(cfg *probe.Config) *server {
	if running == nil {
		return nil
	}
	if port, err := strconv.Atoi(cfg.Port); err != nil || port != running.port() {
		return nil
	}
	return running
}

// conflictWithRunning rejects cfg when the running QoS server listens on its
// probe port bound to one address.
func conflictWithRunning(cfg *probe.Config) error {
	startMu.Lock()
	defer startMu.Unlock()
	if s := sharedServer(cfg); s != nil {
		return probeConflict(cfg, s.port(), s.cfg.Host)
	}
	return nil
}

// serveProbe serves handlers for cfg, the first probe start of the process.
func serveProbe(cfg *probe.Config, handlers map[string]http.HandlerFunc) {
	startMu.Lock()
	defer startMu.Unlock()
	shared := sharedServer(cfg)
	if cfg.UseInternalState {
		probe.UseInternalState()
	}
	if shared != nil {
		shared.serveProbes(handlers)
		return
	}
	s := newProbeOnlyServer(cfg.Port, handlers)
	if err := s.start(); err != nil {
		logger.Errorf("[Metrics][Probe] probe server stopped with err=%v", err)
		return
	}
	probeOnly = s
	logger.Infof("[Metrics][Probe] probe server listening on :%s", cfg.Port)
	extension.AddCustomShutdownCallback(func() {
		probe.SetReady(false)
		ctx, cancel := context.WithTimeout(context.Background(), stopTimeout)
		defer cancel()
		if err := s.stop(ctx); err != nil {
			logger.Errorf("[Metrics][Probe] probe server shutdown failed, err=%v", err)
		}
	})
}

// newProbeOnlyServer returns the listener for a probe port no QoS server
// listens on. It has no QoS commands and no access policy: its handler is the
// mux of the probe server, and its HTTP server has the probe server's
// timeouts and the net/http defaults for everything else, so requests are
// bounded exactly as before.
func newProbeOnlyServer(port string, handlers map[string]http.HandlerFunc) *server {
	mux := http.NewServeMux()
	for path, handler := range handlers {
		mux.HandleFunc(path, handler)
	}
	return &server{
		cfg: &Config{Port: port},
		http: &http.Server{
			Handler:           mux,
			ReadHeaderTimeout: constant.ProbeReadHeaderTimeout,
			WriteTimeout:      constant.ProbeWriteTimeout,
			IdleTimeout:       constant.ProbeIdleTimeout,
		},
	}
}
