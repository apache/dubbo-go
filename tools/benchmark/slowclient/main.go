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

// Command slowclient holds Generate streams open without reading them, the
// way a consumer that stalled does, so a benchmark can watch what the stalled
// streams cost the server and the clients that keep reading.
//
// It speaks gRPC, so it works against the Dubbo-Go (Triple) and the gRPC
// benchmark servers alike. Every stream opens at once and reads its first
// chunk, then stops reading for --hold; the server's Send blocks once the
// stream's flow-control window (--window) is full. After the hold the stream
// reads at most what the window can have buffered: an error there means the
// server reset it, reading past it means it is still open. Then a new stream
// takes its place. The first holds are staggered so the streams cycle at
// different times.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"math"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

import (
	"github.com/dubbogo/gost/log/logger"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

import (
	"dubbo.apache.org/dubbo-go/v3/tools/benchmark/internal/generate"
	"dubbo.apache.org/dubbo-go/v3/tools/benchmark/internal/response"
	benchmark "dubbo.apache.org/dubbo-go/v3/tools/benchmark/proto"
)

// minWindow is the smallest receive window grpc-go accepts; it ignores
// smaller values.
const minWindow = 64 << 10

var (
	addr          = flag.String("addr", "127.0.0.1:20000", "Server address")
	streams       = flag.Int("streams", 10, "Streams held open at a time")
	conns         = flag.Int("conns", 1, "Connections the streams spread over; HTTP/2 servers allow about 250 streams per connection")
	hold          = flag.Duration("hold", 30*time.Second, "How long a stream stays unread before it is drained and replaced")
	window        = flag.Int("window", 64<<10, "HTTP/2 receive window per stream and per connection, in bytes (gRPC enforces at least 64 KiB)")
	chunkSize     = flag.Int("chunk-size", 1024, "Bytes per chunk the stream asks for")
	chunkInterval = flag.Duration("chunk-interval", time.Millisecond, "Time between chunks the stream asks for")
	chunks        = flag.Int("chunks", 1_000_000, "Chunks the stream asks for; enough to outlast --hold")
	duration      = flag.Duration("duration", 0, "Stop after this long (0: until SIGINT or SIGTERM)")
	report        = flag.String("report", "", "Write a JSON summary here on exit")
)

// Report counts how the held streams ended.
type Report struct {
	Addr    string `json:"addr"`
	Streams int    `json:"streams"`
	Conns   int    `json:"conns"`
	Hold    string `json:"hold"`
	Window  int    `json:"window"`
	// Opened counts streams that delivered their first chunk.
	Opened int64 `json:"opened"`
	// ResetByServer counts streams the server ended while they were held,
	// for example after a stream send timeout. HeldToEnd counts streams that
	// were still open when their hold ended. Stalled counts streams that
	// neither delivered nor ended within the drain timeout after their hold.
	ResetByServer int64            `json:"reset_by_server"`
	HeldToEnd     int64            `json:"held_to_end"`
	Stalled       int64            `json:"stalled"`
	OpenFailures  int64            `json:"open_failures"`
	ResetCodes    map[string]int64 `json:"reset_codes,omitempty"`
}

type counters struct {
	opened, reset, heldToEnd, stalled, openFailures atomic.Int64
	mu                                              sync.Mutex
	codes                                           map[string]int64
}

func newCounters() *counters {
	return &counters{codes: map[string]int64{}}
}

func (c *counters) code(name string) {
	c.mu.Lock()
	c.codes[name]++
	c.mu.Unlock()
}

func main() {
	flag.Parse()
	validateFlags()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if *duration > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *duration)
		defer cancel()
	}

	clis, closeAll := dialAll()
	defer closeAll()
	req := &benchmark.GenerateRequest{
		ChunkCount:      int32(*chunks),
		ChunkSize:       int32(*chunkSize),
		ChunkIntervalUs: chunkInterval.Microseconds(),
	}

	logger.Infof("[INFO] Slow client: %d streams over %d connections to %s, each unread for %s, %d B window", *streams, *conns, *addr, *hold, *window)
	c := newCounters()
	d := drain{budget: 2*(*window / *chunkSize) + 2}
	d.timeout = time.Second + time.Duration(d.budget)**chunkInterval
	var wg sync.WaitGroup
	for i := range *streams {
		wg.Go(func() {
			cli := clis[i%len(clis)]
			// Every stream opens now; staggering the first hold spreads the
			// later reopens.
			h := *hold * time.Duration(i+1) / time.Duration(*streams)
			for ctx.Err() == nil {
				holdOne(ctx, cli, req, h, d, c)
				h = *hold
			}
		})
	}
	wg.Wait()
	writeReport(c)
}

