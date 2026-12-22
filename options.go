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

package dubbo

import (
	"maps"
	"strconv"
	"time"
)

import (
	"github.com/dubbogo/gost/log/logger"
)

import (
	"dubbo.apache.org/dubbo-go/v3/cluster/router"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/config_center"
	"dubbo.apache.org/dubbo-go/v3/global"
	"dubbo.apache.org/dubbo-go/v3/graceful_shutdown"
	dubboLogger "dubbo.apache.org/dubbo-go/v3/logger"
	"dubbo.apache.org/dubbo-go/v3/metadata"
	"dubbo.apache.org/dubbo-go/v3/metrics"
	"dubbo.apache.org/dubbo-go/v3/otel/trace"
	"dubbo.apache.org/dubbo-go/v3/protocol"
	"dubbo.apache.org/dubbo-go/v3/qos"
	"dubbo.apache.org/dubbo-go/v3/registry"
	"dubbo.apache.org/dubbo-go/v3/tls"
)

type InstanceOptions struct {
	Application    *global.ApplicationConfig         `validate:"required" yaml:"application" json:"application,omitempty" property:"application"`
	Protocols      map[string]*global.ProtocolConfig `validate:"required" yaml:"protocols" json:"protocols" property:"protocols"`
	Registries     map[string]*global.RegistryConfig `yaml:"registries" json:"registries" property:"registries"`
	ConfigCenter   *global.CenterConfig              `yaml:"config-center" json:"config-center,omitempty"`
	MetadataReport *global.MetadataReportConfig      `yaml:"metadata-report" json:"metadata-report,omitempty" property:"metadata-report"`
	Provider       *global.ProviderConfig            `yaml:"provider" json:"provider" property:"provider"`
	Consumer       *global.ConsumerConfig            `yaml:"consumer" json:"consumer" property:"consumer"`
	Metrics        *global.MetricsConfig             `yaml:"metrics" json:"metrics,omitempty" property:"metrics"`
	Tracing        map[string]*global.TracingConfig  `yaml:"tracing" json:"tracing,omitempty" property:"tracing"`
	Otel           *global.OtelConfig                `yaml:"otel" json:"otel,omitempty" property:"otel"`
	Logger         *global.LoggerConfig              `yaml:"logger" json:"logger,omitempty" property:"logger"`
	Shutdown       *global.ShutdownConfig            `yaml:"shutdown" json:"shutdown,omitempty" property:"shutdown"`
	// todo(DMwangnima): router feature would be supported in the future
	Router              []*global.RouterConfig `yaml:"router" json:"router,omitempty" property:"router"`
	EventDispatcherType string                 `default:"direct" yaml:"event-dispatcher-type" json:"event-dispatcher-type,omitempty"`
	CacheFile           string                 `yaml:"cache_file" json:"cache_file,omitempty" property:"cache_file"`
	Custom              *global.CustomConfig   `yaml:"custom" json:"custom,omitempty" property:"custom"`
	Profiles            *global.ProfilesConfig `yaml:"profiles" json:"profiles,omitempty" property:"profiles"`
	TLSConfig           *global.TLSConfig      `yaml:"tls_config" json:"tls_config,omitempty" property:"tls_config"`

	extensionOptions []extension.Option
	extensionConfigs map[string]any
}

func defaultInstanceOptions() *InstanceOptions {
	return &InstanceOptions{
		Application:    global.DefaultApplicationConfig(),
		Protocols:      make(map[string]*global.ProtocolConfig),
		Registries:     global.DefaultRegistriesConfig(),
		ConfigCenter:   global.DefaultCenterConfig(),
		MetadataReport: global.DefaultMetadataReportConfig(),
		Provider:       global.DefaultProviderConfig(),
		Consumer:       global.DefaultConsumerConfig(),
		Metrics:        global.DefaultMetricsConfig(),
		Tracing:        make(map[string]*global.TracingConfig),
		Otel:           global.DefaultOtelConfig(),
		Logger:         global.DefaultLoggerConfig(),
		Shutdown:       global.DefaultShutdownConfig(),
		Router:         make([]*global.RouterConfig, 0),
		Custom:         global.DefaultCustomConfig(),
		Profiles:       global.DefaultProfilesConfig(),
		TLSConfig:      global.DefaultTLSConfig(),
	}
}

