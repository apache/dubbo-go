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
	"strconv"
	"strings"
)

import (
	"github.com/dubbogo/gost/log/logger"
)

import (
	"dubbo.apache.org/dubbo-go/v3/global"
)

// DefaultPort is the QoS port of Dubbo Java.
const DefaultPort = "22222"

// Config is the resolved QoS configuration.
type Config struct {
	Host                           string
	Port                           string
	AcceptForeignIP                bool
	AcceptForeignIPWhitelist       string
	AnonymousAccessPermissionLevel PermissionLevel
	AnonymousAllowCommands         string
	// Check makes a failure to bind the port fail server initialization
	// instead of only logging a warning.
	Check bool
}

// BuildConfig resolves the QoS settings of an application config. It returns
// nil when QoS is disabled.
func BuildConfig(app *global.ApplicationConfig) *Config {
	if app == nil || app.QosEnable == nil || !*app.QosEnable {
		return nil
	}
	port := strings.TrimSpace(app.QosPort)
	if port == "" {
		port = DefaultPort
	} else if p, err := strconv.Atoi(port); err != nil || p < 0 || p > 65535 {
		logger.Warnf("[QoS] unsupported qos-port %q, using %s", port, DefaultPort)
		port = DefaultPort
	}
	level := ParsePermissionLevel(app.QosAnonymousAccessPermissionLevel)
	if raw := strings.TrimSpace(app.QosAnonymousAccessPermissionLevel); raw != "" && level == PermissionPublic &&
		!strings.EqualFold(raw, PermissionPublic.String()) && raw != strconv.Itoa(int(PermissionPublic)) {
		logger.Warnf("[QoS] unsupported qos-anonymous-access-permission-level %q, using PUBLIC", raw)
	}
	return &Config{
		Host:                           strings.TrimSpace(app.QosHost),
		Port:                           port,
		AcceptForeignIP:                app.QosAcceptForeignIP != nil && *app.QosAcceptForeignIP,
		AcceptForeignIPWhitelist:       app.QosAcceptForeignIPWhitelist,
		AnonymousAccessPermissionLevel: level,
		AnonymousAllowCommands:         app.QosAnonymousAllowCommands,
		Check:                          app.QosCheck != nil && *app.QosCheck,
	}
}

// Option sets a QoS field of the application config.
type Option func(*global.ApplicationConfig)

// WithEnabled turns the QoS server on. It is off by default.
func WithEnabled() Option {
	return func(app *global.ApplicationConfig) {
		enabled := true
		app.QosEnable = &enabled
	}
}

// WithHost sets the address the QoS server binds to; by default it binds to
// all interfaces.
func WithHost(host string) Option {
	return func(app *global.ApplicationConfig) {
		app.QosHost = host
	}
}

// WithPort sets the QoS port, 22222 by default. Port 0 picks a free port.
func WithPort(port int) Option {
	return func(app *global.ApplicationConfig) {
		app.QosPort = strconv.Itoa(port)
	}
}

// WithAcceptForeignIP admits callers from any address when anonymous access
// is turned off. With anonymous access on, every caller is admitted anyway and
// a foreign caller still runs only commands at the anonymous level.
//
// With level NONE there is no per-command check, so together with this
// option every caller can run every command, PRIVATE ones included.
func WithAcceptForeignIP() Option {
	return func(app *global.ApplicationConfig) {
		accept := true
		app.QosAcceptForeignIP = &accept
	}
}

// WithAcceptForeignIPWhitelist sets the foreign callers that get PROTECTED
// commands: IPs, CIDRs, "*", or IPv4 patterns such as "192.168.1.*" or
// "192.168.1.1-100". Unsupported entries are logged and ignored.
func WithAcceptForeignIPWhitelist(patterns ...string) Option {
	return func(app *global.ApplicationConfig) {
		app.QosAcceptForeignIPWhitelist = strings.Join(patterns, ",")
	}
}

// WithAnonymousAccessPermissionLevel sets the level of callers that are
// neither loopback nor whitelisted, PUBLIC by default. NONE refuses them and
// lets every admitted caller run every command: loopback and whitelisted
// callers, and anyone once WithAcceptForeignIP is set. So switching from
// PUBLIC to NONE raises whitelisted callers from PROTECTED to PRIVATE.
//
// Loopback callers get PRIVATE, as in Dubbo Java. A service mesh sidecar
// forwards inbound traffic from a loopback address (Istio from 127.0.0.6,
// Linkerd from 127.0.0.1), whatever address the server binds, so every caller
// through the mesh gets PRIVATE. Exclude the QoS port from inbound
// interception, for example with Istio's
// traffic.sidecar.istio.io/excludeInboundPorts or Linkerd's
// config.linkerd.io/skip-inbound-ports.
func WithAnonymousAccessPermissionLevel(level PermissionLevel) Option {
	return func(app *global.ApplicationConfig) {
		app.QosAnonymousAccessPermissionLevel = level.String()
	}
}

// WithAnonymousAllowCommands sets commands that any caller may run whatever
// their level, such as "metrics" for a scraper.
func WithAnonymousAllowCommands(commands ...string) Option {
	return func(app *global.ApplicationConfig) {
		app.QosAnonymousAllowCommands = strings.Join(commands, ",")
	}
}

// WithCheck makes server initialization fail when the QoS port cannot be
// bound, instead of logging a warning. As in Dubbo Java, a client only logs
// the failure, and a later server initialization tries the port again.
func WithCheck() Option {
	return func(app *global.ApplicationConfig) {
		check := true
		app.QosCheck = &check
	}
}
