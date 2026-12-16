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
	"errors"
	"fmt"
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
		"/metrics?app=":                   noSuchApplication,
		"/metrics/" + allApplications:     `{"` + testApplication + `":"` + reporterNotInit + `"}`,
	} {
		code, body := getBody(t, s, path, "127.0.0.1")
		assert.Equal(t, http.StatusOK, code, path)
		assert.Equal(t, want, body, path)
	}
}

func TestMetricsEmptyApplicationName(t *testing.T) {
	s := defaultTestServer(Config{})
	_, body := getBody(t, s, "/metrics?app=", "127.0.0.1")
	assert.Equal(t, noSuchApplication, body, "an empty name matches no application")
	_, body = getBody(t, s, "/metrics/"+allApplications, "127.0.0.1")
	assert.JSONEq(t, `{"":"`+reporterNotInit+`"}`, body)
}

// useScrape replaces the metrics registry for the duration of the test.
func useScrape(t *testing.T, text string, err error) {
	t.Helper()
	saved := scrapeMetrics
	scrapeMetrics = func() (string, error) { return text, err }
	t.Cleanup(func() { scrapeMetrics = saved })
}

// TestMetricsLineRule pins Java's line-terminator rule on fixed texts; the
// answer of a real registry is in TestMetricsWithRegistry.
func TestMetricsLineRule(t *testing.T) {
	s := defaultTestServer(Config{Application: testApplication})
	for text, want := range map[string]string{
		"":           noApplicationWithData,
		"a 1\n":      noApplicationWithData,
		"a 1\nb 2":   noApplicationWithData,
		"a 1\nb 2\n": "a 1\nb 2\n",
	} {
		useScrape(t, text, nil)
		_, body := getBody(t, s, "/metrics", "127.0.0.1")
		assert.Equal(t, want, body, "%q", text)
		_, body = getBody(t, s, "/metrics/"+testApplication, "127.0.0.1")
		assert.Equal(t, text, body, "the name answers %q as it is", text)
	}
}

func TestMetricsScrapeError(t *testing.T) {
	s := defaultTestServer(Config{Application: testApplication})
	useScrape(t, "", errors.New("gather failed"))
	for _, path := range []string{"/metrics", "/metrics/" + testApplication, "/metrics/" + allApplications} {
		code, body := getBody(t, s, path, "127.0.0.1")
		assert.Equal(t, http.StatusInternalServerError, code, path)
		assert.Equal(t, "gather failed", body, path)
	}
	useScrape(t, "", fmt.Errorf("wrapped: %w", metrics.ErrNotScrapable))
	_, body := getBody(t, s, "/metrics/"+testApplication, "127.0.0.1")
	assert.Equal(t, reporterNotInit, body, "a wrapped ErrNotScrapable is no registry")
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
	// A private registry holds only what the test records, so separate scrapes
	// answer the same bytes; the default one adds go and process collectors
	// whose values change between scrapes.
	var registry metrics.MetricRegistry
	metrics.SetRegistry("qos-test", func(url *common.URL) metrics.MetricRegistry {
		registry = prometheus.NewPromMetricRegistry(prom.NewRegistry(), url)
		return registry
	})
	url, err := common.NewURL("localhost", common.WithProtocol("qos-test"))
	require.NoError(t, err)
	metrics.Init(url)
	require.NotNil(t, registry)
	app := enabledApp("0")
	app.Name = testApplication
	resetStart(t)
	require.NoError(t, Start(app, true, nil))
	base := "http://" + running.listener.Addr().String()

	// The private registry starts empty, so it answers the sentinel. A real
	// metrics.Init holds dubbo metrics such as dubbo_application_info_total
	// from startup, as Java's reporter holds its application info, so there
	// the no-argument form answers metrics before any call, as in Java.
	_, empty := httpGet(t, base+"/metrics")
	assert.Equal(t, noApplicationWithData, empty)

	key := metrics.NewMetricKey("dubbo_consumer_requests_total", "Requests <total> & retries")
	registry.Counter(metrics.NewMetricIdByLabels(key, map[string]string{
		"application_name": testApplication,
		"interface":        "org.apache.dubbo.Greeter",
	})).Add(3)
	registry.Counter(metrics.NewMetricIdByLabels(metrics.NewMetricKey("my.metric_total", "dotted"), nil)).Inc()

	resp, err := http.Get(base + "/metrics")
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "text/plain; charset=utf-8", resp.Header.Get("Content-Type"))
	assert.Positive(t, resp.ContentLength, "the body has a Content-Length, as in Java")
	assert.Empty(t, resp.TransferEncoding)
	parser := expfmt.NewTextParser(model.UTF8Validation)
	families, err := parser.TextToMetricFamilies(resp.Body)
	require.NoError(t, err, "the body is Prometheus text")
	family := families["dubbo_consumer_requests_total"]
	require.NotNil(t, family)
	require.Len(t, family.GetMetric(), 1)
	assert.InDelta(t, 3.0, family.GetMetric()[0].GetCounter().GetValue(), 0)

	_, text := httpGet(t, base+"/metrics")
	assert.True(t, strings.HasPrefix(text, "# HELP dubbo_consumer_requests_total"))
	assert.Contains(t, text, "\nmy_metric_total 1\n", "names are escaped as in the 0.0.4 format")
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
}
