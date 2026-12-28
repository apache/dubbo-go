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

package protocol

import (
	"errors"
	"sync"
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
	"dubbo.apache.org/dubbo-go/v3/global"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/protocolwrapper"
	"dubbo.apache.org/dubbo-go/v3/registry"
)

// interfaceRecordingRegistry is an interface-level registry that records the
// provider URLs it registers and unregisters.
type interfaceRecordingRegistry struct {
	*registry.MockRegistry
	mu            sync.Mutex
	registerErr   error
	unregisterErr error
	registered    []string
	unregistered  []string
}

func (r *interfaceRecordingRegistry) Register(url *common.URL) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.registerErr != nil {
		return r.registerErr
	}
	r.registered = append(r.registered, url.ServiceKey())
	return nil
}

func (r *interfaceRecordingRegistry) UnRegister(url *common.URL) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.unregisterErr != nil {
		return r.unregisterErr
	}
	r.unregistered = append(r.unregistered, url.ServiceKey())
	return nil
}

func (r *interfaceRecordingRegistry) unregisteredKeys() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.unregistered...)
}

// instanceRecordingRegistry is an application-level registry that counts the
// instance-level and per-service unregister calls.
type instanceRecordingRegistry struct {
	*registry.MockRegistry
	registerErr             error
	mu                      sync.Mutex
	unRegisterCount         int
	unRegisterServiceCount  int
	unRegisterServiceErrors []error
}

func (r *instanceRecordingRegistry) UnRegister(*common.URL) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.unRegisterCount++
	return nil
}

func (r *instanceRecordingRegistry) Register(*common.URL) error {
	return r.registerErr
}

func (r *instanceRecordingRegistry) RegisterService() error {
	return nil
}

func (r *instanceRecordingRegistry) UnRegisterService() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.unRegisterServiceCount++
	if len(r.unRegisterServiceErrors) > 0 {
		err := r.unRegisterServiceErrors[0]
		r.unRegisterServiceErrors = r.unRegisterServiceErrors[1:]
		return err
	}
	return nil
}

func (r *instanceRecordingRegistry) counts() (int, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.unRegisterCount, r.unRegisterServiceCount
}

// registrationFixture exports services to one application-level and one
// interface-level registry at the same address, as register-mode all does.
type registrationFixture struct {
	proto     *registryProtocol
	iface     *interfaceRecordingRegistry
	instance  *instanceRecordingRegistry
	ifaceURL  string
	instanceU string
}

func newRegistrationFixture(t *testing.T) *registrationFixture {
	f := &registrationFixture{
		proto:     newRegistryProtocol(),
		ifaceURL:  "rec-iface://127.0.0.1:2181",
		instanceU: "rec-instance://127.0.0.1:2181",
	}
	f.proto.overrideListeners = &sync.Map{}
	f.proto.serviceConfigurationListeners = &sync.Map{}
	extension.SetProtocol(protocolwrapper.FILTER, protocolwrapper.NewMockProtocolFilter)
	extension.SetRegistry("rec-iface", func(*common.URL) (registry.Registry, error) {
		mock, _ := registry.NewMockRegistry(nil)
		f.iface = &interfaceRecordingRegistry{MockRegistry: mock.(*registry.MockRegistry)}
		return f.iface, nil
	})
	extension.SetRegistry("rec-instance", func(*common.URL) (registry.Registry, error) {
		mock, _ := registry.NewMockRegistry(nil)
		f.instance = &instanceRecordingRegistry{MockRegistry: mock.(*registry.MockRegistry)}
		return f.instance, nil
	})
	return f
}

func newProviderURL(t *testing.T, service string) *common.URL {
	providerURL, err := common.NewURL("dubbo://127.0.0.1:20000/"+service,
		common.WithParamsValue(constant.GroupKey, "group"),
		common.WithParamsValue(constant.VersionKey, "1.0.0"),
		common.WithParamsValue(constant.BeanNameKey, service),
		common.WithAttribute(constant.ApplicationKey, &global.ApplicationConfig{Name: "registration-app"}),
	)
	require.NoError(t, err)
	return providerURL
}

