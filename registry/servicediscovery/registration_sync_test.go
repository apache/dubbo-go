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

package servicediscovery

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

import (
	hessian "github.com/apache/dubbo-go-hessian2"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/global"
	"dubbo.apache.org/dubbo-go/v3/metadata"
	"dubbo.apache.org/dubbo-go/v3/metadata/info"
	"dubbo.apache.org/dubbo-go/v3/metadata/report"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/protocolwrapper"
	"dubbo.apache.org/dubbo-go/v3/registry"
	_ "dubbo.apache.org/dubbo-go/v3/registry/protocol"
)

// newSyncTestRegistry returns an application-level registry with one provider
// URL per address given, each URL exporting its own service.
func newSyncTestRegistry(t *testing.T, addresses ...string) (*mockServiceDiscovery, *serviceDiscoveryRegistry, string, []*common.URL) {
	mockSD, _ := setupEnvironment(t)
	regID := fmt.Sprintf("sync-reg-%s-%d", t.Name(), time.Now().UnixNano())

	registryURL, err := common.NewURL(testRegistryURL,
		common.WithParamsValue(constant.RegistryKey, "mock"),
		common.WithParamsValue(constant.RegistryIdKey, regID))
	require.NoError(t, err)
	reg, err := newServiceDiscoveryRegistry(registryURL)
	require.NoError(t, err)
	sdReg, ok := reg.(*serviceDiscoveryRegistry)
	require.True(t, ok)

	urls := make([]*common.URL, 0, len(addresses))
	for i, address := range addresses {
		service := fmt.Sprintf("org.apache.dubbo.test.Service%d", i)
		u, err := common.NewURL("dubbo://"+address+"/"+service,
			common.WithParamsValue(constant.ApplicationKey, testApp),
			common.WithInterface(service),
			common.WithParamsValue(constant.SideKey, constant.SideProvider),
		)
		require.NoError(t, err)
		urls = append(urls, u)
	}
	return mockSD, sdReg, regID, urls
}

func registerAndPublish(t *testing.T, sdReg *serviceDiscoveryRegistry, urls []*common.URL) {
	for _, u := range urls {
		require.NoError(t, sdReg.Register(u))
	}
	require.NoError(t, sdReg.RegisterService())
}

func instanceRevision(instance registry.ServiceInstance) string {
	return instance.GetMetadata()[constant.ExportedServicesRevisionPropertyName]
}

func (m *mockServiceDiscovery) resetCalls() {
	m.instMu.Lock()
	defer m.instMu.Unlock()
	m.registerCalled = false
	m.updateCalled = false
	m.unregisterCalled = false
	m.updatedIDs = nil
	m.unregisterIDs = nil
}

// TestServiceDiscoveryRegistryUnRegisterSameAddressUpdatesInstance verifies
// that unregistering one of two services on one address updates the instance
// instead of removing it.
func TestServiceDiscoveryRegistryUnRegisterSameAddressUpdatesInstance(t *testing.T) {
	mockSD, sdReg, regID, urls := newSyncTestRegistry(t, "127.0.0.1:20880", "127.0.0.1:20880")
	registerAndPublish(t, sdReg, urls)
	metaInfo := metadata.GetMetadataInfo(regID)
	oldRevision := metaInfo.Revision
	mockSD.resetCalls()

	require.NoError(t, sdReg.UnRegister(urls[0].Clone()))

	assert.False(t, mockSD.unregisterCalled)
	assert.True(t, mockSD.updateCalled)
	require.Len(t, metaInfo.GetExportedServiceURLs(), 1)
	assert.Equal(t, urls[1], metaInfo.GetExportedServiceURLs()[0])
	assert.NotEqual(t, oldRevision, metaInfo.Revision)
	assert.NotEmpty(t, sdReg.instances)
	for _, instance := range sdReg.instances {
		assert.Equal(t, metaInfo.Revision, instanceRevision(instance))
	}
}

