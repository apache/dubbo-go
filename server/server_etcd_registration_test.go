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

package server

import (
	"context"
	"net"
	"testing"
	"time"
)

import (
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/global"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/registry"
	_ "dubbo.apache.org/dubbo-go/v3/registry/etcdv3"
)

type unavailableEtcdRegistry struct {
	*mockServeRegistry
	discovery registry.ServiceDiscovery
}

func (r *unavailableEtcdRegistry) RegisterService() error {
	return r.discovery.Register(&registry.DefaultServiceInstance{
		ID: "id", ServiceName: "orders", Host: "127.0.0.1", Port: 20880,
	})
}

type unavailableEtcdRegistryProtocol struct {
	base.BaseProtocol
	registry registry.Registry
}

func (p *unavailableEtcdRegistryProtocol) GetRegistries() []registry.Registry {
	return []registry.Registry{p.registry}
}

func TestServeContextStopsWhenEtcdRegistrationFails(t *testing.T) {
	resetGracefulShutdownStateForTest(t)
	t.Cleanup(func() { resetGracefulShutdownStateForTest(t) })
	resetInternalProviderServicesForTest(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	address := listener.Addr().String()
	require.NoError(t, listener.Close())
	url, err := common.NewURL("etcdv3://" + address)
	require.NoError(t, err)
	url.SetParam(constant.RegistryKey, constant.EtcdV3Key)
	url.SetParam(constant.RegistryTimeoutKey, "200ms")
	discovery, err := extension.GetServiceDiscovery(url)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, discovery.Destroy()) })

	original := extensionProtocols.Snapshot()
	extension.SetProtocol("dubbo", func() base.Protocol {
		return &mockServeProtocol{BaseProtocol: base.NewBaseProtocol()}
	})
	extension.SetProtocol(constant.RegistryKey, func() base.Protocol {
		return &unavailableEtcdRegistryProtocol{
			BaseProtocol: base.NewBaseProtocol(),
			registry:     &unavailableEtcdRegistry{mockServeRegistry: &mockServeRegistry{}, discovery: discovery},
		}
	})
	t.Cleanup(func() {
		for name, factory := range original {
			extension.SetProtocol(name, factory)
		}
	})

	internalSignal := false
	shutdown := global.DefaultShutdownConfig()
	shutdown.InternalSignal = &internalSignal
	shutdown.ConsumerUpdateWaitTime = "0s"
	shutdown.StepTimeout = "0s"
	shutdown.NotifyTimeout = "10ms"
	shutdown.OfflineRequestWindowTimeout = "0s"
	srv, err := NewServer(SetServerShutdown(shutdown))
	require.NoError(t, err)
	require.NoError(t, srv.Register(&MockServerRPCService{}, nil))
	// If the error is dropped, the server keeps serving until this deadline.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	err = srv.ServeContext(ctx)
	require.ErrorContains(t, err, "etcd service discovery client is unavailable")
	require.False(t, srv.serve)
}