// export exports providerURL through the registry URL and returns the exporter.
func (f *registrationFixture) export(t *testing.T, registryAddress string, providerURL *common.URL) base.Exporter {
	registryURL, err := common.NewURL(registryAddress)
	require.NoError(t, err)
	registryURL.SubURL = providerURL
	return f.proto.Export(base.NewBaseInvoker(registryURL))
}

func (f *registrationFixture) exportToBoth(t *testing.T, providerURL *common.URL) {
	require.NotNil(t, f.export(t, f.instanceU, providerURL))
	require.NotNil(t, f.export(t, f.ifaceURL, providerURL))
}

func TestExportRecordsOneRegistrationPerRegistry(t *testing.T) {
	f := newRegistrationFixture(t)
	providerURL := newProviderURL(t, "org.apache.dubbo.test.RegA")

	f.exportToBoth(t, providerURL)

	// One local export serves both registries.
	assert.Equal(t, 1, registry.CountSyncMapEntries(f.proto.bounds))
	states := f.proto.registrationStates()
	require.Len(t, states, 2)
	protocols := make([]string, 0, len(states))
	for _, state := range states {
		assert.Equal(t, providerURL.ServiceKey(), state.serviceKey)
		assert.True(t, state.registered)
		protocols = append(protocols, state.registryURL.Protocol)
	}
	assert.ElementsMatch(t, []string{"rec-iface", "rec-instance"}, protocols)

	// The recorded registry URL does not keep the provider URL the caller
	// goes on changing for the next registry.
	f.proto.bounds.Range(func(_, value any) bool {
		for _, r := range value.(*exporterChangeableWrapper).allRegistrations() {
			assert.Nil(t, r.registryURL.SubURL)
		}
		return true
	})
}

func TestUnregisterRegistriesUnregistersTwoRegistriesOfOneProtocol(t *testing.T) {
	proto := newRegistryProtocol()
	proto.overrideListeners = &sync.Map{}
	proto.serviceConfigurationListeners = &sync.Map{}
	extension.SetProtocol(protocolwrapper.FILTER, protocolwrapper.NewMockProtocolFilter)
	var mu sync.Mutex
	clusters := make(map[string]*interfaceRecordingRegistry)
	extension.SetRegistry("rec-cluster", func(url *common.URL) (registry.Registry, error) {
		mock, _ := registry.NewMockRegistry(nil)
		r := &interfaceRecordingRegistry{MockRegistry: mock.(*registry.MockRegistry)}
		mu.Lock()
		clusters[url.Location] = r
		mu.Unlock()
		return r, nil
	})
	providerURL := newProviderURL(t, "org.apache.dubbo.test.RegA")
	for _, address := range []string{"rec-cluster://10.0.0.1:2181", "rec-cluster://10.0.0.2:2181"} {
		registryURL, err := common.NewURL(address)
		require.NoError(t, err)
		registryURL.SubURL = providerURL
		require.NotNil(t, proto.Export(base.NewBaseInvoker(registryURL)))
	}
	require.Len(t, proto.registrationStates(), 2)

	proto.UnregisterRegistries()

	require.Len(t, clusters, 2)
	for location, r := range clusters {
		assert.Equal(t, []string{providerURL.ServiceKey()}, r.unregisteredKeys(), location)
	}
}

func TestUnregisterRegistriesRemovesInstanceOfFailedRegistration(t *testing.T) {
	f := newRegistrationFixture(t)
	providerURL := newProviderURL(t, "org.apache.dubbo.test.RegA")
	registryURL, err := common.NewURL(f.instanceU)
	require.NoError(t, err)
	f.proto.getRegistry(registryURL)
	f.instance.registerErr = errors.New("update failed")

	assert.Nil(t, f.export(t, f.instanceU, providerURL))
	require.False(t, f.proto.registrationStates()[0].registered)

	f.proto.UnregisterRegistries()

	_, perInstance := f.instance.counts()
	assert.Equal(t, 1, perInstance, "the instance is removed even though the record says not registered")
}

