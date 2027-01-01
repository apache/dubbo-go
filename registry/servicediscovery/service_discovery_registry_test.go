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
	"context"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"sync"
	"testing"
	"time"
)

import (
	gxset "github.com/dubbogo/gost/container/set"
	gxpage "github.com/dubbogo/gost/hash/page"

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
	"dubbo.apache.org/dubbo-go/v3/metadata/mapping"
	"dubbo.apache.org/dubbo-go/v3/metadata/report"
	"dubbo.apache.org/dubbo-go/v3/protocol"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/proxy"
	"dubbo.apache.org/dubbo-go/v3/registry"
)

const (
	testInterface   = "org.apache.dubbo.test.TestService"
	testGroup       = "test-group"
	testApp         = "test-app"
	testRegistryURL = "service-discovery://localhost:12345"
)

// TestServiceDiscoveryRegistryRegister verifies the registration process.
func TestServiceDiscoveryRegistryRegister(t *testing.T) {
	mockSD, mockMapping := setupEnvironment(t)
	regID := fmt.Sprintf("mock-reg-%s-%d", t.Name(), time.Now().UnixNano())

	registryURL, err := common.NewURL(testRegistryURL,
		common.WithParamsValue(constant.RegistryKey, "mock"),
		common.WithParamsValue(constant.RegistryIdKey, regID))
	require.NoError(t, err)

	reg, err := newServiceDiscoveryRegistry(registryURL)
	require.NoError(t, err)

	providerURL, _ := common.NewURL("dubbo://127.0.0.1:20880/",
		common.WithParamsValue(constant.ApplicationKey, testApp),
		common.WithInterface(testInterface),
		common.WithParamsValue(constant.SideKey, constant.SideProvider),
	)

	// Interface Mapping
	err = reg.Register(providerURL)
	require.NoError(t, err)
	assert.True(t, mockMapping.mapCalled, "ServiceNameMapping.Map should be called")

	// Instance Registration
	sdReg, ok := reg.(*serviceDiscoveryRegistry)
	assert.True(t, ok)

	before := time.Now().UnixMilli()
	err = sdReg.RegisterService()
	after := time.Now().UnixMilli()
	require.NoError(t, err)

	assert.True(t, mockSD.registerCalled, "ServiceDiscovery.Register should be called")

	require.NotNil(t, mockSD.capturedInstance)
	assert.Equal(t, testApp, mockSD.capturedInstance.GetServiceName())
	assert.Equal(t, "127.0.0.1", mockSD.capturedInstance.GetHost())
	assert.Equal(t, 20880, mockSD.capturedInstance.GetPort())
	assert.Equal(t, "mock", mockSD.capturedInstance.GetMetadata()[constant.MetadataStorageTypePropertyName])
	timestamp, err := strconv.ParseInt(mockSD.capturedInstance.GetMetadata()[constant.TimestampKey], 10, 64)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, timestamp, before)
	assert.LessOrEqual(t, timestamp, after)
}

// TestServiceDiscoveryRegistryRegisterPublishesMetadataOnce verifies that
// app metadata is published exactly once.
func TestServiceDiscoveryRegistryRegisterPublishesMetadataOnce(t *testing.T) {
	mockSD, mockMapping := setupEnvironment(t)
	regID := fmt.Sprintf("mock-reg-%s-%d", t.Name(), time.Now().UnixNano())
	prevType := metadata.GetMetadataType()
	opts := metadata.NewOptions(metadata.WithMetadataType(constant.RemoteMetadataStorageType))
	_ = opts.Init()
	defer func() {
		restoreOpts := metadata.NewOptions(metadata.WithMetadataType(prevType))
		_ = restoreOpts.Init()
	}()

	registryURL, err := common.NewURL(testRegistryURL,
		common.WithParamsValue(constant.RegistryKey, "mock"),
		common.WithParamsValue(constant.RegistryIdKey, regID))
	require.NoError(t, err)

	reg, err := newServiceDiscoveryRegistry(registryURL)
	require.NoError(t, err)

	// Disable the startup renew so the background publish cannot race the count below.
	renewURL, err := common.NewURL("mock://127.0.0.1:8848",
		common.WithParamsValue(constant.MetadataRenewOnStartupKey, "false"))
	require.NoError(t, err)
	countingReport := &mockMetadataReportForGC{reportURL: renewURL}
	sdReg, ok := reg.(*serviceDiscoveryRegistry)
	require.True(t, ok)
	sdReg.metadataReport = countingReport
	defer sdReg.stopMetadataTimers()

	providerURL1, err := common.NewURL("dubbo://127.0.0.1:20880/",
		common.WithParamsValue(constant.ApplicationKey, testApp),
		common.WithInterface(testInterface),
		common.WithParamsValue(constant.SideKey, constant.SideProvider),
	)
	require.NoError(t, err)
	providerURL2, err := common.NewURL("dubbo://127.0.0.1:20881/",
		common.WithParamsValue(constant.ApplicationKey, testApp),
		common.WithInterface(testInterface),
		common.WithParamsValue(constant.SideKey, constant.SideProvider),
	)
	require.NoError(t, err)

	err = reg.Register(providerURL1)
	require.NoError(t, err)
	err = reg.Register(providerURL2)
	require.NoError(t, err)
	assert.True(t, mockMapping.mapCalled, "ServiceNameMapping.Map should be called")

	err = sdReg.RegisterService()
	require.NoError(t, err)

	assert.True(t, mockSD.registerCalled, "ServiceDiscovery.Register should be called")
	assert.Len(t, sdReg.instances, 2)
	assert.Equal(t, 1, countingReport.published)
}

// TestServiceDiscoveryRegistryRegisterReturnsPublishError verifies that
// RegisterService propagates a PublishAppMetadata error.
func TestServiceDiscoveryRegistryRegisterReturnsPublishError(t *testing.T) {
	mockSD, _ := setupEnvironment(t)
	regID := fmt.Sprintf("mock-reg-%s-%d", t.Name(), time.Now().UnixNano())
	prevType := metadata.GetMetadataType()
	opts := metadata.NewOptions(metadata.WithMetadataType(constant.RemoteMetadataStorageType))
	_ = opts.Init()
	defer func() {
		restoreOpts := metadata.NewOptions(metadata.WithMetadataType(prevType))
		_ = restoreOpts.Init()
	}()

	registryURL, err := common.NewURL(testRegistryURL,
		common.WithParamsValue(constant.RegistryKey, "mock"),
		common.WithParamsValue(constant.RegistryIdKey, regID))
	require.NoError(t, err)

	reg, err := newServiceDiscoveryRegistry(registryURL)
	require.NoError(t, err)

	failingReport := &mockMetadataReportForGC{publishErr: errors.New("mock publish failed")}
	sdReg, ok := reg.(*serviceDiscoveryRegistry)
	require.True(t, ok)
	sdReg.metadataReport = failingReport

	providerURL, err := common.NewURL("dubbo://127.0.0.1:20880/",
		common.WithParamsValue(constant.ApplicationKey, testApp),
		common.WithInterface(testInterface),
		common.WithParamsValue(constant.SideKey, constant.SideProvider),
	)
	require.NoError(t, err)

	err = reg.Register(providerURL)
	require.NoError(t, err)

	err = sdReg.RegisterService()
	require.EqualError(t, err, "mock publish failed")
	assert.False(t, mockSD.registerCalled, "ServiceDiscovery.Register should not be called when publish fails")
	assert.Empty(t, sdReg.instances, "no instance should remain after a failed publish")
}

// TestServiceDiscoveryRegistryRegisterRetryAfterPublishFailure verifies that retrying
// after a failed publish starts clean: no instances left behind, then registers normally.
func TestServiceDiscoveryRegistryRegisterRetryAfterPublishFailure(t *testing.T) {
	mockSD, _ := setupEnvironment(t)
	regID := fmt.Sprintf("mock-reg-%s-%d", t.Name(), time.Now().UnixNano())
	prevType := metadata.GetMetadataType()
	opts := metadata.NewOptions(metadata.WithMetadataType(constant.RemoteMetadataStorageType))
	_ = opts.Init()
	defer func() {
		restoreOpts := metadata.NewOptions(metadata.WithMetadataType(prevType))
		_ = restoreOpts.Init()
	}()

	registryURL, err := common.NewURL(testRegistryURL,
		common.WithParamsValue(constant.RegistryKey, "mock"),
		common.WithParamsValue(constant.RegistryIdKey, regID))
	require.NoError(t, err)

	reg, err := newServiceDiscoveryRegistry(registryURL)
	require.NoError(t, err)

	report := &mockMetadataReportForGC{publishErr: errors.New("mock publish failed")}
	sdReg, ok := reg.(*serviceDiscoveryRegistry)
	require.True(t, ok)
	sdReg.metadataReport = report

	providerURL, err := common.NewURL("dubbo://127.0.0.1:20880/",
		common.WithParamsValue(constant.ApplicationKey, testApp),
		common.WithInterface(testInterface),
		common.WithParamsValue(constant.SideKey, constant.SideProvider),
	)
	require.NoError(t, err)

	err = reg.Register(providerURL)
	require.NoError(t, err)

	// First call: publish fails, so nothing is registered and no state is left behind.
	err = sdReg.RegisterService()
	require.EqualError(t, err, "mock publish failed")
	assert.False(t, mockSD.registerCalled, "ServiceDiscovery.Register should not be called when publish fails")
	assert.Empty(t, sdReg.instances, "no instance should remain after a failed publish")

	// Retry: publish succeeds, the instance is registered and recorded exactly once.
	report.publishErr = nil
	err = sdReg.RegisterService()
	require.NoError(t, err)
	assert.True(t, mockSD.registerCalled, "ServiceDiscovery.Register should be called on retry")
	assert.Len(t, sdReg.instances, 1)
}