// TestServiceDiscoveryRegistryUnRegisterLastServiceRemovesInstance verifies
// that removing the last service unregisters the instances and leaves the
// revision at "0".
func TestServiceDiscoveryRegistryUnRegisterLastServiceRemovesInstance(t *testing.T) {
	mockSD, sdReg, regID, urls := newSyncTestRegistry(t, "127.0.0.1:20880", "127.0.0.1:20881")
	registerAndPublish(t, sdReg, urls)
	metaInfo := metadata.GetMetadataInfo(regID)

	require.NoError(t, sdReg.UnRegister(urls[0].Clone()))
	mockSD.resetCalls()
	require.NoError(t, sdReg.UnRegister(urls[1].Clone()))

	assert.Equal(t, []string{urls[1].Address()}, mockSD.unregisterIDs)
	assert.Empty(t, sdReg.instances)
	assert.Empty(t, metaInfo.GetExportedServiceURLs())
	assert.Equal(t, "0", metaInfo.Revision)
}

// TestServiceDiscoveryRegistryRegisterAfterLastServiceRegistersInstance
// verifies that registering a service after the last one went registers the
// instance again with a real revision.
func TestServiceDiscoveryRegistryRegisterAfterLastServiceRegistersInstance(t *testing.T) {
	mockSD, sdReg, regID, urls := newSyncTestRegistry(t, "127.0.0.1:20880", "127.0.0.1:20881")
	registerAndPublish(t, sdReg, urls)
	metaInfo := metadata.GetMetadataInfo(regID)
	require.NoError(t, sdReg.UnRegister(urls[0].Clone()))
	require.NoError(t, sdReg.UnRegister(urls[1].Clone()))
	require.Empty(t, sdReg.instances)
	mockSD.resetCalls()

	require.NoError(t, sdReg.Register(urls[0].Clone()))

	assert.True(t, mockSD.registerCalled)
	assert.Equal(t, urls[0].Address(), mockSD.capturedInstance.GetID())
	assert.NotEqual(t, "0", metaInfo.Revision)
	assert.Equal(t, metaInfo.Revision, instanceRevision(mockSD.capturedInstance))
	require.Len(t, sdReg.instances, 1)
	assert.Equal(t, urls[0].Address(), sdReg.instances[0].GetID())
}

// TestServiceDiscoveryRegistryRegisterAgainRestoresRevision verifies that
// registering an unregistered service again updates the instance back to the
// revision it had before.
func TestServiceDiscoveryRegistryRegisterAgainRestoresRevision(t *testing.T) {
	mockSD, sdReg, regID, urls := newSyncTestRegistry(t, "127.0.0.1:20880", "127.0.0.1:20880")
	registerAndPublish(t, sdReg, urls)
	metaInfo := metadata.GetMetadataInfo(regID)
	originalRevision := metaInfo.Revision

	require.NoError(t, sdReg.UnRegister(urls[0].Clone()))
	require.NotEqual(t, originalRevision, metaInfo.Revision)
	mockSD.resetCalls()

	require.NoError(t, sdReg.Register(urls[0].Clone()))

	assert.Equal(t, originalRevision, metaInfo.Revision)
	assert.True(t, mockSD.updateCalled)
	assert.False(t, mockSD.registerCalled, "the address already has an instance")
	assert.Len(t, metaInfo.GetExportedServiceURLs(), 2)
	for _, instance := range sdReg.instances {
		assert.Equal(t, originalRevision, instanceRevision(instance))
	}
}

// TestServiceDiscoveryRegistryRegisterBeforePublishLeavesInstancesAlone
// verifies that services exported before RegisterService only reach the
// metadata, as during startup.
func TestServiceDiscoveryRegistryRegisterBeforePublishLeavesInstancesAlone(t *testing.T) {
	mockSD, sdReg, regID, urls := newSyncTestRegistry(t, "127.0.0.1:20880", "127.0.0.1:20881")

	for _, u := range urls {
		require.NoError(t, sdReg.Register(u))
	}

	assert.False(t, mockSD.registerCalled)
	assert.False(t, mockSD.updateCalled)
	assert.Empty(t, sdReg.instances)
	assert.Len(t, metadata.GetMetadataInfo(regID).GetExportedServiceURLs(), 2)
}

