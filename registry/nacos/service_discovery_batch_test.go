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
	"errors"
	"fmt"
	"sync"
	"testing"
)

import (
	gxset "github.com/dubbogo/gost/container/set"

	"github.com/nacos-group/nacos-sdk-go/v2/vo"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/registry"
	"dubbo.apache.org/dubbo-go/v3/remoting/nacos"
)

// batchRecordingClient records the batches registered and the instances
// deregistered, and can fail either call.
type batchRecordingClient struct {
	mockClient
	mu             sync.Mutex
	failBatch      bool
	failDeregister bool
	batches        [][]string
	deregistered   []string
	// deregisteredServices holds the service name of each deregistration.
	deregisteredServices []string
}

func (c *batchRecordingClient) BatchRegisterInstance(param vo.BatchRegisterInstanceParam) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.failBatch {
		return false, errors.New("nacos unavailable")
	}
	batch := make([]string, 0, len(param.Instances))
	for _, instance := range param.Instances {
		batch = append(batch, instance.Metadata[idKey])
	}
	c.batches = append(c.batches, batch)
	return true, nil
}

func (c *batchRecordingClient) DeregisterInstance(param vo.DeregisterInstanceParam) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.failDeregister {
		return false, errors.New("nacos unavailable")
	}
	c.deregistered = append(c.deregistered, fmt.Sprintf("%s:%d", param.Ip, param.Port))
	c.deregisteredServices = append(c.deregisteredServices, param.ServiceName)
	return true, nil
}

func (c *batchRecordingClient) setFailures(batch, deregister bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failBatch, c.failDeregister = batch, deregister
}

func (c *batchRecordingClient) lastBatch() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.batches) == 0 {
		return nil
	}
	return c.batches[len(c.batches)-1]
}

func (c *batchRecordingClient) calls() (batches [][]string, deregistered []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([][]string(nil), c.batches...), append([]string(nil), c.deregistered...)
}

func newBatchRecordingDiscovery(t *testing.T) (*nacosServiceDiscovery, *batchRecordingClient) {
	url, err := common.NewURL("nacos://127.0.0.1:8848")
	require.NoError(t, err)
	discoveryURL := common.NewURLWithOptions(
		common.WithParamsValue(constant.TimeoutKey, constant.DefaultRegTimeout),
		common.WithParamsValue(constant.NacosGroupKey, defaultGroup),
		common.WithParamsValue(constant.ClientNameKey, "nacos-client"))
	discoveryURL.Location = url.Location
	client, err := nacos.NewNacosClientByURL(discoveryURL)
	require.NoError(t, err)
	recording := &batchRecordingClient{}
	client.SetClient(recording)
	return &nacosServiceDiscovery{
		group:               defaultGroup,
		namingClient:        client,
		registryURL:         url,
		instanceListenerMap: make(map[string]*gxset.HashSet),
	}, recording
}

func batchTestInstance(id, host string, port int, revision string) *registry.DefaultServiceInstance {
	return &registry.DefaultServiceInstance{
		ID:          id,
		ServiceName: "batch-app",
		Host:        host,
		Port:        port,
		Enable:      true,
		Healthy:     true,
		Metadata:    map[string]string{constant.ExportedServicesRevisionPropertyName: revision},
	}
}

func TestNacosRegisterSameIDReplacesBatchEntry(t *testing.T) {
	sd, client := newBatchRecordingDiscovery(t)

	require.NoError(t, sd.Register(batchTestInstance("10.0.0.1:20000", "10.0.0.1", 20000, "r1")))
	require.NoError(t, sd.Register(batchTestInstance("10.0.0.1:20000", "10.0.0.1", 20000, "r1")))

	assert.Equal(t, []string{"10.0.0.1:20000"}, client.lastBatch())
	assert.Len(t, sd.registryInstances, 1)
}

func TestNacosUpdateRegistersInPlace(t *testing.T) {
	sd, client := newBatchRecordingDiscovery(t)
	require.NoError(t, sd.Register(batchTestInstance("10.0.0.1:20000", "10.0.0.1", 20000, "r1")))
	require.NoError(t, sd.Register(batchTestInstance("10.0.0.1:50051", "10.0.0.1", 50051, "r1")))

	require.NoError(t, sd.Update(batchTestInstance("10.0.0.1:20000", "10.0.0.1", 20000, "r2")))

	assert.Empty(t, client.deregistered, "an update never takes the instance down")
	assert.Equal(t, []string{"10.0.0.1:20000", "10.0.0.1:50051"}, client.lastBatch())
	assert.Equal(t, "r2", sd.serviceNameInstancesMap["batch-app"][0].GetMetadata()[constant.ExportedServicesRevisionPropertyName])
}