// TestServiceDiscoveryRegistryRegisterPureConsumerDoesNotPublish verifies that a pure
// consumer (no exported URLs, only subscriptions) never publishes or registers.
func TestServiceDiscoveryRegistryRegisterPureConsumerDoesNotPublish(t *testing.T) {
	mockSD, _ := setupEnvironment(t)
	regID := fmt.Sprintf("mock-reg-%s-%d", t.Name(), time.Now().UnixNano())
	prevType := metadata.GetMetadataType()
	opts := metadata.NewOptions(metadata.WithMetadataType(constant.RemoteMetadataStorageType))
	_ = opts.Init()
	defer func() {
		restoreOpts := metadata.NewOptions(metadata.WithMetadataType(prevType))
		_ = restoreOpts.Init()
	}()

	registryURL, err := common.NewURL(testRegistryURL,
		common.WithParamsValue(constant.RegistryKey, "mock"),
		common.WithParamsValue(constant.RegistryIdKey, regID))
	require.NoError(t, err)

	reg, err := newServiceDiscoveryRegistry(registryURL)
	require.NoError(t, err)

	sdReg, ok := reg.(*serviceDiscoveryRegistry)
	require.True(t, ok)

	countingReport := &mockMetadataReportForGC{}
	sdReg.metadataReport = countingReport

	// A pure consumer only subscribes; the consumer URL still creates a
	// MetadataInfo whose exported URLs are empty.
	consumerURL, err := common.NewURL("dubbo://127.0.0.1:20000/",
		common.WithParamsValue(constant.ApplicationKey, testApp),
		common.WithInterface(testInterface),
		common.WithParamsValue(constant.SideKey, constant.SideConsumer),
	)
	require.NoError(t, err)
	metadata.AddSubscribeURL(regID, consumerURL)

	err = sdReg.RegisterService()
	require.NoError(t, err)

	assert.False(t, mockSD.registerCalled, "ServiceDiscovery.Register should not be called for a pure consumer")
	assert.Equal(t, 0, countingReport.published, "app metadata must not be published when exported URLs are empty")
}

// TestServiceDiscoveryRegistryRegisterNilReportReturnsError verifies that a nil
// metadata report is checked before any dereference instead of panicking.
func TestServiceDiscoveryRegistryRegisterNilReportReturnsError(t *testing.T) {
	mockSD, _ := setupEnvironment(t)
	regID := fmt.Sprintf("mock-reg-%s-%d", t.Name(), time.Now().UnixNano())
	prevType := metadata.GetMetadataType()
	opts := metadata.NewOptions(metadata.WithMetadataType(constant.RemoteMetadataStorageType))
	_ = opts.Init()
	defer func() {
		restoreOpts := metadata.NewOptions(metadata.WithMetadataType(prevType))
		_ = restoreOpts.Init()
	}()

	registryURL, err := common.NewURL(testRegistryURL,
		common.WithParamsValue(constant.RegistryKey, "mock"),
		common.WithParamsValue(constant.RegistryIdKey, regID))
	require.NoError(t, err)

	reg, err := newServiceDiscoveryRegistry(registryURL)
	require.NoError(t, err)

	sdReg, ok := reg.(*serviceDiscoveryRegistry)
	require.True(t, ok)
	// Remote mode without a configured metadata report instance.
	sdReg.metadataReport = nil

	providerURL, err := common.NewURL("dubbo://127.0.0.1:20880/",
		common.WithParamsValue(constant.ApplicationKey, testApp),
		common.WithInterface(testInterface),
		common.WithParamsValue(constant.SideKey, constant.SideProvider),
	)
	require.NoError(t, err)

	err = reg.Register(providerURL)
	require.NoError(t, err)

	err = sdReg.RegisterService()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "metadata_report failed:")
	assert.Contains(t, err.Error(), "operation=publish")
	assert.Contains(t, err.Error(), "app="+testApp)
	assert.Contains(t, err.Error(), "revision=")
	assert.Contains(t, err.Error(), "registry_id="+regID)
	assert.Contains(t, err.Error(), "storage_type=remote")
	assert.Contains(t, err.Error(), "no metadata report instance found")
	assert.False(t, mockSD.registerCalled, "no instance should be registered when the metadata report is nil")
}

// TestServiceDiscoveryRegistryRegisterLocalMetadataDoesNotPublish verifies that
// non-remote metadata mode publishes app metadata zero times.
func TestServiceDiscoveryRegistryRegisterLocalMetadataDoesNotPublish(t *testing.T) {
	mockSD, _ := setupEnvironment(t)
	regID := fmt.Sprintf("mock-reg-%s-%d", t.Name(), time.Now().UnixNano())
	// setupEnvironment leaves the metadata type as "mock", i.e. not remote.

	registryURL, err := common.NewURL(testRegistryURL,
		common.WithParamsValue(constant.RegistryKey, "mock"),
		common.WithParamsValue(constant.RegistryIdKey, regID))
	require.NoError(t, err)

	reg, err := newServiceDiscoveryRegistry(registryURL)
	require.NoError(t, err)

	sdReg, ok := reg.(*serviceDiscoveryRegistry)
	require.True(t, ok)

	countingReport := &mockMetadataReportForGC{}
	sdReg.metadataReport = countingReport

	providerURL, err := common.NewURL("dubbo://127.0.0.1:20880/",
		common.WithParamsValue(constant.ApplicationKey, testApp),
		common.WithInterface(testInterface),
		common.WithParamsValue(constant.SideKey, constant.SideProvider),
	)
	require.NoError(t, err)

	err = reg.Register(providerURL)
	require.NoError(t, err)

	err = sdReg.RegisterService()
	require.NoError(t, err)

	assert.True(t, mockSD.registerCalled, "ServiceDiscovery.Register should be called")
	assert.Equal(t, 0, countingReport.published, "app metadata must not be published in non-remote metadata mode")
}

// TestServiceDiscoveryRegistrySubscribe verifies the subscription flow.
func TestServiceDiscoveryRegistrySubscribe(t *testing.T) {
	mockSD, mockMapping := setupEnvironment(t)
	mockMapping.data[testInterface] = gxset.NewSet(testApp)

	registryURL, _ := common.NewURL(testRegistryURL,
		common.WithParamsValue(constant.RegistryKey, "mock"))

	reg, err := newServiceDiscoveryRegistry(registryURL)
	require.NoError(t, err)

	consumerURL, _ := common.NewURL("dubbo://127.0.0.1:20000/",
		common.WithInterface(testInterface),
		common.WithParamsValue(constant.GroupKey, testGroup),
		common.WithParamsValue(constant.SideKey, constant.SideConsumer),
	)

	mockSD.wg.Add(1)
	err = reg.Subscribe(consumerURL, &mockNotifyListener{})
	require.NoError(t, err)

	assert.True(t, mockMapping.getCalled)
	assert.Equal(t, testApp, mockSD.capturedAppName)

	mockSD.wg.Wait()
	assert.True(t, mockSD.listenerAdded)
}

// TestServiceDiscoveryRegistrySubscribeWithProvidedBy verifies that the initial
// provided-by application is subscribed and its instances listener is installed
// exactly once (issue #3617).
func TestServiceDiscoveryRegistrySubscribeWithProvidedBy(t *testing.T) {
	mockSD, _ := setupEnvironment(t)

	registryURL, _ := common.NewURL(testRegistryURL,
		common.WithParamsValue(constant.RegistryKey, "mock"))

	reg, err := newServiceDiscoveryRegistry(registryURL)
	require.NoError(t, err)

	consumerURL, _ := common.NewURL("dubbo://127.0.0.1:20000/",
		common.WithInterface(testInterface),
		common.WithParamsValue(constant.SideKey, constant.SideConsumer),
		common.WithParamsValue(constant.ProvidedBy, testApp),
	)

	mockSD.wg.Add(1)
	err = reg.Subscribe(consumerURL, &mockNotifyListener{})
	require.NoError(t, err)

	assert.Equal(t, testApp, mockSD.capturedAppName)

	done := make(chan struct{})
	go func() {
		mockSD.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("AddListener was not invoked")
	}
	assert.True(t, mockSD.listenerAdded)
	assert.Equal(t, 1, mockSD.getListenerAddCount(), "AddListener must be invoked exactly once for provided-by")
}

// TestServiceDiscoveryRegistrySubscribeMetadataReportA2A verifies that on the
// metadata-report path, replaying an identical mapping event to the installed
// mapping listener does not trigger a second ServiceDiscovery.AddListener call.
// This is the regression that the narrowed fix guards: the initial OnEvent
// establishes the listener baseline so the same mapping is a no-op (P1 #3623).
func TestServiceDiscoveryRegistrySubscribeMetadataReportA2A(t *testing.T) {
	mockSD, mockMapping := setupEnvironment(t)
	mockMapping.data[testInterface] = gxset.NewSet(testApp)

	registryURL, _ := common.NewURL(testRegistryURL,
		common.WithParamsValue(constant.RegistryKey, "mock"))

	reg, err := newServiceDiscoveryRegistry(registryURL)
	require.NoError(t, err)
	sdReg, ok := reg.(*serviceDiscoveryRegistry)
	require.True(t, ok)

	consumerURL, _ := common.NewURL("dubbo://127.0.0.1:20000/",
		common.WithInterface(testInterface),
		common.WithParamsValue(constant.GroupKey, testGroup),
		common.WithParamsValue(constant.SideKey, constant.SideConsumer),
	)

	mockSD.wg.Add(1)
	err = reg.Subscribe(consumerURL, &mockNotifyListener{})
	require.NoError(t, err)

	done := make(chan struct{})
	go func() { mockSD.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("initial AddListener was not invoked")
	}
	require.Equal(t, 1, mockSD.getListenerAddCount(), "AddListener must fire once for the initial mapping")

	protocolServiceKey := consumerURL.ServiceKey() + ":" + consumerURL.Protocol
	sdReg.lock.Lock()
	mappingListener := sdReg.serviceMappingListeners[protocolServiceKey]
	sdReg.lock.Unlock()
	require.NotNil(t, mappingListener, "mapping listener must be registered on the metadata-report path")

	err = mappingListener.OnEvent(registry.NewServiceMappingChangedEvent(consumerURL.ServiceKey(), gxset.NewSet(testApp)))
	require.NoError(t, err)
	assert.Equal(t, 1, mockSD.getListenerAddCount(), "an identical mapping replay must not trigger another AddListener")
}

