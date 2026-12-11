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
	"time"
)

import (
	"dubbo.apache.org/dubbo-go/v3/client"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/graceful_shutdown"
	_ "dubbo.apache.org/dubbo-go/v3/imports"
	benchmark "dubbo.apache.org/dubbo-go/v3/tools/benchmark/proto"
)

type DubboGoClient struct {
	client      benchmark.TripleBenchmarkService
	callMode    string
	compression string
}

func NewDubboGoClient(addr, serialization, compression, callMode string) (*DubboGoClient, error) {
	cli, err := client.NewClient(
		client.WithClientNoCheck(),
		client.WithClientSerialization(serialization),
		client.WithClientParam(constant.SerializationKey, serialization),
		client.WithClientParam("compression", compression),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create Dubbo client: %v", err)
	}

	service, err := benchmark.NewTripleBenchmarkService(cli,
		client.WithURL(fmt.Sprintf("tri://%s/%s", addr, benchmark.BenchmarkServiceName)),
		client.WithSerialization(serialization),
		client.WithParam(constant.MaxCallRecvMsgSize, "16MiB"),
		client.WithParam(constant.MaxCallSendMsgSize, "16MiB"),
		client.WithParam("compression", compression),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create BenchmarkService: %v", err)
	}

	return &DubboGoClient{
		client:      service,
		callMode:    callMode,
		compression: compression,
	}, nil
}

// Call sends payload and asks for respSize response bytes; zero asks the
// server to echo the payload.
func (c *DubboGoClient) Call(ctx context.Context, payload []byte, respSize int32) error {
	req := &benchmark.BenchmarkRequest{Payload: payload, ResponseSize: respSize}
	switch c.callMode {
	case "streaming":
		return c.streamCall(ctx, req)
	default:
		return c.unaryCall(ctx, req)
	}
}

func (c *DubboGoClient) unaryCall(ctx context.Context, req *benchmark.BenchmarkRequest) error {
	_, err := c.client.UnaryCall(ctx, req)
	return err
}

func (c *DubboGoClient) streamCall(ctx context.Context, req *benchmark.BenchmarkRequest) error {
	stream, err := c.client.StreamCall(ctx)
	if err != nil {
		return err
	}
	defer stream.Close()

	if err := stream.Send(req); err != nil {
		return err
	}

	if !stream.Recv() {
		return stream.Err()
	}

	return nil
}

// Generate opens a Generate stream and hands every chunk to onChunk with the
// time it arrived. It returns the stream's error, nil after a clean end.
func (c *DubboGoClient) Generate(ctx context.Context, req *benchmark.GenerateRequest, onChunk func(*benchmark.GenerateChunk, time.Time)) error {
	stream, err := c.client.Generate(ctx, req)
	if err != nil {
		return err
	}
	defer stream.Close()
	for stream.Recv() {
		onChunk(stream.Msg(), time.Now())
	}
	return stream.Err()
}

func (c *DubboGoClient) Close() error {
	return graceful_shutdown.Shutdown(context.Background())
}

func (c *DubboGoClient) String() string {
	return fmt.Sprintf("Dubbo-Go Client: callMode=%s, compression=%s", c.callMode, c.compression)
}
