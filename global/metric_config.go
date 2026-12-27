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

package global

// MetricsConfig This is the config struct for all metrics implementation
type MetricsConfig struct {
	Enable             *bool              `default:"false" yaml:"enable" json:"enable,omitempty" property:"enable"`
	Port               string             `default:"9090" yaml:"port" json:"port,omitempty" property:"port"`
	Path               string             `default:"/metrics" yaml:"path" json:"path,omitempty" property:"path"`
	Protocol           string             `default:"prometheus" yaml:"protocol" json:"protocol,omitempty" property:"protocol"`
	Prometheus         *PrometheusConfig  `yaml:"prometheus" json:"prometheus" property:"prometheus"`
	Otlp               *OtlpMetricsConfig `yaml:"otlp" json:"otlp,omitempty" property:"otlp"`
	Aggregation        *AggregateConfig   `yaml:"aggregation" json:"aggregation" property:"aggregation"`
	Histogram          *HistogramConfig   `yaml:"histogram" json:"histogram" property:"histogram"`
	EnableMetadata     *bool              `default:"false" yaml:"enable-metadata" json:"enable-metadata,omitempty" property:"enable-metadata"`
	EnableRegistry     *bool              `default:"false" yaml:"enable-registry" json:"enable-registry,omitempty" property:"enable-registry"`
	EnableConfigCenter *bool              `default:"false" yaml:"enable-config-center" json:"enable-config-center,omitempty" property:"enable-config-center"`
	Probe              *ProbeConfig       `yaml:"probe" json:"probe" property:"probe"`
}

// HistogramConfig enables cumulative RPC latency buckets independently of the
// sliding-window aggregation. Bucket upper bounds are in seconds.
type HistogramConfig struct {
	Enabled   *bool     `default:"false" yaml:"enabled" json:"enabled,omitempty" property:"enabled"`
	Buckets   []float64 `default:"[0.1,0.3,0.5,1,3,5,10]" yaml:"buckets" json:"buckets,omitempty" property:"buckets"`
	Exemplars bool      `yaml:"exemplars" json:"exemplars,omitempty" property:"exemplars"`
}

// RPCExemplarsEnabled reports whether RPC latency samples may carry exemplars.
func (c *MetricsConfig) RPCExemplarsEnabled() bool {
	return c != nil && c.Enable != nil && *c.Enable && c.Histogram != nil &&
		c.Histogram.Enabled != nil && *c.Histogram.Enabled && c.Histogram.Exemplars
}

// AggregateConfig controls the sliding-window RPC metrics: QPS, the *_aggregate
// counters, the aggregated RT and the RT quantiles.
type AggregateConfig struct {
	Enabled           *bool `default:"true" yaml:"enabled" json:"enabled,omitempty" property:"enabled"`
	BucketNum         int   `default:"10" yaml:"bucket-num" json:"bucket-num,omitempty" property:"bucket-num"`
	TimeWindowSeconds int   `default:"120" yaml:"time-window-seconds" json:"time-window-seconds,omitempty" property:"time-window-seconds"`
}

// OtlpMetricsConfig exports the metrics over OTLP, in addition to the
// Prometheus endpoint and Pushgateway.
type OtlpMetricsConfig struct {
	Enabled  *bool  `default:"false" yaml:"enabled" json:"enabled,omitempty" property:"enabled"`
	Endpoint string `default:"" yaml:"endpoint" json:"endpoint,omitempty" property:"endpoint"`     // host:port of the OTLP receiver
	Protocol string `default:"http" yaml:"protocol" json:"protocol,omitempty" property:"protocol"` // http or grpc
	Insecure bool   `default:"false" yaml:"insecure" json:"insecure,omitempty" property:"insecure"`
	// seconds
	ExportInterval int `default:"30" yaml:"export-interval" json:"export-interval,omitempty" property:"export-interval"`
}

func (c *OtlpMetricsConfig) Clone() *OtlpMetricsConfig {
	if c == nil {
		return nil
	}
	clone := *c
	if c.Enabled != nil {
		enabled := *c.Enabled
		clone.Enabled = &enabled
	}
	return &clone
}

