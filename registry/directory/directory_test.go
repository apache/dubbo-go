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

package directory

import (
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

import (
	gxset "github.com/dubbogo/gost/container/set"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.uber.org/mock/gomock"
)

import (
	"dubbo.apache.org/dubbo-go/v3/cluster/cluster"
	_ "dubbo.apache.org/dubbo-go/v3/cluster/cluster/failover"
	dirbase "dubbo.apache.org/dubbo-go/v3/cluster/directory/base"
	_ "dubbo.apache.org/dubbo-go/v3/cluster/router/tag"
	"dubbo.apache.org/dubbo-go/v3/common"
	common_cfg "dubbo.apache.org/dubbo-go/v3/common/config"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/config_center"
	configparser "dubbo.apache.org/dubbo-go/v3/config_center/parser"
	"dubbo.apache.org/dubbo-go/v3/global"
	protocolbase "dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
	protocolmock "dubbo.apache.org/dubbo-go/v3/protocol/mock"
	"dubbo.apache.org/dubbo-go/v3/protocol/protocolwrapper"
	"dubbo.apache.org/dubbo-go/v3/registry"
	"dubbo.apache.org/dubbo-go/v3/remoting"
)

func TestSubscribe(t *testing.T) {
	registryDirectory, _ := normalRegistryDir()

	time.Sleep(1e9)
	assert.Len(t, registryDirectory.snapshotCacheInvokers(), 3)
}

func TestSubscribe_InvalidUrl(t *testing.T) {
	url, _ := common.NewURL("mock://127.0.0.1:1111")
	mockRegistry, _ := registry.NewMockRegistry(&common.URL{})
	_, err := NewRegistryDirectory(url, mockRegistry)
	require.Error(t, err)
}

func TestUnexpectedCachedInvokerTypeDoesNotPanic(t *testing.T) {
	registryDirectory := newRegistryDirectoryForConcurrencyTest(t)
	t.Cleanup(registryDirectory.Destroy)
	const key = "unexpected-invoker-type"

	t.Run("grouping", func(t *testing.T) {
		registryDirectory.cacheInvokersMap.Store(key, "not-an-invoker")
		require.NotPanics(t, func() {
			registryDirectory.toGroupInvokers()
		})
		_, exists := registryDirectory.cacheInvokersMap.Load(key)
		assert.False(t, exists)
	})

	t.Run("uncache", func(t *testing.T) {
		registryDirectory.cacheInvokersMap.Store(key, "not-an-invoker")
		var invoker protocolbase.Invoker
		require.NotPanics(t, func() {
			invoker = registryDirectory.uncacheInvokerWithKey(key)
		})
		assert.Nil(t, invoker)
	})

	t.Run("remove closing instance", func(t *testing.T) {
		registryDirectory.cacheInvokersMap.Store(key, "not-an-invoker")
		var removed bool
		require.NotPanics(t, func() {
			removed = registryDirectory.RemoveClosingInstance(key)
		})
		assert.False(t, removed)
	})
}

func TestNewRegistryDirectoryResolvesApplicationAttribute(t *testing.T) {
	tests := []struct {
		name      string
		configure func(registryURL *common.URL, subURL *common.URL)
		wantName  string
	}{
		{
			name: "sub URL attribute",
			configure: func(_ *common.URL, subURL *common.URL) {
				subURL.SetAttribute(constant.ApplicationKey, &global.ApplicationConfig{Name: "sub-attr-app"})
			},
			wantName: "sub-attr-app",
		},
		{
			name: "registry URL param",
			configure: func(registryURL *common.URL, _ *common.URL) {
				registryURL.SetParam(constant.ApplicationKey, "registry-param-app")
			},
			wantName: "registry-param-app",
		},
		{
			name: "sub URL param",
			configure: func(_ *common.URL, subURL *common.URL) {
				subURL.SetParam(constant.ApplicationKey, "sub-param-app")
			},
			wantName: "sub-param-app",
		},
		{
			name:      "default",
			configure: func(_ *common.URL, _ *common.URL) {},
			wantName:  constant.DefaultDubboApp,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			registryURL, subURL := newRegistryDirectoryAttributeTestURL(t)
			tt.configure(registryURL, subURL)

			newRegistryDirectoryForAttributeTest(t, registryURL)

			applicationRaw, ok := registryURL.GetAttribute(constant.ApplicationKey)
			require.True(t, ok)
			application, ok := applicationRaw.(*global.ApplicationConfig)
			require.True(t, ok)
			assert.Equal(t, tt.wantName, application.Name)
		})
	}
}

func TestTypedNilCachedInvokerDoesNotPanic(t *testing.T) {
	registryDirectory, _ := normalRegistryDir()
	const key = "typed-nil-invoker"
	var typedNil *protocolbase.BaseInvoker
	registryDirectory.cacheInvokersMap.Store(key, typedNil)

	require.NotPanics(t, func() {
		registryDirectory.toGroupInvokers()
	})
	_, exists := registryDirectory.cacheInvokersMap.Load(key)
	assert.False(t, exists)
}

func TestNewRegistryDirectoryCopiesRegistriesAttributeFromSubURL(t *testing.T) {
	registryURL, subURL := newRegistryDirectoryAttributeTestURL(t)
	registries := map[string]*global.RegistryConfig{
		"mock-registry": {Protocol: "mock", Address: "127.0.0.1:1111"},
	}
	subURL.SetAttribute(constant.RegistriesConfigKey, registries)

	newRegistryDirectoryForAttributeTest(t, registryURL)

	registriesRaw, ok := registryURL.GetAttribute(constant.RegistriesConfigKey)
	require.True(t, ok)
	assert.Equal(t, registries, registriesRaw)
}

func TestNewRegistryDirectoryUsesDefaultRegistriesAttribute(t *testing.T) {
	registryURL, _ := newRegistryDirectoryAttributeTestURL(t)

	newRegistryDirectoryForAttributeTest(t, registryURL)

	registriesRaw, ok := registryURL.GetAttribute(constant.RegistriesConfigKey)
	require.True(t, ok)
	registries, ok := registriesRaw.(map[string]*global.RegistryConfig)
	require.True(t, ok)
	require.Contains(t, registries, constant.DefaultKey)
	assert.Equal(t, global.DefaultRegistryConfig(), registries[constant.DefaultKey])
}

func TestNewRegistryDirectoryConsumerListenerUsesResolvedApplicationName(t *testing.T) {
	env := common_cfg.GetEnvInstance()
	previousDynamicConfiguration := env.GetDynamicConfiguration()
	dynamicConfiguration := newRecordingDynamicConfiguration()
	env.SetDynamicConfiguration(dynamicConfiguration)
	t.Cleanup(func() {
		env.SetDynamicConfiguration(previousDynamicConfiguration)
	})

	registryURL, subURL := newRegistryDirectoryAttributeTestURL(t)
	subURL.SetParam(constant.ApplicationKey, "consumer-listener-app")

	newRegistryDirectoryForAttributeTest(t, registryURL)

	assert.Contains(t, dynamicConfiguration.keys, "consumer-listener-app"+constant.ConfiguratorSuffix)
}

func Test_Destroy(t *testing.T) {
	registryDirectory, _ := normalRegistryDir()

	time.Sleep(3e9)
	assert.Len(t, registryDirectory.snapshotCacheInvokers(), 3)
	assert.Equal(t, 3, registry.CountSyncMapEntries(registryDirectory.cacheInvokersMap))
	assert.True(t, registryDirectory.IsAvailable())

	registryDirectory.Destroy()
	assert.Empty(t, registryDirectory.snapshotCacheInvokers())
	assert.Zero(t, registry.CountSyncMapEntries(registryDirectory.cacheInvokersMap))
	assert.False(t, registryDirectory.IsAvailable())
}