type countingMappingSubscriber struct {
	mockNotifyListener
	deliveries int
}

func (n *countingMappingSubscriber) NotifyAll(_ []*registry.ServiceEvent, callback func()) {
	n.deliveries++
	callback()
}

// TestServiceDiscoveryRegistryUnSubscribe verifies the unsubscription logic.
func TestServiceDiscoveryRegistryUnSubscribe(t *testing.T) {
	mockSD, mockMapping := setupEnvironment(t)
	mockMapping.data[testInterface] = gxset.NewSet(testApp)
	regID := fmt.Sprintf("mock-reg-%s-%d", t.Name(), time.Now().UnixNano())

	registryURL, _ := common.NewURL(testRegistryURL,
		common.WithParamsValue(constant.RegistryKey, "mock"),
		common.WithParamsValue(constant.RegistryIdKey, regID))

	reg, err := newServiceDiscoveryRegistry(registryURL)
	require.NoError(t, err)

	consumerURL, _ := common.NewURL("dubbo://127.0.0.1:20000/",
		common.WithInterface(testInterface),
		common.WithParamsValue(constant.SideKey, constant.SideConsumer),
	)

	notify := &countingMappingSubscriber{}
	mockSD.wg.Add(1)
	require.NoError(t, reg.Subscribe(consumerURL, notify))
	mockSD.wg.Wait()

	metaInfo := metadata.GetMetadataInfo(regID)
	require.NotNil(t, metaInfo)
	assert.Len(t, metaInfo.GetSubscribedURLs(), 1)

	// Replay a snapshot through the listener actually installed on the backend.
	// The first delivery proves the subscription was active before removal.
	listener := mockSD.capturedListener
	require.NotNil(t, listener)
	snapshot := registry.NewServiceInstancesChangedEvent(testApp, nil)
	require.NoError(t, listener.OnEvent(snapshot))
	require.Equal(t, 1, notify.deliveries)

	err = reg.UnSubscribe(consumerURL, notify)
	require.NoError(t, err)
	assert.True(t, mockMapping.removeCalled)
	assert.Empty(t, metaInfo.GetSubscribedURLs())

	require.NoError(t, listener.OnEvent(snapshot))
	assert.Equal(t, 1, notify.deliveries, "backend event reached subscriber after successful unsubscribe")
}

func TestServiceDiscoveryRegistryUnSubscribeKeepsMetadataOnRemoveFailure(t *testing.T) {
	mockSD, mockMapping := setupEnvironment(t)
	mockMapping.data[testInterface] = gxset.NewSet(testApp)
	mockMapping.removeErr = errors.New("mock remove failed")
	regID := fmt.Sprintf("mock-reg-%s-%d", t.Name(), time.Now().UnixNano())

	registryURL, _ := common.NewURL(testRegistryURL,
		common.WithParamsValue(constant.RegistryKey, "mock"),
		common.WithParamsValue(constant.RegistryIdKey, regID))

	reg, err := newServiceDiscoveryRegistry(registryURL)
	require.NoError(t, err)

	consumerURL, _ := common.NewURL("dubbo://127.0.0.1:20000/",
		common.WithInterface(testInterface),
		common.WithParamsValue(constant.SideKey, constant.SideConsumer),
	)

	mockSD.wg.Add(1)
	_ = reg.Subscribe(consumerURL, &mockNotifyListener{})
	mockSD.wg.Wait()

	metaInfo := metadata.GetMetadataInfo(regID)
	require.NotNil(t, metaInfo)
	require.Len(t, metaInfo.GetSubscribedURLs(), 1)

	err = reg.UnSubscribe(consumerURL.Clone(), &mockNotifyListener{})
	require.Error(t, err)
	assert.Len(t, metaInfo.GetSubscribedURLs(), 1)
}

// TestServiceDiscoveryRegistryUnRegisterRemovesOnlyThatService verifies that
// unregistering one service keeps the other in the metadata, moves the
// instances to a new revision, and drops only the instance whose address no
// longer exports anything.
func TestServiceDiscoveryRegistryUnRegisterRemovesOnlyThatService(t *testing.T) {
	mockSD, mockMapping := setupEnvironment(t)
	regID := fmt.Sprintf("mock-reg-%s-%d", t.Name(), time.Now().UnixNano())

	registryURL, err := common.NewURL(testRegistryURL,
		common.WithParamsValue(constant.RegistryKey, "mock"),
		common.WithParamsValue(constant.RegistryIdKey, regID))
	require.NoError(t, err)

	reg, err := newServiceDiscoveryRegistry(registryURL)
	require.NoError(t, err)

	providerURL1, err := common.NewURL("dubbo://127.0.0.1:20880/org.apache.dubbo.test.TestService",
		common.WithParamsValue(constant.ApplicationKey, testApp),
		common.WithInterface(testInterface),
		common.WithMethods([]string{"MethodA"}),
		common.WithParamsValue(constant.SideKey, constant.SideProvider),
	)
	require.NoError(t, err)
	providerURL2, err := common.NewURL("tri://127.0.0.1:20881/org.apache.dubbo.test.TestService",
		common.WithParamsValue(constant.ApplicationKey, testApp),
		common.WithInterface(testInterface),
		common.WithMethods([]string{"MethodB"}),
		common.WithParamsValue(constant.SideKey, constant.SideProvider),
	)
	require.NoError(t, err)

	err = reg.Register(providerURL1)
	require.NoError(t, err)
	err = reg.Register(providerURL2)
	require.NoError(t, err)
	assert.True(t, mockMapping.mapCalled)

	sdReg, ok := reg.(*serviceDiscoveryRegistry)
	require.True(t, ok)

	err = sdReg.RegisterService()
	require.NoError(t, err)

	metaInfo := metadata.GetMetadataInfo(regID)
	require.NotNil(t, metaInfo)
	require.Len(t, metaInfo.GetExportedServiceURLs(), 2)
	oldRevision := metaInfo.Revision
	require.NotEmpty(t, oldRevision)

	err = sdReg.UnRegister(providerURL1.Clone())
	require.NoError(t, err)

	require.Len(t, metaInfo.GetExportedServiceURLs(), 1)
	assert.Equal(t, providerURL2, metaInfo.GetExportedServiceURLs()[0])
	assert.Len(t, metaInfo.Services, 1)
	assert.NotEqual(t, oldRevision, metaInfo.Revision)
	assert.NotEqual(t, "0", metaInfo.Revision)
	// providerURL1 was the only service on its address, so its instance goes;
	// the instance of providerURL2 stays and moves to the new revision.
	assert.Equal(t, []string{providerURL1.Address()}, mockSD.unregisterIDs)
	assert.Equal(t, []string{providerURL2.Address()}, mockSD.updatedIDs)
	require.Len(t, sdReg.instances, 1)
	assert.Equal(t, metaInfo.Revision, sdReg.instances[0].GetMetadata()[constant.ExportedServicesRevisionPropertyName])
}

func TestServiceDiscoveryRegistryUnRegisterServicePartialFailSyncsMetadata(t *testing.T) {
	mockSD, mockMapping := setupEnvironment(t)
	regID := fmt.Sprintf("mock-reg-%s-%d", t.Name(), time.Now().UnixNano())

	registryURL, err := common.NewURL(testRegistryURL,
		common.WithParamsValue(constant.RegistryKey, "mock"),
		common.WithParamsValue(constant.RegistryIdKey, regID))
	require.NoError(t, err)

	reg, err := newServiceDiscoveryRegistry(registryURL)
	require.NoError(t, err)

	providerURL1, err := common.NewURL("dubbo://127.0.0.1:20880/org.apache.dubbo.test.TestService",
		common.WithParamsValue(constant.ApplicationKey, testApp),
		common.WithInterface(testInterface),
		common.WithMethods([]string{"MethodA"}),
		common.WithParamsValue(constant.SideKey, constant.SideProvider),
	)
	require.NoError(t, err)
	providerURL2, err := common.NewURL("tri://127.0.0.1:20881/org.apache.dubbo.test.TestService",
		common.WithParamsValue(constant.ApplicationKey, testApp),
		common.WithInterface(testInterface),
		common.WithMethods([]string{"MethodB"}),
		common.WithParamsValue(constant.SideKey, constant.SideProvider),
	)
	require.NoError(t, err)

	err = reg.Register(providerURL1)
	require.NoError(t, err)
	err = reg.Register(providerURL2)
	require.NoError(t, err)
	assert.True(t, mockMapping.mapCalled)

	sdReg, ok := reg.(*serviceDiscoveryRegistry)
	require.True(t, ok)

	err = sdReg.RegisterService()
	require.NoError(t, err)

	mockSD.unregisterErrByID = map[string]error{
		providerURL1.Address(): errors.New("mock unregister failed"),
	}

	err = sdReg.UnRegisterService()
	require.Error(t, err)

	metaInfo := metadata.GetMetadataInfo(regID)
	require.NotNil(t, metaInfo)
	require.Len(t, metaInfo.GetExportedServiceURLs(), 1)
	assert.Equal(t, providerURL1, metaInfo.GetExportedServiceURLs()[0])
	assert.Len(t, metaInfo.Services, 1)

	expectedRevision := createInstance(metaInfo, providerURL1, regID).GetMetadata()[constant.ExportedServicesRevisionPropertyName]
	assert.Equal(t, expectedRevision, metaInfo.Revision)
	assert.True(t, mockSD.updateCalled)
	assert.Contains(t, mockSD.updatedIDs, providerURL1.Address())
}