// TestServiceDiscoveryRegistryUnRegisterServiceClearsInstanceAndMetadata
// verifies the shutdown path: unregistering the application removes every
// instance and every service from the metadata in one call, and a later
// Register does not bring the instance back.
func TestServiceDiscoveryRegistryUnRegisterServiceClearsInstanceAndMetadata(t *testing.T) {
	mockSD, sdReg, regID, urls := newSyncTestRegistry(t, "127.0.0.1:20880", "127.0.0.1:20881")
	registerAndPublish(t, sdReg, urls)
	metaInfo := metadata.GetMetadataInfo(regID)
	mockSD.resetCalls()

	require.NoError(t, sdReg.UnRegisterService())

	assert.ElementsMatch(t, []string{urls[0].Address(), urls[1].Address()}, mockSD.unregisterIDs)
	assert.False(t, mockSD.updateCalled)
	assert.Empty(t, sdReg.instances)
	assert.Empty(t, metaInfo.GetExportedServiceURLs())
	assert.Empty(t, metaInfo.Services)
	assert.Equal(t, "0", metaInfo.Revision)

	mockSD.resetCalls()
	require.NoError(t, sdReg.Register(urls[0].Clone()))
	assert.False(t, mockSD.registerCalled)
	assert.Empty(t, sdReg.instances)
}

// orderRecordingServiceDiscovery records Update calls into a shared log.
type orderRecordingServiceDiscovery struct {
	*mockServiceDiscovery
	mu  *sync.Mutex
	log *[]string
}

func (o *orderRecordingServiceDiscovery) Update(instance registry.ServiceInstance) error {
	o.mu.Lock()
	*o.log = append(*o.log, "update:"+instanceRevision(instance))
	o.mu.Unlock()
	return o.mockServiceDiscovery.Update(instance)
}

// orderRecordingReport records PublishAppMetadata calls into a shared log.
type orderRecordingReport struct {
	*mockMetadataReportForGC
	mu  *sync.Mutex
	log *[]string
}

func (o *orderRecordingReport) PublishAppMetadata(app, revision string, meta *info.MetadataInfo) error {
	o.mu.Lock()
	*o.log = append(*o.log, "publish:"+revision)
	o.mu.Unlock()
	return o.mockMetadataReportForGC.PublishAppMetadata(app, revision, meta)
}

// TestServiceDiscoveryRegistryUnRegisterPublishesRevisionBeforeUpdate
// verifies that with remote metadata the new revision is published before any
// instance points to it.
func TestServiceDiscoveryRegistryUnRegisterPublishesRevisionBeforeUpdate(t *testing.T) {
	mockSD, sdReg, regID, urls := newSyncTestRegistry(t, "127.0.0.1:20880", "127.0.0.1:20880")
	prevType := metadata.GetMetadataType()
	opts := metadata.NewOptions(metadata.WithMetadataType(constant.RemoteMetadataStorageType))
	_ = opts.Init()
	defer func() {
		restoreOpts := metadata.NewOptions(metadata.WithMetadataType(prevType))
		_ = restoreOpts.Init()
	}()

	var mu sync.Mutex
	var log []string
	renewURL, err := common.NewURL("mock://127.0.0.1:8848",
		common.WithParamsValue(constant.MetadataRenewOnStartupKey, "false"))
	require.NoError(t, err)
	sdReg.metadataReport = &orderRecordingReport{mockMetadataReportForGC: &mockMetadataReportForGC{reportURL: renewURL}, mu: &mu, log: &log}
	defer sdReg.stopMetadataTimers()
	registerAndPublish(t, sdReg, urls)
	sdReg.serviceDiscovery = &orderRecordingServiceDiscovery{mockServiceDiscovery: mockSD, mu: &mu, log: &log}
	mu.Lock()
	log = nil
	mu.Unlock()

	require.NoError(t, sdReg.UnRegister(urls[0].Clone()))

	revision := metadata.GetMetadataInfo(regID).Revision
	mu.Lock()
	defer mu.Unlock()
	require.NotEmpty(t, log)
	assert.Equal(t, "publish:"+revision, log[0])
	for _, entry := range log[1:] {
		assert.Equal(t, "update:"+revision, entry)
	}
}

// revisionSwitchingServiceDiscovery changes the current revision when the GC
// lists the alive instances, as a service registered again at that moment
// would.
type revisionSwitchingServiceDiscovery struct {
	*mockServiceDiscoveryWithInstances
	metaInfo *info.MetadataInfo
	revision string
}

func (r *revisionSwitchingServiceDiscovery) GetInstances(name string) []registry.ServiceInstance {
	r.metaInfo.Revision = r.revision
	return r.mockServiceDiscoveryWithInstances.GetInstances(name)
}

