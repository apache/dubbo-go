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
	"context"
	"net"
	"sync"
	"testing"
)

import (
	"github.com/stretchr/testify/require"

	pb "go.etcd.io/etcd/api/v3/etcdserverpb"
	"go.etcd.io/etcd/api/v3/mvccpb"
	"go.etcd.io/etcd/api/v3/v3rpc/rpctypes"

	"google.golang.org/grpc"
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

// fakeEtcd serves the etcd calls used by RegisterTemp and Get from memory.
type fakeEtcd struct {
	pb.UnimplementedKVServer
	pb.UnimplementedLeaseServer
	mu     sync.Mutex
	values map[string]string
	putErr error
}

func (f *fakeEtcd) Put(_ context.Context, req *pb.PutRequest) (*pb.PutResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.putErr != nil {
		return nil, f.putErr
	}
	f.values[string(req.Key)] = string(req.Value)
	return &pb.PutResponse{Header: &pb.ResponseHeader{}}, nil
}

func (f *fakeEtcd) Range(_ context.Context, req *pb.RangeRequest) (*pb.RangeResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	resp := &pb.RangeResponse{Header: &pb.ResponseHeader{}}
	if value, ok := f.values[string(req.Key)]; ok {
		resp.Kvs = []*mvccpb.KeyValue{{Key: req.Key, Value: []byte(value)}}
	}
	return resp, nil
}

func (f *fakeEtcd) LeaseGrant(_ context.Context, req *pb.LeaseGrantRequest) (*pb.LeaseGrantResponse, error) {
	return &pb.LeaseGrantResponse{Header: &pb.ResponseHeader{}, ID: 1, TTL: req.TTL}, nil
}

func (f *fakeEtcd) LeaseRevoke(context.Context, *pb.LeaseRevokeRequest) (*pb.LeaseRevokeResponse, error) {
	return &pb.LeaseRevokeResponse{Header: &pb.ResponseHeader{}}, nil
}

func (f *fakeEtcd) LeaseKeepAlive(stream pb.Lease_LeaseKeepAliveServer) error {
	for {
		req, err := stream.Recv()
		if err != nil {
			return err
		}
		if err := stream.Send(&pb.LeaseKeepAliveResponse{Header: &pb.ResponseHeader{}, ID: req.ID, TTL: 30}); err != nil {
			return err
		}
	}
}

func (f *fakeEtcd) failPuts(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.putErr = err
}

func TestServiceDiscoveryReportsRegisterTempFailure(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	etcd := &fakeEtcd{values: make(map[string]string)}
	server := grpc.NewServer()
	pb.RegisterKVServer(server, etcd)
	pb.RegisterLeaseServer(server, etcd)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)

	url, err := common.NewURL("etcdv3://" + listener.Addr().String())
	require.NoError(t, err)
	url.SetParam(constant.RegistryTimeoutKey, "5s")
	sd, err := newEtcdV3ServiceDiscovery(url)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sd.Destroy()) })
	client := sd.(*etcdV3ServiceDiscovery).client
	require.NotNil(t, client)

	instance := &registry.DefaultServiceInstance{
		ID: "id", ServiceName: "orders", Host: "127.0.0.1", Port: 20880,
		Enable: true, Healthy: true, Metadata: map[string]string{"revision": "one"},
	}
	etcd.failPuts(rpctypes.ErrGRPCNoSpace)
	require.ErrorContains(t, sd.Register(instance), "database space exceeded")
	require.True(t, sd.GetServices().Empty(), "a failed registration must not be recorded")

	etcd.failPuts(nil)
	require.NoError(t, sd.Register(instance))
	require.True(t, sd.GetServices().Contains("orders"))
	stored, err := client.Get(toPath(instance))
	require.NoError(t, err)
	require.Contains(t, stored, `"revision":"one"`)

	instance.Metadata["revision"] = "two"
	etcd.failPuts(rpctypes.ErrGRPCNoSpace)
	require.ErrorContains(t, sd.Update(instance), "database space exceeded")

	etcd.failPuts(nil)
	require.NoError(t, sd.Update(instance))
	stored, err = client.Get(toPath(instance))
	require.NoError(t, err)
	require.Contains(t, stored, `"revision":"two"`)
}
