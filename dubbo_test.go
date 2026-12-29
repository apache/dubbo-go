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
	"errors"
	"maps"
	"testing"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/client"
	commonCfg "dubbo.apache.org/dubbo-go/v3/common/config"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/config_center"
	"dubbo.apache.org/dubbo-go/v3/global"
	"dubbo.apache.org/dubbo-go/v3/metadata"
	"dubbo.apache.org/dubbo-go/v3/metrics"
	"dubbo.apache.org/dubbo-go/v3/qos"
	"dubbo.apache.org/dubbo-go/v3/registry"
	"dubbo.apache.org/dubbo-go/v3/server"
)

type instanceEntryConfig struct {
	prefix      string
	Value       int
	initialized extension.Scope
	onInit      func(*instanceEntryConfig)
}

func (c *instanceEntryConfig) Prefix() string {
	return c.prefix
}

func (c *instanceEntryConfig) New() extension.Config {
	return &instanceEntryConfig{
		prefix: c.prefix,
		Value:  1,
		onInit: c.onInit,
	}
}

func (c *instanceEntryConfig) Init(scope extension.Scope) error {
	if scope != extension.InstanceScope && scope != extension.ClientScope {
		return errors.New("instance or client scope is required")
	}
	c.initialized = scope
	if c.onInit != nil {
		c.onInit(c)
	}
	return nil
}

func (c *instanceEntryConfig) FilterNames(extension.Scope) []string {
	return nil
}

type instanceEntryOption struct {
	prefix string
	value  int
}

func (o instanceEntryOption) Prefix() string {
	return o.prefix
}

func (o instanceEntryOption) Apply(config extension.Config) error {
	config.(*instanceEntryConfig).Value = o.value
	return nil
}

type configCenterEntryConfig struct {
	prefix      string
	LocalValue  int `yaml:"local-value"`
	RemoteValue int `yaml:"remote-value"`
	onInit      func(*configCenterEntryConfig)
}

func (c *configCenterEntryConfig) Prefix() string {
	return c.prefix
}

func (c *configCenterEntryConfig) New() extension.Config {
	return &configCenterEntryConfig{prefix: c.prefix, onInit: c.onInit}
}

func (c *configCenterEntryConfig) Init(scope extension.Scope) error {
	if scope != extension.ClientScope {
		return errors.New("client scope is required")
	}
	if c.onInit != nil {
		c.onInit(c)
	}
	return nil
}

func (c *configCenterEntryConfig) FilterNames(extension.Scope) []string {
	return nil
}

func TestWithExtensionBuildsInstanceConfig(t *testing.T) {
	const prefix = "instance-entry"
	extension.UnregisterConfig(prefix)
	t.Cleanup(func() { extension.UnregisterConfig(prefix) })

	var initialized *instanceEntryConfig
	require.NoError(t, extension.RegisterConfig(&instanceEntryConfig{
		prefix: prefix,
		onInit: func(config *instanceEntryConfig) {
			initialized = config
		},
	}))

	_, err := NewInstance(WithExtension(instanceEntryOption{prefix: prefix, value: 9}))
	require.NoError(t, err)
	require.NotNil(t, initialized)
	assert.Equal(t, 9, initialized.Value)
	assert.Equal(t, extension.InstanceScope, initialized.initialized)
}

func TestInstancePropagatesRoleSpecificExtensionYAMLToClient(t *testing.T) {
	const prefix = "instance-to-client-entry"
	extension.UnregisterConfig(prefix)
	t.Cleanup(func() { extension.UnregisterConfig(prefix) })

	var initialized *instanceEntryConfig
	require.NoError(t, extension.RegisterConfig(&instanceEntryConfig{
		prefix: prefix,
		onInit: func(config *instanceEntryConfig) {
			initialized = config
		},
	}))

	instance, err := NewInstance(func(opts *InstanceOptions) {
		opts.extensionConfigs = map[string]any{
			prefix: map[string]any{
				"consumer": map[string]any{"value": 7},
			},
		}
	})
	require.NoError(t, err)
	_, err = instance.NewClient()
	require.NoError(t, err)
	require.NotNil(t, initialized)
	assert.Equal(t, 7, initialized.Value)
	assert.Equal(t, extension.ClientScope, initialized.initialized)
}