// TestServiceDiscoveryRegistryDoGarbageCollectKeepsRevisionThatBecameCurrent
// verifies the re-check before unpublishing: a stale revision which becomes
// current after the GC listed the alive instances is not removed.
func TestServiceDiscoveryRegistryDoGarbageCollectKeepsRevisionThatBecameCurrent(t *testing.T) {
	mockReport := &mockMetadataReportForGC{
		revisions: []report.AppRevision{
			{Revision: "old-rev", ModifyTime: time.Now().Add(-240 * time.Hour).UnixMilli()},
			{Revision: "other-old-rev", ModifyTime: time.Now().Add(-240 * time.Hour).UnixMilli()},
			{Revision: "current-rev", ModifyTime: time.Now().UnixMilli()},
		},
	}
	regID := fmt.Sprintf("gc-reg-%d", time.Now().UnixNano())
	url := common.NewURLWithOptions(
		common.WithParamsValue(constant.RegistryIdKey, regID),
		common.WithParamsValue(constant.ApplicationKey, "test-app"),
	)
	serviceURL, _ := common.NewURL("dubbo://127.0.0.1:20880/org.test.GCSwitch",
		common.WithParamsValue(constant.ApplicationKey, "test-app"),
	)
	metadata.AddService(regID, serviceURL)
	metaInfo := metadata.GetMetadataInfo(regID)
	metaInfo.Revision = "current-rev"

	reg := &serviceDiscoveryRegistry{
		url: url,
		serviceDiscovery: &revisionSwitchingServiceDiscovery{
			mockServiceDiscoveryWithInstances: &mockServiceDiscoveryWithInstances{
				mockServiceDiscovery: &mockServiceDiscovery{},
				instances: []registry.ServiceInstance{
					&registry.DefaultServiceInstance{
						Metadata: map[string]string{constant.ExportedServicesRevisionPropertyName: "current-rev"},
					},
				},
			},
			metaInfo: metaInfo,
			revision: "old-rev",
		},
		metadataReport: mockReport,
	}

	reg.doGarbageCollect()

	assert.Equal(t, []string{"other-old-rev"}, mockReport.deleted)
}

// useRemoteMetadata switches the metadata type to remote for one test.
func useRemoteMetadata(t *testing.T) {
	prevType := metadata.GetMetadataType()
	opts := metadata.NewOptions(metadata.WithMetadataType(constant.RemoteMetadataStorageType))
	_ = opts.Init()
	t.Cleanup(func() {
		restoreOpts := metadata.NewOptions(metadata.WithMetadataType(prevType))
		_ = restoreOpts.Init()
	})
}

func newCountingReport(t *testing.T) *mockMetadataReportForGC {
	renewURL, err := common.NewURL("mock://127.0.0.1:8848",
		common.WithParamsValue(constant.MetadataRenewOnStartupKey, "false"))
	require.NoError(t, err)
	return &mockMetadataReportForGC{reportURL: renewURL}
}

// TestServiceDiscoveryRegistryRegisterTwiceThenUnRegisterRemovesService
// verifies that a service registered twice is gone after one unregister.
func TestServiceDiscoveryRegistryRegisterTwiceThenUnRegisterRemovesService(t *testing.T) {
	_, sdReg, regID, urls := newSyncTestRegistry(t, "127.0.0.1:20880", "127.0.0.1:20880")
	registerAndPublish(t, sdReg, urls)
	metaInfo := metadata.GetMetadataInfo(regID)

	require.NoError(t, sdReg.Register(urls[0].Clone()))
	require.NoError(t, sdReg.UnRegister(urls[0].Clone()))

	require.Len(t, metaInfo.GetExportedServiceURLs(), 1)
	assert.Equal(t, urls[1].ServiceKey(), metaInfo.GetExportedServiceURLs()[0].ServiceKey())
}

// TestServiceDiscoveryRegistryUnRegisterAbsentServiceChangesNothing verifies
// that unregistering a service that is not exported neither publishes nor
// updates anything.
func TestServiceDiscoveryRegistryUnRegisterAbsentServiceChangesNothing(t *testing.T) {
	mockSD, sdReg, _, urls := newSyncTestRegistry(t, "127.0.0.1:20880", "127.0.0.1:20880", "127.0.0.1:20880")
	useRemoteMetadata(t)
	countingReport := newCountingReport(t)
	sdReg.metadataReport = countingReport
	defer sdReg.stopMetadataTimers()
	registerAndPublish(t, sdReg, urls[:2])
	published := countingReport.published
	mockSD.resetCalls()

	require.NoError(t, sdReg.UnRegister(urls[2].Clone()))

	assert.Equal(t, published, countingReport.published)
	assert.False(t, mockSD.updateCalled)
	assert.False(t, mockSD.unregisterCalled)
}

