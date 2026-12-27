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

package etcdv3

import (
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

import (
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/registry"
)

func TestServiceDiscoveryReportsMissingClient(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	address := listener.Addr().String()
	require.NoError(t, listener.Close())

	url, err := common.NewURL("etcdv3://" + address)
	require.NoError(t, err)
	url.SetParam(constant.RegistryTimeoutKey, "200ms")
	sd, err := newEtcdV3ServiceDiscovery(url)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sd.Destroy()) })

	instance := &registry.DefaultServiceInstance{
		ID: "id", ServiceName: "orders", Host: "127.0.0.1", Port: 20880,
		Enable: true, Healthy: true,
	}
	require.Error(t, sd.Register(instance), "registration must report an unreachable etcd server")
	require.Error(t, sd.Update(instance), "update must report an unreachable etcd server")
}

// Set DUBBO_TEST_ETCD_DOCKER=1 to run this integration test with the local image.
func TestServiceDiscoveryReportsRegisterTempFailure(t *testing.T) {
	if os.Getenv("DUBBO_TEST_ETCD_DOCKER") != "1" {
		t.Skip("set DUBBO_TEST_ETCD_DOCKER=1 for the Docker integration test")
	}
	const image = "gcr.io/etcd-development/etcd:v3.7.5"
	output, err := exec.Command("docker", "run", "--rm", "-d", "-p", "127.0.0.1::2379", image,
		"/usr/local/bin/etcd", "--listen-client-urls=http://0.0.0.0:2379",
		"--advertise-client-urls=http://127.0.0.1:2379").CombinedOutput()
	require.NoError(t, err, string(output))
	id := strings.TrimSpace(string(output))
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			_, _ = exec.Command("docker", "rm", "-f", id).CombinedOutput()
		}
	})
	output, err = exec.Command("docker", "port", id, "2379/tcp").CombinedOutput()
	require.NoError(t, err, string(output))
	address := strings.TrimSpace(string(output))
	url, err := common.NewURL("etcdv3://" + address)
	require.NoError(t, err)
	url.SetParam(constant.RegistryTimeoutKey, "1s")

	var sd registry.ServiceDiscovery
	require.Eventually(t, func() bool {
		var createErr error
		sd, createErr = newEtcdV3ServiceDiscovery(url)
		return createErr == nil && sd.(*etcdV3ServiceDiscovery).client != nil
	}, 15*time.Second, 200*time.Millisecond)
	t.Cleanup(func() { require.NoError(t, sd.Destroy()) })

	instance := &registry.DefaultServiceInstance{
		ID: "id", ServiceName: "orders", Host: "127.0.0.1", Port: 20880,
		Enable: true, Healthy: true, Metadata: map[string]string{"revision": "one"},
	}
	require.NoError(t, sd.Register(instance))
	first, err := sd.(*etcdV3ServiceDiscovery).client.Get(toPath(instance))
	require.NoError(t, err)
	require.Contains(t, first, `"revision":"one"`)
	instance.Metadata["revision"] = "two"
	require.NoError(t, sd.Update(instance))
	second, err := sd.(*etcdV3ServiceDiscovery).client.Get(toPath(instance))
	require.NoError(t, err)
	require.Contains(t, second, `"revision":"two"`)

	output, err = exec.Command("docker", "stop", id).CombinedOutput()
	require.NoError(t, err, string(output))
	stopped = true
	t.Run("register", func(t *testing.T) {
		require.Error(t, sd.Register(instance), "RegisterTemp failure must reach Register")
	})
	t.Run("update", func(t *testing.T) {
		require.Error(t, sd.Update(instance), "RegisterTemp failure must reach Update")
	})
}
