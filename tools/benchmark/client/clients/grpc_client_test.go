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
	"io"
	"net"
	"testing"
	"time"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"google.golang.org/grpc"
)

import (
	"dubbo.apache.org/dubbo-go/v3/tools/benchmark/internal/generate"
	"dubbo.apache.org/dubbo-go/v3/tools/benchmark/internal/response"
	benchmark "dubbo.apache.org/dubbo-go/v3/tools/benchmark/proto"
)

type echoServer struct {
	benchmark.UnimplementedBenchmarkServiceServer
}

func (echoServer) UnaryCall(_ context.Context, req *benchmark.BenchmarkRequest) (*benchmark.BenchmarkResponse, error) {
	return &benchmark.BenchmarkResponse{Payload: response.Payload(req)}, nil
}

func (echoServer) StreamCall(stream benchmark.BenchmarkService_StreamCallServer) error {
	for {
		req, err := stream.Recv()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if err := stream.Send(&benchmark.BenchmarkResponse{Payload: response.Payload(req)}); err != nil {
			return err
		}
	}
}

func (echoServer) Generate(req *benchmark.GenerateRequest, stream benchmark.BenchmarkService_GenerateServer) error {
	return generate.Serve(stream.Context(), req, stream.Send)
}

func startEcho(t *testing.T) string {
	t.Helper()
	return startGrpc(t, echoServer{})
}

// startGrpc serves impl on a gRPC-Go server with the message limit of the
// benchmark servers and returns its address.
func startGrpc(t *testing.T, impl benchmark.BenchmarkServiceServer, opts ...grpc.ServerOption) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	opts = append([]grpc.ServerOption{grpc.MaxRecvMsgSize(response.MessageLimit), grpc.MaxSendMsgSize(response.MessageLimit)}, opts...)
	s := grpc.NewServer(opts...)
	benchmark.RegisterBenchmarkServiceServer(s, impl)
	go func() { _ = s.Serve(lis) }()
	t.Cleanup(s.Stop)
	return lis.Addr().String()
}

func TestGrpcClientCalls(t *testing.T) {
	addr := startEcho(t)
	for _, mode := range []string{"unary", "streaming"} {
		t.Run(mode, func(t *testing.T) {
			c, err := NewGrpcClient(addr, mode)
			require.NoError(t, err)
			defer c.Close()
			assert.Contains(t, c.String(), mode)
			require.NoError(t, c.Call(context.Background(), []byte("hi"), 0))
			// The largest payload fits the message limit both ways.
			require.NoError(t, c.Call(context.Background(), make([]byte, response.MaxSize), response.MaxSize))
		})
	}
}

func TestGrpcClientGenerate(t *testing.T) {
	c, err := NewGrpcClient(startEcho(t), "generate")
	require.NoError(t, err)
	defer c.Close()

	var got []int32
	req := &benchmark.GenerateRequest{ChunkCount: 5, ChunkSize: 8, ChunkIntervalUs: 1000}
	err = c.Generate(context.Background(), req, func(chunk *benchmark.GenerateChunk, at time.Time) {
		got = append(got, chunk.GetIndex())
		assert.Len(t, chunk.GetData(), 8)
		assert.False(t, at.IsZero())
	})
	require.NoError(t, err)
	assert.Equal(t, []int32{0, 1, 2, 3, 4}, got)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	err = c.Generate(ctx, &benchmark.GenerateRequest{ChunkCount: 2, ChunkIntervalUs: time.Hour.Microseconds()}, func(*benchmark.GenerateChunk, time.Time) {})
	require.Error(t, err, "a stream cut by the deadline fails")
}
