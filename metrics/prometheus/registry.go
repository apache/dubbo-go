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
	"bytes"
	"context"
	"net/http"
	"sync"
	"time"
	"unicode/utf8"
)

import (
	"github.com/dubbogo/gost/log/logger"

	prom "github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/prometheus/client_golang/prometheus/push"

	"github.com/prometheus/common/expfmt"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/metrics"
)

func init() {
	metrics.SetRegistry(constant.ProtocolPrometheus, func(url *common.URL) metrics.MetricRegistry {
		return &promMetricRegistry{r: prom.DefaultRegisterer, gather: prom.DefaultGatherer, url: url}
	})
}

type promMetricRegistry struct {
	r      prom.Registerer
	gather prom.Gatherer
	vecs   sync.Map
	url    *common.URL
}

func NewPromMetricRegistry(reg *prom.Registry, url *common.URL) *promMetricRegistry {
	return &promMetricRegistry{r: reg, gather: reg, url: url}
}

func (p *promMetricRegistry) getOrComputeVec(key string, supplier func() prom.Collector) any {
	v, ok := p.vecs.Load(key)
	if !ok {
		v, ok = p.vecs.LoadOrStore(key, supplier())
		if !ok {
			p.r.MustRegister(v.(prom.Collector)) // only registe collector which stored success
		}
	}
	return v
}

func (p *promMetricRegistry) Counter(m *metrics.MetricId) metrics.CounterMetric {
	vec := p.getOrComputeVec(m.Name, func() prom.Collector {
		return prom.NewCounterVec(prom.CounterOpts{
			Name: m.Name,
			Help: m.Desc,
		}, m.TagKeys())
	}).(*prom.CounterVec)
	return vec.With(m.Tags)
}

func (p *promMetricRegistry) Gauge(m *metrics.MetricId) metrics.GaugeMetric {
	vec := p.getOrComputeVec(m.Name, func() prom.Collector {
		return prom.NewGaugeVec(prom.GaugeOpts{
			Name: m.Name,
			Help: m.Desc,
		}, m.TagKeys())
	}).(*prom.GaugeVec)
	return vec.With(m.Tags)
}

// GaugeFunc registers a lazy value for a metric's label set. All export paths
// use the same gatherer, so both pulls and Pushgateway pushes evaluate it.
// Re-registering the same series replaces its callback; windows are not merged.
func (p *promMetricRegistry) GaugeFunc(m *metrics.MetricId, value func() float64) {
	vec := p.getOrComputeVec(m.Name, func() prom.Collector {
		return newGaugeFuncVec(m)
	}).(*gaugeFuncVec)
	vec.add(m.Tags, value)
}

func (p *promMetricRegistry) Histogram(m *metrics.MetricId) metrics.ObservableMetric {
	return p.HistogramWithOptions(m, nil)
}

var _ metrics.HistogramProvider = (*promMetricRegistry)(nil)

// HistogramWithOptions registers a histogram without changing the defaults of
// Histogram. Invalid bounds fall back to the Prometheus defaults with a warning.
func (p *promMetricRegistry) HistogramWithOptions(m *metrics.MetricId, opts *metrics.HistogramOpts) metrics.ObservableMetric {
	vec := p.getOrComputeVec(m.Name, func() prom.Collector {
		var buckets []float64
		if err := opts.Validate(); err != nil {
			logger.Warnf("[Metrics][Prometheus] invalid histogram buckets for %s: %v; using Prometheus defaults", m.Name, err)
		} else if opts != nil {
			buckets = append([]float64(nil), opts.Buckets...)
		}
		return prom.NewHistogramVec(prom.HistogramOpts{
			Name:    m.Name,
			Help:    m.Desc,
			Buckets: buckets,
		}, m.TagKeys())
	}).(*prom.HistogramVec)
	histogram := vec.With(m.Tags)
	if p.exemplarsEnabled() {
		if observer, ok := histogram.(prom.ExemplarObserver); ok {
			return exemplarHistogram{Observer: histogram, exemplars: observer}
		}
	}
	return histogram
}

type exemplarHistogram struct {
	prom.Observer
	exemplars prom.ExemplarObserver
}

func (h exemplarHistogram) ObserveWithExemplar(value float64, traceID, spanID string) {
	if traceID == "" || spanID == "" || !utf8.ValidString(traceID) || !utf8.ValidString(spanID) ||
		len("trace_id")+len("span_id")+utf8.RuneCountInString(traceID)+utf8.RuneCountInString(spanID) > prom.ExemplarMaxRunes {
		h.Observe(value)
		return
	}
	h.exemplars.ObserveWithExemplar(value, prom.Labels{"trace_id": traceID, "span_id": spanID})
}

func (p *promMetricRegistry) exemplarsEnabled() bool {
	return p.url != nil && p.url.GetParamBool(constant.HistogramEnabledKey, false) &&
		p.url.GetParamBool(constant.HistogramExemplarsKey, false)
}

func (p *promMetricRegistry) Summary(m *metrics.MetricId) metrics.ObservableMetric {
	vec := p.getOrComputeVec(m.Name, func() prom.Collector {
		return prom.NewSummaryVec(prom.SummaryOpts{
			Name: m.Name,
			Help: m.Desc,
		}, m.TagKeys())
	}).(*prom.SummaryVec)
	return vec.With(m.Tags)
}