func TestExportRecordsFailedRegistration(t *testing.T) {
	f := newRegistrationFixture(t)
	providerURL := newProviderURL(t, "org.apache.dubbo.test.RegFail")
	registryURL, err := common.NewURL(f.ifaceURL)
	require.NoError(t, err)
	f.proto.getRegistry(registryURL)
	f.iface.registerErr = errors.New("registry unavailable")

	assert.Nil(t, f.export(t, f.ifaceURL, providerURL))

	states := f.proto.registrationStates()
	require.Len(t, states, 1)
	assert.False(t, states[0].registered)

	f.proto.UnregisterRegistries()
	assert.Empty(t, f.iface.unregisteredKeys(), "a failed registration has nothing to unregister")
}

func TestUnregisterRegistriesUnregistersEveryRegistry(t *testing.T) {
	f := newRegistrationFixture(t)
	providerA := newProviderURL(t, "org.apache.dubbo.test.RegA")
	providerB := newProviderURL(t, "org.apache.dubbo.test.RegB")
	f.exportToBoth(t, providerA)
	f.exportToBoth(t, providerB)

	f.proto.UnregisterRegistries()

	assert.ElementsMatch(t, []string{providerA.ServiceKey(), providerB.ServiceKey()}, f.iface.unregisteredKeys())
	perService, perInstance := f.instance.counts()
	assert.Equal(t, 0, perService, "the application-level registry is not walked per service")
	assert.Equal(t, 1, perInstance, "the application-level instance is unregistered once")
	for _, state := range f.proto.registrationStates() {
		assert.False(t, state.registered, state.registryURL.String())
	}
}

func TestUnregisterRegistriesKeepsStateWhenUnregisterFails(t *testing.T) {
	f := newRegistrationFixture(t)
	providerURL := newProviderURL(t, "org.apache.dubbo.test.RegA")
	f.exportToBoth(t, providerURL)
	f.iface.unregisterErr = errors.New("registry unavailable")
	f.instance.unRegisterServiceErrors = []error{errors.New("registry unavailable")}

	f.proto.UnregisterRegistries()

	for _, state := range f.proto.registrationStates() {
		assert.True(t, state.registered, state.registryURL.String())
	}
}

func TestDestroyUnregistersEveryRegistry(t *testing.T) {
	f := newRegistrationFixture(t)
	providerA := newProviderURL(t, "org.apache.dubbo.test.RegA")
	providerB := newProviderURL(t, "org.apache.dubbo.test.RegB")
	f.exportToBoth(t, providerA)
	f.exportToBoth(t, providerB)

	f.proto.Destroy()

	assert.ElementsMatch(t, []string{providerA.ServiceKey(), providerB.ServiceKey()}, f.iface.unregisteredKeys())
	perService, perInstance := f.instance.counts()
	assert.Equal(t, 0, perService)
	assert.Equal(t, 1, perInstance)
}

func TestRegistrationStatesAreOrdered(t *testing.T) {
	f := newRegistrationFixture(t)
	providerB := newProviderURL(t, "org.apache.dubbo.test.RegB")
	providerA := newProviderURL(t, "org.apache.dubbo.test.RegA")
	f.exportToBoth(t, providerB)
	f.exportToBoth(t, providerA)

	states := f.proto.registrationStates()

	require.Len(t, states, 4)
	assert.Equal(t, providerA.ServiceKey(), states[0].serviceKey)
	assert.Equal(t, providerA.ServiceKey(), states[1].serviceKey)
	assert.Equal(t, providerB.ServiceKey(), states[2].serviceKey)
	assert.Less(t, states[0].registryURL.String(), states[1].registryURL.String())
}

