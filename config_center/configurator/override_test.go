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

package configurator

import (
	"fmt"
	"testing"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/config_center/parser"
)

const (
	defaults = "default"
	override = "override"
	failfast = "failfast"
	failover = "failover"
)

func TestConfigureVersion2p6(t *testing.T) {
	url, err := common.NewURL("override://0.0.0.0:0/com.xxx.mock.userProvider?group=1&version=1&cluster=failfast&application=BDTService")
	require.NoError(t, err)
	configurator := extension.GetConfigurator(defaults, url)
	assert.Equal(t, override, configurator.GetUrl().Protocol)

	providerUrl, err := common.NewURL("jsonrpc://127.0.0.1:20001/com.ikurento.user.UserProvider?anyhost=true&app.version=0.0.1&application=BDTService&category=providers&cluster=failover&dubbo=dubbo-provider-golang-2.6.0&environment=dev&group=&interface=com.ikurento.user.UserProvider&ip=10.32.20.124&loadbalance=random&methods.GetUser.loadbalance=random&methods.GetUser.retries=1&methods.GetUser.weight=0&module=dubbogo+user-info+server&name=BDTService&organization=ikurento.com&owner=ZX&pid=64225&retries=0&service.filter=echo&side=provider&timestamp=1562076628&version=&warmup=100")
	require.NoError(t, err)
	configurator.Configure(providerUrl)
	assert.Equal(t, failfast, providerUrl.GetParam(constant.ClusterKey, ""))
}

func TestConfigureVersionOverrideAddr(t *testing.T) {
	url, err := common.NewURL("override://0.0.0.0:0/com.xxx.mock.userProvider?group=1&version=1&cluster=failfast&application=BDTService&providerAddresses=127.0.0.2:20001|127.0.0.3:20001")
	require.NoError(t, err)
	configurator := extension.GetConfigurator(defaults, url)
	assert.Equal(t, override, configurator.GetUrl().Protocol)

	providerUrl, err := common.NewURL("jsonrpc://127.0.0.1:20001/com.ikurento.user.UserProvider?anyhost=true&app.version=0.0.1&application=BDTService&category=providers&cluster=failover&dubbo=dubbo-provider-golang-2.6.0&environment=dev&group=&interface=com.ikurento.user.UserProvider&ip=10.32.20.124&loadbalance=random&methods.GetUser.loadbalance=random&methods.GetUser.retries=1&methods.GetUser.weight=0&module=dubbogo+user-info+server&name=BDTService&organization=ikurento.com&owner=ZX&pid=64225&retries=0&service.filter=echo&side=provider&timestamp=1562076628&version=&warmup=100")
	require.NoError(t, err)
	configurator.Configure(providerUrl)
	assert.Equal(t, failover, providerUrl.GetParam(constant.ClusterKey, ""))
}

func TestConfigureVersion2p6WithIp(t *testing.T) {
	url, err := common.NewURL("override://127.0.0.1:20001/com.xxx.mock.userProvider?group=1&version=1&cluster=failfast&application=BDTService")
	require.NoError(t, err)
	configurator := extension.GetConfigurator(defaults, url)
	assert.Equal(t, override, configurator.GetUrl().Protocol)

	providerUrl, err := common.NewURL("jsonrpc://127.0.0.1:20001/com.ikurento.user.UserProvider?anyhost=true&app.version=0.0.1&application=BDTService&category=providers&cluster=failover&dubbo=dubbo-provider-golang-2.6.0&environment=dev&group=&interface=com.ikurento.user.UserProvider&ip=10.32.20.124&loadbalance=random&methods.GetUser.loadbalance=random&methods.GetUser.retries=1&methods.GetUser.weight=0&module=dubbogo+user-info+server&name=BDTService&organization=ikurento.com&owner=ZX&pid=64225&retries=0&service.filter=echo&side=provider&timestamp=1562076628&version=&warmup=100")
	require.NoError(t, err)
	configurator.Configure(providerUrl)
	assert.Equal(t, failfast, providerUrl.GetParam(constant.ClusterKey, ""))
}

func TestConfigureVersion2p7(t *testing.T) {
	url, err := common.NewURL("jsonrpc://0.0.0.0:20001/com.xxx.mock.userProvider?group=1&version=1&cluster=failfast&application=BDTService&configVersion=1.0&side=provider")
	require.NoError(t, err)
	configurator := extension.GetConfigurator(defaults, url)

	providerUrl, err := common.NewURL("jsonrpc://127.0.0.1:20001/com.ikurento.user.UserProvider?anyhost=true&app.version=0.0.1&application=BDTService&category=providers&cluster=failover&dubbo=dubbo-provider-golang-2.6.0&environment=dev&group=&interface=com.ikurento.user.UserProvider&ip=10.32.20.124&loadbalance=random&methods.GetUser.loadbalance=random&methods.GetUser.retries=1&methods.GetUser.weight=0&module=dubbogo+user-info+server&name=BDTService&organization=ikurento.com&owner=ZX&pid=64225&retries=0&service.filter=echo&side=provider&timestamp=1562076628&version=&warmup=100")
	require.NoError(t, err)
	configurator.Configure(providerUrl)
	assert.Equal(t, failfast, providerUrl.GetParam(constant.ClusterKey, ""))
}

// applyRule sends a rule through the same steps as a rule from the config center and returns the new timeout.
func applyRule(t *testing.T, rule string, target *common.URL) string {
	urls, err := (&parser.DefaultConfigurationParser{}).ParseToUrls(rule)
	require.NoError(t, err)
	require.NotEmpty(t, urls)
	for _, url := range urls {
		extension.GetDefaultConfigurator(url).Configure(target)
	}
	return target.GetParam(constant.TimeoutKey, "")
}

