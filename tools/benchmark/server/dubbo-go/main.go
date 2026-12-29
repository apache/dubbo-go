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
	"errors"
	"flag"
	"io"
	"os"
	"os/signal"
	"syscall"
)

import (
	"github.com/dubbogo/gost/log/logger"
)

import (
	"dubbo.apache.org/dubbo-go/v3/graceful_shutdown"
	_ "dubbo.apache.org/dubbo-go/v3/imports"
	"dubbo.apache.org/dubbo-go/v3/protocol"
	"dubbo.apache.org/dubbo-go/v3/protocol/triple"
	"dubbo.apache.org/dubbo-go/v3/server"
	"dubbo.apache.org/dubbo-go/v3/tools/benchmark/internal/generate"
	"dubbo.apache.org/dubbo-go/v3/tools/benchmark/internal/response"
	"dubbo.apache.org/dubbo-go/v3/tools/benchmark/internal/rtstats"
	benchmark "dubbo.apache.org/dubbo-go/v3/tools/benchmark/proto"
)

const separator = "========================================"

var (
	serialization = flag.String("serialization", "protobuf", "Serialization protocol: hessian2 / protobuf / msgpack")
	compression   = flag.String("compression", "none", "Response compression: none answers uncompressed requests uncompressed (the Triple default); default and fastest gzip responses of 512 B or more whenever the client accepts gzip")
	port          = flag.Int("port", 20000, "Server port")
	pprofAddr     = flag.String("pprof", "", "Expose pprof and runtime stats on this address, e.g. 127.0.0.1:6060")
	mutexFraction = flag.Int("mutex-profile-fraction", 0, "Sample one in N mutex contention events for the pprof mutex profile (0: off)")
	blockRate     = flag.Int("block-profile-rate", 0, "Sample one blocking event per N nanoseconds blocked for the pprof block profile (0: off)")
	sendTimeout   = flag.Duration("stream-send-timeout", 0, "Bound one stream Send waiting for a peer that stopped reading (0: wait)")
)

type BenchmarkServiceImpl struct {
	benchmark.TripleBenchmarkServiceHandler
}

func (s *BenchmarkServiceImpl) UnaryCall(ctx context.Context, req *benchmark.BenchmarkRequest) (*benchmark.BenchmarkResponse, error) {
	return &benchmark.BenchmarkResponse{Payload: response.Payload(req)}, nil
}

func (s *BenchmarkServiceImpl) StreamCall(ctx context.Context, stream benchmark.TripleBenchmarkService_StreamCallServer) error {
	for {
		req, err := stream.Recv()
		if err != nil {
			// The stream's terminal error wraps io.EOF rather than being the
			// sentinel itself, so errors.Is is required here.
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if err := stream.Send(&benchmark.BenchmarkResponse{Payload: response.Payload(req)}); err != nil {
			return err
		}
	}
}

func (s *BenchmarkServiceImpl) Generate(ctx context.Context, req *benchmark.GenerateRequest, stream benchmark.TripleBenchmarkService_GenerateServer) error {
	return generate.Serve(ctx, req, stream.Send)
}

func main() {
	flag.Parse()

	logger.Info(separator)
	logger.Info("    Dubbo-Go Benchmark Server")
	logger.Info(separator)
	logger.Infof("[INFO] Serialization: %s", *serialization)
	logger.Infof("[INFO] Compression:   %s", *compression)
	logger.Infof("[INFO] Port:          %d", *port)
	if *sendTimeout > 0 {
		logger.Infof("[INFO] Stream send timeout: %s", *sendTimeout)
	}
	startPprof(*pprofAddr)

	tripleOpts := []triple.Option{
		triple.WithMaxServerRecvMsgSize("16MiB"),
		triple.WithMaxServerSendMsgSize("16MiB"),
	}
	switch *compression {
	case "none", "default", "fastest":
	default:
		logger.Fatalf("Invalid compression: %s. Valid values: none, default, fastest", *compression)
	}
	if *compression != "none" {
		// The benchmark sends uncompressed requests, which Triple answers
		// uncompressed by default. Compressing accepted responses gzips those
		// of 512 B or more, since dubbo-go clients always accept gzip.
		tripleOpts = append(tripleOpts, triple.WithServerCompressOnAccept())
	}
	if *sendTimeout > 0 {
		tripleOpts = append(tripleOpts, triple.WithStreamSendTimeout(*sendTimeout))
	}

	srv, err := server.NewServer(
		server.WithServerProtocol(
			protocol.WithTriple(tripleOpts...),
			protocol.WithPort(*port),
			protocol.WithParams(map[string]string{
				"serialization": *serialization,
				"compression":   *compression,
			}),
		),
	)
	if err != nil {
		logger.Fatalf("Failed to create server: %v", err)
	}

	if err := benchmark.RegisterTripleBenchmarkServiceHandler(srv, &BenchmarkServiceImpl{}); err != nil {
		logger.Fatalf("Failed to register service: %v", err)
	}

	go func() {
		if err := srv.Serve(); err != nil {
			logger.Fatalf("Failed to start server: %v", err)
		}
	}()

	logger.Infof("[INFO] Server started, listening on: 127.0.0.1:%d", *port)

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	<-sig

	logger.Info("[INFO] Stopping server...")
	if err := graceful_shutdown.Shutdown(context.Background()); err != nil {
		logger.Errorf("Failed to stop server: %v", err)
	}
	logger.Info("[INFO] Server stopped")
	os.Exit(0)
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
