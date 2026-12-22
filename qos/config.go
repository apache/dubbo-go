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
	// Application is the name of the application of the server or client
	// that started QoS; one process serves one application.
	Application                    string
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
		Application:                    app.Name,
		Host:                           strings.TrimSpace(app.QosHost),
		Port:                           port,
		AcceptForeignIP:                app.QosAcceptForeignIP != nil && *app.QosAcceptForeignIP,
		AcceptForeignIPWhitelist:       app.QosAcceptForeignIPWhitelist,
		AnonymousAccessPermissionLevel: level,
		AnonymousAllowCommands:         app.QosAnonymousAllowCommands,
		Check:                          app.QosCheck != nil && *app.QosCheck,
	}
}