func TestRegistryDirectoryRemovesRPCStatus(t *testing.T) {
	dir := newRegistryDirectoryForConcurrencyTest(t)
	dir.GetURL().SubURL.SetParam(constant.ClusterKey, constant.DefaultCluster)
	t.Cleanup(func() {
		if !dir.IsDestroyed() {
			dir.Destroy()
		}
		protocolbase.CleanAllStatus()
	})

	const method = "test"
	type invokerStatus struct {
		url     *common.URL
		service *protocolbase.RPCStatus
		method  *protocolbase.RPCStatus
	}
	cacheInvoker := func(rawURL string) invokerStatus {
		t.Helper()
		url := mustURL(t, rawURL)
		dir.storeCachedInvoker(url.GetCacheInvokerMapKey(), protocolbase.NewBaseInvoker(url))
		protocolbase.BeginCount(url, method)
		protocolbase.EndCount(url, method, 100, true)
		serviceStatus := protocolbase.GetURLStatus(url)
		methodStatus := protocolbase.GetMethodStatus(url, method)
		require.Equal(t, int32(1), serviceStatus.GetTotal())
		require.Equal(t, int32(1), methodStatus.GetTotal())
		return invokerStatus{url: url, service: serviceStatus, method: methodStatus}
	}
	closing := cacheInvoker("dubbo://127.0.0.1:20000/RPCStatusService?group=g1")
	remaining := []invokerStatus{
		cacheInvoker("dubbo://127.0.0.1:20001/RPCStatusService?group=g1"),
		cacheInvoker("dubbo://127.0.0.1:20002/RPCStatusService?group=g1"),
		cacheInvoker("dubbo://127.0.0.1:20003/RPCStatusService?group=g2"),
	}
	dir.setNewInvokers()

	assertStatusCleared := func(previous invokerStatus) {
		t.Helper()
		serviceStatus := protocolbase.GetURLStatus(previous.url)
		methodStatus := protocolbase.GetMethodStatus(previous.url, method)
		assert.NotSame(t, previous.service, serviceStatus, previous.url.Location)
		assert.NotSame(t, previous.method, methodStatus, previous.url.Location)
		assert.Equal(t, &protocolbase.RPCStatus{}, serviceStatus, previous.url.Location)
		assert.Equal(t, &protocolbase.RPCStatus{}, methodStatus, previous.url.Location)
	}
	require.True(t, dir.RemoveClosingInstance(closing.url.GetCacheInvokerMapKey()))
	assertStatusCleared(closing)
	require.Len(t, dir.snapshotCacheInvokers(), 2)
	for _, status := range remaining {
		assert.Same(t, status.service, protocolbase.GetURLStatus(status.url), status.url.Location)
		assert.Same(t, status.method, protocolbase.GetMethodStatus(status.url, method), status.url.Location)
	}
	dir.Destroy()
	for _, status := range remaining {
		assertStatusCleared(status)
	}
}

func TestRegistryDirectoryPreservesSharedRPCStatus(t *testing.T) {
	first, _ := normalRegistryDir(true)
	second, _ := normalRegistryDir(true)
	t.Cleanup(func() {
		first.Destroy()
		if !second.IsDestroyed() {
			second.Destroy()
		}
		protocolbase.CleanAllStatus()
	})

	makeEvent := func(timestamp string) *registry.ServiceEvent {
		return &registry.ServiceEvent{
			Action:  remoting.EventTypeAdd,
			Service: mustURL(t, "dubbo://127.0.0.1:20000/SharedRPCStatusService?timestamp="+timestamp),
		}
	}
	first.Notify(makeEvent("1000"))
	second.Notify(makeEvent("1000"))
	require.Len(t, first.snapshotCacheInvokers(), 1)
	require.Len(t, second.snapshotCacheInvokers(), 1)
	url := first.snapshotCacheInvokers()[0].GetURL()
	require.Equal(t, url.Key(), second.snapshotCacheInvokers()[0].GetURL().Key())
	const method = "test"
	call := protocolbase.BeginStatusCall(url, method)
	service := protocolbase.GetURLStatus(url)
	status := protocolbase.GetMethodStatus(url, method)
	require.Equal(t, int32(1), status.GetActive())

	second.Destroy()
	assert.Same(t, service, protocolbase.GetURLStatus(url))
	assert.Same(t, status, protocolbase.GetMethodStatus(url, method))

	first.NotifyAll([]*registry.ServiceEvent{makeEvent("2000")}, func() {})
	require.Len(t, first.snapshotCacheInvokers(), 1)
	replacement := first.snapshotCacheInvokers()[0].GetURL()
	require.NotEqual(t, url.GetCacheInvokerMapKey(), replacement.GetCacheInvokerMapKey())
	require.Equal(t, url.Key(), replacement.Key())
	assert.Same(t, service, protocolbase.GetURLStatus(replacement))
	assert.Same(t, status, protocolbase.GetMethodStatus(replacement, method))
	assert.Equal(t, int32(1), protocolbase.GetMethodActive(replacement, method))

	require.True(t, first.RemoveClosingInstance(replacement.GetCacheInvokerMapKey()))
	call.End(100, true)
	assert.Equal(t, &protocolbase.RPCStatus{}, protocolbase.GetURLStatus(replacement))
	assert.Equal(t, &protocolbase.RPCStatus{}, protocolbase.GetMethodStatus(replacement, method))
}

func BenchmarkStoreCachedInvoker(b *testing.B) {
	dirURL, err := common.NewURL("registry://127.0.0.1:2181/com.ikurento.user.UserProvider")
	if err != nil {
		b.Fatal(err)
	}
	subURL, err := common.NewURL("dubbo://127.0.0.1:20000/BenchRPCStatusService")
	if err != nil {
		b.Fatal(err)
	}
	dirURL.SubURL = subURL
	dir := &RegistryDirectory{
		Directory:        dirbase.NewDirectory(dirURL),
		cacheInvokersMap: &sync.Map{},
		statusReleases:   make(map[string]func()),
	}
	ivk := protocolbase.NewBaseInvoker(subURL)
	key := subURL.GetCacheInvokerMapKey()
	defer protocolbase.CleanAllStatus()

	for b.Loop() {
		dir.storeCachedInvoker(key, ivk)
	}
}

func BenchmarkBatchStoreCachedInvoker100(b *testing.B) {
	dirURL, err := common.NewURL("registry://127.0.0.1:2181/com.ikurento.user.UserProvider")
	if err != nil {
		b.Fatal(err)
	}
	const batchSize = 100
	urls := make([]*common.URL, batchSize)
	invokers := make([]protocolbase.Invoker, batchSize)
	keys := make([]string, batchSize)
	for i := range batchSize {
		u, err := common.NewURL("dubbo://127.0.0.1:" + strconv.Itoa(20000+i) + "/BenchBatchRPCStatusService")
		if err != nil {
			b.Fatal(err)
		}
		urls[i] = u
		invokers[i] = protocolbase.NewBaseInvoker(u)
		keys[i] = u.GetCacheInvokerMapKey()
	}
	dirURL.SubURL = urls[0]
	dir := &RegistryDirectory{
		Directory:        dirbase.NewDirectory(dirURL),
		cacheInvokersMap: &sync.Map{},
		statusReleases:   make(map[string]func(), batchSize),
	}
	defer protocolbase.CleanAllStatus()

	for b.Loop() {
		for i := range batchSize {
			dir.storeCachedInvoker(keys[i], invokers[i])
		}
	}
}