func validateFlags() {
	switch {
	case *streams < 1 || *conns < 1 || *hold <= 0:
		logger.Fatalf("streams, conns and hold must be positive")
	case *window < minWindow || *window > math.MaxInt32:
		logger.Fatalf("window must be between %d and %d", minWindow, math.MaxInt32)
	case *chunks < 1 || *chunks > generate.MaxChunks:
		logger.Fatalf("chunks must be between 1 and %d", generate.MaxChunks)
	case *chunkSize < 1 || *chunkSize > response.MaxSize:
		logger.Fatalf("chunk-size must be between 1 and %d", response.MaxSize)
	case *chunkInterval < 0 || *chunkInterval > generate.MaxDelay:
		logger.Fatalf("chunk-interval must be between 0 and %s", generate.MaxDelay)
	}
}

// dialAll opens --conns connections with the slow receive window.
func dialAll() ([]benchmark.BenchmarkServiceClient, func()) {
	clis := make([]benchmark.BenchmarkServiceClient, *conns)
	conns := make([]*grpc.ClientConn, 0, *conns)
	for i := range clis {
		conn, err := grpc.NewClient(*addr,
			grpc.WithTransportCredentials(insecure.NewCredentials()),
			grpc.WithInitialWindowSize(int32(*window)),
			grpc.WithInitialConnWindowSize(int32(*window)),
			grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(response.MessageLimit)),
		)
		if err != nil {
			logger.Fatalf("Failed to create client: %v", err)
		}
		conns = append(conns, conn)
		clis[i] = benchmark.NewBenchmarkServiceClient(conn)
	}
	return clis, func() {
		for _, conn := range conns {
			_ = conn.Close()
		}
	}
}

func writeReport(c *counters) {
	r := Report{
		Addr: *addr, Streams: *streams, Conns: *conns, Hold: hold.String(), Window: *window,
		Opened: c.opened.Load(), ResetByServer: c.reset.Load(), HeldToEnd: c.heldToEnd.Load(), Stalled: c.stalled.Load(),
		OpenFailures: c.openFailures.Load(), ResetCodes: c.codes,
	}
	logger.Infof("[INFO] Slow client done: opened %d, reset by server %d, held to end %d, stalled %d, open failures %d",
		r.Opened, r.ResetByServer, r.HeldToEnd, r.Stalled, r.OpenFailures)
	if *report != "" {
		data, _ := json.MarshalIndent(r, "", "  ")
		if err := os.WriteFile(*report, data, 0o644); err != nil {
			logger.Errorf("Failed to write report: %v", err)
		}
	}
}

// drain bounds the reads after a hold. budget is two windows of chunks plus
// a margin: what the client can have buffered, plus what a server may have
// queued ahead of its final status. Reading past it proves the stream is
// still open, and stopping there keeps the server from sending the chunks
// that fell due during the hold. timeout bounds the reads in time.
type drain struct {
	budget  int
	timeout time.Duration
}

// holdOne opens a stream, reads its first chunk, leaves it unread for hold,
// then drains it to learn whether the server reset it.
func holdOne(ctx context.Context, cli benchmark.BenchmarkServiceClient, req *benchmark.GenerateRequest, hold time.Duration, d drain, c *counters) {
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := cli.Generate(streamCtx, req)
	if err == nil {
		_, err = stream.Recv()
	}
	if err != nil {
		if ctx.Err() == nil {
			c.openFailures.Add(1)
			logger.Warnf("[WARN] Open failed: %v", err)
			sleep(ctx, time.Second)
		}
		return
	}
	c.opened.Add(1)
	if !sleep(ctx, hold) {
		return
	}
	var timedOut atomic.Bool
	timer := time.AfterFunc(d.timeout, func() {
		timedOut.Store(true)
		cancel()
	})
	defer timer.Stop()
	for range d.budget {
		if _, err := stream.Recv(); err != nil {
			switch {
			case ctx.Err() != nil:
				// The run ended during the drain; the stream says nothing.
			case timedOut.Load():
				c.stalled.Add(1)
			case errors.Is(err, io.EOF):
				// The server sent every chunk: it never gave up on the stream.
				c.heldToEnd.Add(1)
			default:
				c.reset.Add(1)
				c.code(status.Code(err).String())
			}
			return
		}
	}
	c.heldToEnd.Add(1)
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