type testRPCService struct {
	ref string
}

func (s *testRPCService) Reference() string {
	return s.ref
}

func cloneClientDefinitions(src map[string]*client.ClientDefinition) map[string]*client.ClientDefinition {
	return maps.Clone(src)
}

func cloneServiceDefinitions(src map[string]*server.ServiceDefinition) map[string]*server.ServiceDefinition {
	return maps.Clone(src)
}

// TestIndependentConfig tests the configurations of the `instance`, `client`, and `server` are independent.
func TestIndependentConfig(t *testing.T) {
	// instance configuration
	ins, err := NewInstance(
		WithName("dubbo_test"),
		WithRegistry(
			registry.WithZookeeper(),
			registry.WithAddress("127.0.0.1:2181"),
		),
	)
	if err != nil {
		panic(err)
	}

	// client configuration, ensure that the `instance` configuration can be passed to the `client`.
	_, err = ins.NewClient(
		func(options *client.ClientOptions) {
			assert.Equal(t, "dubbo_test", options.Application.Name)
			options.Application.Name = "dubbo_test_client"
			assert.Equal(t, "dubbo_test_client", options.Application.Name)

			assert.Equal(t, "127.0.0.1:2181", options.Registries[constant.ZookeeperKey].Address)
			options.Registries[constant.ZookeeperKey].Address = "127.0.0.1:2182"
			assert.Equal(t, "127.0.0.1:2182", options.Registries[constant.ZookeeperKey].Address)
		},
	)
	if err != nil {
		panic(err)
	}

	// server configuration, ensure that the `instance` configuration can be passed to the `server`, and the
	// `instance` configuration is not affected by the `client` configuration.
	_, err = ins.NewServer(
		func(options *server.ServerOptions) {
			assert.Equal(t, "dubbo_test", options.Application.Name)
			options.Application.Name = "dubbo_test_server"
			assert.Equal(t, "dubbo_test_server", options.Application.Name)

			assert.Equal(t, "127.0.0.1:2181", options.Registries[constant.ZookeeperKey].Address)
			options.Registries[constant.ZookeeperKey].Address = "127.0.0.1:2183"
			assert.Equal(t, "127.0.0.1:2183", options.Registries[constant.ZookeeperKey].Address)
		},
	)
	if err != nil {
		panic(err)
	}

	// check client configuration again, ensure that the `instance` and `client` configuration is not affected
	// by the `server` configuration.
	_, err = ins.NewClient(
		func(options *client.ClientOptions) {
			assert.Equal(t, "dubbo_test", options.Application.Name)
			options.Application.Name = "dubbo_test_client"
			assert.Equal(t, "dubbo_test_client", options.Application.Name)

			assert.Equal(t, "127.0.0.1:2181", options.Registries[constant.ZookeeperKey].Address)
			options.Registries[constant.ZookeeperKey].Address = "127.0.0.1:2184"
			assert.Equal(t, "127.0.0.1:2184", options.Registries[constant.ZookeeperKey].Address)
		},
	)
	if err != nil {
		panic(err)
	}
}

