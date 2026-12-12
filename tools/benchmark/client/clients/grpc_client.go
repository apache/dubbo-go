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
	"fmt"
)

import (
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

import (
	"dubbo.apache.org/dubbo-go/v3/tools/benchmark/internal/response"
	benchmark "dubbo.apache.org/dubbo-go/v3/tools/benchmark/proto"
)

type GrpcClient struct {
	conn     *grpc.ClientConn
	client   benchmark.BenchmarkServiceClient
	callMode string
}

func NewGrpcClient(addr string, callMode string) (*GrpcClient, error) {
	conn, err := grpc.NewClient(addr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		// Match the message limit of the benchmark servers.
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(response.MessageLimit), grpc.MaxCallSendMsgSize(response.MessageLimit)),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create gRPC client: %v", err)
	}

	client := benchmark.NewBenchmarkServiceClient(conn)

	return &GrpcClient{
		conn:     conn,
		client:   client,
		callMode: callMode,
	}, nil
}

// Call sends payload and asks for respSize response bytes; zero asks the
// server to echo the payload.
func (c *GrpcClient) Call(ctx context.Context, payload []byte, respSize int32) error {
	req := &benchmark.BenchmarkRequest{Payload: payload, ResponseSize: respSize}
	switch c.callMode {
	case "streaming":
		return c.streamCall(ctx, req)
	default:
		return c.unaryCall(ctx, req)
	}
}

func (c *GrpcClient) unaryCall(ctx context.Context, req *benchmark.BenchmarkRequest) error {
	_, err := c.client.UnaryCall(ctx, req)
	return err
}

func (c *GrpcClient) streamCall(ctx context.Context, req *benchmark.BenchmarkRequest) error {
	stream, err := c.client.StreamCall(ctx)
	if err != nil {
		return err
	}
	defer stream.CloseSend()

	if sendErr := stream.Send(req); sendErr != nil {
		return sendErr
	}

	_, err = stream.Recv()
	return err
}

func (c *GrpcClient) Close() error {
	return c.conn.Close()
}

func (c *GrpcClient) String() string {
	return fmt.Sprintf("gRPC Client: callMode=%s", c.callMode)
}
