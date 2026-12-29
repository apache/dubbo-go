/*
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements.  See the NOTICE file distributed with
 * this work for additional information regarding copyright ownership.
 * The ASF licenses this file to You under the Apache License, Version 2.0
 * (the "License"); you may not use this file except in compliance with
 * the License.  You may obtain a copy of the License at
 *
 *       http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package clients

import (
	"context"
	"sync"
	"testing"
	"time"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

import (
	"dubbo.apache.org/dubbo-go/v3/tools/benchmark/internal/response"
	benchmark "dubbo.apache.org/dubbo-go/v3/tools/benchmark/proto"
)

// contentTypes records the content type of every call a gRPC-Go server
// accepted.
type contentTypes struct {
	mu   sync.Mutex
	seen []string
}

func (c *contentTypes) record(ctx context.Context) {
	md, _ := metadata.FromIncomingContext(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seen = append(c.seen, md.Get("content-type")...)
}

func (c *contentTypes) options() []grpc.ServerOption {
	return []grpc.ServerOption{
		grpc.UnaryInterceptor(func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
			c.record(ctx)
			return handler(ctx, req)
		}),
		grpc.StreamInterceptor(func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
			c.record(ss.Context())
			return handler(srv, ss)
		}),
	}
}

func (c *contentTypes) all() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.seen...)
}

// The grpc-server case drives the gRPC-Go benchmark server with the Dubbo-Go
// client, so every call mode must work on the gRPC wire.
func TestDubboGoClientCallsGrpcServer(t *testing.T) {
	var types contentTypes
	addr := startGrpc(t, echoServer{}, types.options()...)
	for _, mode := range []string{"unary", "streaming"} {
		t.Run(mode, func(t *testing.T) {
			c, err := NewDubboGoClient(addr, "protobuf", "none", mode)
			require.NoError(t, err)
			require.NoError(t, c.Call(context.Background(), []byte("hi"), 0))
			require.NoError(t, c.Call(context.Background(), make([]byte, response.MaxSize), response.MaxSize))
		})
	}
	t.Run("generate", func(t *testing.T) {
		c, err := NewDubboGoClient(addr, "protobuf", "none", "generate")
		require.NoError(t, err)
		var got []int32
		req := &benchmark.GenerateRequest{ChunkCount: 3, ChunkSize: 8, ChunkIntervalUs: 1000}
		require.NoError(t, c.Generate(context.Background(), req, func(chunk *benchmark.GenerateChunk, _ time.Time) {
			got = append(got, chunk.GetIndex())
		}))
		assert.Equal(t, []int32{0, 1, 2}, got)
	})

	seen := types.all()
	require.Len(t, seen, 5, "two unary calls, two streaming calls and one Generate stream")
	for _, ct := range seen {
		assert.Contains(t, []string{"application/grpc", "application/grpc+proto"}, ct, "the calls use gRPC framing")
	}
}

type failingServer struct {
	benchmark.UnimplementedBenchmarkServiceServer
}

func (failingServer) UnaryCall(context.Context, *benchmark.BenchmarkRequest) (*benchmark.BenchmarkResponse, error) {
	return nil, status.Error(codes.ResourceExhausted, "overloaded")
}

func (failingServer) StreamCall(benchmark.BenchmarkService_StreamCallServer) error {
	return status.Error(codes.ResourceExhausted, "overloaded")
}

func (failingServer) Generate(*benchmark.GenerateRequest, benchmark.BenchmarkService_GenerateServer) error {
	return status.Error(codes.ResourceExhausted, "overloaded")
}

// A gRPC status from the gRPC-Go server fails the call, so the benchmark
// counts it as a failure.
func TestDubboGoClientReportsGrpcServerErrors(t *testing.T) {
	addr := startGrpc(t, failingServer{})
	for _, mode := range []string{"unary", "streaming"} {
		t.Run(mode, func(t *testing.T) {
			c, err := NewDubboGoClient(addr, "protobuf", "none", mode)
			require.NoError(t, err)
			err = c.Call(context.Background(), []byte("hi"), 0)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "overloaded")
		})
	}
	t.Run("generate", func(t *testing.T) {
		c, err := NewDubboGoClient(addr, "protobuf", "none", "generate")
		require.NoError(t, err)
		err = c.Generate(context.Background(), &benchmark.GenerateRequest{ChunkCount: 1}, func(*benchmark.GenerateChunk, time.Time) {})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "overloaded")
	})
}