func TestServiceDiscoveryRegistryUnRegisterWithoutTrackedInstancesReconcilesMetadata(t *testing.T) {
	_, mockMapping := setupEnvironment(t)
	regID := fmt.Sprintf("mock-reg-%s-%d", t.Name(), time.Now().UnixNano())

	registryURL, err := common.NewURL(testRegistryURL,
		common.WithParamsValue(constant.RegistryKey, "mock"),
		common.WithParamsValue(constant.RegistryIdKey, regID))
	require.NoError(t, err)

	reg, err := newServiceDiscoveryRegistry(registryURL)
	require.NoError(t, err)

	providerURL1, err := common.NewURL("dubbo://127.0.0.1:20880/org.apache.dubbo.test.TestService",
		common.WithParamsValue(constant.ApplicationKey, testApp),
		common.WithInterface(testInterface),
		common.WithMethods([]string{"MethodA"}),
		common.WithParamsValue(constant.SideKey, constant.SideProvider),
	)
	require.NoError(t, err)
	providerURL2, err := common.NewURL("tri://127.0.0.1:20881/org.apache.dubbo.test.TestService",
		common.WithParamsValue(constant.ApplicationKey, testApp),
		common.WithInterface(testInterface),
		common.WithMethods([]string{"MethodB"}),
		common.WithParamsValue(constant.SideKey, constant.SideProvider),
	)
	require.NoError(t, err)

	err = reg.Register(providerURL1)
	require.NoError(t, err)
	err = reg.Register(providerURL2)
	require.NoError(t, err)
	assert.True(t, mockMapping.mapCalled)

	metaInfo := metadata.GetMetadataInfo(regID)
	require.NotNil(t, metaInfo)
	require.Len(t, metaInfo.GetExportedServiceURLs(), 2)

	err = reg.UnRegister(providerURL1.Clone())
	require.NoError(t, err)

	require.Len(t, metaInfo.GetExportedServiceURLs(), 1)
	assert.Equal(t, providerURL2, metaInfo.GetExportedServiceURLs()[0])
	assert.Len(t, metaInfo.Services, 1)

	expectedRevision := createInstance(metaInfo, providerURL2, regID).GetMetadata()[constant.ExportedServicesRevisionPropertyName]
	assert.Equal(t, expectedRevision, metaInfo.Revision)
}

// setupEnvironment initializes the test environment.
func setupEnvironment(_ *testing.T) (*mockServiceDiscovery, *mockServiceNameMapping) {
	appConfig := global.DefaultApplicationConfig()
	appConfig.Name = testApp

	mockSD := &mockServiceDiscovery{}
	mockMapping := &mockServiceNameMapping{data: make(map[string]*gxset.HashSet)}

	extension.SetProtocol("dubbo", func() protocol.Protocol { return &mockProtocol{} })
	extension.SetProxyFactory("default", func(options ...proxy.Option) proxy.ProxyFactory { return &mockProxyFactory{} })
	extension.SetRegistry("service-discovery", newServiceDiscoveryRegistry)
	extension.SetServiceDiscovery("mock", func(url *common.URL) (registry.ServiceDiscovery, error) {
		return mockSD, nil
	})
	extension.SetGlobalServiceNameMapping(func() mapping.ServiceNameMapping {
		return mockMapping
	})

	opts := metadata.NewOptions(metadata.WithMetadataType("mock"))
	_ = opts.Init()
	return mockSD, mockMapping
}

type mockServiceDiscovery struct {
	wg               sync.WaitGroup
	registerCalled   bool
	registerErr      error
	listenerAdded    bool
	capturedAppName  string
	capturedInstance registry.ServiceInstance

	// AddListener invocation tracking. Counts every AddListener call so tests
	// can assert that the underlying ServiceDiscovery is not re-registered
	// (see PR #3623 review feedback on metadata-report path baseline).
	listenerMu       sync.Mutex
	listenerAddCount int
	capturedListener registry.ServiceInstancesChangedListener

	// for Unregister tests
	instMu            sync.Mutex
	instances         map[string]registry.ServiceInstance
	unregisterCalled  bool
	unregisterIDs     []string
	unregisterErrByID map[string]error
	updateCalled      bool
	updatedIDs        []string
}

func (m *mockServiceDiscovery) String() string { return "mock" }
func (m *mockServiceDiscovery) Destroy() error { return nil }
func (m *mockServiceDiscovery) Register(inst registry.ServiceInstance) error {
	m.instMu.Lock()
	defer m.instMu.Unlock()
	m.registerCalled = true
	m.capturedInstance = inst
	if m.registerErr != nil {
		return m.registerErr
	}
	if inst != nil {
		if m.instances == nil {
			m.instances = make(map[string]registry.ServiceInstance)
		}
		m.instances[inst.GetID()] = inst
	}
	return nil
}
func (m *mockServiceDiscovery) Update(inst registry.ServiceInstance) error {
	m.instMu.Lock()
	defer m.instMu.Unlock()
	m.updateCalled = true
	if inst != nil {
		m.updatedIDs = append(m.updatedIDs, inst.GetID())
		if m.instances == nil {
			m.instances = make(map[string]registry.ServiceInstance)
		}
		m.instances[inst.GetID()] = inst
	}
	return nil
}
func (m *mockServiceDiscovery) Unregister(inst registry.ServiceInstance) error {
	m.instMu.Lock()
	defer m.instMu.Unlock()
	m.unregisterCalled = true
	if inst != nil {
		m.unregisterIDs = append(m.unregisterIDs, inst.GetID())
		if m.unregisterErrByID != nil {
			if err, ok := m.unregisterErrByID[inst.GetID()]; ok {
				return err
			}
		}
		if m.instances != nil {
			delete(m.instances, inst.GetID())
		}
	}
	return nil
}

func (m *mockServiceDiscovery) getRegisteredInstances() map[string]registry.ServiceInstance {
	m.instMu.Lock()
	defer m.instMu.Unlock()
	cp := make(map[string]registry.ServiceInstance, len(m.instances))
	maps.Copy(cp, m.instances)
	return cp
}

func (m *mockServiceDiscovery) isRegisterCalled() bool {
	m.instMu.Lock()
	defer m.instMu.Unlock()
	return m.registerCalled
}

func (m *mockServiceDiscovery) isUnregisterCalled() bool {
	m.instMu.Lock()
	defer m.instMu.Unlock()
	return m.unregisterCalled
}
func (m *mockServiceDiscovery) GetDefaultPageSize() int     { return 10 }
func (m *mockServiceDiscovery) GetServices() *gxset.HashSet { return gxset.NewSet("mock-service") }
func (m *mockServiceDiscovery) GetInstances(name string) []registry.ServiceInstance {
	m.capturedAppName = name
	return []registry.ServiceInstance{}
}
func (m *mockServiceDiscovery) GetInstancesByPage(string, int, int) gxpage.Pager { return nil }
func (m *mockServiceDiscovery) GetHealthyInstancesByPage(string, int, int, bool) gxpage.Pager {
	return nil
}

func (m *mockServiceDiscovery) GetRequestInstances([]string, int, int) map[string]gxpage.Pager {
	return nil
}

func (m *mockServiceDiscovery) AddListener(listener registry.ServiceInstancesChangedListener) error {
	defer m.wg.Done()
	m.listenerMu.Lock()
	m.listenerAdded = true
	m.listenerAddCount++
	m.capturedListener = listener
	m.listenerMu.Unlock()
	return nil
}

// getListenerAddCount returns the number of AddListener calls observed by the
// mock under the listener lock.
func (m *mockServiceDiscovery) getListenerAddCount() int {
	m.listenerMu.Lock()
	defer m.listenerMu.Unlock()
	return m.listenerAddCount
}

type mockServiceNameMapping struct {
	data          map[string]*gxset.HashSet
	mapCalled     bool
	getCalled     bool
	removeCalled  bool
	capturedGroup string
	mapErr        error
	removeErr     error
}

func (m *mockServiceNameMapping) Map(url *common.URL) error {
	m.mapCalled = true
	if m.mapErr != nil {
		return m.mapErr
	}
	serviceInterface := url.GetParam(constant.InterfaceKey, "")
	appName := url.GetParam(constant.ApplicationKey, "")
	m.data[serviceInterface] = gxset.NewSet(appName)
	return nil
}

func (m *mockServiceNameMapping) Get(url *common.URL, _ mapping.MappingListener) (*gxset.HashSet, error) {
	m.getCalled = true
	m.capturedGroup = url.GetParam(constant.GroupKey, "")
	serviceInterface := url.GetParam(constant.InterfaceKey, "")
	if s, ok := m.data[serviceInterface]; ok {
		return s, nil
	}
	return gxset.NewSet(), nil
}
func (m *mockServiceNameMapping) Remove(url *common.URL) error {
	m.removeCalled = true
	return m.removeErr
}

type mockNotifyListener struct{}

func (m *mockNotifyListener) Notify(*registry.ServiceEvent) {
	// for mocking
}

func (m *mockNotifyListener) NotifyAll([]*registry.ServiceEvent, func()) {
	// for mocking
}

type mockProtocol struct{}

func (m *mockProtocol) Export(invoker protocol.Invoker) protocol.Exporter { return &mockExporter{} }
func (m *mockProtocol) Refer(url *common.URL) protocol.Invoker            { return &mockInvoker{} }
func (m *mockProtocol) Destroy() {
	// for mocking
}

type mockExporter struct{}

func (m *mockExporter) UnExport() {
	// for mocking
}

func (m *mockExporter) Unexport() {
	// for mocking
}
func (m *mockExporter) GetInvoker() protocol.Invoker { return &mockInvoker{} }