func TestInstanceOptionsSnapshotIsDetached(t *testing.T) {
	useAgent := false
	ins, err := NewInstance(func(opts *InstanceOptions) {
		opts.Application.Name = "snapshot-app"
		opts.Registries = map[string]*global.RegistryConfig{
			"zk": {
				Protocol:        constant.ZookeeperKey,
				Address:         "127.0.0.1:2181",
				UseAsMetaReport: "false",
			},
		}
		opts.Tracing = map[string]*global.TracingConfig{
			"jaeger": {
				Name:     "jaeger",
				Address:  "127.0.0.1:6831",
				UseAgent: &useAgent,
			},
		}
		opts.Custom = &global.CustomConfig{
			ConfigMap: map[string]any{"k": "v"},
		}
	})
	require.NoError(t, err)

	snapshot := ins.GetInstanceOptionsSnapshot()
	require.NotNil(t, snapshot)
	require.NotNil(t, snapshot.Application)
	require.NotNil(t, snapshot.Registries["zk"])
	require.NotNil(t, snapshot.Tracing["jaeger"])
	require.NotNil(t, snapshot.Tracing["jaeger"].UseAgent)
	require.NotNil(t, snapshot.Custom)

	snapshot.Application.Name = "changed-app"
	snapshot.Registries["zk"].Address = "127.0.0.1:2182"
	*snapshot.Tracing["jaeger"].UseAgent = true
	snapshot.Custom.ConfigMap["k"] = "changed"

	assert.Equal(t, "snapshot-app", ins.insOpts.Application.Name)
	assert.Equal(t, "127.0.0.1:2181", ins.insOpts.Registries["zk"].Address)
	assert.False(t, *ins.insOpts.Tracing["jaeger"].UseAgent)
	assert.Equal(t, "v", ins.insOpts.Custom.ConfigMap["k"])
}

func TestWithCustom(t *testing.T) {
	configMap := map[string]any{"k": "v"}
	ins, err := NewInstance(WithCustom(configMap))
	require.NoError(t, err)

	configMap["k"] = "changed"

	custom := ins.GetCustomConfigSnapshot()
	require.NotNil(t, custom)
	assert.Equal(t, "v", custom.ConfigMap["k"])

	custom.ConfigMap["k"] = "changed-again"
	assert.Equal(t, "v", ins.insOpts.Custom.ConfigMap["k"])
}

func TestGlobalInstanceOptionsSnapshotIsDetached(t *testing.T) {
	prevIns := instanceOptions
	defer func() { instanceOptions = prevIns }()

	instanceOptions = defaultInstanceOptions()
	instanceOptions.Application.Name = "global-snapshot-app"
	instanceOptions.Custom = &global.CustomConfig{
		ConfigMap: map[string]any{"k": "v"},
	}

	snapshot := GetInstanceOptionsSnapshot()
	require.NotNil(t, snapshot)
	require.NotNil(t, snapshot.Application)
	require.NotNil(t, snapshot.Custom)

	snapshot.Application.Name = "changed-app"
	snapshot.Custom.ConfigMap["k"] = "changed"

	assert.Equal(t, "global-snapshot-app", instanceOptions.Application.Name)
	assert.Equal(t, "v", instanceOptions.Custom.ConfigMap["k"])

	custom := GetCustomConfigSnapshot()
	require.NotNil(t, custom)
	custom.ConfigMap["k"] = "changed-again"
	assert.Equal(t, "v", instanceOptions.Custom.ConfigMap["k"])
}