type slowReferProtocol struct {
	protocolbase.BaseProtocol
	started   chan struct{}
	resume    chan struct{}
	destroyed chan struct{}
}

type trackingDestroyInvoker struct {
	*protocolbase.BaseInvoker
	destroyed chan struct{}
}

func (ivk *trackingDestroyInvoker) Destroy() {
	ivk.BaseInvoker.Destroy()
	close(ivk.destroyed)
}

func (p *slowReferProtocol) Refer(url *common.URL) protocolbase.Invoker {
	if url.Port != "20099" {
		return protocolbase.NewBaseInvoker(url)
	}
	close(p.started)
	<-p.resume
	return &trackingDestroyInvoker{
		BaseInvoker: protocolbase.NewBaseInvoker(url),
		destroyed:   p.destroyed,
	}
}

func TestRegistryDirectorySlowReferDoesNotBlockDestroy(t *testing.T) {
	for _, mode := range []string{"Notify", "NotifyAll"} {
		t.Run(mode, func(t *testing.T) {
			dir := newRegistryDirectoryForConcurrencyTest(t)
			p := &slowReferProtocol{
				started:   make(chan struct{}),
				resume:    make(chan struct{}),
				destroyed: make(chan struct{}),
			}
			extension.SetProtocol(protocolwrapper.FILTER, func() protocolbase.Protocol { return p })
			resume := sync.OnceFunc(func() { close(p.resume) })
			var wg sync.WaitGroup
			t.Cleanup(func() {
				resume()
				wg.Wait()
				if !dir.IsDestroyed() {
					dir.Destroy()
				}
				extension.SetProtocol(protocolwrapper.FILTER, protocolwrapper.NewMockProtocolFilter)
			})
			event := &registry.ServiceEvent{
				Action:  remoting.EventTypeAdd,
				Service: mustURL(t, "dubbo://127.0.0.1:20099/SlowReferService"),
			}
			wg.Go(func() {
				if mode == "NotifyAll" {
					dir.NotifyAll([]*registry.ServiceEvent{event}, func() {})
				} else {
					dir.Notify(event)
				}
			})
			select {
			case <-p.started:
			case <-time.After(5 * time.Second):
				t.Fatal("slow Refer did not start")
			}
			done := make(chan struct{})
			wg.Go(func() {
				dir.Destroy()
				close(done)
			})
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("Destroy blocked on slow Refer")
			}
			resume()
			wg.Wait()
			select {
			case <-p.destroyed:
			case <-time.After(5 * time.Second):
				t.Fatal("late invoker was not destroyed")
			}
			assert.Empty(t, dir.statusReleases)
			assert.Zero(t, registry.CountSyncMapEntries(dir.cacheInvokersMap))
			assert.Empty(t, dir.snapshotCacheInvokers())
			assert.Empty(t, dir.RouterChain().Route(dir.consumerURL, &invocation.RPCInvocation{}))
		})
	}
}

func TestRegistryDirectoryDestroyDuringSnapshot(t *testing.T) {
	dir := newRegistryDirectoryForConcurrencyTest(t)
	url := mustURL(t, "dubbo://127.0.0.1:20098/SnapshotService")
	candidate := protocolmock.NewMockInvoker(gomock.NewController(t))
	candidate.EXPECT().GetURL().Return(url)
	candidate.EXPECT().Destroy().Times(1)
	require.Nil(t, dir.storeCachedInvoker(url.GetCacheInvokerMapKey(), candidate))

	// Stop grouping after the cache store but before the snapshot is published.
	grouping := make(chan struct{})
	resume := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(resume) })
	var wg sync.WaitGroup
	t.Cleanup(func() {
		unblock()
		wg.Wait()
		if !dir.IsDestroyed() {
			dir.Destroy()
		}
	})
	candidate.EXPECT().GetURL().DoAndReturn(func() *common.URL {
		close(grouping)
		<-resume
		return url
	})
	candidate.EXPECT().GetURL().Return(url).AnyTimes()
	wg.Go(func() { dir.refreshInvokers(nil) })
	select {
	case <-grouping:
	case <-time.After(5 * time.Second):
		t.Fatal("snapshot preparation did not start")
	}
	wg.Go(dir.Destroy)
	require.Eventually(t, dir.IsDestroyed, 5*time.Second, time.Millisecond)
	unblock()
	wg.Wait()
	assert.Empty(t, dir.statusReleases)
	assert.Zero(t, registry.CountSyncMapEntries(dir.cacheInvokersMap))
	assert.Empty(t, dir.snapshotCacheInvokers())
	assert.Empty(t, dir.RouterChain().Route(dir.consumerURL, &invocation.RPCInvocation{}))
}

func TestRegistryDirectoryRejectsNilURL(t *testing.T) {
	dir := newRegistryDirectoryForConcurrencyTest(t)
	t.Cleanup(dir.Destroy)
	url := mustURL(t, "dubbo://127.0.0.1:20099/NilURLService")
	key := url.GetCacheInvokerMapKey()
	old := protocolbase.NewBaseInvoker(url)
	require.Nil(t, dir.storeCachedInvoker(key, old))
	dir.setNewInvokers()
	status := protocolbase.GetURLStatus(url)
	invalid := protocolmock.NewMockInvoker(gomock.NewController(t))
	invalid.EXPECT().GetURL().Return(nil)
	invalid.EXPECT().Destroy()
	retired := dir.storeCachedInvoker(key, invalid)
	require.Same(t, invalid, retired)
	retired.Destroy()
	dir.setNewInvokers()
	assert.Same(t, status, protocolbase.GetURLStatus(url))
	assert.Same(t, old, dir.snapshotCacheInvokers()[0])
}

func Test_List(t *testing.T) {
	registryDirectory, _ := normalRegistryDir()

	time.Sleep(6e9)
	assert.Len(t, registryDirectory.List(&invocation.RPCInvocation{}), 3)
	assert.True(t, registryDirectory.IsAvailable())
}

func Test_MergeProviderUrl(t *testing.T) {
	registryDirectory, mockRegistry := normalRegistryDir(true)
	providerUrl, _ := common.NewURL("dubbo://0.0.0.0:20000/org.apache.dubbo-go.mockService",
		common.WithParamsValue(constant.ClusterKey, "mock1"),
		common.WithParamsValue(constant.GroupKey, "group"),
		common.WithParamsValue(constant.VersionKey, "1.0.0"))
	mockRegistry.MockEvent(&registry.ServiceEvent{Action: remoting.EventTypeAdd, Service: providerUrl})
	time.Sleep(1e9)
	assert.Len(t, registryDirectory.snapshotCacheInvokers(), 1)
	invokers := registryDirectory.snapshotCacheInvokers()
	if len(invokers) > 0 {
		assert.Equal(t, "mock1", invokers[0].GetURL().GetParam(constant.ClusterKey, ""))
	}
}

