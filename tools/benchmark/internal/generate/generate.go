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

// Package generate serves the Generate stream that mimics LLM inference.
package generate

import (
	"context"
	"fmt"
	"time"
)

import (
	"dubbo.apache.org/dubbo-go/v3/tools/benchmark/internal/response"
	benchmark "dubbo.apache.org/dubbo-go/v3/tools/benchmark/proto"
)

const (
	// MaxChunks bounds chunk_count.
	MaxChunks = 1_000_000
	// MaxDelay bounds first_chunk_delay and chunk_interval each, and
	// MaxStream the time to the last chunk, so a bad request cannot hold a
	// handler for days.
	MaxDelay  = time.Hour
	MaxStream = 24 * time.Hour
)

// Validate reports a request the server refuses.
func Validate(req *benchmark.GenerateRequest) error {
	switch {
	case req.GetChunkCount() < 0 || req.GetChunkCount() > MaxChunks:
		return fmt.Errorf("chunk_count %d out of range [0, %d]", req.GetChunkCount(), MaxChunks)
	case req.GetChunkSize() < 0 || req.GetChunkSize() > response.MaxSize:
		return fmt.Errorf("chunk_size %d out of range [0, %d]", req.GetChunkSize(), response.MaxSize)
	case req.GetFirstChunkDelayUs() < 0 || req.GetChunkIntervalUs() < 0:
		return fmt.Errorf("delays must be zero or positive")
	case req.GetFirstChunkDelayUs() > MaxDelay.Microseconds() || req.GetChunkIntervalUs() > MaxDelay.Microseconds():
		return fmt.Errorf("delays must be at most %s", MaxDelay)
	}
	last := req.GetFirstChunkDelayUs() + int64(max(req.GetChunkCount()-1, 0))*req.GetChunkIntervalUs()
	if last > MaxStream.Microseconds() {
		return fmt.Errorf("the last chunk would be due after %s", MaxStream)
	}
	return nil
}

// Due returns when chunk i is due, relative to the start of the stream: the
// first chunk after the prefill delay, then one every interval.
func Due(req *benchmark.GenerateRequest, i int) time.Duration {
	return time.Duration(req.GetFirstChunkDelayUs())*time.Microsecond +
		time.Duration(i)*time.Duration(req.GetChunkIntervalUs())*time.Microsecond
}

// Serve sends the chunks of req through send on an absolute schedule from
// the moment it is called, so a chunk that Send delays does not push back
// the chunks after it. It returns the first error of send or ctx.
func Serve(ctx context.Context, req *benchmark.GenerateRequest, send func(*benchmark.GenerateChunk) error) error {
	if err := Validate(req); err != nil {
		return err
	}
	start := time.Now()
	data := response.Bytes(int(req.GetChunkSize()))
	var w waiter
	defer w.stop()
	for i := range int(req.GetChunkCount()) {
		if err := w.until(ctx, start.Add(Due(req, i))); err != nil {
			return err
		}
		chunk := &benchmark.GenerateChunk{
			Index:        int32(i),
			SentUnixNano: time.Now().UnixNano(),
			Data:         data,
		}
		if err := send(chunk); err != nil {
			return err
		}
	}
	return nil
}

// waiter sleeps until a due time on one timer, created on first use.
type waiter struct {
	timer *time.Timer
}

// until returns at due, or with ctx's error once ctx ends.
func (w *waiter) until(ctx context.Context, due time.Time) error {
	wait := time.Until(due)
	if wait <= 0 {
		return ctx.Err()
	}
	if w.timer == nil {
		w.timer = time.NewTimer(wait)
	} else {
		w.timer.Reset(wait)
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-w.timer.C:
		return nil
	}
}

func (w *waiter) stop() {
	if w.timer != nil {
		w.timer.Stop()
	}
}