type PrometheusConfig struct {
	Exporter    *Exporter          `yaml:"exporter" json:"exporter,omitempty" property:"exporter"`
	Pushgateway *PushgatewayConfig `yaml:"pushgateway" json:"pushgateway,omitempty" property:"pushgateway"`
}

// ProbeConfig configures the probe paths. Each runs its probe checks and
// answers a GET with 200 and "ok" when they pass, or 503 and the error.
//
// The probe listener is deprecated: enable QoS with
// dubbo.application.qos-enable instead, whose live, ready and startup
// commands run the same checks and answer 200 "true" or 503 "false". The
// probe paths keep working: on the QoS port, the QoS server serves them; on
// any other port, a listener serves only them. A process that also calls
// probe.Init starts only the first of the two. Each probe needs a path of its
// own. Only the listener fields, Enabled, Port, LivenessPath, ReadinessPath
// and StartupPath, will be removed in the next major version.
// UseInternalState is not deprecated and stays after it, as the switch for
// both the probe paths and the QoS commands ready and startup.
type ProbeConfig struct {
	// Deprecated: enable QoS with dubbo.application.qos-enable instead. It
	// will be removed in the next major version.
	Enabled *bool `default:"false" yaml:"enabled" json:"enabled,omitempty" property:"enabled"`
	// Deprecated: use dubbo.application.qos-port instead. It will be removed
	// in the next major version.
	Port string `default:"22222" yaml:"port" json:"port,omitempty" property:"port"`
	// Deprecated: use the QoS live command instead. It will be removed in the
	// next major version.
	LivenessPath string `default:"/live" yaml:"liveness-path" json:"liveness-path,omitempty" property:"liveness-path"`
	// Deprecated: use the QoS ready command instead. It will be removed in the
	// next major version.
	ReadinessPath string `default:"/ready" yaml:"readiness-path" json:"readiness-path,omitempty" property:"readiness-path"`
	// Deprecated: use the QoS startup command instead. It will be removed in
	// the next major version.
	StartupPath string `default:"/startup" yaml:"startup-path" json:"startup-path,omitempty" property:"startup-path"`
	// UseInternalState makes readiness and startup also report the server's
	// state: not started and not ready until it serves, not ready once
	// graceful shutdown starts. It is the switch for both the probe paths and
	// the QoS commands ready and startup, whichever of a server or a client
	// starts QoS, and is on by default. It is not deprecated and stays after
	// the next major version, when the listener fields are removed.
	UseInternalState *bool `default:"true" yaml:"use-internal-state" json:"use-internal-state,omitempty" property:"use-internal-state"`
}

type Exporter struct {
	Enabled *bool `default:"true" yaml:"enabled" json:"enabled,omitempty" property:"enabled"`
}

type PushgatewayConfig struct {
	Enabled  *bool  `default:"false" yaml:"enabled" json:"enabled,omitempty" property:"enabled"`
	BaseUrl  string `default:"" yaml:"base-url" json:"base-url,omitempty" property:"base-url"`
	Job      string `default:"default_dubbo_job" yaml:"job" json:"job,omitempty" property:"job"`
	Username string `default:"" yaml:"username" json:"username,omitempty" property:"username"`
	Password string `default:"" yaml:"password" json:"password,omitempty" property:"password"`
	// seconds
	PushInterval int `default:"30" yaml:"push-interval" json:"push-interval,omitempty" property:"push-interval"`
}

func DefaultMetricsConfig() *MetricsConfig {
	// return a new config without setting any field means there is not any default value for initialization
	return &MetricsConfig{Prometheus: defaultPrometheusConfig(), Otlp: &OtlpMetricsConfig{}, Aggregation: defaultAggregateConfig(), Histogram: &HistogramConfig{}, Probe: defaultProbeConfig()}
}

