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
	"sync"
)

import (
	"github.com/dubbogo/gost/log/logger"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/graceful_shutdown"
	"dubbo.apache.org/dubbo-go/v3/metrics/probe"
)

var (
	// probeAttempted is set once a probe-only server was tried, so it starts
	// at most once per process, as the probe server did.
	probeAttempted bool
	probeOnly      *server

	probeDeprecation sync.Once
)

// ServeProbe serves the probe paths of metrics.probe, the configuration of
// the deprecated probe server. A server calls it when it initializes, after
// Start. The probe paths answer exactly as on the probe server: same paths,
// methods, status codes and bodies, open to every caller.
//
// On the port of the running QoS server, that server serves the probe paths
// next to its commands. A QoS server bound to one address is rejected with an
// error there, since the probe server listens on all interfaces. On any other
// port, a QoS server starts that serves only the probe paths and answers
// every other path with the probe server's 404, without the QoS commands, so
// enabling metrics.probe exposes nothing new. A port that cannot be bound is
// logged, as the probe server did.
//
// ServeProbe logs the deprecation once per process.
func ServeProbe(cfg *probe.Config) error {
	if cfg == nil || !cfg.Enabled {
		return nil
	}
	probeDeprecation.Do(func() {
		logger.Warnf("[QoS] metrics.probe is deprecated and will be removed in the next major version; " +
			"enable QoS with dubbo.application.qos-enable and point the Kubernetes probes at /live, /ready " +
			"and /startup on the QoS port")
	})
	if cfg.UseInternalState {
		probe.UseInternalState()
	}
	startMu.Lock()
	defer startMu.Unlock()
	if s := running; s != nil {
		if port, err := strconv.Atoi(cfg.Port); err == nil && port == s.port() {
			if err := probeConflict(cfg, port, s.cfg.Host); err != nil {
				return err
			}
			s.serveProbes(probe.Handlers(cfg))
			return nil
		}
	}
	if probeAttempted || graceful_shutdown.IsDone() {
		return nil
	}
	probeAttempted = true
	s := newProbeOnlyServer(cfg)
	if err := s.start(); err != nil {
		logger.Errorf("[QoS] failed to serve the probe paths on port %s, err=%v", cfg.Port, err)
		return nil
	}
	probeOnly = s
	logger.Infof("[QoS] serving the probe paths of metrics.probe on %s", s.listener.Addr())
	extension.AddCustomShutdownCallback(func() {
		probe.SetReady(false)
		ctx, cancel := context.WithTimeout(context.Background(), stopTimeout)
		defer cancel()
		if err := s.stop(ctx); err != nil {
			logger.Errorf("[QoS] probe listener shutdown failed, err=%v", err)
		}
	})
	return nil
}

// newProbeOnlyServer returns a QoS server for the probe port alone. It routes
// every request through the probe paths, as the probe server's mux did.
func newProbeOnlyServer(cfg *probe.Config) *server {
	s := newServer(&Config{Port: cfg.Port})
	mux := http.NewServeMux()
	for path, handler := range probe.Handlers(cfg) {
		mux.HandleFunc(path, handler)
	}
	s.http.Handler = mux
	return s
}
