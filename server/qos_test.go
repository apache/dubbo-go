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
	"io"
	"net"
	"net/http"
	"strconv"
	"testing"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/global"
)

// TestNewServerSharesProbePortWithQos checks the wiring of a server that
// enables QoS and the probe server on one port: QoS listens, serves the probe
// paths with the probe handlers, and they follow the server's state.
func TestNewServerSharesProbePortWithQos(t *testing.T) {
	free, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := strconv.Itoa(free.Addr().(*net.TCPAddr).Port)
	require.NoError(t, free.Close())

	enabled := true
	app := global.DefaultApplicationConfig()
	app.QosEnable, app.QosPort = &enabled, port
	metrics := global.DefaultMetricsConfig()
	metrics.Probe = &global.ProbeConfig{Enabled: &enabled, Port: port, LivenessPath: "/healthz"}
	_, err = NewServer(SetServerApplication(app), SetServerMetrics(metrics))
	require.NoError(t, err)

	get := func(path string) (int, string) {
		resp, err := http.Get("http://127.0.0.1:" + port + path)
		require.NoError(t, err)
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, string(body)
	}
	code, body := get("/healthz")
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, "ok", body, "the probe path is served on the QoS port")
	code, body = get("/ready")
	assert.Equal(t, http.StatusServiceUnavailable, code, "not ready before the server serves")
	assert.NotEqual(t, "false", body, "answered by the probe handler, as on the probe server")
	code, body = get("/live")
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, "true", body, "/live is not a probe path here, so the QoS command answers")
	code, _ = get("/version")
	assert.Equal(t, http.StatusOK, code)
}
