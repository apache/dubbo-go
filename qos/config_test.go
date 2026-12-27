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
	"testing"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/global"
)

func TestBuildConfig(t *testing.T) {
	assert.Nil(t, BuildConfig(nil))
	assert.Nil(t, BuildConfig(&global.ApplicationConfig{}), "QoS is off unless enabled")

	app := &global.ApplicationConfig{}
	WithEnabled()(app)
	cfg := BuildConfig(app)
	require.NotNil(t, cfg)
	assert.Equal(t, Config{Port: DefaultPort, AnonymousAccessPermissionLevel: PermissionPublic}, *cfg)

	app.QosPort = "70000"
	assert.Equal(t, DefaultPort, BuildConfig(app).Port, "an invalid port falls back to the default")

	for _, opt := range []Option{
		WithHost("127.0.0.1"),
		WithPort(33333),
		WithAcceptForeignIP(),
		WithAcceptForeignIPWhitelist("10.0.0.0/8", "192.168.1.*"),
		WithAnonymousAccessPermissionLevel(PermissionProtected),
		WithAnonymousAllowCommands("metrics", "ls"),
		WithCheck(),
	} {
		opt(app)
	}
	app.Name = "shop-user"
	assert.Equal(t, Config{
		Application:                    "shop-user",
		Host:                           "127.0.0.1",
		Port:                           "33333",
		AcceptForeignIP:                true,
		AcceptForeignIPWhitelist:       "10.0.0.0/8,192.168.1.*",
		AnonymousAccessPermissionLevel: PermissionProtected,
		AnonymousAllowCommands:         "metrics,ls",
		Check:                          true,
	}, *BuildConfig(app))
}