type mockProxyFactory struct{}

func (m *mockProxyFactory) GetProxy(invoker base.Invoker, url *common.URL) *proxy.Proxy {
	return &proxy.Proxy{}
}

func (m *mockProxyFactory) GetAsyncProxy(invoker base.Invoker, callBack any, url *common.URL) *proxy.Proxy {
	return &proxy.Proxy{}
}

func (m *mockProxyFactory) GetInvoker(url *common.URL) protocol.Invoker { return &mockInvoker{} }

// ========== Metadata Lifecycle Tests ==========

// mockMetadataReportForGC is a lightweight mock for testing GC logic
type mockMetadataReportForGC struct {
	revisions  []report.AppRevision
	deleted    []string // tracks deleted revisions
	published  int      // tracks publish calls
	reportURL  *common.URL
	publishErr error // optional error returned by PublishAppMetadata
}

func (m *mockMetadataReportForGC) GetAppMetadata(string, string) (*info.MetadataInfo, error) {
	return nil, nil
}
func (m *mockMetadataReportForGC) PublishAppMetadata(string, string, *info.MetadataInfo) error {
	m.published++
	if m.publishErr != nil {
		return m.publishErr
	}
	return nil
}
func (m *mockMetadataReportForGC) RegisterServiceAppMapping(string, string, string) error {
	return nil
}
func (m *mockMetadataReportForGC) GetServiceAppMapping(string, string, mapping.MappingListener) (*gxset.HashSet, error) {
	return gxset.NewSet(), nil
}
func (m *mockMetadataReportForGC) RemoveServiceAppMappingListener(string, string) error {
	return nil
}
func (m *mockMetadataReportForGC) UnPublishAppMetadata(application, revision string) error {
	m.deleted = append(m.deleted, revision)
	return nil
}
func (m *mockMetadataReportForGC) ListAppRevisions(application string) ([]report.AppRevision, error) {
	return m.revisions, nil
}
func (m *mockMetadataReportForGC) URL() *common.URL {
	if m.reportURL != nil {
		return m.reportURL
	}
	u, _ := common.NewURL("mock://127.0.0.1:8848")
	return u
}

// mockServiceDiscoveryWithInstances returns configurable instances for GC tests
type mockServiceDiscoveryWithInstances struct {
	*mockServiceDiscovery
	instances []registry.ServiceInstance
}

func (m *mockServiceDiscoveryWithInstances) GetInstances(name string) []registry.ServiceInstance {
	return m.instances
}

func TestServiceDiscoveryRegistry_DoGarbageCollect_CleansStaleRevisions(t *testing.T) {
	mockReport := &mockMetadataReportForGC{
		revisions: []report.AppRevision{
			{Revision: "stale-rev1", ModifyTime: time.Now().Add(-96 * time.Hour).UnixMilli()}, // 4 days old
			{Revision: "stale-rev2", ModifyTime: time.Now().Add(-48 * time.Hour).UnixMilli()}, // 2 days old, but < 72h window
			{Revision: "fresh-rev", ModifyTime: time.Now().UnixMilli()},                       // current
		},
		reportURL: common.NewURLWithOptions(
			common.WithParamsValue(constant.MetadataGCWindowKey, "3"),
		),
	}

	sd := &mockServiceDiscoveryWithInstances{
		mockServiceDiscovery: &mockServiceDiscovery{},
		instances: []registry.ServiceInstance{
			&registry.DefaultServiceInstance{
				Metadata: map[string]string{
					constant.ExportedServicesRevisionPropertyName: "fresh-rev",
				},
			},
		},
	}

	regID := fmt.Sprintf("gc-reg-%d", time.Now().UnixNano())
	url := common.NewURLWithOptions(
		common.WithParamsValue(constant.RegistryIdKey, regID),
		common.WithParamsValue(constant.ApplicationKey, "test-app"),
	)

	reg := &serviceDiscoveryRegistry{
		url:              url,
		serviceDiscovery: sd,
		metadataReport:   mockReport,
	}

	// Set up metadata info so doGarbageCollect can find the app name
	serviceURL, _ := common.NewURL("dubbo://127.0.0.1:20880/org.test.GCStale",
		common.WithParamsValue(constant.ApplicationKey, "test-app"),
	)
	metadata.AddService(regID, serviceURL)

	reg.doGarbageCollect()

	// Only stale-rev1 should be deleted (stale-rev2 is within 72h window, fresh-rev is alive)
	assert.Equal(t, []string{"stale-rev1"}, mockReport.deleted)
}

func TestServiceDiscoveryRegistry_DoGarbageCollect_SkipsWhenNoStaleRevisions(t *testing.T) {
	mockReport := &mockMetadataReportForGC{
		revisions: []report.AppRevision{
			{Revision: "fresh-rev", ModifyTime: time.Now().UnixMilli()},
		},
		reportURL: common.NewURLWithOptions(
			common.WithParamsValue(constant.MetadataGCWindowKey, "3"),
		),
	}

	sd := &mockServiceDiscoveryWithInstances{
		mockServiceDiscovery: &mockServiceDiscovery{},
		instances:            nil,
	}

	regID := fmt.Sprintf("gc-nostale-reg-%d", time.Now().UnixNano())
	url := common.NewURLWithOptions(
		common.WithParamsValue(constant.RegistryIdKey, regID),
		common.WithParamsValue(constant.ApplicationKey, "test-app"),
	)

	reg := &serviceDiscoveryRegistry{
		url:              url,
		serviceDiscovery: sd,
		metadataReport:   mockReport,
	}

	serviceURL, _ := common.NewURL("dubbo://127.0.0.1:20880/org.test.GCNoStale",
		common.WithParamsValue(constant.ApplicationKey, "test-app"),
	)
	metadata.AddService(regID, serviceURL)

	reg.doGarbageCollect()

	assert.Empty(t, mockReport.deleted)
}

func TestServiceDiscoveryRegistry_DoGarbageCollect_SkipsReferencedStaleRevision(t *testing.T) {
	staleTime := time.Now().Add(-96 * time.Hour).UnixMilli()
	mockReport := &mockMetadataReportForGC{
		revisions: []report.AppRevision{
			{Revision: "stale-but-alive", ModifyTime: staleTime},
		},
		reportURL: common.NewURLWithOptions(
			common.WithParamsValue(constant.MetadataGCWindowKey, "3"),
		),
	}

	sd := &mockServiceDiscoveryWithInstances{
		mockServiceDiscovery: &mockServiceDiscovery{},
		instances: []registry.ServiceInstance{
			&registry.DefaultServiceInstance{
				Metadata: map[string]string{
					constant.ExportedServicesRevisionPropertyName: "stale-but-alive",
				},
			},
		},
	}

	regID := fmt.Sprintf("gc-ref-reg-%d", time.Now().UnixNano())
	url := common.NewURLWithOptions(
		common.WithParamsValue(constant.RegistryIdKey, regID),
		common.WithParamsValue(constant.ApplicationKey, "test-app"),
	)

	reg := &serviceDiscoveryRegistry{
		url:              url,
		serviceDiscovery: sd,
		metadataReport:   mockReport,
	}

	serviceURL, _ := common.NewURL("dubbo://127.0.0.1:20880/org.test.GCRefStale",
		common.WithParamsValue(constant.ApplicationKey, "test-app"),
	)
	metadata.AddService(regID, serviceURL)

	reg.doGarbageCollect()

	// stale-but-alive is referenced by a live instance, should NOT be deleted
	assert.Empty(t, mockReport.deleted)
}

func TestServiceDiscoveryRegistry_DoRenewAppMetadata(t *testing.T) {
	// doRenewAppMetadata refreshes application metadata only when it lives in
	// the metadata center; the definition half of the pass runs regardless.
	prevType := metadata.GetMetadataType()
	opts := metadata.NewOptions(metadata.WithMetadataType(constant.RemoteMetadataStorageType))
	_ = opts.Init()
	defer func() {
		restoreOpts := metadata.NewOptions(metadata.WithMetadataType(prevType))
		_ = restoreOpts.Init()
	}()

	mockReport := &mockMetadataReportForGC{}

	regID := fmt.Sprintf("renew-reg-%d", time.Now().UnixNano())
	url := common.NewURLWithOptions(
		common.WithParamsValue(constant.RegistryIdKey, regID),
	)

	reg := &serviceDiscoveryRegistry{
		url:            url,
		metadataReport: mockReport,
	}

	// Set up metadata info via AddService (which populates registryMetadataInfo)
	serviceURL, _ := common.NewURL("dubbo://127.0.0.1:20880/org.test.RenewAppMetadata",
		common.WithParamsValue(constant.ApplicationKey, "test-app"),
		common.WithParamsValue(constant.SideKey, constant.SideProvider),
	)
	metadata.AddService(regID, serviceURL)
	metaInfo := metadata.GetMetadataInfo(regID)
	require.NotNil(t, metaInfo)
	metaInfo.Revision = "abc123"

	reg.doRenewAppMetadata()
	assert.Equal(t, 1, mockReport.published)
}

