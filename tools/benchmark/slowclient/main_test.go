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
	"net"
	"testing"
	"time"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

import (
	"dubbo.apache.org/dubbo-go/v3/tools/benchmark/internal/generate"
	"dubbo.apache.org/dubbo-go/v3/tools/benchmark/internal/response"
	benchmark "dubbo.apache.org/dubbo-go/v3/tools/benchmark/proto"
)

// server serves Generate. With giveUp set, its handler returns after giveUp
// whatever Send is doing, and grpc-go resets the stream, the way a server
// with a stream send timeout resets a stalled stream. gaveUp records when.
type server struct {
	benchmark.UnimplementedBenchmarkServiceServer
	giveUp time.Duration
	gaveUp chan time.Time
}

func (s *server) Generate(req *benchmark.GenerateRequest, stream benchmark.BenchmarkService_GenerateServer) error {
	if s.giveUp == 0 {
		return generate.Serve(stream.Context(), req, stream.Send)
	}
	go func() { _ = generate.Serve(stream.Context(), req, stream.Send) }()
	time.Sleep(s.giveUp)
	s.gaveUp <- time.Now()
	return status.Error(codes.DeadlineExceeded, "send timed out")
}

func dial(t *testing.T, srv *server) benchmark.BenchmarkServiceClient {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	s := grpc.NewServer()
	benchmark.RegisterBenchmarkServiceServer(s, srv)
	go func() { _ = s.Serve(lis) }()
	t.Cleanup(s.Stop)
	conn, err := grpc.NewClient(lis.Addr().String(),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithInitialWindowSize(minWindow),
		grpc.WithInitialConnWindowSize(minWindow),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return benchmark.NewBenchmarkServiceClient(conn)
}

var (
	stalledReq = &benchmark.GenerateRequest{ChunkCount: 100_000, ChunkSize: 1024, ChunkIntervalUs: 100}
	testDrain  = drain{budget: 2*(minWindow/1024) + 2, timeout: time.Second}
)

func TestHoldOneCountsAResetDuringTheHold(t *testing.T) {
	// Initialize the shared payload before the send timeout starts. Under
	// -race, building it can outlast the timeout and fail the first Recv.
	response.Bytes(int(stalledReq.GetChunkSize()))
	srv := &server{giveUp: 100 * time.Millisecond, gaveUp: make(chan time.Time, 1)}
	cli := dial(t, srv)
	c := newCounters()
	start := time.Now()
	holdOne(context.Background(), cli, stalledReq, 300*time.Millisecond, testDrain, c)
	assert.Less(t, (<-srv.gaveUp).Sub(start), 300*time.Millisecond, "the server must give up while the stream is held")
	assert.Equal(t, int64(1), c.opened.Load())
	assert.Equal(t, int64(1), c.reset.Load())
	assert.Zero(t, c.heldToEnd.Load()+c.stalled.Load())
	assert.Equal(t, map[string]int64{"DeadlineExceeded": 1}, c.codes)
}

func TestHoldOneCountsAStreamStillOpen(t *testing.T) {
	cli := dial(t, &server{})
	c := newCounters()
	start := time.Now()
	holdOne(context.Background(), cli, stalledReq, 100*time.Millisecond, testDrain, c)
	assert.Equal(t, int64(1), c.opened.Load())
	assert.Equal(t, int64(1), c.heldToEnd.Load())
	assert.Zero(t, c.reset.Load()+c.stalled.Load())
	assert.Less(t, time.Since(start), 600*time.Millisecond, "the drain stops after the budget instead of reading the backlog")
}

func TestHoldOneCountsAStalledStream(t *testing.T) {
	cli := dial(t, &server{})
	c := newCounters()
	// One chunk, then the next is due in an hour: the drain times out.
	req := &benchmark.GenerateRequest{ChunkCount: 2, ChunkIntervalUs: time.Hour.Microseconds()}
	holdOne(context.Background(), cli, req, 10*time.Millisecond, drain{budget: 10, timeout: 100 * time.Millisecond}, c)
	assert.Equal(t, int64(1), c.stalled.Load())
	assert.Zero(t, c.reset.Load()+c.heldToEnd.Load())
}

func TestHoldOneIgnoresTheEndOfTheRun(t *testing.T) {
	cli := dial(t, &server{})
	c := newCounters()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	holdOne(ctx, cli, stalledReq, time.Hour, testDrain, c)
	assert.Equal(t, int64(1), c.opened.Load())
	assert.Zero(t, c.reset.Load()+c.heldToEnd.Load()+c.stalled.Load(), "a hold cut short by the run is left out")
}