func (rc *InstanceOptions) init(opts ...InstanceOption) error {
	for _, opt := range opts {
		opt(rc)
	}

	if err := rc.initGlobalLogger(); err != nil {
		return err
	}
	if loadedRemoteConfig, err := rc.initGlobalConfigCenter(); err != nil {
		logger.Info("[ConfigCenter] config center doesn't start")
		logger.Debugf("[ConfigCenter] config center doesn't start, err=%v", err)
	} else if loadedRemoteConfig {
		// Config center may refresh logger settings.
		if err := rc.initGlobalLogger(); err != nil {
			return err
		}
	}

	if err := rc.finalizeGlobalOptionsWithRuntimeActivation(true); err != nil {
		return err
	}

	if err := rc.initMetadataReport(); err != nil {
		return err
	}
	if err := metadata.InitRegistryMetadataReport(rc.Registries); err != nil {
		return err
	}
	if _, err := extension.Initialize(rc.extensionConfigs, rc.extensionOptions, extension.InstanceScope); err != nil {
		return err
	}

	return nil
}

func (rc *InstanceOptions) initMetadataReport() error {
	if rc.MetadataReport.Address != "" {
		opts, err := reportConfigToReportOptions(rc.MetadataReport)
		if err != nil {
			return err
		}
		if err := opts.Init(); err != nil {
			return err
		}
	}
	return nil
}

func reportConfigToReportOptions(mc *global.MetadataReportConfig) (*metadata.ReportOptions, error) {
	opts := metadata.NewReportOptions(
		metadata.WithRegistryId(constant.DefaultKey),
		metadata.WithProtocol(mc.Protocol),
		metadata.WithAddress(mc.Address),
		metadata.WithUsername(mc.Username),
		metadata.WithPassword(mc.Password),
		metadata.WithGroup(mc.Group),
		metadata.WithNamespace(mc.Namespace),
		metadata.WithParams(mc.Params),
	)
	if mc.Timeout != "" {
		timeout, err := time.ParseDuration(mc.Timeout)
		if err != nil {
			return nil, err
		}
		metadata.WithTimeout(timeout)(opts)
	}
	// Only forwarded when set, so an unset field keeps the default rather than
	// pinning it. This conversion builds ReportOptions field by field, so a new
	// config field that is not listed here is silently dropped — which is what
	// happened to this one, leaving report-definition:false with no effect.
	if mc.ReportDefinition != nil {
		metadata.WithReportDefinition(*mc.ReportDefinition)(opts)
	}
	return opts, nil
}

func (rc *InstanceOptions) Prefix() string {
	return constant.Dubbo
}

func (rc *InstanceOptions) CloneApplication() *global.ApplicationConfig {
	if rc.Application == nil {
		return nil
	}
	return rc.Application.Clone()
}

func (rc *InstanceOptions) CloneProtocols() map[string]*global.ProtocolConfig {
	if rc.Protocols == nil {
		return nil
	}
	protocols := make(map[string]*global.ProtocolConfig, len(rc.Protocols))
	for k, v := range rc.Protocols {
		protocols[k] = v.Clone()
	}
	return protocols
}

func (rc *InstanceOptions) CloneRegistries() map[string]*global.RegistryConfig {
	if rc.Registries == nil {
		return nil
	}
	registries := make(map[string]*global.RegistryConfig, len(rc.Registries))
	for k, v := range rc.Registries {
		registries[k] = v.Clone()
	}
	return registries
}

func (rc *InstanceOptions) CloneConfigCenter() *global.CenterConfig {
	if rc.ConfigCenter == nil {
		return nil
	}
	return rc.ConfigCenter.Clone()
}

func (rc *InstanceOptions) CloneMetadataReport() *global.MetadataReportConfig {
	if rc.MetadataReport == nil {
		return nil
	}
	return rc.MetadataReport.Clone()
}

func (rc *InstanceOptions) CloneProvider() *global.ProviderConfig {
	if rc.Provider == nil {
		return nil
	}
	return rc.Provider.Clone()
}

