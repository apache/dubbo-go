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

package nacos

import (
	"fmt"
	"testing"
)

import (
	gxset "github.com/dubbogo/gost/container/set"
	nacosClient "github.com/dubbogo/gost/database/kv/nacos"
	"github.com/dubbogo/gost/gof/observer"

	"github.com/nacos-group/nacos-sdk-go/v2/clients/naming_client/naming_cache"
	"github.com/nacos-group/nacos-sdk-go/v2/model"
	"github.com/nacos-group/nacos-sdk-go/v2/vo"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/registry"
)

type cachedNamingClient struct {
	mockClient
	cache    naming_cache.ServiceInfoHolder
	callback func([]model.Instance, error)
}

func (c *cachedNamingClient) SelectAllInstances(p vo.SelectAllInstancesParam) ([]model.Instance, error) {
	service, _ := c.cache.GetServiceInfo(p.ServiceName, p.GroupName, "")
	return naming_cache.NewClusterSelector(nil).SelectInstance(&service), nil
}

func (c *cachedNamingClient) Subscribe(p *vo.SubscribeParam) error {
	c.callback = p.SubscribeCallback
	return nil
}

type instanceRecorder struct {
	registry.ServiceInstancesChangedListener
	instances []registry.ServiceInstance
}

func (l *instanceRecorder) GetServiceNames() *gxset.HashSet { return gxset.NewSet("A") }
func (l *instanceRecorder) OnEvent(e observer.Event) error {
	l.instances = e.(*registry.ServiceInstancesChangedEvent).Instances
	return nil
}

func newCachedDiscovery() (*nacosServiceDiscovery, *cachedNamingClient) {
	c := &cachedNamingClient{}
	n := &nacosServiceDiscovery{
		group:               "test",
		namingClient:        &nacosClient.NacosNamingClient{},
		instanceListenerMap: make(map[string]*gxset.HashSet),
	}
	n.namingClient.SetClient(c)
	return n, c
}

func TestNacosInstanceConversion(t *testing.T) {
	for _, mode := range []string{"pull", "push"} {
		t.Run(mode, func(t *testing.T) {
			n, c := newCachedDiscovery()
			service := model.Service{Hosts: []model.Instance{{
				Ip: "127.0.0.1", Port: 20000, Healthy: false,
				Metadata: map[string]string{idKey: "node-1", constant.Tagkey: "blue"},
			}}}
			c.cache.ServiceInfoMap.Store("test@@A", service)
			l := &instanceRecorder{}
			require.NoError(t, n.AddListener(l))
			var got []registry.ServiceInstance
			if mode == "pull" {
				got = n.GetInstances("A")
			} else {
				c.callback(service.Hosts, nil)
				got = l.instances
			}
			require.Len(t, got, 1)
			first := got[0]
			require.NotContains(t, first.GetMetadata(), idKey)
			second := n.GetInstances("A")
			require.Len(t, second, 1)
			assert.Equal(t, "node-1", first.GetID())
			assert.Equal(t, "node-1", second[0].GetID(), "cached ID after conversion")
			assert.Equal(t, "blue", first.GetTag())
			assert.False(t, first.IsHealthy())
			first.GetMetadata()["local"] = "value"
			assert.NotContains(t, service.Hosts[0].Metadata, "local", "metadata must not alias the cache")
		})
	}
}

func BenchmarkNacosInstanceConversion(b *testing.B) {
	for _, mode := range []string{"pull", "push"} {
		for _, size := range []int{1, 100} {
			b.Run(fmt.Sprintf("%s/%d", mode, size), func(b *testing.B) {
				n, c := newCachedDiscovery()
				service := model.Service{Hosts: make([]model.Instance, size)}
				for i := range service.Hosts {
					service.Hosts[i] = model.Instance{
						Ip: "127.0.0.1", Port: uint64(20000 + i), Healthy: true,
						Metadata: map[string]string{idKey: "node", constant.Tagkey: "blue", "revision": "rev", "zone": "a"},
					}
				}
				c.cache.ServiceInfoMap.Store("test@@A", service)
				l := &instanceRecorder{}
				require.NoError(b, n.AddListener(l))
				b.ReportAllocs()
				for b.Loop() {
					// Restore the ID on both versions so the original implementation
					// never benchmarks an already stripped cache entry.
					for i := range service.Hosts {
						service.Hosts[i].Metadata[idKey] = "node"
					}
					if mode == "pull" {
						l.instances = n.GetInstances("A")
					} else {
						c.callback(service.Hosts, nil)
					}
				}
				require.Len(b, l.instances, size)
			})
		}
	}
}