func TestInstanceInitKeepsGlobalOnlyConfigWithConfigCenter(t *testing.T) {
	resetDynamicConfiguration(t)

	const configCenterProtocol = "mock-global-init"
	extension.SetConfigCenterFactory(configCenterProtocol, func() config_center.DynamicConfigurationFactory {
		return &config_center.MockDynamicConfigurationFactory{
			Content: `
dubbo:
  application:
    name: remote-app
`,
		}
	})

	ins, err := NewInstance(func(opts *InstanceOptions) {
		opts.ConfigCenter = &global.CenterConfig{
			Protocol:      configCenterProtocol,
			Address:       "127.0.0.1:8848",
			DataId:        "dubbo.yaml",
			Group:         "dubbo",
			FileExtension: "yaml",
		}
		opts.Shutdown = global.DefaultShutdownConfig()
		opts.Shutdown.ClosingInvokerExpireTime = "7s"
		opts.Protocols = map[string]*global.ProtocolConfig{
			constant.TriProtocol: {
				Name: constant.TriProtocol,
				Port: constant.DefaultTripleProtocolPort,
				TripleConfig: &global.TripleConfig{
					Cors: &global.CorsConfig{
						AllowOrigins: []string{"https://example.com"},
					},
					OpenAPI: &global.OpenAPIConfig{
						Enabled: true,
						Path:    "/dubbo/openapi/",
					},
				},
			},
		}
	})
	require.NoError(t, err)

	assert.Equal(t, "remote-app", ins.insOpts.Application.Name)
	assert.Equal(t, "7s", ins.insOpts.Shutdown.ClosingInvokerExpireTime)
	tri := ins.insOpts.Protocols[constant.TriProtocol]
	require.NotNil(t, tri)
	require.NotNil(t, tri.TripleConfig)
	require.NotNil(t, tri.TripleConfig.Cors)
	require.NotNil(t, tri.TripleConfig.OpenAPI)
	assert.Equal(t, []string{"https://example.com"}, tri.TripleConfig.Cors.AllowOrigins)
	assert.Equal(t, "/dubbo/openapi", tri.TripleConfig.OpenAPI.Path)
	defaultOpenAPI := global.DefaultOpenAPIConfig()
	assert.Equal(t, defaultOpenAPI.InfoTitle, tri.TripleConfig.OpenAPI.InfoTitle)
	assert.Equal(t, defaultOpenAPI.InfoVersion, tri.TripleConfig.OpenAPI.InfoVersion)
	assert.Equal(t, defaultOpenAPI.DefaultConsumesMediaTypes, tri.TripleConfig.OpenAPI.DefaultConsumesMediaTypes)
	assert.Equal(t, defaultOpenAPI.DefaultProducesMediaTypes, tri.TripleConfig.OpenAPI.DefaultProducesMediaTypes)
	assert.Equal(t, defaultOpenAPI.DefaultHttpStatusCodes, tri.TripleConfig.OpenAPI.DefaultHttpStatusCodes)
	require.NotNil(t, tri.TripleConfig.OpenAPI.Settings)

	_, err = ins.NewServer(func(options *server.ServerOptions) {
		require.NotNil(t, options.Shutdown)
		assert.Equal(t, "7s", options.Shutdown.ClosingInvokerExpireTime)

		tri := options.Protocols[constant.TriProtocol]
		require.NotNil(t, tri)
		require.NotNil(t, tri.TripleConfig)
		require.NotNil(t, tri.TripleConfig.Cors)
		require.NotNil(t, tri.TripleConfig.OpenAPI)
		assert.Equal(t, []string{"https://example.com"}, tri.TripleConfig.Cors.AllowOrigins)
		assert.Equal(t, "/dubbo/openapi", tri.TripleConfig.OpenAPI.Path)
		assert.Equal(t, defaultOpenAPI.InfoTitle, tri.TripleConfig.OpenAPI.InfoTitle)
		assert.Equal(t, defaultOpenAPI.InfoVersion, tri.TripleConfig.OpenAPI.InfoVersion)
		assert.Equal(t, defaultOpenAPI.DefaultConsumesMediaTypes, tri.TripleConfig.OpenAPI.DefaultConsumesMediaTypes)
		assert.Equal(t, defaultOpenAPI.DefaultProducesMediaTypes, tri.TripleConfig.OpenAPI.DefaultProducesMediaTypes)
		assert.Equal(t, defaultOpenAPI.DefaultHttpStatusCodes, tri.TripleConfig.OpenAPI.DefaultHttpStatusCodes)
		require.NotNil(t, tri.TripleConfig.OpenAPI.Settings)
	})
	require.NoError(t, err)
}