func (rc *InstanceOptions) CloneConsumer() *global.ConsumerConfig {
	if rc.Consumer == nil {
		return nil
	}
	return rc.Consumer.Clone()
}

func (rc *InstanceOptions) CloneMetrics() *global.MetricsConfig {
	if rc.Metrics == nil {
		return nil
	}
	return rc.Metrics.Clone()
}

func (rc *InstanceOptions) CloneTracing() map[string]*global.TracingConfig {
	if rc.Tracing == nil {
		return nil
	}
	tracing := make(map[string]*global.TracingConfig, len(rc.Tracing))
	for k, v := range rc.Tracing {
		tracing[k] = v.Clone()
	}
	return tracing
}

func (rc *InstanceOptions) CloneOtel() *global.OtelConfig {
	if rc.Otel == nil {
		return nil
	}
	return rc.Otel.Clone()
}

func (rc *InstanceOptions) CloneLogger() *global.LoggerConfig {
	if rc.Logger == nil {
		return nil
	}
	return rc.Logger.Clone()
}

func (rc *InstanceOptions) CloneShutdown() *global.ShutdownConfig {
	if rc.Shutdown == nil {
		return nil
	}
	return rc.Shutdown.Clone()
}

func (rc *InstanceOptions) CloneRouter() []*global.RouterConfig {
	if rc.Router == nil {
		return nil
	}
	routers := make([]*global.RouterConfig, 0, len(rc.Router))
	for _, r := range rc.Router {
		routers = append(routers, r.Clone())
	}
	return routers
}

func (rc *InstanceOptions) CloneCustom() *global.CustomConfig {
	if rc.Custom == nil {
		return nil
	}
	return rc.Custom.Clone()
}

func (rc *InstanceOptions) CloneProfiles() *global.ProfilesConfig {
	if rc.Profiles == nil {
		return nil
	}
	return rc.Profiles.Clone()
}

func (rc *InstanceOptions) CloneTLSConfig() *global.TLSConfig {
	if rc.TLSConfig == nil {
		return nil
	}
	return rc.TLSConfig.Clone()
}

func cloneExtensionConfigs(configs map[string]any) map[string]any {
	if configs == nil {
		return nil
	}
	cloned := make(map[string]any, len(configs))
	for key, value := range configs {
		cloned[key] = cloneExtensionValue(value)
	}
	return cloned
}

func mergeExtensionConfigs(base, overlay map[string]any) map[string]any {
	if base == nil && overlay == nil {
		return nil
	}
	merged := cloneExtensionConfigs(base)
	if merged == nil {
		merged = make(map[string]any, len(overlay))
	}
	for key, overlayValue := range overlay {
		overlayMap, overlayIsMap := overlayValue.(map[string]any)
		baseMap, baseIsMap := merged[key].(map[string]any)
		if overlayIsMap && baseIsMap {
			merged[key] = mergeExtensionConfigs(baseMap, overlayMap)
			continue
		}
		merged[key] = cloneExtensionValue(overlayValue)
	}
	return merged
}

func cloneExtensionValue(value any) any {
	switch value := value.(type) {
	case map[string]any:
		return cloneExtensionConfigs(value)
	case []any:
		cloned := make([]any, len(value))
		for index, item := range value {
			cloned[index] = cloneExtensionValue(item)
		}
		return cloned
	default:
		return value
	}
}

func (rc *InstanceOptions) cloneExtensionConfigs() map[string]any {
	if rc == nil {
		return nil
	}
	return cloneExtensionConfigs(rc.extensionConfigs)
}