// TestServiceDiscoveryRegistry_DoRenewSkipsAppMetadataWhenLocal pins the guard
// that moved from startMetadataTimers into doRenewAppMetadata. The timer now
// also starts for interface-level definitions, which publish regardless of
// metadataType, so the pass can run while application metadata lives locally —
// and must not push it to the metadata center then.
func TestServiceDiscoveryRegistry_DoRenewSkipsAppMetadataWhenLocal(t *testing.T) {
	prevType := metadata.GetMetadataType()
	opts := metadata.NewOptions(metadata.WithMetadataType(constant.DefaultMetadataStorageType))
	_ = opts.Init()
	defer func() {
		restoreOpts := metadata.NewOptions(metadata.WithMetadataType(prevType))
		_ = restoreOpts.Init()
	}()

	mockReport := &mockMetadataReportForGC{}
	regID := fmt.Sprintf("renew-local-reg-%d", time.Now().UnixNano())
	reg := &serviceDiscoveryRegistry{
		url: common.NewURLWithOptions(
			common.WithParamsValue(constant.RegistryIdKey, regID),
		),
		metadataReport: mockReport,
	}

	serviceURL, _ := common.NewURL("dubbo://127.0.0.1:20880/org.test.RenewLocal",
		common.WithParamsValue(constant.ApplicationKey, "test-app"),
		common.WithParamsValue(constant.SideKey, constant.SideProvider),
	)
	metadata.AddService(regID, serviceURL)
	metaInfo := metadata.GetMetadataInfo(regID)
	require.NotNil(t, metaInfo)
	metaInfo.Revision = "abc123"

	assert.NotPanics(t, func() { reg.doRenewAppMetadata() })
	assert.Equal(t, 0, mockReport.published,
		"application metadata is not the metadata center's business in local mode")
	assert.Empty(t, mockReport.deleted, "GC reasons about revisions, so it is skipped too")
}

// TestServiceDiscoveryRegistry_StartMetadataTimersSkipsEmptyRevision verifies that the
// renewAppMetadata timer is not started while the metadata revision is an empty
// marker ("" initial state, "0" after exports are cleared, or "N/A" customizer
// default), otherwise doRenewAppMetadata would spin as a no-op.
func TestServiceDiscoveryRegistry_StartMetadataTimersSkipsEmptyRevision(t *testing.T) {
	prevType := metadata.GetMetadataType()
	opts := metadata.NewOptions(metadata.WithMetadataType(constant.RemoteMetadataStorageType))
	_ = opts.Init()
	defer func() {
		restoreOpts := metadata.NewOptions(metadata.WithMetadataType(prevType))
		_ = restoreOpts.Init()
	}()

	mockReport := &mockMetadataReportForGC{}

	tests := []struct {
		name     string
		revision string
	}{
		{"initial empty revision", ""},
		{"cleared revision", "0"},
		{"customizer default revision", "N/A"},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			regID := fmt.Sprintf("timer-empty-rev-reg-%d-%d", i, time.Now().UnixNano())
			url := common.NewURLWithOptions(
				common.WithParamsValue(constant.RegistryIdKey, regID),
			)

			reg := &serviceDiscoveryRegistry{
				url:            url,
				metadataReport: mockReport,
			}

			serviceURL, _ := common.NewURL("dubbo://127.0.0.1:20880/org.test.EmptyRevision",
				common.WithParamsValue(constant.ApplicationKey, "test-app"),
				common.WithParamsValue(constant.SideKey, constant.SideProvider),
			)
			metadata.AddService(regID, serviceURL)
			metaInfo := metadata.GetMetadataInfo(regID)
			require.NotNil(t, metaInfo)
			metaInfo.Revision = tt.revision

			reg.startMetadataTimers()

			assert.Nil(t, reg.renewAppMetadataTimer)
		})
	}
}

func TestServiceDiscoveryRegistry_Destroy_StopsTimers(t *testing.T) {
	url := common.NewURLWithOptions()
	sd := &mockServiceDiscovery{}

	reg := &serviceDiscoveryRegistry{
		url:              url,
		serviceDiscovery: sd,
	}

	// Simulate running timer
	reg.renewAppMetadataTimer = time.AfterFunc(1*time.Hour, func() {})

	reg.Destroy()

	assert.Nil(t, reg.renewAppMetadataTimer)
}

func TestServiceDiscoveryRegistry_CalculateRenewAppMetadataDelay(t *testing.T) {
	url := common.NewURLWithOptions()
	reg := &serviceDiscoveryRegistry{url: url}

	delay := reg.calculateRenewAppMetadataDelay()

	// Delay should be between ~14h and ~28h (next day 2AM + 0~4h random offset)
	// Minimum: if now is 23:59, next 2AM is ~2h + 0 = 2h
	// Maximum: if now is 00:01, next 2AM is ~26h + 4h = 30h
	assert.GreaterOrEqual(t, delay, 1*time.Hour, "delay should be at least 1 hour")
	assert.LessOrEqual(t, delay, 32*time.Hour, "delay should be at most 32 hours")
}

// TestServiceDiscoveryRegistry_DoGarbageCollect_SkipsSpecialRevisions verifies that
// special revisions ("0", "N/A", "") and entries with ModifyTime==0 are never GC'd,
// while genuinely stale revisions are cleaned up.
func TestServiceDiscoveryRegistry_DoGarbageCollect_SkipsSpecialRevisions(t *testing.T) {
	staleTime := time.Now().Add(-240 * time.Hour).UnixMilli() // 10 days old
	mockReport := &mockMetadataReportForGC{
		revisions: []report.AppRevision{
			{Revision: "0", ModifyTime: staleTime},               // special — skip
			{Revision: "N/A", ModifyTime: staleTime},             // special — skip
			{Revision: "", ModifyTime: staleTime},                // special — skip
			{Revision: "no-timestamp", ModifyTime: 0},            // ModifyTime==0 — skip
			{Revision: "genuinely-stale", ModifyTime: staleTime}, // stale, no alive ref — delete
		},
		reportURL: common.NewURLWithOptions(
			common.WithParamsValue(constant.MetadataGCWindowKey, "5"),
		),
	}

	sd := &mockServiceDiscoveryWithInstances{
		mockServiceDiscovery: &mockServiceDiscovery{},
		instances:            nil, // no alive instances
	}

	regID := fmt.Sprintf("gc-special-reg-%d", time.Now().UnixNano())
	url := common.NewURLWithOptions(
		common.WithParamsValue(constant.RegistryIdKey, regID),
		common.WithParamsValue(constant.ApplicationKey, "test-app"),
	)

	reg := &serviceDiscoveryRegistry{
		url:              url,
		serviceDiscovery: sd,
		metadataReport:   mockReport,
	}

	serviceURL, _ := common.NewURL("dubbo://127.0.0.1:20880/org.test.GCSpecial",
		common.WithParamsValue(constant.ApplicationKey, "test-app"),
	)
	metadata.AddService(regID, serviceURL)

	reg.doGarbageCollect()

	// Only "genuinely-stale" should be deleted; all special/zero-timestamp revisions skipped
	assert.Equal(t, []string{"genuinely-stale"}, mockReport.deleted)
}

// TestServiceDiscoveryRegistry_DoGarbageCollect_MixedAliveAndStale verifies the core
// GC branch: stale revisions with no alive reference are cleaned, while stale revisions
// still referenced by alive instances are preserved.
func TestServiceDiscoveryRegistry_DoGarbageCollect_MixedAliveAndStale(t *testing.T) {
	staleTime := time.Now().Add(-240 * time.Hour).UnixMilli() // 10 days old, well beyond 5-day window

	mockReport := &mockMetadataReportForGC{
		revisions: []report.AppRevision{
			{Revision: "stale-unreferenced", ModifyTime: staleTime},     // stale, no ref — delete
			{Revision: "stale-but-referenced", ModifyTime: staleTime},   // stale, but alive ref — keep
			{Revision: "fresh-rev", ModifyTime: time.Now().UnixMilli()}, // fresh — keep
		},
		reportURL: common.NewURLWithOptions(
			common.WithParamsValue(constant.MetadataGCWindowKey, "5"),
		),
	}

	sd := &mockServiceDiscoveryWithInstances{
		mockServiceDiscovery: &mockServiceDiscovery{},
		instances: []registry.ServiceInstance{
			&registry.DefaultServiceInstance{
				Metadata: map[string]string{
					constant.ExportedServicesRevisionPropertyName: "stale-but-referenced",
				},
			},
			&registry.DefaultServiceInstance{
				Metadata: map[string]string{
					constant.ExportedServicesRevisionPropertyName: "fresh-rev",
				},
			},
		},
	}

	regID := fmt.Sprintf("gc-mixed-reg-%d", time.Now().UnixNano())
	url := common.NewURLWithOptions(
		common.WithParamsValue(constant.RegistryIdKey, regID),
		common.WithParamsValue(constant.ApplicationKey, "test-app"),
	)

	reg := &serviceDiscoveryRegistry{
		url:              url,
		serviceDiscovery: sd,
		metadataReport:   mockReport,
	}

	serviceURL, _ := common.NewURL("dubbo://127.0.0.1:20880/org.test.GCMixed",
		common.WithParamsValue(constant.ApplicationKey, "test-app"),
	)
	metadata.AddService(regID, serviceURL)

	reg.doGarbageCollect()

	// Only "stale-unreferenced" should be deleted
	assert.Equal(t, []string{"stale-unreferenced"}, mockReport.deleted)
}

type mockInvoker struct{}

func (m *mockInvoker) GetURL() *common.URL { return nil }
func (m *mockInvoker) IsAvailable() bool   { return true }
func (m *mockInvoker) Destroy() {
	// for mocking
}
func (m *mockInvoker) Invoke(context.Context, protocol.Invocation) protocol.Result { return nil }

