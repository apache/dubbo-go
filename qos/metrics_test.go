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
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
)

import (
	prom "github.com/prometheus/client_golang/prometheus"

	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/metrics"
	"dubbo.apache.org/dubbo-go/v3/metrics/prometheus"
)

const testApplication = "qos-metrics-app"

func getBody(t *testing.T, s *server, path, remoteIP string) (int, string) {
	t.Helper()
	rec := serve(s, httptest.NewRequest(http.MethodGet, path, nil), remoteIP)
	return rec.Code, rec.Body.String()
}

// TestMetricsWithoutRegistry runs in a process where metrics were never
// initialized.
func TestMetricsWithoutRegistry(t *testing.T) {
	s := defaultTestServer(Config{Application: testApplication})
	for path, want := range map[string]string{
		"/metrics":                        noApplicationWithData,
		"/metrics/" + testApplication:     reporterNotInit,
		"/metrics/other":                  noSuchApplication + "other",
		"/metrics?app=" + testApplication: reporterNotInit,
		"/metrics/" + allApplications:     `{"` + testApplication + `":"` + reporterNotInit + `"}`,
	} {
		code, body := getBody(t, s, path, "127.0.0.1")
		assert.Equal(t, http.StatusOK, code, path)
		assert.Equal(t, want, body, path)
	}
}

func TestMetricsPermission(t *testing.T) {
	for _, test := range []struct {
		name   string
		cfg    Config
		caller string
		status int
	}{
		{"loopback", Config{}, "127.0.0.1", http.StatusOK},
		{"foreign", Config{}, "192.168.1.9", http.StatusForbidden},
		{"foreign accepted", Config{AcceptForeignIP: true}, "192.168.1.9", http.StatusForbidden},
		{"whitelisted", Config{AcceptForeignIPWhitelist: "192.168.1.0/24"}, "192.168.1.9", http.StatusOK},
		{"anonymous PROTECTED", Config{AnonymousAccessPermissionLevel: PermissionProtected}, "192.168.1.9", http.StatusOK},
		{"anonymous allowed", Config{AnonymousAllowCommands: "metrics"}, "192.168.1.9", http.StatusOK},
		{"anonymous NONE", Config{AnonymousAccessPermissionLevel: PermissionNone}, "192.168.1.9", http.StatusForbidden},
	} {
		t.Run(test.name, func(t *testing.T) {
			code, _ := getBody(t, defaultTestServer(test.cfg), "/metrics", test.caller)
			assert.Equal(t, test.status, code)
		})
	}
	cmd, ok := lookupCommand("metrics")
	require.True(t, ok)
	assert.Equal(t, PermissionProtected, cmd.Level)
	_, help := getBody(t, defaultTestServer(Config{}), "/help", "127.0.0.1")
	assert.Regexp(t, `(?m)^\| +metrics \| reuse qos report +\|$`, help)
}

// TestMetricsWithRegistry initializes metrics, which happens once per process,
// in a child process, and reads them over a real QoS port.
func TestMetricsWithRegistry(t *testing.T) {
	if os.Getenv("QOS_TEST_METRICS_CHILD") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestMetricsWithRegistry$", "-test.count=1", "-test.v")
		cmd.Env = append(os.Environ(), "QOS_TEST_METRICS_CHILD=1")
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "child process:\n%s", out)
		return
	}
	var registry metrics.MetricRegistry
	metrics.SetRegistry("qos-test", func(url *common.URL) metrics.MetricRegistry {
		registry = prometheus.NewPromMetricRegistry(prom.NewRegistry(), url)
		return registry
	})
	url, err := common.NewURL("localhost", common.WithProtocol("qos-test"))
	require.NoError(t, err)
	metrics.Init(url)
	require.NotNil(t, registry)
	key := metrics.NewMetricKey("dubbo_consumer_requests_total", "Requests <total> & retries")
	registry.Counter(metrics.NewMetricIdByLabels(key, map[string]string{
		"application_name": testApplication,
		"interface":        "org.apache.dubbo.Greeter",
	})).Add(3)

	app := enabledApp("0")
	app.Name = testApplication
	resetStart(t)
	require.NoError(t, Start(app, true, nil))
	base := "http://" + running.listener.Addr().String()

	resp, err := http.Get(base + "/metrics")
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "text/plain; charset=utf-8", resp.Header.Get("Content-Type"))
	parser := expfmt.NewTextParser(model.UTF8Validation)
	families, err := parser.TextToMetricFamilies(resp.Body)
	require.NoError(t, err, "the body is Prometheus text")
	family := families["dubbo_consumer_requests_total"]
	require.NotNil(t, family)
	require.Len(t, family.GetMetric(), 1)
	assert.InDelta(t, 3.0, family.GetMetric()[0].GetCounter().GetValue(), 0)

	_, text := httpGet(t, base+"/metrics")
	_, named := httpGet(t, base+"/metrics/"+testApplication)
	assert.Equal(t, text, named, "the application name answers the same metrics")
	assert.Contains(t, text, `dubbo_consumer_requests_total{application_name="`+testApplication+`",interface="org.apache.dubbo.Greeter"} 3`)

	_, all := httpGet(t, base+"/metrics/"+allApplications)
	var byApplication map[string]string
	require.NoError(t, json.Unmarshal([]byte(all), &byApplication), all)
	assert.Equal(t, map[string]string{testApplication: text}, byApplication)
	assert.Contains(t, all, `<total> & retries`, "HTML characters stay unescaped, as with fastjson2 in Java")

	_, other := httpGet(t, base+"/metrics/other")
	assert.Equal(t, noSuchApplication+"other", other)
	assert.True(t, strings.HasPrefix(text, "# HELP dubbo_consumer_requests_total"))
}
