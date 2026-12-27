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

package probe

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"
)

import (
	"github.com/dubbogo/gost/log/logger"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/global"
	"dubbo.apache.org/dubbo-go/v3/internal/probestart"
)

// Config is the resolved metrics.probe configuration. A server serves it
// through the QoS server.
type Config struct {
	Enabled          bool
	Port             string
	LivenessPath     string
	ReadinessPath    string
	StartupPath      string
	UseInternalState bool
}

var internalStateOnce sync.Once

// UseInternalState registers the readiness and startup checks backed by the
// internal state flags, which the server sets once its services are exported
// and clears when graceful shutdown starts. Both start unset, so the checks
// fail until the server is up. Later calls do nothing, so a second caller does
// not clear state the server has already set.
func UseInternalState() {
	internalStateOnce.Do(func() {
		EnableInternalState(true)
		SetReady(false)
		SetStartupComplete(false)
		RegisterReadiness("internal", func(ctx context.Context) error {
			if internalReady() {
				return nil
			}
			return errNotReady
		})
		RegisterStartup("internal", func(ctx context.Context) error {
			if internalStartup() {
				return nil
			}
			return errNotStarted
		})
	})
}

// Handlers returns the probe handlers keyed by their configured paths, for a
// server that serves them in place of the probe server. It returns an error
// when two probes are configured on the same path, a configuration the probe
// server could not serve either.
func Handlers(cfg *Config) (map[string]http.HandlerFunc, error) {
	handlers := make(map[string]http.HandlerFunc, 3)
	owners := make(map[string]string, 3)
	probes := []struct {
		key, path string
		handler   http.HandlerFunc
	}{
		{"liveness-path", cfg.LivenessPath, livenessHandler},
		{"readiness-path", cfg.ReadinessPath, readinessHandler},
		{"startup-path", cfg.StartupPath, startupHandler},
	}
	for _, p := range probes {
		if p.path == "" {
			continue
		}
		if owner, dup := owners[p.path]; dup {
			return nil, fmt.Errorf("metrics.probe.%s and metrics.probe.%s are both %s; each probe needs a path of its own",
				owner, p.key, p.path)
		}
		owners[p.path] = p.key
		handlers[p.path] = p.handler
	}
	return handlers, nil
}

// Init starts a standalone probe server for cfg. It shares one start per
// process with the metrics.probe paths a server serves: whichever comes
// first decides the port, the paths and use-internal-state, and a later one
// does nothing. It logs the deprecation of metrics.probe once per process.
//
// Deprecated: a server serves metrics.probe through the QoS server. Init
// starts a listener of its own and is kept for callers that start it
// themselves; it will be removed in the next major version.
func Init(cfg *Config) {
	if cfg == nil || !cfg.Enabled {
		return
	}
	probestart.WarnDeprecated()
	probestart.Do(func() {
		if cfg.UseInternalState {
			UseInternalState()
		}

		mux := http.NewServeMux()
		if cfg.LivenessPath != "" {
			mux.HandleFunc(cfg.LivenessPath, livenessHandler)
		}
		if cfg.ReadinessPath != "" {
			mux.HandleFunc(cfg.ReadinessPath, readinessHandler)
		}
		if cfg.StartupPath != "" {
			mux.HandleFunc(cfg.StartupPath, startupHandler)
		}
		srv := &http.Server{
			Addr:              ":" + cfg.Port,
			Handler:           mux,
			ReadHeaderTimeout: constant.ProbeReadHeaderTimeout,
			WriteTimeout:      constant.ProbeWriteTimeout,
			IdleTimeout:       constant.ProbeIdleTimeout,
		}
		extension.AddCustomShutdownCallback(func() {
			SetReady(false)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := srv.Shutdown(ctx); err != nil {
				logger.Errorf("[Metrics][Probe] probe server shutdown failed, err=%v", err)
			}
		})

		go func() {
			logger.Infof("[Metrics][Probe] probe server listening on :%s", cfg.Port)
			if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				logger.Errorf("[Metrics][Probe] probe server stopped with err=%v", err)
			}
		}()
	})
}

func BuildProbeConfig(probeCfg *global.ProbeConfig) *Config {
	if probeCfg == nil || probeCfg.Enabled == nil || !*probeCfg.Enabled {
		return nil
	}

	useInternal := UsesInternalState(probeCfg)
	port := probeCfg.Port

	if port == "" {
		port = constant.ProbeDefaultPort
	} else if p, err := strconv.Atoi(port); p < 1 || p > 65535 || err != nil {
		logger.Errorf("[Metrics][Probe] unsupported probe server port %q, set to default %s", port, constant.ProbeDefaultPort)
		port = constant.ProbeDefaultPort
	}

	livenessPath := probeCfg.LivenessPath
	if livenessPath == "" {
		livenessPath = constant.ProbeDefaultLivenessPath
	}
	readinessPath := probeCfg.ReadinessPath
	if readinessPath == "" {
		readinessPath = constant.ProbeDefaultReadinessPath
	}
	startupPath := probeCfg.StartupPath
	if startupPath == "" {
		startupPath = constant.ProbeDefaultStartupPath
	}

	return &Config{
		Enabled:          true,
		Port:             port,
		LivenessPath:     livenessPath,
		ReadinessPath:    readinessPath,
		StartupPath:      startupPath,
		UseInternalState: useInternal,
	}
}

// UsesInternalState reports whether probeCfg lets readiness and startup
// report the server's state, on the probe paths and in the QoS commands ready
// and startup. It does unless use-internal-state is set to false, also when
// probeCfg is nil or metrics.probe is disabled.
func UsesInternalState(probeCfg *global.ProbeConfig) bool {
	return probeCfg == nil || probeCfg.UseInternalState == nil || *probeCfg.UseInternalState
}
