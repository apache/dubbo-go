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

package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"syscall"
)

import (
	"github.com/dubbogo/gost/log/logger"

	"google.golang.org/grpc"
)

import (
	"dubbo.apache.org/dubbo-go/v3/tools/benchmark/internal/generate"
	"dubbo.apache.org/dubbo-go/v3/tools/benchmark/internal/response"
	"dubbo.apache.org/dubbo-go/v3/tools/benchmark/internal/rtstats"
	benchmark "dubbo.apache.org/dubbo-go/v3/tools/benchmark/proto"
)

const separator = "========================================"

var (
	port          = flag.Int("port", 50051, "Server port")
	pprofAddr     = flag.String("pprof", "", "Expose pprof and runtime stats on this address, e.g. 127.0.0.1:6061")
	mutexFraction = flag.Int("mutex-profile-fraction", 0, "Sample one in N mutex contention events for the pprof mutex profile (0: off)")
	blockRate     = flag.Int("block-profile-rate", 0, "Sample one blocking event per N nanoseconds blocked for the pprof block profile (0: off)")
)

type benchmarkServiceImpl struct {
	benchmark.UnimplementedBenchmarkServiceServer
}

func (s *benchmarkServiceImpl) UnaryCall(ctx context.Context, req *benchmark.BenchmarkRequest) (*benchmark.BenchmarkResponse, error) {
	return &benchmark.BenchmarkResponse{Payload: response.Payload(req)}, nil
}

func (s *benchmarkServiceImpl) StreamCall(stream benchmark.BenchmarkService_StreamCallServer) error {
	for {
		req, err := stream.Recv()
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		if err := stream.Send(&benchmark.BenchmarkResponse{Payload: response.Payload(req)}); err != nil {
			return err
		}
	}
}

func (s *benchmarkServiceImpl) Generate(req *benchmark.GenerateRequest, stream benchmark.BenchmarkService_GenerateServer) error {
	return generate.Serve(stream.Context(), req, stream.Send)
}

func main() {
	flag.Parse()

	logger.Info(separator)
	logger.Info("      gRPC Benchmark Server")
	logger.Info(separator)
	logger.Infof("[INFO] Port:          %d", *port)
	startPprof(*pprofAddr)

	lis, err := net.Listen("tcp", fmt.Sprintf(":%d", *port))
	if err != nil {
		logger.Fatalf("Failed to listen: %v", err)
	}

	s := grpc.NewServer(
		grpc.MaxRecvMsgSize(response.MessageLimit),
		grpc.MaxSendMsgSize(response.MessageLimit),
	)
	benchmark.RegisterBenchmarkServiceServer(s, &benchmarkServiceImpl{})

	go func() {
		if err := s.Serve(lis); err != nil {
			logger.Fatalf("Failed to start server: %v", err)
		}
	}()

	logger.Infof("[INFO] Server started, listening on: 127.0.0.1:%d", *port)

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	<-sig

	logger.Info("[INFO] Stopping server...")
	s.GracefulStop()
	logger.Info("[INFO] Server stopped")
}

func startPprof(addr string) {
	if addr == "" {
		return
	}
	rtstats.EnableContentionProfiles(*mutexFraction, *blockRate)
	go func() {
		if err := rtstats.Serve(addr); err != nil {
			logger.Fatalf("Failed to serve pprof on %s: %v", addr, err)
		}
	}()
	logger.Infof("[INFO] pprof:         http://%s/debug/pprof/", addr)
}