func (p *promMetricRegistry) Rt(m *metrics.MetricId, opts *metrics.RtOpts) metrics.ObservableMetric {
	key := m.Name
	var supplier func() prom.Collector
	if opts != nil && opts.Aggregate {
		key += "_aggregate"
		if opts.BucketNum == 0 {
			opts.BucketNum = p.url.GetParamByIntValue(constant.AggregationBucketNumKey, constant.AggregationDefaultBucketNum)
		}
		if opts.TimeWindowSeconds == 0 {
			opts.TimeWindowSeconds = p.url.GetParamInt(constant.AggregationTimeWindowSecondsKey, constant.AggregationDefaultTimeWindowSeconds)
		}
		supplier = func() prom.Collector {
			return NewAggRtVec(&RtOpts{
				Name:              m.Name,
				Help:              m.Desc,
				bucketNum:         opts.BucketNum,
				timeWindowSeconds: opts.TimeWindowSeconds,
			}, m.TagKeys())
		}
	} else {
		supplier = func() prom.Collector {
			return NewRtVec(&RtOpts{
				Name: m.Name,
				Help: m.Desc,
			}, m.TagKeys())
		}
	}
	vec := p.getOrComputeVec(key, supplier).(*RtVec)
	return vec.With(m.Tags)
}

func (p *promMetricRegistry) Export() {
	if p.url.GetParamBool(constant.PrometheusExporterEnabledKey, false) {
		go p.exportHttp()
	}
	if p.url.GetParamBool(constant.PrometheusPushgatewayEnabledKey, false) {
		p.exportPushgateway()
	}
	if p.url.GetParamBool(constant.OtlpMetricsEnabledKey, false) {
		p.exportOtlp()
	}
}

func (p *promMetricRegistry) httpHandler() http.Handler {
	return promhttp.InstrumentMetricHandler(p.r, promhttp.HandlerFor(p.gather, promhttp.HandlerOpts{
		EnableOpenMetrics: p.exemplarsEnabled(),
	}))
}

func (p *promMetricRegistry) exportHttp() {
	mux := http.NewServeMux()
	path := p.url.GetParam(constant.PrometheusExporterMetricsPathKey, constant.PrometheusDefaultMetricsPath)
	port := p.url.GetParam(constant.PrometheusExporterMetricsPortKey, constant.PrometheusDefaultMetricsPort)
	mux.Handle(path, p.httpHandler())
	srv := &http.Server{Addr: ":" + port, Handler: mux}
	extension.AddCustomShutdownCallback(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); nil != err {
			logger.Fatalf("[Metrics][Prometheus] prometheus server shutdown failed, err=%v", err)
		} else {
			logger.Info("[Metrics][Prometheus] prometheus server gracefully shutdown success")
		}
	})
	logger.Infof("[Metrics][Prometheus] prometheus endpoint :%s%s", port, path)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed { // except Shutdown or Close
		logger.Errorf("[Metrics][Prometheus] new prometheus server with err=%v", err)
	}
}

func (p *promMetricRegistry) exportPushgateway() {
	baseUrl, exist := p.url.GetNonDefaultParam(constant.PrometheusPushgatewayBaseUrlKey)
	if !exist {
		logger.Error("[Metrics][Prometheus] no pushgateway base url found in config path: metrics.prometheus.pushgateway.base-url, please check your config")
		return
	}
	username := p.url.GetParam(constant.PrometheusPushgatewayUsernameKey, "")
	password := p.url.GetParam(constant.PrometheusPushgatewayPasswordKey, "")
	job := p.url.GetParam(constant.PrometheusPushgatewayJobKey, constant.PrometheusDefaultJobName)
	pushInterval := p.url.GetParamByIntValue(constant.PrometheusPushgatewayPushIntervalKey, constant.PrometheusDefaultPushInterval)
	pusher := push.New(baseUrl, job).Gatherer(p.gather)
	if len(username) != 0 {
		pusher.BasicAuth(username, password)
	}
	logger.Infof("[Metrics][Prometheus] prometheus pushgateway will push to %s every %d seconds", baseUrl, pushInterval)
	ticker := time.NewTicker(time.Duration(pushInterval) * time.Second)
	go func() {
		for range ticker.C {
			err := pusher.Add()
			if err != nil {
				logger.Errorf("[Metrics][Prometheus] push metric data to prometheus pushgateway err=%v", err)
			} else {
				logger.Debugf("[Metrics][Prometheus] prometheus pushgateway push to %s success", baseUrl)
			}
		}
	}()
}

var _ metrics.Scraper = (*promMetricRegistry)(nil)

// Scrape renders every metric of the gatherer in the Prometheus text
// exposition format, version 0.0.4, with names outside the legacy character
// set escaped to underscores, as promhttp answers a request without an Accept
// header. Like promhttp with ContinueOnError, a gather error is logged and the
// families gathered are rendered; it fails only when nothing was gathered.
func (p *promMetricRegistry) Scrape() (string, error) {
	gathering, err := p.gather.Gather()
	if err != nil {
		if len(gathering) == 0 {
			return "", err
		}
		logger.Warnf("[Metrics][Prometheus] gathered metrics partially, err=%v", err)
	}
	out := &bytes.Buffer{}
	encoder := expfmt.NewEncoder(out, expfmt.NewFormat(expfmt.TypeTextPlain))
	for _, mf := range gathering {
		if err := encoder.Encode(mf); err != nil {
			return "", err
		}
	}
	return out.String(), nil
}