// failingUpdateServiceDiscovery refuses every Update.
type failingUpdateServiceDiscovery struct {
	*mockServiceDiscovery
}

func (f *failingUpdateServiceDiscovery) Update(registry.ServiceInstance) error {
	return errors.New("registry unavailable")
}

// TestServiceDiscoveryRegistryUpdateErrorKeepsRegisteredInstance verifies
// that a refused update leaves the tracked instance as the registry has it.
func TestServiceDiscoveryRegistryUpdateErrorKeepsRegisteredInstance(t *testing.T) {
	mockSD, sdReg, _, urls := newSyncTestRegistry(t, "127.0.0.1:20880", "127.0.0.1:20880")
	registerAndPublish(t, sdReg, urls)
	before := append([]registry.ServiceInstance(nil), sdReg.instances...)
	oldRevision := instanceRevision(before[0])
	sdReg.serviceDiscovery = &failingUpdateServiceDiscovery{mockServiceDiscovery: mockSD}

	require.Error(t, sdReg.UnRegister(urls[0].Clone()))

	require.Len(t, sdReg.instances, len(before))
	for i, instance := range sdReg.instances {
		assert.Same(t, before[i], instance)
		assert.Equal(t, oldRevision, instanceRevision(instance))
	}
}

// TestServiceDiscoveryRegistryRegisterErrorForNewAddressIsRetried verifies
// that an instance the registry refused stays untracked and is registered by
// the next call.
func TestServiceDiscoveryRegistryRegisterErrorForNewAddressIsRetried(t *testing.T) {
	mockSD, sdReg, _, urls := newSyncTestRegistry(t, "127.0.0.1:20880", "127.0.0.1:20881")
	registerAndPublish(t, sdReg, urls[:1])
	mockSD.registerErr = errors.New("registry unavailable")

	require.Error(t, sdReg.Register(urls[1].Clone()))
	require.Len(t, sdReg.instances, 1)

	mockSD.registerErr = nil
	mockSD.resetCalls()
	require.NoError(t, sdReg.Register(urls[1].Clone()))

	assert.True(t, mockSD.registerCalled)
	assert.Equal(t, urls[1].Address(), mockSD.capturedInstance.GetID())
	assert.Len(t, sdReg.instances, 2)
}

// TestServiceDiscoveryRegistryStaleUnregisterErrorKeepsInstanceTracked
// verifies that an instance the registry failed to remove stays tracked, so
// unregistering the application retries it.
func TestServiceDiscoveryRegistryStaleUnregisterErrorKeepsInstanceTracked(t *testing.T) {
	mockSD, sdReg, _, urls := newSyncTestRegistry(t, "127.0.0.1:20880", "127.0.0.1:20881")
	registerAndPublish(t, sdReg, urls)
	mockSD.unregisterErrByID = map[string]error{urls[0].Address(): errors.New("registry unavailable")}

	require.Error(t, sdReg.UnRegister(urls[0].Clone()))
	ids := make([]string, 0, len(sdReg.instances))
	for _, instance := range sdReg.instances {
		ids = append(ids, instance.GetID())
	}
	assert.ElementsMatch(t, []string{urls[0].Address(), urls[1].Address()}, ids)

	mockSD.unregisterErrByID = nil
	mockSD.resetCalls()
	require.NoError(t, sdReg.UnRegisterService())
	assert.Contains(t, mockSD.unregisterIDs, urls[0].Address())
	assert.Empty(t, sdReg.instances)
}

// TestServiceDiscoveryRegistryPublishErrorLeavesInstancesUntouched verifies
// that no instance moves to a revision the metadata center refused.
func TestServiceDiscoveryRegistryPublishErrorLeavesInstancesUntouched(t *testing.T) {
	mockSD, sdReg, _, urls := newSyncTestRegistry(t, "127.0.0.1:20880", "127.0.0.1:20880")
	useRemoteMetadata(t)
	countingReport := newCountingReport(t)
	sdReg.metadataReport = countingReport
	defer sdReg.stopMetadataTimers()
	registerAndPublish(t, sdReg, urls)
	oldRevision := instanceRevision(sdReg.instances[0])
	countingReport.publishErr = errors.New("metadata center unavailable")
	mockSD.resetCalls()

	require.Error(t, sdReg.UnRegister(urls[0].Clone()))

	assert.False(t, mockSD.updateCalled)
	for _, instance := range sdReg.instances {
		assert.Equal(t, oldRevision, instanceRevision(instance))
	}
}