// Clone a new MetricsConfig
func (c *MetricsConfig) Clone() *MetricsConfig {
	if c == nil {
		return nil
	}

	var newEnable *bool
	if c.Enable != nil {
		newEnable = new(bool)
		*newEnable = *c.Enable
	}

	var newEnableMetadata *bool
	if c.EnableMetadata != nil {
		newEnableMetadata = new(bool)
		*newEnableMetadata = *c.EnableMetadata
	}

	var newEnableRegistry *bool
	if c.EnableRegistry != nil {
		newEnableRegistry = new(bool)
		*newEnableRegistry = *c.EnableRegistry
	}

	var newEnableConfigCenter *bool
	if c.EnableConfigCenter != nil {
		newEnableConfigCenter = new(bool)
		*newEnableConfigCenter = *c.EnableConfigCenter
	}

	return &MetricsConfig{
		Enable:             newEnable,
		Port:               c.Port,
		Path:               c.Path,
		Protocol:           c.Protocol,
		Prometheus:         c.Prometheus.Clone(),
		Otlp:               c.Otlp.Clone(),
		Aggregation:        c.Aggregation.Clone(),
		Histogram:          c.Histogram.Clone(),
		EnableMetadata:     newEnableMetadata,
		EnableRegistry:     newEnableRegistry,
		EnableConfigCenter: newEnableConfigCenter,
		Probe:              c.Probe.Clone(),
	}
}

func (c *HistogramConfig) Clone() *HistogramConfig {
	if c == nil {
		return nil
	}
	var enabled *bool
	if c.Enabled != nil {
		enabled = new(bool)
		*enabled = *c.Enabled
	}
	return &HistogramConfig{Enabled: enabled, Buckets: append([]float64(nil), c.Buckets...), Exemplars: c.Exemplars}
}

func defaultPrometheusConfig() *PrometheusConfig {
	return &PrometheusConfig{Exporter: &Exporter{}, Pushgateway: &PushgatewayConfig{}}
}

func (c *PrometheusConfig) Clone() *PrometheusConfig {
	if c == nil {
		return nil
	}

	return &PrometheusConfig{
		Exporter:    c.Exporter.Clone(),
		Pushgateway: c.Pushgateway.Clone(),
	}
}

func (c *Exporter) Clone() *Exporter {
	if c == nil {
		return nil
	}

	var newEnabled *bool
	if c.Enabled != nil {
		newEnabled = new(bool)
		*newEnabled = *c.Enabled
	}

	return &Exporter{
		Enabled: newEnabled,
	}
}

func (c *PushgatewayConfig) Clone() *PushgatewayConfig {
	if c == nil {
		return nil
	}

	var newEnabled *bool
	if c.Enabled != nil {
		newEnabled = new(bool)
		*newEnabled = *c.Enabled
	}

	return &PushgatewayConfig{
		Enabled:      newEnabled,
		BaseUrl:      c.BaseUrl,
		Job:          c.Job,
		Username:     c.Username,
		Password:     c.Password,
		PushInterval: c.PushInterval,
	}
}

func defaultProbeConfig() *ProbeConfig {
	return &ProbeConfig{}
}

func (c *ProbeConfig) Clone() *ProbeConfig {
	if c == nil {
		return nil
	}

	var newEnabled *bool
	if c.Enabled != nil {
		newEnabled = new(bool)
		*newEnabled = *c.Enabled
	}
	var newUseInternalState *bool
	if c.UseInternalState != nil {
		newUseInternalState = new(bool)
		*newUseInternalState = *c.UseInternalState
	}

	return &ProbeConfig{
		Enabled:          newEnabled,
		Port:             c.Port,
		LivenessPath:     c.LivenessPath,
		ReadinessPath:    c.ReadinessPath,
		StartupPath:      c.StartupPath,
		UseInternalState: newUseInternalState,
	}
}

func defaultAggregateConfig() *AggregateConfig {
	return &AggregateConfig{}
}

func (c *AggregateConfig) Clone() *AggregateConfig {
	if c == nil {
		return nil
	}

	var newEnabled *bool
	if c.Enabled != nil {
		newEnabled = new(bool)
		*newEnabled = *c.Enabled
	}

	return &AggregateConfig{
		Enabled:           newEnabled,
		BucketNum:         c.BucketNum,
		TimeWindowSeconds: c.TimeWindowSeconds,
	}
}