func Test_MergeOverrideUrl(t *testing.T) {
	registryDirectory, mockRegistry := normalRegistryDir(true)
	providerUrl, _ := common.NewURL("dubbo://0.0.0.0:20000/org.apache.dubbo-go.mockService",
		common.WithParamsValue(constant.ClusterKey, "mock"),
		common.WithParamsValue(constant.GroupKey, "group"),
		common.WithParamsValue(constant.VersionKey, "1.0.0"))
	mockRegistry.MockEvent(&registry.ServiceEvent{Action: remoting.EventTypeAdd, Service: providerUrl})
Loop1:
	for {
		if len(registryDirectory.snapshotCacheInvokers()) > 0 {
			overrideUrl, _ := common.NewURL("override://0.0.0.0:20000/org.apache.dubbo-go.mockService",
				common.WithParamsValue(constant.ClusterKey, "mock1"),
				common.WithParamsValue(constant.GroupKey, "group"),
				common.WithParamsValue(constant.VersionKey, "1.0.0"))
			mockRegistry.MockEvent(&registry.ServiceEvent{Action: remoting.EventTypeAdd, Service: overrideUrl})
		Loop2:
			for {
				invokers := registryDirectory.snapshotCacheInvokers()
				if len(invokers) > 0 {
					if invokers[0].GetURL().GetParam(constant.ClusterKey, "") == "mock1" {
						assert.Len(t, invokers, 1)

						break Loop2
					} else {
						time.Sleep(500 * time.Millisecond)
					}
				}
			}
			break Loop1
		}
	}
}

func Test_RefreshUrl(t *testing.T) {
	registryDirectory, mockRegistry := normalRegistryDir()
	providerUrl, _ := common.NewURL("dubbo://0.0.0.0:20011/org.apache.dubbo-go.mockService",
		common.WithParamsValue(constant.ClusterKey, "mock1"),
		common.WithParamsValue(constant.GroupKey, "group"),
		common.WithParamsValue(constant.VersionKey, "1.0.0"))
	providerUrl2, _ := common.NewURL("dubbo://0.0.0.0:20012/org.apache.dubbo-go.mockService",
		common.WithParamsValue(constant.ClusterKey, "mock1"),
		common.WithParamsValue(constant.GroupKey, "group"),
		common.WithParamsValue(constant.VersionKey, "1.0.0"))
	time.Sleep(1e9)
	assert.Len(t, registryDirectory.snapshotCacheInvokers(), 3)
	mockRegistry.MockEvent(&registry.ServiceEvent{Action: remoting.EventTypeAdd, Service: providerUrl})
	time.Sleep(1e9)
	assert.Len(t, registryDirectory.snapshotCacheInvokers(), 4)
	mockRegistry.MockEvents([]*registry.ServiceEvent{{Action: remoting.EventTypeUpdate, Service: providerUrl}})
	time.Sleep(1e9)
	assert.Len(t, registryDirectory.snapshotCacheInvokers(), 1)
	mockRegistry.MockEvents([]*registry.ServiceEvent{
		{Action: remoting.EventTypeUpdate, Service: providerUrl},
		{Action: remoting.EventTypeUpdate, Service: providerUrl2},
	})
	time.Sleep(1e9)
	assert.Len(t, registryDirectory.snapshotCacheInvokers(), 2)
	// clear all address
	mockRegistry.MockEvents([]*registry.ServiceEvent{})
	time.Sleep(1e9)
	assert.Empty(t, registryDirectory.snapshotCacheInvokers())
}

func TestRemoveClosingInstanceRemovesExactInstanceKey(t *testing.T) {
	registryDirectory, mockRegistry := normalRegistryDir(true)

	providerURL1, _ := common.NewURL("dubbo://0.0.0.0:20000/org.apache.dubbo-go.mockService",
		common.WithParamsValue(constant.ClusterKey, "mock1"),
		common.WithParamsValue(constant.GroupKey, "group"),
		common.WithParamsValue(constant.VersionKey, "1.0.0"))
	providerURL2, _ := common.NewURL("dubbo://0.0.0.0:20001/org.apache.dubbo-go.mockService",
		common.WithParamsValue(constant.ClusterKey, "mock1"),
		common.WithParamsValue(constant.GroupKey, "group"),
		common.WithParamsValue(constant.VersionKey, "1.0.0"))

	event1 := &registry.ServiceEvent{Action: remoting.EventTypeAdd, Service: providerURL1}
	event2 := &registry.ServiceEvent{Action: remoting.EventTypeAdd, Service: providerURL2}
	key1 := registryDirectory.invokerCacheKey(event1)
	key2 := registryDirectory.invokerCacheKey(event2)

	mockRegistry.MockEvent(event1)
	mockRegistry.MockEvent(event2)
	time.Sleep(1e9)

	assert.Len(t, registryDirectory.snapshotCacheInvokers(), 2)
	assert.NotEqual(t, key1, key2)

	removed := registryDirectory.RemoveClosingInstance(key1)
	require.True(t, removed)

	assert.Len(t, registryDirectory.snapshotCacheInvokers(), 1)
	assert.Len(t, registryDirectory.List(&invocation.RPCInvocation{}), 1)

	_, stillExists := registryDirectory.cacheInvokersMap.Load(key1)
	assert.False(t, stillExists)

	remaining, ok := registryDirectory.cacheInvokersMap.Load(key2)
	require.True(t, ok)
	assert.Equal(t, key2, remaining.(interface{ GetURL() *common.URL }).GetURL().GetCacheInvokerMapKey())
}

func TestRemoveClosingInstanceReturnsFalseForUnknownKey(t *testing.T) {
	registryDirectory, _ := normalRegistryDir(true)

	removed := registryDirectory.RemoveClosingInstance("missing-instance-key")
	assert.False(t, removed)
	assert.Empty(t, registryDirectory.snapshotCacheInvokers())
}

// hasActiveClosingTombstone reports whether an unexpired tombstone exists for
// the instance key. Test helper; production code uses activeClosingTombstone
// directly because it also needs the tombstone payload.
func hasActiveClosingTombstone(dir *RegistryDirectory, instanceKey string) bool {
	_, ok := dir.activeClosingTombstone(instanceKey)
	return ok
}

func TestClosingTombstonePreventsRebuildUntilDeleteEvent(t *testing.T) {
	registryDirectory, mockRegistry := normalRegistryDir(true)

	providerURL, _ := common.NewURL("dubbo://0.0.0.0:20000/org.apache.dubbo-go.mockService",
		common.WithParamsValue(constant.ClusterKey, "mock1"),
		common.WithParamsValue(constant.GroupKey, "group"),
		common.WithParamsValue(constant.VersionKey, "1.0.0"))
	event := &registry.ServiceEvent{Action: remoting.EventTypeAdd, Service: providerURL}
	key := registryDirectory.invokerCacheKey(event)

	mockRegistry.MockEvent(event)
	time.Sleep(1e9)
	assert.Len(t, registryDirectory.snapshotCacheInvokers(), 1)

	removed := registryDirectory.RemoveClosingInstance(key)
	require.True(t, removed)
	assert.Empty(t, registryDirectory.snapshotCacheInvokers())
	assert.True(t, hasActiveClosingTombstone(registryDirectory, key))

	mockRegistry.MockEvent(&registry.ServiceEvent{Action: remoting.EventTypeAdd, Service: providerURL})
	time.Sleep(1e9)
	assert.Empty(t, registryDirectory.snapshotCacheInvokers())

	mockRegistry.MockEvent(&registry.ServiceEvent{Action: remoting.EventTypeDel, Service: providerURL})
	time.Sleep(1e9)
	assert.False(t, hasActiveClosingTombstone(registryDirectory, key))

	mockRegistry.MockEvent(&registry.ServiceEvent{Action: remoting.EventTypeAdd, Service: providerURL})
	time.Sleep(1e9)
	assert.Len(t, registryDirectory.snapshotCacheInvokers(), 1)
}