// TestServiceDiscoveryRegistryLateExportOnNewAddressRegistersInstance
// verifies that a service exported after the application was published on an
// address without an instance gets one, and that the metadata timers start.
func TestServiceDiscoveryRegistryLateExportOnNewAddressRegistersInstance(t *testing.T) {
	mockSD, sdReg, regID, urls := newSyncTestRegistry(t, "127.0.0.1:20881")
	useRemoteMetadata(t)
	sdReg.metadataReport = newCountingReport(t)
	defer sdReg.stopMetadataTimers()
	// Published before any service was exported: no instance, no timer.
	metadata.AddService(regID, urls[0].Clone())
	metadata.GetMetadataInfo(regID).RemoveService(urls[0].Clone())
	require.NoError(t, sdReg.RegisterService())
	require.Empty(t, sdReg.instances)
	require.Nil(t, sdReg.renewAppMetadataTimer)

	require.NoError(t, sdReg.Register(urls[0].Clone()))

	assert.True(t, mockSD.registerCalled)
	require.Len(t, sdReg.instances, 1)
	assert.Equal(t, urls[0].Address(), sdReg.instances[0].GetID())
	sdReg.lock.RLock()
	assert.NotNil(t, sdReg.renewAppMetadataTimer)
	sdReg.lock.RUnlock()
}

// TestServiceDiscoveryRegistryRegisterAfterDestroyLeavesBackendAlone verifies
// that a late register after Destroy does not reach the backend.
func TestServiceDiscoveryRegistryRegisterAfterDestroyLeavesBackendAlone(t *testing.T) {
	mockSD, sdReg, _, urls := newSyncTestRegistry(t, "127.0.0.1:20880", "127.0.0.1:20881")
	registerAndPublish(t, sdReg, urls[:1])
	sdReg.Destroy()
	mockSD.resetCalls()

	require.NoError(t, sdReg.Register(urls[1].Clone()))

	assert.False(t, mockSD.registerCalled)
	assert.False(t, mockSD.updateCalled)
}

// serviceKeys returns the sorted service keys of metadata.
func serviceKeys(metaInfo *info.MetadataInfo) []string {
	keys := make([]string, 0, len(metaInfo.Services))
	for key := range metaInfo.Services {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// TestServiceDiscoveryRegistryConcurrentChangesAndMetadataReads runs service
// changes, application unregister, the GC and MetadataService reads, encoded
// as a response would be, at the same time. Run it with -race. Every metadata
// served for a revision must hold the services that revision stands for.
func TestServiceDiscoveryRegistryConcurrentChangesAndMetadataReads(t *testing.T) {
	_, sdReg, regID, urls := newSyncTestRegistry(t, "127.0.0.1:20880", "127.0.0.1:20880", "127.0.0.1:20881")
	sdReg.metadataReport = &mockMetadataReportForGC{
		revisions: []report.AppRevision{{Revision: "old", ModifyTime: time.Now().Add(-240 * time.Hour).UnixMilli()}},
	}
	registerAndPublish(t, sdReg, urls)
	metaInfo := metadata.GetMetadataInfo(regID)

	// Record what each reachable revision stands for while nothing runs.
	expected := make(map[string][]string)
	record := func() { expected[metaInfo.GetRevision()] = serviceKeys(metaInfo) }
	record()
	require.NoError(t, sdReg.UnRegister(urls[0].Clone()))
	record()
	require.NoError(t, sdReg.UnRegister(urls[2].Clone()))
	record()
	require.NoError(t, sdReg.Register(urls[0].Clone()))
	record()
	require.NoError(t, sdReg.Register(urls[2].Clone()))
	require.Len(t, expected, 4)
	revisions := make([]string, 0, len(expected))
	for revision := range expected {
		revisions = append(revisions, revision)
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	var mismatches, served atomic.Int64
	run := func(f func()) {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					f()
				}
			}
		})
	}
	run(func() {
		_ = sdReg.UnRegister(urls[0].Clone())
		_ = sdReg.Register(urls[0].Clone())
	})
	run(func() {
		_ = sdReg.UnRegister(urls[2].Clone())
		_ = sdReg.Register(urls[2].Clone())
	})
	run(func() {
		for _, revision := range revisions {
			got, err := metadata.GetMetadataService().GetMetadataInfo(revision)
			if err != nil || got == nil {
				continue
			}
			served.Add(1)
			if !slices.Equal(expected[revision], serviceKeys(got)) {
				mismatches.Add(1)
			}
			_ = hessian.NewEncoder().Encode(got)
		}
	})
	run(func() { sdReg.doGarbageCollect() })

	time.Sleep(300 * time.Millisecond)
	require.NoError(t, sdReg.UnRegisterService())
	time.Sleep(100 * time.Millisecond)
	close(stop)
	wg.Wait()

	assert.Positive(t, served.Load())
	assert.Zero(t, mismatches.Load(), "metadata served under a revision it does not stand for")
}

