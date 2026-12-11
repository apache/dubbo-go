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
	"fmt"
	"math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

import (
	"dubbo.apache.org/dubbo-go/v3/tools/benchmark/client/engine"
	benchmark "dubbo.apache.org/dubbo-go/v3/tools/benchmark/proto"
)

// Generator opens Generate streams.
type Generator interface {
	Generate(ctx context.Context, req *benchmark.GenerateRequest, onChunk func(*benchmark.GenerateChunk, time.Time)) error
}

// genShape is the stream every Generate call asks for.
type genShape struct {
	FirstChunkDelay time.Duration
	Chunks          int
	ChunkSize       int
	ChunkInterval   time.Duration
	PromptSize      int
}

func (g genShape) request(prompt []byte) *benchmark.GenerateRequest {
	return &benchmark.GenerateRequest{
		Prompt:            prompt,
		FirstChunkDelayUs: g.FirstChunkDelay.Microseconds(),
		ChunkCount:        int32(g.Chunks),
		ChunkSize:         int32(g.ChunkSize),
		ChunkIntervalUs:   g.ChunkInterval.Microseconds(),
	}
}

// ideal is how long a stream takes when every chunk arrives on schedule.
func (g genShape) ideal() time.Duration {
	return g.FirstChunkDelay + time.Duration(max(g.Chunks-1, 0))*g.ChunkInterval
}

var errShortStream = errors.New("stream ended before its last chunk")

// streamSample is one stream that delivered all its chunks.
type streamSample struct {
	done     time.Time
	ttft     time.Duration
	duration time.Duration
	gaps     []time.Duration
	lags     []time.Duration
}

// streamRecorder collects the streams of a run. Each stream records once, at
// its end, so one lock is enough.
type streamRecorder struct {
	shape genShape
	// dephase is the number of calls, one per closed-loop worker, that first
	// wait a random part of a stream's ideal duration. Workers that start
	// together would otherwise open, finish and reopen their streams in
	// lockstep for the whole run.
	dephase int64
	started atomic.Int64
	mu      sync.Mutex
	samples []streamSample
}

// call returns the engine function that opens one stream and records it.
func (r *streamRecorder) call(g Generator, prompt []byte) engine.BenchmarkFunc {
	req := r.shape.request(prompt)
	return func(ctx context.Context) error {
		if err := r.dephaseWait(ctx); err != nil {
			return err
		}
		begin := time.Now()
		s := streamSample{
			gaps: make([]time.Duration, 0, min(max(r.shape.Chunks-1, 0), 1024)),
			lags: make([]time.Duration, 0, min(r.shape.Chunks, 1024)),
		}
		var last time.Time
		received := 0
		err := g.Generate(ctx, req, func(c *benchmark.GenerateChunk, at time.Time) {
			if received == 0 {
				s.ttft = at.Sub(begin)
			} else {
				s.gaps = append(s.gaps, at.Sub(last))
			}
			s.lags = append(s.lags, at.Sub(time.Unix(0, c.GetSentUnixNano())))
			last = at
			received++
		})
		if err != nil {
			return err
		}
		if received < r.shape.Chunks {
			return fmt.Errorf("%w: %d of %d chunks", errShortStream, received, r.shape.Chunks)
		}
		s.done = time.Now()
		s.duration = s.done.Sub(begin)
		r.mu.Lock()
		r.samples = append(r.samples, s)
		r.mu.Unlock()
		return nil
	}
}

// dephaseWait delays each of the first dephase calls by a random part of a
// stream's ideal duration.
func (r *streamRecorder) dephaseWait(ctx context.Context) error {
	ideal := r.shape.ideal()
	if r.started.Add(1) > r.dephase || ideal <= 0 {
		return nil
	}
	t := time.NewTimer(rand.N(ideal))
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// StreamResult describes the streams that completed inside a window.
type StreamResult struct {
	Streams       int64   `json:"streams"`
	StreamsPerSec float64 `json:"streams_per_sec"`
	Chunks        int64   `json:"chunks"`
	// TTFTMs is the time to the first chunk; TTFTOverheadMs subtracts the
	// configured prefill delay, leaving what the framework and the network
	// added.
	TTFTMs         *Dist `json:"ttft_ms"`
	TTFTOverheadMs *Dist `json:"ttft_overhead_ms"`
	// ChunkGapMs is the time between consecutive chunks of a stream, against
	// the configured interval.
	ChunkGapMs *Dist `json:"chunk_gap_ms,omitempty"`
	// ChunkLagMs is the arrival time of a chunk minus the time the server
	// handed it to Send (same host clock).
	ChunkLagMs *Dist `json:"chunk_lag_ms"`
	// Stretch is the duration of a stream over its ideal duration.
	Stretch *Dist `json:"stretch,omitempty"`
}

// Dist summarizes a distribution.
type Dist struct {
	P50 float64 `json:"p50"`
	P90 float64 `json:"p90"`
	P99 float64 `json:"p99"`
	Max float64 `json:"max"`
}

func distOf(v []time.Duration, unit func(time.Duration) float64) *Dist {
	if len(v) == 0 {
		return nil
	}
	slices.Sort(v)
	return &Dist{
		P50: unit(engine.Percentile(v, 0.50)),
		P90: unit(engine.Percentile(v, 0.90)),
		P99: unit(engine.Percentile(v, 0.99)),
		Max: unit(v[len(v)-1]),
	}
}

// result summarizes the streams that ended inside [start, start+window).
func (r *streamRecorder) result(start time.Time, window time.Duration) *StreamResult {
	end := start.Add(window)
	r.mu.Lock()
	defer r.mu.Unlock()
	var ttft, overhead, gaps, lags, stretch []time.Duration
	res := &StreamResult{}
	ideal := r.shape.ideal()
	for _, s := range r.samples {
		if s.done.Before(start) || !s.done.Before(end) {
			continue
		}
		res.Streams++
		res.Chunks += int64(len(s.lags))
		ttft = append(ttft, s.ttft)
		overhead = append(overhead, s.ttft-r.shape.FirstChunkDelay)
		gaps = append(gaps, s.gaps...)
		lags = append(lags, s.lags...)
		if ideal > 0 {
			// Stored as a ratio in Duration units: 1.0 = time.Second.
			stretch = append(stretch, time.Duration(float64(s.duration)/float64(ideal)*float64(time.Second)))
		}
	}
	if res.Streams == 0 {
		return nil
	}
	if window > 0 {
		res.StreamsPerSec = float64(res.Streams) / window.Seconds()
	}
	res.TTFTMs = distOf(ttft, ms)
	res.TTFTOverheadMs = distOf(overhead, ms)
	res.ChunkGapMs = distOf(gaps, ms)
	res.ChunkLagMs = distOf(lags, ms)
	res.Stretch = distOf(stretch, func(d time.Duration) float64 { return d.Seconds() })
	return res
}

func (s *StreamResult) String() string {
	line := fmt.Sprintf("streams %d (%.1f/s) | ttft p50/p99 %.2f/%.2fms (overhead %.2f/%.2fms) | lag p99 %.2fms",
		s.Streams, s.StreamsPerSec, s.TTFTMs.P50, s.TTFTMs.P99, s.TTFTOverheadMs.P50, s.TTFTOverheadMs.P99, s.ChunkLagMs.P99)
	if s.ChunkGapMs != nil {
		line += fmt.Sprintf(" | gap p50/p99 %.2f/%.2fms", s.ChunkGapMs.P50, s.ChunkGapMs.P99)
	}
	if s.Stretch != nil {
		line += fmt.Sprintf(" | stretch p99 %.3f", s.Stretch.P99)
	}
	return line
}
