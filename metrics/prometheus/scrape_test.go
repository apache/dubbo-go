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

package prometheus

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

import (
	prom "github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/metrics"
)

// promhttpBody answers what the exporter serves to a request without an
// Accept header.
func promhttpBody(t *testing.T, gatherer prom.Gatherer) string {
	t.Helper()
	rec := httptest.NewRecorder()
	promhttp.HandlerFor(gatherer, promhttp.HandlerOpts{}).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	body, err := io.ReadAll(rec.Body)
	require.NoError(t, err)
	return string(body)
}

func TestScrapeEscapesNamesAsTheExporter(t *testing.T) {
	reg := prom.NewRegistry()
	p := NewPromMetricRegistry(reg, url)
	p.Counter(&metrics.MetricId{Name: "my.metric_total", Desc: "dotted", Tags: map[string]string{"service.name": "greeter"}}).Inc()
	p.Counter(&metrics.MetricId{Name: "dubbo_requests_total", Desc: "legacy", Tags: map[string]string{"app": "dubbo"}}).Add(2)

	text, err := p.Scrape()
	require.NoError(t, err)
	assert.Contains(t, text, "# TYPE my_metric_total counter\n")
	assert.Contains(t, text, `my_metric_total{service_name="greeter"} 1`+"\n")
	assert.NotContains(t, text, `"my.metric_total"`, "no UTF-8 quoted names")
	assert.Equal(t, promhttpBody(t, reg), text)
}

// invalidCollector emits one metric that fails to gather.
type invalidCollector struct {
	desc *prom.Desc
}

func (c invalidCollector) Describe(ch chan<- *prom.Desc) { ch <- c.desc }

func (c invalidCollector) Collect(ch chan<- prom.Metric) {
	ch <- prom.NewInvalidMetric(c.desc, errors.New("collector broke"))
}

func TestScrapeRendersGatheredFamiliesOnError(t *testing.T) {
	broken := invalidCollector{desc: prom.NewDesc("broken_total", "broken", nil, nil)}

	reg := prom.NewRegistry()
	reg.MustRegister(broken)
	p := NewPromMetricRegistry(reg, url)
	p.Counter(&metrics.MetricId{Name: "dubbo_ok_total", Desc: "ok", Tags: map[string]string{"app": "dubbo"}}).Inc()
	text, err := p.Scrape()
	require.NoError(t, err, "the healthy families are served")
	assert.Contains(t, text, "dubbo_ok_total{")
	assert.NotContains(t, text, "broken_total")

	onlyBroken := prom.NewRegistry()
	onlyBroken.MustRegister(broken)
	_, err = NewPromMetricRegistry(onlyBroken, url).Scrape()
	require.ErrorContains(t, err, "collector broke", "nothing gathered is an error")
}