// TestServiceDiscoveryRegistryUnRegister_AllSuccess verifies UnRegisterService bulk deregister success.
func TestServiceDiscoveryRegistryUnRegister_AllSuccess(t *testing.T) {
	mockSD, _ := setupEnvironment(t)

	registryURL, _ := common.NewURL(testRegistryURL,
		common.WithParamsValue(constant.RegistryKey, "mock"))

	reg, err := newServiceDiscoveryRegistry(registryURL)
	require.NoError(t, err)

	sdReg, ok := reg.(*serviceDiscoveryRegistry)
	assert.True(t, ok)

	inst1 := &registry.DefaultServiceInstance{
		ID:          "inst-1",
		ServiceName: testApp,
		Host:        "127.0.0.1",
		Port:        20880,
		Enable:      true,
		Healthy:     true,
		Metadata:    map[string]string{"k": "v"},
	}
	inst2 := &registry.DefaultServiceInstance{
		ID:          "inst-2",
		ServiceName: testApp,
		Host:        "127.0.0.1",
		Port:        20881,
		Enable:      true,
		Healthy:     true,
		Metadata:    map[string]string{"k2": "v2"},
	}

	sdReg.instances = []registry.ServiceInstance{inst1, inst2}
	mockSD.unregisterErrByID = nil

	err = sdReg.UnRegisterService()
	require.NoError(t, err)

	// all instances should be removed after successful deregister
	assert.Empty(t, sdReg.instances)

	// verify Unregister called for each instance
	assert.True(t, mockSD.unregisterCalled)
	assert.ElementsMatch(t, []string{"inst-1", "inst-2"}, mockSD.unregisterIDs)
}

// TestServiceDiscoveryRegistryUnRegister_PartialFail verifies failed instances are kept and errors are returned.
func TestServiceDiscoveryRegistryUnRegister_PartialFail(t *testing.T) {
	mockSD, _ := setupEnvironment(t)

	registryURL, _ := common.NewURL(testRegistryURL,
		common.WithParamsValue(constant.RegistryKey, "mock"))

	reg, err := newServiceDiscoveryRegistry(registryURL)
	require.NoError(t, err)

	sdReg, ok := reg.(*serviceDiscoveryRegistry)
	assert.True(t, ok)

	inst1 := &registry.DefaultServiceInstance{
		ID:          "inst-1",
		ServiceName: testApp,
		Host:        "127.0.0.1",
		Port:        20880,
		Enable:      true,
		Healthy:     true,
	}
	inst2 := &registry.DefaultServiceInstance{
		ID:          "inst-2",
		ServiceName: testApp,
		Host:        "127.0.0.1",
		Port:        20881,
		Enable:      true,
		Healthy:     true,
	}

	sdReg.instances = []registry.ServiceInstance{inst1, inst2}

	mockSD.unregisterErrByID = map[string]error{
		"inst-1": errors.New("mock unregister failed"),
	}

	err = sdReg.UnRegisterService()
	require.Error(t, err)

	// failed instance should remain, successful one removed
	assert.Len(t, sdReg.instances, 1)
	assert.Equal(t, "inst-1", sdReg.instances[0].GetID())

	// still called for both
	assert.True(t, mockSD.unregisterCalled)
	assert.ElementsMatch(t, []string{"inst-1", "inst-2"}, mockSD.unregisterIDs)
}

// TestServiceDiscoveryRegistryUnRegister_NoInstances verifies UnRegisterService handles empty list.
func TestServiceDiscoveryRegistryUnRegister_NoInstances(t *testing.T) {
	mockSD, _ := setupEnvironment(t)

	registryURL, _ := common.NewURL(testRegistryURL,
		common.WithParamsValue(constant.RegistryKey, "mock"))

	reg, err := newServiceDiscoveryRegistry(registryURL)
	require.NoError(t, err)

	sdReg, ok := reg.(*serviceDiscoveryRegistry)
	assert.True(t, ok)

	sdReg.instances = []registry.ServiceInstance{}

	err = sdReg.UnRegisterService()
	require.NoError(t, err)

	// should stay empty
	assert.Empty(t, sdReg.instances)

	// should not call Unregister
	assert.False(t, mockSD.unregisterCalled)
	assert.Empty(t, mockSD.unregisterIDs)
}

// TestServiceDiscoveryRegistryUnRegister_Concurrent verifies UnRegisterService and RegisterService
// under concurrent access.
func TestServiceDiscoveryRegistryUnRegister_Concurrent(t *testing.T) {
	mockSD, _ := setupEnvironment(t)
	regID := fmt.Sprintf("mock-reg-%s-%d", t.Name(), time.Now().UnixNano())

	registryURL, err := common.NewURL(testRegistryURL,
		common.WithParamsValue(constant.RegistryKey, "mock"),
		common.WithParamsValue(constant.RegistryIdKey, regID))
	require.NoError(t, err)

	reg, err := newServiceDiscoveryRegistry(registryURL)
	require.NoError(t, err)

	sdReg, ok := reg.(*serviceDiscoveryRegistry)
	require.True(t, ok)

	// prepare initial registered services
	for i := range 5 {
		providerURL, err := common.NewURL(fmt.Sprintf("dubbo://127.0.0.1:%d/org.apache.dubbo.test.TestService%d", 20000+i, i),
			common.WithParamsValue(constant.ApplicationKey, testApp),
			common.WithInterface(fmt.Sprintf("org.apache.dubbo.test.TestService%d", i)),
			common.WithMethods([]string{"MethodA"}),
			common.WithParamsValue(constant.SideKey, constant.SideProvider),
		)
		require.NoError(t, err)
		require.NoError(t, reg.Register(providerURL))
	}
	require.NoError(t, sdReg.RegisterService())

	mockSD.unregisterErrByID = map[string]error{
		"127.0.0.1:20002": errors.New("mock unregister failed"),
	}

	var wg sync.WaitGroup
	panicCh := make(chan any, 2)
	errCh := make(chan error, 10)
	var unregErr error
	var unregMu sync.Mutex

	// goroutine 1: unregister
	wg.Go(func() {
		defer func() {
			if r := recover(); r != nil {
				panicCh <- r
			}
		}()
		err := sdReg.UnRegisterService()
		unregMu.Lock()
		unregErr = err
		unregMu.Unlock()
	})

	// goroutine 2: simulate concurrent register
	wg.Go(func() {
		defer func() {
			if r := recover(); r != nil {
				panicCh <- r
			}
		}()

		for i := range 3 {
			concurrentURL, err := common.NewURL(fmt.Sprintf("dubbo://127.0.0.1:%d/org.apache.dubbo.test.ConcurrentService%d", 21000+i, i),
				common.WithParamsValue(constant.ApplicationKey, testApp),
				common.WithInterface(fmt.Sprintf("org.apache.dubbo.test.ConcurrentService%d", i)),
				common.WithMethods([]string{"MethodC"}),
				common.WithParamsValue(constant.SideKey, constant.SideProvider),
			)
			if err != nil {
				errCh <- err
				return
			}
			if err := reg.Register(concurrentURL); err != nil {
				errCh <- err
			}
			if err := sdReg.RegisterService(); err != nil {
				errCh <- err
			}
			time.Sleep(5 * time.Millisecond)
		}
	})

	wg.Wait()
	close(panicCh)
	close(errCh)

	// assert no panic happened
	for p := range panicCh {
		t.Fatalf("panic occurred during concurrent unregister: %v", p)
	}

	for err := range errCh {
		require.NoError(t, err)
	}

	unregMu.Lock()
	require.Error(t, unregErr)
	assert.Contains(t, unregErr.Error(), "mock unregister failed")
	unregMu.Unlock()

	// unregister should be called
	assert.True(t, mockSD.isUnregisterCalled())

	sdReg.lock.RLock()
	var remainingIDs []string
	for _, inst := range sdReg.instances {
		remainingIDs = append(remainingIDs, inst.GetID())
	}
	sdReg.lock.RUnlock()

	// failed instance must be kept after UnRegisterService
	assert.Contains(t, remainingIDs, "127.0.0.1:20002", "failed instance should be kept after UnRegisterService")

	metaInfo := metadata.GetMetadataInfo(regID)
	require.NotNil(t, metaInfo)
	if len(remainingIDs) > 0 {
		assert.NotEqual(t, "0", metaInfo.Revision)
		assert.NotEmpty(t, metaInfo.Revision)
	} else {
		assert.Equal(t, "0", metaInfo.Revision)
	}
}