// TestRegistryProtocolShutdownRemovesApplicationInstance wires the registry
// protocol to a real application-level registry: the shutdown unregister
// removes the instance and clears the metadata.
func TestRegistryProtocolShutdownRemovesApplicationInstance(t *testing.T) {
	mockSD, _ := setupEnvironment(t)
	extension.SetProtocol(protocolwrapper.FILTER, protocolwrapper.NewMockProtocolFilter)
	regID := fmt.Sprintf("shutdown-reg-%d", time.Now().UnixNano())
	registryURL, err := common.NewURL("service-discovery://127.0.0.1:12345?registry.id="+regID,
		common.WithParamsValue(constant.RegistryKey, "mock"),
		common.WithParamsValue(constant.RegistryIdKey, regID))
	require.NoError(t, err)
	providerURL, err := common.NewURL("dubbo://127.0.0.1:20880/org.apache.dubbo.test.ShutdownService",
		common.WithParamsValue(constant.ApplicationKey, testApp),
		common.WithInterface("org.apache.dubbo.test.ShutdownService"),
		common.WithParamsValue(constant.SideKey, constant.SideProvider),
		common.WithAttribute(constant.ApplicationKey, &global.ApplicationConfig{Name: testApp}),
	)
	require.NoError(t, err)
	registryURL.SubURL = providerURL

	proto := extension.GetProtocol(constant.RegistryProtocol)
	t.Cleanup(proto.Destroy)
	require.NotNil(t, proto.Export(base.NewBaseInvoker(registryURL)))
	var sdReg *serviceDiscoveryRegistry
	for _, r := range proto.(registry.RegistryFactory).GetRegistries() {
		if candidate, ok := r.(*serviceDiscoveryRegistry); ok && candidate.url.GetParam(constant.RegistryIdKey, "") == regID {
			sdReg = candidate
		}
	}
	require.NotNil(t, sdReg)
	require.NoError(t, sdReg.RegisterService())
	require.NotEmpty(t, sdReg.instances)
	mockSD.resetCalls()

	proto.(base.RegistryUnregisterer).UnregisterRegistries()

	assert.Equal(t, []string{providerURL.Address()}, mockSD.unregisterIDs)
	metaInfo := metadata.GetMetadataInfo(regID)
	assert.Empty(t, metaInfo.GetExportedServiceURLs())
	assert.Equal(t, "0", metaInfo.GetRevision())
}

// TestServiceDiscoveryRegistryOverrideThenUnRegisterRemovesService verifies
// that a service registered again with overridden parameters, as an override
// re-export does, is gone after one unregister of the new URL.
func TestServiceDiscoveryRegistryOverrideThenUnRegisterRemovesService(t *testing.T) {
	mockSD, sdReg, regID, urls := newSyncTestRegistry(t, "127.0.0.1:20880")
	registerAndPublish(t, sdReg, urls)
	metaInfo := metadata.GetMetadataInfo(regID)
	overridden := urls[0].Clone()
	overridden.SetParam(constant.TimeoutKey, "5000")

	require.NoError(t, sdReg.Register(overridden.Clone()))
	require.Len(t, metaInfo.GetExportedServiceURLs(), 1)
	assert.Equal(t, "5000", metaInfo.GetExportedServiceURLs()[0].GetParam(constant.TimeoutKey, ""))
	mockSD.resetCalls()

	require.NoError(t, sdReg.UnRegister(overridden.Clone()))

	assert.Empty(t, metaInfo.GetExportedServiceURLs())
	assert.Empty(t, metaInfo.Services)
	assert.Equal(t, "0", metaInfo.GetRevision())
	assert.Equal(t, []string{urls[0].Address()}, mockSD.unregisterIDs)
}