func TestExpiredClosingTombstoneAllowsRebuild(t *testing.T) {
	registryDirectory, mockRegistry := normalRegistryDir(true)
	registryDirectory.closingTombstoneTTL = 20 * time.Millisecond

	providerURL, _ := common.NewURL("dubbo://0.0.0.0:20000/org.apache.dubbo-go.mockService",
		common.WithParamsValue(constant.ClusterKey, "mock1"),
		common.WithParamsValue(constant.GroupKey, "group"),
		common.WithParamsValue(constant.VersionKey, "1.0.0"))
	event := &registry.ServiceEvent{Action: remoting.EventTypeAdd, Service: providerURL}
	key := registryDirectory.invokerCacheKey(event)

	mockRegistry.MockEvent(event)
	time.Sleep(1e9)
	require.Len(t, registryDirectory.snapshotCacheInvokers(), 1)

	require.True(t, registryDirectory.RemoveClosingInstance(key))
	assert.Empty(t, registryDirectory.snapshotCacheInvokers())

	time.Sleep(40 * time.Millisecond)
	assert.False(t, hasActiveClosingTombstone(registryDirectory, key))

	mockRegistry.MockEvent(&registry.ServiceEvent{Action: remoting.EventTypeAdd, Service: providerURL})
	time.Sleep(1e9)
	assert.Len(t, registryDirectory.snapshotCacheInvokers(), 1)
}

// TestSecondClosingEventKeepsTombstone checks that a second closing event for an
// instance that is already gone leaves the tombstone as it is, so that a restart
// on the same address is still told from a stale snapshot.
func TestSecondClosingEventKeepsTombstone(t *testing.T) {
	registryDirectory, _ := normalRegistryDir(true)
	add := func(timestamp string) *registry.ServiceEvent {
		service := mustURL(t, "dubbo://0.0.0.0:20000/org.apache.dubbo-go.mockService?group=group&version=1.0.0")
		service.SetParam(constant.TimestampKey, timestamp)
		return &registry.ServiceEvent{Action: remoting.EventTypeAdd, Service: service}
	}
	key := registryDirectory.invokerCacheKey(add("1000"))
	require.Equal(t, key, registryDirectory.invokerCacheKey(add("2000")))
	registryDirectory.refreshInvokers(add("1000"))
	require.Len(t, registryDirectory.snapshotCacheInvokers(), 1)

	require.True(t, registryDirectory.RemoveClosingInstance(key))
	first, ok := registryDirectory.activeClosingTombstone(key)
	require.True(t, ok)
	require.False(t, registryDirectory.RemoveClosingInstance(key))
	second, ok := registryDirectory.activeClosingTombstone(key)
	require.True(t, ok)
	assert.Equal(t, first, second)

	registryDirectory.refreshInvokers(add("1000"))
	assert.Empty(t, registryDirectory.snapshotCacheInvokers())
	registryDirectory.refreshInvokers(add("2000"))
	assert.Len(t, registryDirectory.snapshotCacheInvokers(), 1)
}

// TestClosingEventMarksUnknownInstance checks that a closing event for an
// instance the directory doesn't have sets a tombstone, also after an earlier
// one has expired.
func TestClosingEventMarksUnknownInstance(t *testing.T) {
	registryDirectory, _ := normalRegistryDir(true)
	ttl := registryDirectory.closingTombstoneTTL

	registryDirectory.closingTombstoneTTL = -time.Second
	require.False(t, registryDirectory.RemoveClosingInstance("unknown"))
	registryDirectory.closingTombstoneTTL = ttl
	require.False(t, registryDirectory.RemoveClosingInstance("unknown"))
	assert.True(t, hasActiveClosingTombstone(registryDirectory, "unknown"))
}

// TestClosingTombstoneAllowsRebuildAfterGenuineRestart verifies the tombstone
// only vetoes stale pre-shutdown snapshots: a re-add with a new export
// timestamp is a genuine same-address restart and must rebuild immediately.
func TestClosingTombstoneAllowsRebuildAfterGenuineRestart(t *testing.T) {
	registryDirectory, mockRegistry := normalRegistryDir(true)

	oldURL, _ := common.NewURL("dubbo://0.0.0.0:20000/org.apache.dubbo-go.mockService",
		common.WithParamsValue(constant.ClusterKey, "mock1"),
		common.WithParamsValue(constant.GroupKey, "group"),
		common.WithParamsValue(constant.VersionKey, "1.0.0"),
		common.WithParamsValue(constant.TimestampKey, "1000"))
	newURL, _ := common.NewURL("dubbo://0.0.0.0:20000/org.apache.dubbo-go.mockService",
		common.WithParamsValue(constant.ClusterKey, "mock1"),
		common.WithParamsValue(constant.GroupKey, "group"),
		common.WithParamsValue(constant.VersionKey, "1.0.0"),
		common.WithParamsValue(constant.TimestampKey, "2000"))

	oldEvent := &registry.ServiceEvent{Action: remoting.EventTypeAdd, Service: oldURL}
	newEvent := &registry.ServiceEvent{Action: remoting.EventTypeAdd, Service: newURL}
	key := registryDirectory.invokerCacheKey(oldEvent)
	// The discrimination only matters when both URLs map to the same instance key.
	require.Equal(t, key, registryDirectory.invokerCacheKey(newEvent))

	mockRegistry.MockEvent(oldEvent)
	time.Sleep(1e9)
	require.Len(t, registryDirectory.snapshotCacheInvokers(), 1)

	require.True(t, registryDirectory.RemoveClosingInstance(key))
	assert.Empty(t, registryDirectory.snapshotCacheInvokers())
	require.True(t, hasActiveClosingTombstone(registryDirectory, key))

	// Stale snapshot re-add (same export timestamp) stays vetoed.
	mockRegistry.MockEvent(&registry.ServiceEvent{Action: remoting.EventTypeAdd, Service: oldURL})
	time.Sleep(1e9)
	assert.Empty(t, registryDirectory.snapshotCacheInvokers())

	// Genuine restart (new export timestamp) rebuilds despite the active tombstone.
	mockRegistry.MockEvent(newEvent)
	time.Sleep(1e9)
	assert.Len(t, registryDirectory.snapshotCacheInvokers(), 1)
	assert.False(t, hasActiveClosingTombstone(registryDirectory, key))
}