func newTarget(t *testing.T, side, ip, service, app string) *common.URL {
	url, err := common.NewURL(fmt.Sprintf("dubbo://%s:20000/%s?side=%s&application=%s&timeout=3000", ip, service, side, app))
	require.NoError(t, err)
	return url
}

func TestConfigureRuleAddress(t *testing.T) {
	const (
		service    = "com.x.UserService"
		providerIP = "10.0.0.1"
		ignored    = "3000"
		applied    = "1"
	)
	localIP := common.GetLocalIp()

	tests := []struct {
		name      string
		version   string
		side      string
		addresses string
		want      string
	}{
		{"any host on consumer", "v2.7", "consumer", `["0.0.0.0"]`, applied},
		{"any host on provider", "v2.7", "provider", `["0.0.0.0"]`, applied},
		{"no address on consumer", "v2.7", "consumer", `[]`, applied},
		{"no address on provider", "v2.7", "provider", `[]`, applied},
		{"no version", "", "provider", `["0.0.0.0"]`, applied},
		{"consumer address", "v2.7", "consumer", `["` + localIP + `"]`, applied},
		{"provider address", "v2.7", "provider", `["10.0.0.1"]`, applied},
		{"provider address before 2.7", "", "provider", `["10.0.0.1"]`, ignored},
		{"other consumer", "v2.7", "consumer", `["192.0.2.1"]`, ignored},
		{"other provider", "v2.7", "provider", `["192.0.2.1"]`, ignored},
		{"several addresses", "v2.7", "provider", `["192.0.2.1", "10.0.0.1"]`, applied},
		{"port 0 on consumer", "v2.7", "consumer", `["0.0.0.0:0"]`, applied},
		{"port 0 on provider", "v2.7", "provider", `["0.0.0.0:0"]`, applied},
		{"provider address with port 0", "v2.7", "provider", `["10.0.0.1:0"]`, ignored},
		{"same port", "v2.7", "provider", `["10.0.0.1:20000"]`, applied},
		{"other port", "v2.7", "provider", `["10.0.0.1:20001"]`, ignored},
		{"v3 stays ignored", "v3.0", "consumer", `["0.0.0.0"]`, ignored},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rule := fmt.Sprintf(`configVersion: %s
scope: service
key: com.x.UserService
enabled: true
configs:
- addresses: %s
  side: %s
  parameters:
    timeout: "1"`, tt.version, tt.addresses, tt.side)
			assert.Equal(t, tt.want, applyRule(t, rule, newTarget(t, tt.side, providerIP, service, "app")))

			otherSide := "provider"
			if tt.side == otherSide {
				otherSide = "consumer"
			}
			assert.Equal(t, ignored, applyRule(t, rule, newTarget(t, otherSide, providerIP, service, "app")))
		})
	}
}

func TestConfigureRuleIPv6WithPort(t *testing.T) {
	rule := `configVersion: v2.7
scope: service
key: com.x.UserService
enabled: true
configs:
- addresses: ["[2001:db8::1]:20000"]
  side: provider
  parameters:
    timeout: "1"`
	assert.Equal(t, "1", applyRule(t, rule, newTarget(t, "provider", "[2001:db8::1]", "com.x.UserService", "app")))
}

func TestConfigureRuleWithoutPortScope(t *testing.T) {
	serviceRule := `configVersion: v2.7
scope: service
key: com.x.UserService
enabled: true
configs:
- addresses: ["0.0.0.0"]
  applications: ["app-a", "app-b"]
  side: consumer
  parameters:
    timeout: "1"`
	appRule := `configVersion: v2.7
scope: application
key: app-a
enabled: true
configs:
- addresses: ["0.0.0.0"]
  services: ["com.x.UserService", "com.x.OrderService"]
  side: consumer
  parameters:
    timeout: "1"`
	allServicesRule := `configVersion: v2.7
scope: application
key: app-a
enabled: true
configs:
- side: consumer
  parameters:
    timeout: "1"`
	disabledRule := `configVersion: v2.7
scope: service
key: com.x.UserService
enabled: false
configs:
- addresses: ["0.0.0.0"]
  side: consumer
  parameters:
    timeout: "1"`
	providerAddressRule := `configVersion: v2.7
scope: service
key: com.x.UserService
enabled: true
configs:
- providerAddresses: ["10.0.0.2:20000"]
  side: consumer
  parameters:
    timeout: "1"`
	matchRule := `configVersion: v2.7
scope: service
key: com.x.UserService
enabled: true
configs:
- match:
    app:
      oneof:
      - exact: app-b
  side: consumer
  parameters:
    timeout: "1"`

	tests := []struct {
		name    string
		rule    string
		service string
		app     string
		want    string
	}{
		{"first application", serviceRule, "com.x.UserService", "app-a", "1"},
		{"second application", serviceRule, "com.x.UserService", "app-b", "1"},
		{"application not listed", serviceRule, "com.x.UserService", "app-c", "3000"},
		{"first service", appRule, "com.x.UserService", "app-a", "1"},
		{"second service", appRule, "com.x.OrderService", "app-a", "1"},
		{"service not listed", appRule, "com.x.CartService", "app-a", "3000"},
		{"all services", allServicesRule, "com.x.CartService", "app-a", "1"},
		{"all services of another application", allServicesRule, "com.x.CartService", "app-b", "3000"},
		{"disabled", disabledRule, "com.x.UserService", "app-a", "3000"},
		{"other provider address", providerAddressRule, "com.x.UserService", "app-a", "3000"},
		{"match condition is not skipped", matchRule, "com.x.UserService", "app-a", "3000"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, applyRule(t, tt.rule, newTarget(t, "consumer", "10.0.0.1", tt.service, tt.app)))
		})
	}
}