func TestInstanceInitDefaultsGlobalProtocolBeforeNewServer(t *testing.T) {
	ins, err := NewInstance(func(opts *InstanceOptions) {
		opts.Protocols = map[string]*global.ProtocolConfig{
			constant.TriProtocol: {},
		}
	})
	require.NoError(t, err)

	tri := ins.insOpts.Protocols[constant.TriProtocol]
	require.NotNil(t, tri)
	assert.Equal(t, constant.TriProtocol, tri.Name)
	assert.Equal(t, constant.DefaultTripleProtocolPort, tri.Port)

	_, err = ins.NewServer(func(options *server.ServerOptions) {
		tri := options.Protocols[constant.TriProtocol]
		require.NotNil(t, tri)
		assert.Equal(t, constant.TriProtocol, tri.Name)
		assert.Equal(t, constant.DefaultTripleProtocolPort, tri.Port)
	})
	require.NoError(t, err)
}

func TestInstanceInitAddsDefaultGlobalProtocolWhenEmpty(t *testing.T) {
	ins, err := NewInstance()
	require.NoError(t, err)

	tri := ins.insOpts.Protocols[constant.TriProtocol]
	require.NotNil(t, tri)
	assert.Equal(t, constant.TriProtocol, tri.Name)
	assert.Equal(t, constant.DefaultTripleProtocolPort, tri.Port)
	assert.Equal(t, "4mib", tri.MaxServerRecvMsgSize)
}

func TestInstanceInitTranslatesGlobalRegistryAddress(t *testing.T) {
	ins, err := NewInstance(func(opts *InstanceOptions) {
		opts.Registries = map[string]*global.RegistryConfig{
			"zk": {
				Address:         "zookeeper://127.0.0.1:2181?unused=true",
				UseAsMetaReport: "false",
			},
		}
	})
	require.NoError(t, err)

	reg := ins.insOpts.Registries["zk"]
	require.NotNil(t, reg)
	assert.Equal(t, constant.ZookeeperKey, reg.Protocol)
	assert.Equal(t, "127.0.0.1:2181", reg.Address)

	_, err = ins.NewClient(func(options *client.ClientOptions) {
		reg := options.Registries["zk"]
		require.NotNil(t, reg)
		assert.Equal(t, constant.ZookeeperKey, reg.Protocol)
		assert.Equal(t, "127.0.0.1:2181", reg.Address)
	})
	require.NoError(t, err)

	_, err = ins.NewServer(func(options *server.ServerOptions) {
		reg := options.Registries["zk"]
		require.NotNil(t, reg)
		assert.Equal(t, constant.ZookeeperKey, reg.Protocol)
		assert.Equal(t, "127.0.0.1:2181", reg.Address)
	})
	require.NoError(t, err)
}