// TestClosingTombstoneAllowsRebuildAfterInstanceRestart covers application-level
// discovery: the URL is rebuilt from MetadataInfo cached by revision, so the
// export timestamp is unchanged after a restart and only the instance
// registration timestamp tells the new run apart (#3848).
func TestClosingTombstoneAllowsRebuildAfterInstanceRestart(t *testing.T) {
	registryDirectory, mockRegistry := normalRegistryDir(true)

	instanceURL := func(instanceTimestamp string) *common.URL {
		u, err := common.NewURL("dubbo://0.0.0.0:20000/org.apache.dubbo-go.mockService",
			common.WithParamsValue(constant.ClusterKey, "mock1"),
			common.WithParamsValue(constant.GroupKey, "group"),
			common.WithParamsValue(constant.VersionKey, "1.0.0"),
			common.WithParamsValue(constant.TimestampKey, "1000"),
			common.WithParamsValue(constant.InstanceTimestampKey, instanceTimestamp))
		require.NoError(t, err)
		return u
	}
	oldURL, newURL := instanceURL("1795000000000"), instanceURL("1795000009000")

	oldEvent := &registry.ServiceEvent{Action: remoting.EventTypeAdd, Service: oldURL}
	key := registryDirectory.invokerCacheKey(oldEvent)
	require.Equal(t, key, registryDirectory.invokerCacheKey(&registry.ServiceEvent{Action: remoting.EventTypeAdd, Service: newURL}))

	mockRegistry.MockEvent(oldEvent)
	time.Sleep(1e9)
	require.Len(t, registryDirectory.snapshotCacheInvokers(), 1)

	require.True(t, registryDirectory.RemoveClosingInstance(key))
	require.True(t, hasActiveClosingTombstone(registryDirectory, key))

	// Stale snapshot of the closing run stays vetoed.
	mockRegistry.MockEvent(&registry.ServiceEvent{Action: remoting.EventTypeAdd, Service: oldURL})
	time.Sleep(1e9)
	assert.Empty(t, registryDirectory.snapshotCacheInvokers())

	// The restarted run has the same export timestamp but a new registration timestamp.
	mockRegistry.MockEvent(&registry.ServiceEvent{Action: remoting.EventTypeAdd, Service: newURL})
	time.Sleep(1e9)
	assert.Len(t, registryDirectory.snapshotCacheInvokers(), 1)
	assert.False(t, hasActiveClosingTombstone(registryDirectory, key))
}

func TestRefreshConfiguratorsUseLatestBatch(t *testing.T) {
	realConfigurator := extension.GetDefaultConfiguratorFunc()

	t.Run("single events keep incremental configs", func(t *testing.T) {
		registryDirectory, _ := normalRegistryDir(true)

		registryDirectory.refreshInvokers(&registry.ServiceEvent{Action: remoting.EventTypeAdd, Service: mustURL(t,
			"override://0.0.0.0:0/org.apache.dubbo-go.mockService?timeout=2s",
		)})
		require.Len(t, registryDirectory.snapshotConfigurators(), 1)

		registryDirectory.refreshInvokers(&registry.ServiceEvent{Action: remoting.EventTypeAdd, Service: mustURL(t,
			"override://0.0.0.0:0/org.apache.dubbo-go.mockService?cluster=mock2",
		)})
		require.Len(t, registryDirectory.snapshotConfigurators(), 2)

		target := mustURL(t, "dubbo://127.0.0.1:20000/org.apache.dubbo-go.mockService")
		registryDirectory.overrideUrl(target)

		assert.Equal(t, "2s", target.GetParam("timeout", ""))
		assert.Equal(t, "mock2", target.GetParam(constant.ClusterKey, ""))
	})

	t.Run("same batch keeps param union", func(t *testing.T) {
		extension.SetDefaultConfigurator(realConfigurator)

		registryDirectory, _ := normalRegistryDir(true)
		registryDirectory.refreshAllInvokers([]*registry.ServiceEvent{
			{Action: remoting.EventTypeAdd, Service: mustURL(t,
				"override://0.0.0.0:0/org.apache.dubbo-go.mockService?timeout=2s",
			)},
			{Action: remoting.EventTypeAdd, Service: mustURL(t,
				"override://0.0.0.0:0/org.apache.dubbo-go.mockService?cluster=mock2",
			)},
		}, func() {})

		target := mustURL(t, "dubbo://127.0.0.1:20000/org.apache.dubbo-go.mockService")
		registryDirectory.overrideUrl(target)

		assert.Equal(t, "2s", target.GetParam("timeout", ""))
		assert.Equal(t, "mock2", target.GetParam(constant.ClusterKey, ""))
	})

	t.Run("new batch replaces previous batch", func(t *testing.T) {
		extension.SetDefaultConfigurator(realConfigurator)

		registryDirectory, _ := normalRegistryDir(true)
		registryDirectory.refreshAllInvokers([]*registry.ServiceEvent{
			{Action: remoting.EventTypeAdd, Service: mustURL(t,
				"override://0.0.0.0:0/org.apache.dubbo-go.mockService?timeout=2s",
			)},
			{Action: remoting.EventTypeAdd, Service: mustURL(t,
				"override://0.0.0.0:0/org.apache.dubbo-go.mockService?cluster=mock2",
			)},
		}, func() {})

		registryDirectory.refreshAllInvokers([]*registry.ServiceEvent{
			{Action: remoting.EventTypeAdd, Service: mustURL(t,
				"override://0.0.0.0:0/org.apache.dubbo-go.mockService?cluster=mock3",
			)},
		}, func() {})

		target := mustURL(t, "dubbo://127.0.0.1:20000/org.apache.dubbo-go.mockService")
		registryDirectory.overrideUrl(target)

		assert.Empty(t, target.GetParam("timeout", ""))
		assert.Equal(t, "mock3", target.GetParam(constant.ClusterKey, ""))
	})

	t.Run("configurator-only notify all refreshes cached invokers immediately", func(t *testing.T) {
		extension.SetDefaultConfigurator(realConfigurator)

		registryDirectory, _ := normalRegistryDir(true)
		registryDirectory.refreshAllInvokers([]*registry.ServiceEvent{
			{Action: remoting.EventTypeAdd, Service: mustURL(t,
				"dubbo://0.0.0.0:20011/org.apache.dubbo-go.mockService?cluster=mock1&group=group&version=1.0.0",
			)},
			{Action: remoting.EventTypeAdd, Service: mustURL(t,
				"dubbo://0.0.0.0:20012/org.apache.dubbo-go.mockService?cluster=mock1&group=group&version=1.0.0",
			)},
		}, func() {})

		require.Len(t, registryDirectory.snapshotCacheInvokers(), 2)
		assert.Equal(t, "mock1", findInvokerURLByPort(t, registryDirectory, "20011").GetParam(constant.ClusterKey, ""))
		assert.Equal(t, "mock1", findInvokerURLByPort(t, registryDirectory, "20012").GetParam(constant.ClusterKey, ""))

		registryDirectory.refreshAllInvokers([]*registry.ServiceEvent{
			{Action: remoting.EventTypeAdd, Service: mustURL(t,
				"override://0.0.0.0:0/org.apache.dubbo-go.mockService?timeout=2s",
			)},
			{Action: remoting.EventTypeAdd, Service: mustURL(t,
				"override://0.0.0.0:0/org.apache.dubbo-go.mockService?cluster=mock2",
			)},
		}, func() {})

		require.Len(t, registryDirectory.snapshotCacheInvokers(), 2)
		assert.Equal(t, "mock2", findInvokerURLByPort(t, registryDirectory, "20011").GetParam(constant.ClusterKey, ""))
		assert.Equal(t, "2s", findInvokerURLByPort(t, registryDirectory, "20011").GetParam("timeout", ""))
		assert.Equal(t, "mock2", findInvokerURLByPort(t, registryDirectory, "20012").GetParam(constant.ClusterKey, ""))
		assert.Equal(t, "2s", findInvokerURLByPort(t, registryDirectory, "20012").GetParam("timeout", ""))

		registryDirectory.refreshAllInvokers([]*registry.ServiceEvent{
			{Action: remoting.EventTypeAdd, Service: mustURL(t,
				"override://0.0.0.0:0/org.apache.dubbo-go.mockService?cluster=mock3",
			)},
		}, func() {})

		require.Len(t, registryDirectory.snapshotCacheInvokers(), 2)
		assert.Equal(t, "mock3", findInvokerURLByPort(t, registryDirectory, "20011").GetParam(constant.ClusterKey, ""))
		assert.Empty(t, findInvokerURLByPort(t, registryDirectory, "20011").GetParam("timeout", ""))
		assert.Equal(t, "mock3", findInvokerURLByPort(t, registryDirectory, "20012").GetParam(constant.ClusterKey, ""))
		assert.Empty(t, findInvokerURLByPort(t, registryDirectory, "20012").GetParam("timeout", ""))
	})
}