func TestRecordRegistrationReplacesSameRegistry(t *testing.T) {
	providerURL := newProviderURL(t, "org.apache.dubbo.test.RegA")
	registryURL, err := common.NewURL("rec-iface://127.0.0.1:2181")
	require.NoError(t, err)
	exporter := newExporterChangeableWrapper(base.NewBaseInvoker(registryURL), nil)

	exporter.recordRegistration(registryURL, nil, providerURL, false)
	exporter.recordRegistration(registryURL, nil, providerURL, true)

	registrations := exporter.allRegistrations()
	require.Len(t, registrations, 1)
	assert.True(t, registrations[0].registered.Load())
}

func TestAdoptRegistrationsKeepsOwnEntries(t *testing.T) {
	providerURL := newProviderURL(t, "org.apache.dubbo.test.RegA")
	ifaceURL, err := common.NewURL("rec-iface://127.0.0.1:2181")
	require.NoError(t, err)
	instanceURL, err := common.NewURL("rec-instance://127.0.0.1:2181")
	require.NoError(t, err)

	old := newExporterChangeableWrapper(base.NewBaseInvoker(ifaceURL), nil)
	old.recordRegistration(ifaceURL, nil, providerURL, true)
	old.recordRegistration(instanceURL, nil, providerURL, true)
	replacement := newExporterChangeableWrapper(base.NewBaseInvoker(ifaceURL), nil)
	replacement.recordRegistration(ifaceURL, nil, providerURL, false)

	replacement.adoptRegistrations(old.registrationsExcept(registryCacheKey(ifaceURL)))
	replacement.adoptRegistrations(old.allRegistrations())

	registrations := replacement.allRegistrations()
	require.Len(t, registrations, 2)
	assert.False(t, registrations[0].registered.Load(), "the own entry of a registry wins")
	assert.Equal(t, registryCacheKey(instanceURL), registrations[1].registryKey)
}

func TestReExportKeepsOtherRegistries(t *testing.T) {
	for name, registerErr := range map[string]error{
		"register succeeds": nil,
		"register fails":    errors.New("register failed"),
	} {
		t.Run(name, func(t *testing.T) { testReExportKeepsOtherRegistries(t, registerErr) })
	}
}

func testReExportKeepsOtherRegistries(t *testing.T, registerErr error) {
	f := newRegistrationFixture(t)
	service := "org.apache.dubbo-go.mockService"
	common.ServiceMap.UnRegister(service, "dubbo", "group/"+service+":1.0.0")
	t.Cleanup(func() {
		common.ServiceMap.UnRegister(service, "dubbo", "group/"+service+":1.0.0")
	})
	providerURL := newProviderURL(t, service)
	providerURL.SetAttribute(constant.ProviderConfigKey, &global.ProviderConfig{
		Services: map[string]*global.ServiceConfig{
			service: {Interface: service, ProtocolIDs: []string{"dubbo"}, Group: "group", Version: "1.0.0"},
		},
	})
	providerURL.SetAttribute(constant.RpcServiceKey, &MockRPCService{})
	require.NotNil(t, f.export(t, f.instanceU, providerURL))
	ifaceURL, err := common.NewURL(f.ifaceURL)
	require.NoError(t, err)
	ifaceURL.SubURL = providerURL
	ifaceInvoker := base.NewBaseInvoker(ifaceURL)
	require.NotNil(t, f.proto.Export(ifaceInvoker))

	f.iface.mu.Lock()
	f.iface.registerErr = registerErr
	f.iface.mu.Unlock()
	newURL := ifaceInvoker.GetURL().Clone()
	newURL.SubURL = providerURL.Clone()
	newURL.SubURL.SetParam(constant.ClusterKey, "mock1")
	f.proto.reExport(ifaceInvoker, newURL)

	states := f.proto.registrationStates()
	require.Len(t, states, 2, "the application-level registry is still tracked after the re-export")
	for _, state := range states {
		want := registerErr == nil || state.registryURL.Protocol != "rec-iface"
		assert.Equal(t, want, state.registered, state.registryURL.String())
	}

	f.proto.Destroy()
	_, perInstance := f.instance.counts()
	assert.Equal(t, 1, perInstance, "shutdown unregisters the application-level registry")
}