// Clone returns a snapshot of InstanceOptions. The returned value is detached
// from the running instance, so callers can inspect or modify it without
// changing live framework configuration.
func (rc *InstanceOptions) Clone() *InstanceOptions {
	if rc == nil {
		return nil
	}

	return &InstanceOptions{
		Application:         rc.CloneApplication(),
		Protocols:           rc.CloneProtocols(),
		Registries:          rc.CloneRegistries(),
		ConfigCenter:        rc.CloneConfigCenter(),
		MetadataReport:      rc.CloneMetadataReport(),
		Provider:            rc.CloneProvider(),
		Consumer:            rc.CloneConsumer(),
		Metrics:             rc.CloneMetrics(),
		Tracing:             rc.CloneTracing(),
		Otel:                rc.CloneOtel(),
		Logger:              rc.CloneLogger(),
		Shutdown:            rc.CloneShutdown(),
		Router:              rc.CloneRouter(),
		EventDispatcherType: rc.EventDispatcherType,
		CacheFile:           rc.CacheFile,
		Custom:              rc.CloneCustom(),
		Profiles:            rc.CloneProfiles(),
		TLSConfig:           rc.CloneTLSConfig(),
		extensionOptions:    append([]extension.Option(nil), rc.extensionOptions...),
		extensionConfigs:    cloneExtensionConfigs(rc.extensionConfigs),
	}
}

type InstanceOption func(*InstanceOptions)

// WithExtension declares typed extension options for the Instance lifecycle.
// The extension is initialized with InstanceScope after the regular instance
// options have been applied.
func WithExtension(options ...extension.Option) InstanceOption {
	return func(opts *InstanceOptions) {
		opts.extensionOptions = append(opts.extensionOptions, options...)
	}
}

func WithOrganization(organization string) InstanceOption {
	return func(opts *InstanceOptions) {
		opts.Application.Organization = organization
	}
}

func WithName(name string) InstanceOption {
	return func(opts *InstanceOptions) {
		opts.Application.Name = name
	}
}

func WithModule(module string) InstanceOption {
	return func(opts *InstanceOptions) {
		opts.Application.Module = module
	}
}

func WithGroup(group string) InstanceOption {
	return func(opts *InstanceOptions) {
		opts.Application.Group = group
	}
}

func WithVersion(version string) InstanceOption {
	return func(opts *InstanceOptions) {
		opts.Application.Version = version
	}
}

func WithOwner(owner string) InstanceOption {
	return func(opts *InstanceOptions) {
		opts.Application.Owner = owner
	}
}

func WithEnvironment(environment string) InstanceOption {
	return func(opts *InstanceOptions) {
		opts.Application.Environment = environment
	}
}

func WithRemoteMetadata() InstanceOption {
	return func(opts *InstanceOptions) {
		opts.Application.MetadataType = constant.RemoteMetadataStorageType
	}
}

func WithTag(tag string) InstanceOption {
	return func(opts *InstanceOptions) {
		opts.Application.Tag = tag
	}
}

func WithMetadataServicePort(port int) InstanceOption {
	return func(insOpts *InstanceOptions) {
		insOpts.Application.MetadataServicePort = strconv.Itoa(port)
	}
}

func WithMetadataServiceProtocol(protocol string) InstanceOption {
	return func(insOpts *InstanceOptions) {
		insOpts.Application.MetadataServiceProtocol = protocol
	}
}

// TODO: deal this fuction
// this function I want handle the protocol.Option which
// both server and client can use together.
// like:
//
//	func WithProtocol(opts ...protocol.Option) InstanceOption {
//		proOpts := protocol.NewOptions(opts...)
//
//		log.Warnf("proOpts: %+v", proOpts)
//
//		return func(insOpts *InstanceOptions) {
//			if insOpts.Protocols == nil {
//				insOpts.Protocols = make(map[string]*global.ProtocolConfig)
//			}
//			insOpts.Protocols[proOpts.ID] = proOpts.Protocol
//		}
//	}
//
// but now only work in server side for compat old API.
func WithProtocol(opts ...protocol.ServerOption) InstanceOption {
	proOpts := protocol.NewServerOptions(opts...)

	return func(insOpts *InstanceOptions) {
		if insOpts.Protocols == nil {
			insOpts.Protocols = make(map[string]*global.ProtocolConfig)
		}
		insOpts.Protocols[proOpts.ID] = proOpts.Protocol
	}
}

func WithRegistry(opts ...registry.Option) InstanceOption {
	regOpts := registry.NewOptions(opts...)

	return func(insOpts *InstanceOptions) {
		if insOpts.Registries == nil {
			insOpts.Registries = make(map[string]*global.RegistryConfig)
		}
		insOpts.Registries[regOpts.ID] = regOpts.Registry
	}
}