func mustURL(t *testing.T, rawURL string) *common.URL {
	t.Helper()
	u, err := common.NewURL(rawURL)
	require.NoError(t, err)
	return u
}

func newRegistryDirectoryAttributeTestURL(t *testing.T) (*common.URL, *common.URL) {
	t.Helper()

	registryURL, err := common.NewURL("mock://127.0.0.1:1111")
	require.NoError(t, err)
	subURL, err := common.NewURL(
		"dubbo://127.0.0.1:20000/org.apache.dubbo-go.mockService",
		common.WithParamsValue(constant.ClusterKey, "mock"),
		common.WithParamsValue(constant.GroupKey, "group"),
		common.WithParamsValue(constant.VersionKey, "1.0.0"),
	)
	require.NoError(t, err)
	registryURL.SubURL = subURL
	return registryURL, subURL
}

func newRegistryDirectoryForAttributeTest(t *testing.T, registryURL *common.URL) *RegistryDirectory {
	t.Helper()

	mockRegistry, err := registry.NewMockRegistry(&common.URL{})
	require.NoError(t, err)
	dir, err := NewRegistryDirectory(registryURL, mockRegistry)
	require.NoError(t, err)
	registryDirectory := dir.(*RegistryDirectory)
	t.Cleanup(registryDirectory.Destroy)
	return registryDirectory
}

func findInvokerURLByPort(t *testing.T, dir *RegistryDirectory, port string) *common.URL {
	t.Helper()
	for _, invoker := range dir.snapshotCacheInvokers() {
		if invoker.GetURL().Port == port {
			return invoker.GetURL()
		}
	}
	require.FailNowf(t, "missing invoker", "no cached invoker found for port %s", port)
	return nil
}

func normalRegistryDir(noMockEvent ...bool) (*RegistryDirectory, *registry.MockRegistry) {
	extension.SetProtocol(protocolwrapper.FILTER, protocolwrapper.NewMockProtocolFilter)

	applicationConfig := &global.ApplicationConfig{
		Name: "test-application",
	}

	url, _ := common.NewURL("mock://127.0.0.1:1111")
	suburl, _ := common.NewURL(
		"dubbo://127.0.0.1:20000/org.apache.dubbo-go.mockService",
		common.WithParamsValue(constant.ClusterKey, "mock"),
		common.WithParamsValue(constant.GroupKey, "group"),
		common.WithParamsValue(constant.VersionKey, "1.0.0"),
		common.WithParamsValue(constant.ApplicationKey, applicationConfig.Name),
	)
	url.SubURL = suburl
	mockRegistry, _ := registry.NewMockRegistry(&common.URL{})
	dir, _ := NewRegistryDirectory(url, mockRegistry)

	_ = dir.(*RegistryDirectory).Subscribe(suburl)
	if len(noMockEvent) == 0 {
		for i := range 3 {
			mockRegistry.(*registry.MockRegistry).MockEvent(
				&registry.ServiceEvent{
					Action: remoting.EventTypeAdd,
					Service: common.NewURLWithOptions(
						common.WithPath("TEST"+strconv.FormatInt(int64(i), 10)),
						common.WithProtocol("dubbo"),
					),
				},
			)
		}
	}
	return dir.(*RegistryDirectory), mockRegistry.(*registry.MockRegistry)
}

func TestToGroupInvokers(t *testing.T) {
	t.Run("SameGroup", func(t *testing.T) {
		registryDirectory, mockRegistry := normalRegistryDir(true)
		providerUrl, _ := common.NewURL("dubbo://0.0.0.0:20000/org.apache.dubbo-go.mockService",
			common.WithParamsValue(constant.ClusterKey, "mock1"),
			common.WithParamsValue(constant.GroupKey, "group"),
			common.WithParamsValue(constant.VersionKey, "1.0.0"))
		mockRegistry.MockEvent(&registry.ServiceEvent{Action: remoting.EventTypeAdd, Service: providerUrl})
		time.Sleep(1e9)
		assert.Len(t, registryDirectory.toGroupInvokers(), 1)
		providerUrl1, _ := common.NewURL("dubbo://0.0.0.0:20001/org.apache.dubbo-go.mockService",
			common.WithParamsValue(constant.ClusterKey, "mock1"),
			common.WithParamsValue(constant.GroupKey, "group"),
			common.WithParamsValue(constant.VersionKey, "1.0.0"))
		mockRegistry.MockEvent(&registry.ServiceEvent{Action: remoting.EventTypeAdd, Service: providerUrl1})
		time.Sleep(1e9)
		assert.Len(t, registryDirectory.toGroupInvokers(), 2)
	})
	t.Run("DifferentGroup", func(t *testing.T) {
		extension.SetCluster("mock", cluster.NewMockCluster)

		registryDirectory, mockRegistry := normalRegistryDir(true)
		providerUrl, _ := common.NewURL("dubbo://0.0.0.0:20000/org.apache.dubbo-go.mockService",
			common.WithParamsValue(constant.ClusterKey, "mock1"),
			common.WithParamsValue(constant.GroupKey, "group"),
			common.WithParamsValue(constant.VersionKey, "1.0.0"))
		mockRegistry.MockEvent(&registry.ServiceEvent{Action: remoting.EventTypeAdd, Service: providerUrl})
		time.Sleep(1e9)
		assert.Len(t, registryDirectory.toGroupInvokers(), 1)

		providerUrl1, _ := common.NewURL("dubbo://0.0.0.0:20000/org.apache.dubbo-go.mockService",
			common.WithParamsValue(constant.ClusterKey, "mock1"),
			common.WithParamsValue(constant.GroupKey, "group1"),
			common.WithParamsValue(constant.VersionKey, "1.0.0"))
		mockRegistry.MockEvent(&registry.ServiceEvent{Action: remoting.EventTypeAdd, Service: providerUrl1})
		time.Sleep(1e9)
		assert.Len(t, registryDirectory.toGroupInvokers(), 2)
	})
}

func TestRegistryDirectoryIsAvailableConcurrentWithCacheUpdates(t *testing.T) {
	dir := newRegistryDirectoryForConcurrencyTest(t)
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	invoker := protocolmock.NewMockInvoker(ctrl)
	invoker.EXPECT().IsAvailable().AnyTimes().Return(true)

	dir.invokersLock.Lock()
	dir.cacheInvokers = []protocolbase.Invoker{invoker}
	dir.invokersLock.Unlock()

	var wg sync.WaitGroup
	for range 200 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = dir.IsAvailable()
		}()
		go func() {
			defer wg.Done()
			dir.invokersLock.Lock()
			dir.cacheInvokers = []protocolbase.Invoker{invoker}
			dir.invokersLock.Unlock()
		}()
	}
	wg.Wait()
}