// TestServiceDiscoveryRegistrySameServiceOnTwoPortsUnregistersTheRightOne
// verifies that one service exported on two ports of one protocol stays two
// entries and that unregistering one port removes that port only.
func TestServiceDiscoveryRegistrySameServiceOnTwoPortsUnregistersTheRightOne(t *testing.T) {
	mockSD, sdReg, regID, _ := newSyncTestRegistry(t)
	service := "org.apache.dubbo.test.TwoPorts"
	var urls []*common.URL
	for _, address := range []string{"127.0.0.1:20880", "127.0.0.1:20881"} {
		u, err := common.NewURL("dubbo://"+address+"/"+service,
			common.WithParamsValue(constant.ApplicationKey, testApp),
			common.WithInterface(service),
			common.WithParamsValue(constant.SideKey, constant.SideProvider),
		)
		require.NoError(t, err)
		urls = append(urls, u)
	}
	registerAndPublish(t, sdReg, urls)
	metaInfo := metadata.GetMetadataInfo(regID)
	require.Len(t, metaInfo.GetExportedServiceURLs(), 2)
	mockSD.resetCalls()

	require.NoError(t, sdReg.UnRegister(urls[1].Clone()))

	remaining := metaInfo.GetExportedServiceURLs()
	require.Len(t, remaining, 1)
	assert.Equal(t, urls[0].Address(), remaining[0].Address())
	assert.Len(t, metaInfo.Services, 1)
	assert.Equal(t, []string{urls[1].Address()}, mockSD.unregisterIDs)
}

// TestServiceDiscoveryRegistryUnRegisterLastServiceAfterDestroyLeavesBackendAlone
// verifies that removing the last service after Destroy does not reach the
// backend.
func TestServiceDiscoveryRegistryUnRegisterLastServiceAfterDestroyLeavesBackendAlone(t *testing.T) {
	mockSD, sdReg, regID, urls := newSyncTestRegistry(t, "127.0.0.1:20880")
	registerAndPublish(t, sdReg, urls)
	sdReg.Destroy()
	mockSD.resetCalls()

	require.NoError(t, sdReg.UnRegister(urls[0].Clone()))

	assert.False(t, mockSD.unregisterCalled)
	assert.Equal(t, "0", metadata.GetMetadataInfo(regID).GetRevision())
}

// TestServiceDiscoveryRegistryUnRegisterServicePartialFailUpdatesCopy
// verifies that the instance kept after a failed unregister is updated from a
// copy, and stays as it was when that update fails too.
func TestServiceDiscoveryRegistryUnRegisterServicePartialFailUpdatesCopy(t *testing.T) {
	for _, updateFails := range []bool{false, true} {
		t.Run(fmt.Sprintf("updateFails=%v", updateFails), func(t *testing.T) {
			mockSD, sdReg, regID, urls := newSyncTestRegistry(t, "127.0.0.1:20880", "127.0.0.1:20881")
			registerAndPublish(t, sdReg, urls)
			var kept registry.ServiceInstance
			for _, instance := range sdReg.instances {
				if instance.GetID() == urls[0].Address() {
					kept = instance
				}
			}
			require.NotNil(t, kept)
			oldRevision := instanceRevision(kept)
			mockSD.unregisterErrByID = map[string]error{urls[0].Address(): errors.New("registry unavailable")}
			if updateFails {
				sdReg.serviceDiscovery = &failingUpdateServiceDiscovery{mockServiceDiscovery: mockSD}
			}

			require.Error(t, sdReg.UnRegisterService())

			require.Len(t, sdReg.instances, 1)
			tracked := sdReg.instances[0]
			assert.Equal(t, oldRevision, instanceRevision(kept), "the registered instance is never changed in place")
			if updateFails {
				assert.Same(t, kept, tracked)
				return
			}
			assert.NotSame(t, kept, tracked)
			assert.Equal(t, metadata.GetMetadataInfo(regID).GetRevision(), instanceRevision(tracked))
			sdReg.lock.RLock()
			assert.Equal(t, urls[0], sdReg.instanceURLs[tracked])
			sdReg.lock.RUnlock()
		})
	}
}