// TestServiceDiscoveryRegistry_ConcurrentRegisterAndUnregisterSameAddress verifies that concurrent
// RegisterService and UnRegisterService with the same IP:Port are properly serialized by
// serviceLifecycleMu without write/write races on MetadataInfo.Revision or backend state desync.
func TestServiceDiscoveryRegistry_ConcurrentRegisterAndUnregisterSameAddress(t *testing.T) {
	mockSD, _ := setupEnvironment(t)
	regID := fmt.Sprintf("mock-reg-%s-%d", t.Name(), time.Now().UnixNano())

	registryURL, err := common.NewURL(testRegistryURL,
		common.WithParamsValue(constant.RegistryKey, "mock"),
		common.WithParamsValue(constant.RegistryIdKey, regID))
	require.NoError(t, err)

	reg, err := newServiceDiscoveryRegistry(registryURL)
	require.NoError(t, err)

	sdReg, ok := reg.(*serviceDiscoveryRegistry)
	require.True(t, ok)

	oldURL, err := common.NewURL("dubbo://127.0.0.1:20880/org.apache.dubbo.test.OldService",
		common.WithParamsValue(constant.ApplicationKey, testApp),
		common.WithInterface("org.apache.dubbo.test.OldService"),
		common.WithMethods([]string{"MethodOld"}),
		common.WithParamsValue(constant.SideKey, constant.SideProvider),
	)
	require.NoError(t, err)
	require.NoError(t, reg.Register(oldURL))
	require.NoError(t, sdReg.RegisterService())

	var wg sync.WaitGroup
	panicCh := make(chan any, 2)
	errCh := make(chan error, 4)

	// goroutine 1: unregister old service
	wg.Go(func() {
		defer func() {
			if r := recover(); r != nil {
				panicCh <- r
			}
		}()
		if err := sdReg.UnRegisterService(); err != nil {
			errCh <- err
		}
	})

	// goroutine 2: re-register new service at the same address (127.0.0.1:20880)
	wg.Go(func() {
		defer func() {
			if r := recover(); r != nil {
				panicCh <- r
			}
		}()
		newURL, err := common.NewURL("dubbo://127.0.0.1:20880/org.apache.dubbo.test.NewService",
			common.WithParamsValue(constant.ApplicationKey, testApp),
			common.WithInterface("org.apache.dubbo.test.NewService"),
			common.WithMethods([]string{"MethodNew"}),
			common.WithParamsValue(constant.SideKey, constant.SideProvider),
		)
		if err != nil {
			errCh <- err
			return
		}
		if err := reg.Register(newURL); err != nil {
			errCh <- err
			return
		}
		if err := sdReg.RegisterService(); err != nil {
			errCh <- err
			return
		}
	})

	wg.Wait()
	close(panicCh)
	close(errCh)

	for p := range panicCh {
		t.Fatalf("panic occurred during concurrent register/unregister: %v", p)
	}

	for err := range errCh {
		require.NoError(t, err)
	}

	assert.True(t, mockSD.isUnregisterCalled())
	assert.True(t, mockSD.isRegisterCalled())

	sdReg.lock.RLock()
	instances := append([]registry.ServiceInstance(nil), sdReg.instances...)
	sdReg.lock.RUnlock()

	metaInfoSameAddr := metadata.GetMetadataInfo(regID)
	require.NotNil(t, metaInfoSameAddr)

	exportedURLs := metaInfoSameAddr.GetExportedServiceURLs()
	backendInstances := mockSD.getRegisteredInstances()

	if len(instances) > 0 {
		// Case A: UnRegisterService executed first, then RegisterService re-registered NewService
		assert.Len(t, instances, 1)
		assert.Equal(t, "127.0.0.1:20880", instances[0].GetID())
		assert.Len(t, exportedURLs, 1)
		assert.NotEqual(t, "0", metaInfoSameAddr.Revision)
		assert.NotEmpty(t, metaInfoSameAddr.Revision)

		// Backend must also contain exactly this 1 instance with ID 127.0.0.1:20880
		// Proves that unregistering the old instance did NOT delete the new instance at the same address from backend!
		assert.Len(t, backendInstances, 1)
		assert.Contains(t, backendInstances, "127.0.0.1:20880")
	} else {
		// Case B: RegisterService executed first, then UnRegisterService unregistered all services
		assert.Empty(t, instances)
		assert.Empty(t, exportedURLs)
		assert.Equal(t, "0", metaInfoSameAddr.Revision)

		// Backend must also be empty
		assert.Empty(t, backendInstances)
	}
}

// TestServiceDiscoveryRegistrySubscribeURLDoesNotHoldLockOnExternalCall
// verifies that a stalled GetInstances (e.g. an external RPC or metadata-report
// fetch) for one service does not block subscription for a different service.
// The registry write lock must only guard the serviceListeners map, not the
// external GetInstances / OnEvent calls. See review feedback [P1] on PR #3442.
func TestServiceDiscoveryRegistrySubscribeURLDoesNotHoldLockOnExternalCall(t *testing.T) {
	mockSD, _ := setupEnvironment(t)
	regID := fmt.Sprintf("mock-reg-%s-%d", t.Name(), time.Now().UnixNano())

	registryURL, err := common.NewURL(testRegistryURL,
		common.WithParamsValue(constant.RegistryKey, "mock"),
		common.WithParamsValue(constant.RegistryIdKey, regID))
	require.NoError(t, err)

	reg, err := newServiceDiscoveryRegistry(registryURL)
	require.NoError(t, err)
	sdReg := reg.(*serviceDiscoveryRegistry)

	unblock := make(chan struct{})
	started := make(chan struct{}, 1)
	sdReg.serviceDiscovery = &blockingMockServiceDiscovery{
		mockServiceDiscovery: mockSD,
		blockName:            "appA",
		unblock:              unblock,
		started:              started,
	}

	// service A targets appA (GetInstances blocks); service B targets appB (returns at once).
	urlA, _ := common.NewURL("dubbo://127.0.0.1:20000/",
		common.WithInterface(testInterface),
		common.WithParamsValue(constant.GroupKey, "A"),
		common.WithParamsValue(constant.SideKey, constant.SideConsumer))
	urlB, _ := common.NewURL("dubbo://127.0.0.1:20001/",
		common.WithInterface("org.apache.dubbo.test.OtherService"),
		common.WithParamsValue(constant.GroupKey, "B"),
		common.WithParamsValue(constant.SideKey, constant.SideConsumer))

	doneA := make(chan struct{})
	go func() {
		sdReg.SubscribeURL(urlA, &mockNotifyListener{}, gxset.NewSet("appA"))
		close(doneA)
	}()

	// wait until A is blocked inside GetInstances("appA")
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("GetInstances for service A was never invoked")
	}

	// B must complete promptly even though A is still blocked in GetInstances.
	// If the registry write lock were held across GetInstances, B would stall here.
	completedB := make(chan struct{})
	go func() {
		sdReg.SubscribeURL(urlB, &mockNotifyListener{}, gxset.NewSet("appB"))
		close(completedB)
	}()
	select {
	case <-completedB:
	case <-time.After(2 * time.Second):
		t.Fatal("subscribe for B was blocked by A's stalled external call; lock must not cover GetInstances")
	}

	close(unblock)
	<-doneA
}

// blockingMockServiceDiscovery wraps mockServiceDiscovery and blocks
// GetInstances for blockName until unblock is closed, to assert that a stalled
// external call does not hold the registry lock and stall other keys. AddListener
// is overridden so the async wiring goroutine does not touch the mock's WaitGroup.
type blockingMockServiceDiscovery struct {
	*mockServiceDiscovery
	blockName string
	unblock   chan struct{}
	started   chan struct{}
}

func (m *blockingMockServiceDiscovery) GetInstances(name string) []registry.ServiceInstance {
	if name == m.blockName {
		select {
		case m.started <- struct{}{}:
		default:
		}
		<-m.unblock
	}
	return m.mockServiceDiscovery.GetInstances(name)
}

func (m *blockingMockServiceDiscovery) AddListener(registry.ServiceInstancesChangedListener) error {
	return nil
}

func TestMappedSubscriptionsShareOwnerAndDetachIndependently(t *testing.T) {
	sd, mapping := setupEnvironment(t)
	u, err := common.NewURL(testRegistryURL, common.WithParamsValue(constant.RegistryKey, "mock"))
	require.NoError(t, err)
	reg, err := newServiceDiscoveryRegistry(u)
	require.NoError(t, err)
	owner := reg.(*serviceDiscoveryRegistry)
	notify := &mockNotifyListener{}
	subscribe := func(name string) *common.URL {
		mapping.data[name] = gxset.NewSet(testApp)
		url, err := common.NewURL("dubbo://127.0.0.1:20000/", common.WithInterface(name), common.WithParamsValue(constant.SideKey, constant.SideConsumer))
		require.NoError(t, err)
		sd.wg.Add(1)
		require.NoError(t, owner.Subscribe(url, notify))
		sd.wg.Wait()
		return url
	}
	first := subscribe(testInterface)
	l := owner.getServiceListener(testApp)
	require.NotNil(t, l)
	second := subscribe(testInterface + "Other")
	require.Same(t, l, owner.getServiceListener(testApp))
	require.NoError(t, owner.UnSubscribe(first, notify))
	require.True(t, listenerHasSubscribers(l))
	require.NoError(t, owner.UnSubscribe(second, notify))
	require.False(t, listenerHasSubscribers(l))
}

func TestMappingAdditionUsesSubscribingRegistry(t *testing.T) {
	sd, names := setupEnvironment(t)
	names.data[testInterface] = gxset.NewSet(testApp)
	u, err := common.NewURL(testRegistryURL, common.WithParamsValue(constant.RegistryKey, "mock"))
	require.NoError(t, err)
	reg, err := newServiceDiscoveryRegistry(u)
	require.NoError(t, err)
	owner := reg.(*serviceDiscoveryRegistry)
	consumer, err := common.NewURL("dubbo://127.0.0.1:20000/", common.WithInterface(testInterface), common.WithParamsValue(constant.SideKey, constant.SideConsumer))
	require.NoError(t, err)

	sd.wg.Add(1)
	require.NoError(t, owner.Subscribe(consumer, &mockNotifyListener{}))
	sd.wg.Wait()
	listener := owner.serviceMappingListeners[protocolSubscribeKey(consumer)]
	require.NotNil(t, listener)

	// The second event must install its expanded listener on the original registry.
	expanded := gxset.NewSet(testApp, "another-app")
	sd.wg.Add(1)
	require.NoError(t, listener.OnEvent(registry.NewServiceMappingChangedEvent(consumer.ServiceKey(), expanded)))
	require.NotNil(t, owner.getServiceListener(sortServices(expanded)))
	sd.wg.Wait()
	require.Same(t, sd.capturedListener, owner.getServiceListener(sortServices(expanded)))
}

func TestStandaloneMappingListenerRetriesRegistryLookup(t *testing.T) {
	sd, _ := setupEnvironment(t)
	u, err := common.NewURL(testRegistryURL, common.WithParamsValue(constant.RegistryKey, "unavailable-discovery"))
	require.NoError(t, err)
	consumer, err := common.NewURL("dubbo://127.0.0.1:20000/", common.WithInterface(testInterface))
	require.NoError(t, err)
	listener := NewMappingListener(u, consumer, gxset.NewSet(), &mockNotifyListener{})
	event := registry.NewServiceMappingChangedEvent(consumer.ServiceKey(), gxset.NewSet(testApp))
	require.Error(t, listener.OnEvent(event))
	require.True(t, listener.oldServiceNames.Empty())

	// A failed lookup must not suppress a replay of the same mapping.
	u.SetParam(constant.RegistryKey, "mock")
	sd.wg.Add(1)
	require.NoError(t, listener.OnEvent(event))
	require.True(t, listener.oldServiceNames.Contains(testApp))
	sd.wg.Wait()
	require.Equal(t, 1, sd.getListenerAddCount())
}