func TestNacosUnregisterRebatchesRemainingInstances(t *testing.T) {
	sd, client := newBatchRecordingDiscovery(t)
	a := batchTestInstance("10.0.0.1:20000", "10.0.0.1", 20000, "r1")
	b := batchTestInstance("10.0.0.1:50051", "10.0.0.1", 50051, "r1")
	require.NoError(t, sd.Register(a))
	require.NoError(t, sd.Register(b))

	require.NoError(t, sd.Unregister(b))

	assert.Empty(t, client.deregistered, "deregistering one instance would drop the whole batch")
	assert.Equal(t, []string{"10.0.0.1:20000"}, client.lastBatch())
	assert.Len(t, sd.registryInstances, 1)

	require.NoError(t, sd.Unregister(a))

	assert.Equal(t, []string{"10.0.0.1:20000"}, client.deregistered)
	assert.Empty(t, sd.registryInstances)
	assert.NotContains(t, sd.serviceNameInstancesMap, "batch-app")
}

func TestNacosRegisterFailureLeavesCacheUnchanged(t *testing.T) {
	sd, client := newBatchRecordingDiscovery(t)
	a := batchTestInstance("10.0.0.1:20000", "10.0.0.1", 20000, "r1")
	require.NoError(t, sd.Register(a))
	client.setFailures(true, false)

	require.Error(t, sd.Register(batchTestInstance("10.0.0.1:50051", "10.0.0.1", 50051, "r1")))

	require.Len(t, sd.registryInstances, 1)
	assert.Same(t, a, sd.registryInstances[0])
	require.Len(t, sd.serviceNameInstancesMap["batch-app"], 1)
	assert.Same(t, a, sd.serviceNameInstancesMap["batch-app"][0])
}

func TestNacosUnregisterFailureKeepsInstance(t *testing.T) {
	sd, client := newBatchRecordingDiscovery(t)
	a := batchTestInstance("10.0.0.1:20000", "10.0.0.1", 20000, "r1")
	b := batchTestInstance("10.0.0.1:50051", "10.0.0.1", 50051, "r1")
	require.NoError(t, sd.Register(a))
	require.NoError(t, sd.Register(b))
	client.setFailures(true, true)

	require.Error(t, sd.Unregister(b), "the re-batch fails")
	require.Error(t, sd.Unregister(a))

	assert.Len(t, sd.registryInstances, 2)
	assert.Len(t, sd.serviceNameInstancesMap["batch-app"], 2)
}

func TestNacosDestroyRebatchesThenDeregisters(t *testing.T) {
	sd, client := newBatchRecordingDiscovery(t)
	for _, port := range []int{20000, 20001, 20002} {
		require.NoError(t, sd.Register(batchTestInstance(fmt.Sprintf("10.0.0.1:%d", port), "10.0.0.1", port, "r1")))
	}
	before, _ := client.calls()

	require.NoError(t, sd.Destroy())

	batches, deregistered := client.calls()
	rebatches := batches[len(before):]
	require.Len(t, rebatches, 2, "each instance but the last re-registers the others")
	assert.Len(t, rebatches[0], 2)
	assert.Len(t, rebatches[1], 1)
	assert.Len(t, deregistered, 1, "the last instance is deregistered")
	assert.Empty(t, sd.registryInstances)
}

func TestNacosDestroyDeregistersEveryServiceSharingAnID(t *testing.T) {
	sd, client := newBatchRecordingDiscovery(t)
	a := batchTestInstance("127.0.0.1:20000", "127.0.0.1", 20000, "r1")
	a.ServiceName = "app-a"
	b := batchTestInstance("127.0.0.1:20000", "127.0.0.1", 20000, "r1")
	b.ServiceName = "app-b"
	require.NoError(t, sd.Register(a))
	require.NoError(t, sd.Register(b))
	require.Len(t, sd.registryInstances, 2)

	require.NoError(t, sd.Destroy())

	client.mu.Lock()
	defer client.mu.Unlock()
	assert.ElementsMatch(t, []string{"app-a", "app-b"}, client.deregisteredServices)
	assert.Empty(t, sd.registryInstances)
}

func TestNacosRegisterLeavesInstanceMetadataUntouched(t *testing.T) {
	sd, client := newBatchRecordingDiscovery(t)
	instance := batchTestInstance("10.0.0.1:20000", "10.0.0.1", 20000, "r1")

	require.NoError(t, sd.Register(instance))

	assert.NotContains(t, instance.Metadata, idKey)
	assert.Equal(t, []string{"10.0.0.1:20000"}, client.lastBatch())
}

// TestNacosConcurrentRegisterUnregisterDestroy runs registrations,
// unregistrations and a destroy at the same time. Run it with -race.
func TestNacosConcurrentRegisterUnregisterDestroy(t *testing.T) {
	sd, _ := newBatchRecordingDiscovery(t)
	var wg sync.WaitGroup
	for worker := range 4 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := range 50 {
				instance := batchTestInstance(fmt.Sprintf("10.0.0.%d:%d", worker, 20000+i%3), fmt.Sprintf("10.0.0.%d", worker), 20000+i%3, "r1")
				_ = sd.Register(instance)
				_ = sd.Update(instance)
				if i%2 == 0 {
					_ = sd.Unregister(instance)
				}
			}
		}(worker)
	}
	wg.Go(func() {
		_ = sd.Destroy()
	})
	wg.Wait()
}
