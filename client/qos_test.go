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

package client

import (
	"net"
	"testing"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/global"
)

// TestNewClientRejectsProbeConflictBeforeBinding covers a client that starts
// QoS first, as dubbo.Load does: a probe configured on the QoS port while
// qos-host binds one address fails the client before the port is bound.
func TestNewClientRejectsProbeConflictBeforeBinding(t *testing.T) {
	free, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	_, port, _ := net.SplitHostPort(free.Addr().String())
	require.NoError(t, free.Close())

	enabled := true
	app := global.DefaultApplicationConfig()
	app.QosEnable, app.QosPort, app.QosHost = &enabled, port, "127.0.0.1"
	metrics := global.DefaultMetricsConfig()
	metrics.Probe = &global.ProbeConfig{Enabled: &enabled, Port: port}

	_, err = NewClient(SetClientApplication(app), SetClientMetrics(metrics))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "qos-host 127.0.0.1")
	listener, err := net.Listen("tcp", "127.0.0.1:"+port)
	require.NoError(t, err, "the QoS port is left unbound")
	require.NoError(t, listener.Close())
}