func TestRegistryDirectoryConfiguratorConcurrentAccess(t *testing.T) {
	dir := newRegistryDirectoryForConcurrencyTest(t)
	overrideURL, err := common.NewURL(
		"override://127.0.0.1:20000/org.apache.dubbo-go.mockService",
		common.WithParamsValue(constant.CategoryKey, constant.ConfiguratorsCategory),
	)
	require.NoError(t, err)

	var wg sync.WaitGroup
	for range 50 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			event := &registry.ServiceEvent{
				Action:  remoting.EventTypeAdd,
				Service: overrideURL,
			}
			_ = dir.convertUrl(event)
		}()
		go func() {
			defer wg.Done()
			targetURL, _ := common.NewURL("dubbo://127.0.0.1:20000/org.apache.dubbo-go.mockService")
			dir.overrideUrl(targetURL)
		}()
	}
	wg.Wait()
}

func TestRegistryDirectorySubscribedURLConcurrentAccess(t *testing.T) {
	dir := &RegistryDirectory{}
	subscribedURL, err := common.NewURL("consumer://127.0.0.1:20000/org.apache.dubbo-go.mockService")
	require.NoError(t, err)
	registeredURL, err := common.NewURL("registry://127.0.0.1:20000/org.apache.dubbo-go.mockService")
	require.NoError(t, err)
	dir.RegisteredUrl = registeredURL

	var wg sync.WaitGroup
	for range 200 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			dir.setSubscribedURL(subscribedURL)
		}()
		go func() {
			defer wg.Done()
			gotRegisteredURL, gotSubscribedURL := dir.snapshotRegistryURLs()
			_ = gotRegisteredURL
			_ = gotSubscribedURL
		}()
	}
	wg.Wait()
}

func TestRegistryDirectorySubscribeTimeoutStillStartsSubscribe(t *testing.T) {
	registryURL, err := common.NewURL(
		"registry://127.0.0.1:20000",
		common.WithParamsValue(constant.RegistryTimeoutKey, "100ms"),
	)
	require.NoError(t, err)
	subscribeURL, err := common.NewURL("consumer://127.0.0.1:20000/org.apache.dubbo-go.mockService")
	require.NoError(t, err)

	blockingRegistry := &blockingRegistryForSubscribeTest{
		url:           registryURL,
		registerBlock: make(chan struct{}),
	}
	defer close(blockingRegistry.registerBlock)

	dir := &RegistryDirectory{
		registry: blockingRegistry,
	}

	err = dir.Subscribe(subscribeURL)
	require.Error(t, err)
	require.Contains(t, err.Error(), "timed out")
	assert.Eventually(t, func() bool {
		return blockingRegistry.subscribeCalls.Load() == 1
	}, time.Second, 10*time.Millisecond)
}

func TestRegistryDirectorySubscribeTimeoutLateRegisterRollback(t *testing.T) {
	registryURL, err := common.NewURL(
		"registry://127.0.0.1:20000",
		common.WithParamsValue(constant.RegistryTimeoutKey, "100ms"),
	)
	require.NoError(t, err)
	subscribeURL, err := common.NewURL("consumer://127.0.0.1:20000/org.apache.dubbo-go.mockService")
	require.NoError(t, err)

	blockingRegistry := &blockingRegistryForSubscribeTest{
		url:           registryURL,
		registerBlock: make(chan struct{}),
	}

	dir := &RegistryDirectory{
		registry: blockingRegistry,
	}

	err = dir.Subscribe(subscribeURL)
	require.Error(t, err)
	require.Contains(t, err.Error(), "timed out")
	assert.Eventually(t, func() bool {
		return blockingRegistry.subscribeCalls.Load() == 1
	}, time.Second, 10*time.Millisecond)

	close(blockingRegistry.registerBlock)
	assert.Eventually(t, func() bool {
		return blockingRegistry.unregisterCalls.Load() == 1
	}, time.Second, 10*time.Millisecond)
}

type blockingRegistryForSubscribeTest struct {
	url             *common.URL
	registerBlock   chan struct{}
	subscribeCalls  atomic.Int32
	unregisterCalls atomic.Int32
}

func (r *blockingRegistryForSubscribeTest) Register(_ *common.URL) error {
	<-r.registerBlock
	return nil
}

func (r *blockingRegistryForSubscribeTest) UnRegister(_ *common.URL) error {
	r.unregisterCalls.Add(1)
	return nil
}

func (r *blockingRegistryForSubscribeTest) Subscribe(_ *common.URL, _ registry.NotifyListener) error {
	r.subscribeCalls.Add(1)
	return nil
}

func (r *blockingRegistryForSubscribeTest) UnSubscribe(_ *common.URL, _ registry.NotifyListener) error {
	return nil
}

func (r *blockingRegistryForSubscribeTest) LoadSubscribeInstances(_ *common.URL, _ registry.NotifyListener) error {
	return nil
}

func (r *blockingRegistryForSubscribeTest) GetURL() *common.URL {
	return r.url
}

func (r *blockingRegistryForSubscribeTest) IsAvailable() bool {
	return true
}

func (r *blockingRegistryForSubscribeTest) Destroy() {}

func newRegistryDirectoryForConcurrencyTest(t *testing.T) *RegistryDirectory {
	t.Helper()

	applicationConfig := &global.ApplicationConfig{
		Name: "test-application",
	}

	url, err := common.NewURL("mock://127.0.0.1:1111")
	require.NoError(t, err)
	suburl, err := common.NewURL(
		"dubbo://127.0.0.1:20000/org.apache.dubbo-go.mockService",
		common.WithParamsValue(constant.ClusterKey, "mock"),
		common.WithParamsValue(constant.GroupKey, "group"),
		common.WithParamsValue(constant.VersionKey, "1.0.0"),
		common.WithParamsValue(constant.ApplicationKey, applicationConfig.Name),
	)
	require.NoError(t, err)
	url.SubURL = suburl

	mockRegistry, err := registry.NewMockRegistry(&common.URL{})
	require.NoError(t, err)

	dir, err := NewRegistryDirectory(url, mockRegistry)
	require.NoError(t, err)
	return dir.(*RegistryDirectory)
}

type recordingDynamicConfiguration struct {
	parser configparser.ConfigurationParser
	keys   []string
}

func newRecordingDynamicConfiguration() *recordingDynamicConfiguration {
	return &recordingDynamicConfiguration{parser: &configparser.DefaultConfigurationParser{}}
}

func (c *recordingDynamicConfiguration) Parser() configparser.ConfigurationParser {
	return c.parser
}

func (c *recordingDynamicConfiguration) SetParser(parser configparser.ConfigurationParser) {
	c.parser = parser
}

func (c *recordingDynamicConfiguration) AddListener(key string, _ config_center.ConfigurationListener, _ ...config_center.Option) {
	c.keys = append(c.keys, key)
}

func (c *recordingDynamicConfiguration) RemoveListener(_ string, _ config_center.ConfigurationListener, _ ...config_center.Option) {
}

func (c *recordingDynamicConfiguration) GetProperties(_ string, _ ...config_center.Option) (string, error) {
	return "", nil
}

func (c *recordingDynamicConfiguration) GetRule(_ string, _ ...config_center.Option) (string, error) {
	return "", nil
}

func (c *recordingDynamicConfiguration) GetInternalProperty(_ string, _ ...config_center.Option) (string, error) {
	return "", nil
}

func (c *recordingDynamicConfiguration) PublishConfig(_, _, _ string) error {
	return nil
}

func (c *recordingDynamicConfiguration) RemoveConfig(_, _ string) error {
	return nil
}

func (c *recordingDynamicConfiguration) GetConfigKeysByGroup(_ string) (*gxset.HashSet, error) {
	return gxset.NewSet(), nil
}