func TestInstanceInitRejectsDuplicateGlobalRegistryAddress(t *testing.T) {
	_, err := NewInstance(func(opts *InstanceOptions) {
		opts.Registries = map[string]*global.RegistryConfig{
			"zk-a": {
				Protocol: "zookeeper",
				Address:  "127.0.0.1:2181",
			},
			"zk-b": {
				Protocol: "zookeeper",
				Address:  "127.0.0.1:2181",
			},
		}
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "duplicate registry address")
}

func TestInstanceInitPropagatesTLSConfig(t *testing.T) {
	assertTLS := func(t *testing.T, cfg *global.TLSConfig) {
		t.Helper()
		require.NotNil(t, cfg)
		assert.Equal(t, "ca.pem", cfg.CACertFile)
		assert.Equal(t, "cert.pem", cfg.TLSCertFile)
		assert.Equal(t, "key.pem", cfg.TLSKeyFile)
		assert.Equal(t, "dubbo.example", cfg.TLSServerName)
	}

	ins, err := NewInstance(func(opts *InstanceOptions) {
		opts.TLSConfig = &global.TLSConfig{
			CACertFile:    "ca.pem",
			TLSCertFile:   "cert.pem",
			TLSKeyFile:    "key.pem",
			TLSServerName: "dubbo.example",
		}
	})
	require.NoError(t, err)
	assertTLS(t, ins.insOpts.TLSConfig)

	_, err = ins.NewClient(func(options *client.ClientOptions) {
		assertTLS(t, options.TLS)
	})
	require.NoError(t, err)

	_, err = ins.NewServer(func(options *server.ServerOptions) {
		assertTLS(t, options.TLS)
	})
	require.NoError(t, err)
}

func TestInstanceInitUsesGlobalMetricsDefaults(t *testing.T) {
	enabled := true
	rc := defaultInstanceOptions()
	rc.Metrics = &global.MetricsConfig{Enable: &enabled}

	require.NoError(t, rc.finalizeGlobalOptionsWithRuntimeActivation(false))

	require.NotNil(t, rc.Metrics.EnableMetadata)
	require.NotNil(t, rc.Metrics.EnableRegistry)
	require.NotNil(t, rc.Metrics.EnableConfigCenter)
	require.NotNil(t, rc.Metrics.Prometheus)
	require.NotNil(t, rc.Metrics.Prometheus.Exporter)
	require.NotNil(t, rc.Metrics.Prometheus.Exporter.Enabled)
	assert.False(t, *rc.Metrics.EnableMetadata)
	assert.False(t, *rc.Metrics.EnableRegistry)
	assert.False(t, *rc.Metrics.EnableConfigCenter)
	assert.True(t, *rc.Metrics.Prometheus.Exporter.Enabled)
}

// TestWithQosSetsApplicationConfig verifies that the QoS options land on the
// application config that servers and clients receive.
func TestWithQosSetsApplicationConfig(t *testing.T) {
	rc := defaultInstanceOptions()
	WithQos(qos.WithEnabled(), qos.WithPort(33333), qos.WithAnonymousAllowCommands("metrics"))(rc)

	app := rc.CloneApplication()
	cfg := qos.BuildConfig(app)
	require.NotNil(t, cfg)
	assert.Equal(t, "33333", cfg.Port)
	assert.Equal(t, "metrics", cfg.AnonymousAllowCommands)
	assert.Nil(t, qos.BuildConfig(defaultInstanceOptions().CloneApplication()), "QoS is off by default")
}

func TestHistogramConfigDefaultsAndURL(t *testing.T) {
	for _, present := range []bool{false, true} {
		rc := defaultInstanceOptions()
		rc.Metrics = &global.MetricsConfig{}
		if present {
			rc.Metrics.Histogram = &global.HistogramConfig{}
		}
		require.NoError(t, rc.initGlobalMetrics(false))
		require.NotNil(t, rc.Metrics.Histogram)
		require.NotNil(t, rc.Metrics.Histogram.Enabled)
		assert.False(t, *rc.Metrics.Histogram.Enabled)
		assert.Equal(t, []float64{0.1, 0.3, 0.5, 1, 3, 5, 10}, rc.Metrics.Histogram.Buckets)
		u := metricsURL(rc)
		assert.False(t, u.GetParamBool(constant.HistogramEnabledKey, true))
		assert.False(t, u.GetParamBool(constant.HistogramExemplarsKey, true))
		assert.Equal(t, "0.1,0.3,0.5,1,3,5,10", u.GetParam(constant.HistogramBucketsKey, ""))
	}
}

func TestHistogramFunctionalConfigAndClone(t *testing.T) {
	rc := defaultInstanceOptions()
	WithMetrics(metrics.WithEnabled(), metrics.WithHistogramEnabled(), metrics.WithHistogramExemplars(), metrics.WithHistogramBuckets([]float64{0.0005, 0.005}))(rc)
	require.NoError(t, rc.initGlobalMetrics(false))
	u := metricsURL(rc)
	assert.True(t, u.GetParamBool(constant.HistogramEnabledKey, false))
	assert.Equal(t, "0.0005,0.005", u.GetParam(constant.HistogramBucketsKey, ""))
	assert.True(t, u.GetParamBool(constant.HistogramExemplarsKey, false))
	clone := rc.CloneMetrics()
	assert.True(t, clone.RPCExemplarsEnabled())
	clone.Histogram.Buckets[0] = 10
	*clone.Histogram.Enabled = false
	assert.Equal(t, []float64{0.0005, 0.005}, rc.Metrics.Histogram.Buckets)
	assert.True(t, *rc.Metrics.Histogram.Enabled)
}

func TestInstanceInitPreservesGlobalTracingConfig(t *testing.T) {
	ins, err := NewInstance(func(opts *InstanceOptions) {
		opts.Tracing = map[string]*global.TracingConfig{
			"jaeger": {
				Address: "127.0.0.1:6831",
			},
		}
	})
	require.NoError(t, err)

	assert.Equal(t, "jaeger", ins.insOpts.Provider.TracingKey)
	assert.Equal(t, "jaeger", ins.insOpts.Consumer.TracingKey)

	tracing := ins.insOpts.Tracing["jaeger"]
	require.NotNil(t, tracing)
	assert.Equal(t, "jaeger", tracing.Name)
	assert.Equal(t, "127.0.0.1:6831", tracing.Address)
	require.NotNil(t, tracing.UseAgent)
	assert.False(t, *tracing.UseAgent)
}

func TestInstanceProcessAppliesDynamicUpdatesToLiveOptions(t *testing.T) {
	ins, err := NewInstance(func(opts *InstanceOptions) {
		opts.Application = &global.ApplicationConfig{
			Name:    "stable-app",
			Version: "1.0.0",
		}
		opts.Consumer = global.DefaultConsumerConfig()
		opts.Consumer.RequestTimeout = "3s"
		opts.Registries = map[string]*global.RegistryConfig{
			"zk": {
				Protocol:        "zookeeper",
				Address:         "127.0.0.1:2181",
				Timeout:         "5s",
				UseAsMetaReport: "false",
			},
		}
		opts.Shutdown = global.DefaultShutdownConfig()
		opts.Shutdown.ClosingInvokerExpireTime = "7s"
		opts.TLSConfig = &global.TLSConfig{
			CACertFile:    "ca.pem",
			TLSCertFile:   "cert.pem",
			TLSKeyFile:    "key.pem",
			TLSServerName: "dubbo.example",
		}
	})
	require.NoError(t, err)

	ins.insOpts.Process(&config_center.ConfigChangeEvent{Value: `
dubbo:
  application:
    name: dynamic-app
  registries:
    zk:
      timeout: 9s
  consumer:
    request-timeout: 11s
  shutdown:
    closing-invoker-expire-time: 2s
`})

	assert.Equal(t, "stable-app", ins.insOpts.Application.Name)
	assert.Equal(t, "1.0.0", ins.insOpts.Application.Version)
	assert.Equal(t, "9s", ins.insOpts.Registries["zk"].Timeout)
	assert.Equal(t, "11s", ins.insOpts.Consumer.RequestTimeout)
	assert.Equal(t, "7s", ins.insOpts.Shutdown.ClosingInvokerExpireTime)
	require.NotNil(t, ins.insOpts.TLSConfig)
	assert.Equal(t, "dubbo.example", ins.insOpts.TLSConfig.TLSServerName)
}

func TestInstanceProcessDoesNotMutateLiveOptionsOnInvalidPayload(t *testing.T) {
	ins, err := NewInstance(WithName("stable-app"))
	require.NoError(t, err)

	ins.insOpts.Process(&config_center.ConfigChangeEvent{Value: 123})

	assert.Equal(t, "stable-app", ins.insOpts.Application.Name)
}

func TestWithMetadataReportPreservesReportDefinitionThroughConversion(t *testing.T) {
	opts := defaultInstanceOptions()
	WithMetadataReport(
		metadata.WithNacos(),
		metadata.WithAddress("127.0.0.1:8848"),
		metadata.WithReportDefinition(false),
	)(opts)

	reportOpts, err := reportConfigToReportOptions(opts.MetadataReport)
	require.NoError(t, err)
	require.NotNil(t, reportOpts.ReportDefinition)
	assert.False(t, *reportOpts.ReportDefinition)
}

func TestSetProviderServiceRegistersByReference(t *testing.T) {
	proLock.Lock()
	original := cloneServiceDefinitions(providerServices)
	providerServices = make(map[string]*server.ServiceDefinition)
	proLock.Unlock()

	defer func() {
		proLock.Lock()
		providerServices = original
		proLock.Unlock()
	}()

	svc := &testRPCService{ref: "provider.test.Service"}
	SetProviderService(svc)

	proLock.RLock()
	defer proLock.RUnlock()
	def, ok := providerServices[svc.Reference()]
	require.True(t, ok)
	require.NotNil(t, def)
	assert.Equal(t, svc, def.Handler)
}

func TestGetConsumerConnectionFromConsumerServices(t *testing.T) {
	conLock.Lock()
	original := cloneClientDefinitions(consumerServices)
	consumerServices = make(map[string]*client.ClientDefinition)
	conLock.Unlock()

	defer func() {
		conLock.Lock()
		consumerServices = original
		conLock.Unlock()
	}()

	svc := &testRPCService{ref: "consumer.test.Service"}
	SetConsumerService(svc)

	conn, err := GetConsumerConnection(svc.Reference())
	require.Error(t, err)
	require.Nil(t, conn)

	expectedConn := &client.Connection{}
	conLock.Lock()
	consumerServices[svc.Reference()].SetConnection(expectedConn)
	conLock.Unlock()

	conn, err = GetConsumerConnection(svc.Reference())
	require.NoError(t, err)
	assert.Equal(t, expectedConn, conn)
}

func resetDynamicConfiguration(t *testing.T) {
	t.Helper()
	env := commonCfg.GetEnvInstance()
	original := env.GetDynamicConfiguration()
	env.SetDynamicConfiguration(nil)
	t.Cleanup(func() {
		env.SetDynamicConfiguration(original)
	})
}

func TestConfigCenterMergesExtensionConfig(t *testing.T) {
	resetDynamicConfiguration(t)

	const prefix = "config-center-extension"
	const configCenterProtocol = "mock-extension-config-center"
	extension.UnregisterConfig(prefix)
	t.Cleanup(func() { extension.UnregisterConfig(prefix) })

	var initialized *configCenterEntryConfig
	require.NoError(t, extension.RegisterConfig(&configCenterEntryConfig{
		prefix: prefix,
		onInit: func(config *configCenterEntryConfig) {
			initialized = config
		},
	}))
	extension.SetConfigCenterFactory(configCenterProtocol, func() config_center.DynamicConfigurationFactory {
		return &config_center.MockDynamicConfigurationFactory{Content: `
dubbo:
  extensions:
    config-center-extension:
      consumer:
        remote-value: 7
`}
	})

	ins, err := NewInstance(func(opts *InstanceOptions) {
		opts.ConfigCenter = &global.CenterConfig{
			Protocol:      configCenterProtocol,
			Address:       "127.0.0.1:8848",
			DataId:        "dubbo.yaml",
			Group:         "dubbo",
			FileExtension: "yaml",
		}
		opts.extensionConfigs = map[string]any{
			prefix: map[string]any{
				"consumer": map[string]any{"local-value": 5},
			},
		}
	})
	require.NoError(t, err)
	_, err = ins.NewClient()
	require.NoError(t, err)
	require.NotNil(t, initialized)
	assert.Equal(t, 5, initialized.LocalValue)
	assert.Equal(t, 7, initialized.RemoteValue)
}
