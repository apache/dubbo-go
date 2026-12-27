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
	"testing"
)

import (
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/registry"
)

func TestServiceDiscoveryReportsFailedRegistration(t *testing.T) {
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