// WithTracing otel configuration, currently only supports tracing
func WithTracing(opts ...trace.Option) InstanceOption {
	traceOpts := trace.NewOptions(opts...)

	return func(insOpts *InstanceOptions) {
		insOpts.Otel.TracingConfig = traceOpts.Otel.TracingConfig
	}
}

func WithConfigCenter(opts ...config_center.Option) InstanceOption {
	configOpts := config_center.NewOptions(opts...)

	return func(cfg *InstanceOptions) {
		cfg.ConfigCenter = configOpts.Center
	}
}

func WithMetadataReport(opts ...metadata.ReportOption) InstanceOption {
	metadataOpts := metadata.NewReportOptions(opts...)

	return func(cfg *InstanceOptions) {
		cfg.MetadataReport = metadataOpts.MetadataReportConfig
	}
}

func WithMetrics(opts ...metrics.Option) InstanceOption {
	metricOpts := metrics.NewOptions(opts...)

	return func(cfg *InstanceOptions) {
		cfg.Metrics = metricOpts.Metrics
	}
}

// WithQos configures the QoS server, which serves Dubbo Java's operations
// commands such as live, ready and startup on port 22222. It is off unless
// qos.WithEnabled is given.
//
// Its metrics command serves the registry the Prometheus exporter serves, in
// Prometheus text, at GET /metrics for Dubbo Admin. It needs metrics enabled
// with WithMetrics(metrics.WithEnabled()). Admin scrapes from another host,
// so it also needs qos.WithAcceptForeignIPWhitelist, anonymous level
// PROTECTED, or qos.WithAnonymousAllowCommands("metrics").
func WithQos(opts ...qos.Option) InstanceOption {
	return func(insOpts *InstanceOptions) {
		for _, opt := range opts {
			opt(insOpts.Application)
		}
	}
}

func WithLogger(opts ...dubboLogger.Option) InstanceOption {
	loggerOpts := dubboLogger.NewOptions(opts...)

	return func(cfg *InstanceOptions) {
		cfg.Logger = loggerOpts.Logger
	}
}

func WithShutdown(opts ...graceful_shutdown.Option) InstanceOption {
	sdOpts := graceful_shutdown.NewOptions(opts...)

	return func(insOpts *InstanceOptions) {
		insOpts.Shutdown = sdOpts.Shutdown
	}
}

func WithRouter(opts ...router.Option) InstanceOption {
	sdOpts := router.NewOptions(opts...)

	return func(insOpts *InstanceOptions) {
		if insOpts.Router == nil {
			insOpts.Router = make([]*global.RouterConfig, 0)
		}
		insOpts.Router = append(insOpts.Router, sdOpts.Router)
	}
}

// todo(DMwangnima): enumerate specific EventDispatcherType
//func WithEventDispatcherType(typ string) InstanceOption {
//	return func(cfg *InstanceOptions) {
//		cfg.EventDispatcherType = typ
//	}
//}

//func WithCacheFile(file string) InstanceOption {
//	return func(cfg *InstanceOptions) {
//		cfg.CacheFile = file
//	}
//}

func WithCustom(configMap map[string]any) InstanceOption {
	return func(cfg *InstanceOptions) {
		custom := global.DefaultCustomConfig()
		maps.Copy(custom.ConfigMap, configMap)
		cfg.Custom = custom
	}
}

//func WithProfiles(opts ...global.ProfilesOption) InstanceOption {
//	proCfg := new(global.ProfilesConfig)
//	for _, opt := range opts {
//		opt(proCfg)
//	}
//
//	return func(cfg *InstanceOptions) {
//		cfg.Profiles = proCfg
//	}
//}

func WithTLS(opts ...tls.Option) InstanceOption {
	tlsOpts := tls.NewOptions(opts...)

	return func(insOpts *InstanceOptions) {
		if insOpts.TLSConfig == nil {
			insOpts.TLSConfig = new(global.TLSConfig)
		}
		insOpts.TLSConfig = tlsOpts.TLSConf
	}
}
