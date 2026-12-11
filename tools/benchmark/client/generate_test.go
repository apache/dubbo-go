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
	"testing"
	"time"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

import (
	benchmark "dubbo.apache.org/dubbo-go/v3/tools/benchmark/proto"
)

// fakeGenerator delivers chunks at fixed offsets from the call, each sent
// lag before it arrives, without a network.
type fakeGenerator struct {
	arrivals []time.Duration
	lag      time.Duration
	err      error
}

func (f fakeGenerator) Generate(ctx context.Context, req *benchmark.GenerateRequest, onChunk func(*benchmark.GenerateChunk, time.Time)) error {
	begin := time.Now()
	for i, at := range f.arrivals {
		arrived := begin.Add(at)
		time.Sleep(time.Until(arrived))
		onChunk(&benchmark.GenerateChunk{Index: int32(i), SentUnixNano: arrived.Add(-f.lag).UnixNano()}, arrived)
	}
	return f.err
}

func TestStreamRecorderMeasuresAStream(t *testing.T) {
	shape := genShape{FirstChunkDelay: 20 * time.Millisecond, Chunks: 3, ChunkInterval: 10 * time.Millisecond}
	rec := &streamRecorder{shape: shape}
	gen := fakeGenerator{arrivals: []time.Duration{22 * time.Millisecond, 32 * time.Millisecond, 52 * time.Millisecond}, lag: time.Millisecond}

	start := time.Now()
	require.NoError(t, rec.call(gen, nil)(context.Background()))
	res := rec.result(start, time.Minute)
	require.NotNil(t, res)

	assert.Equal(t, int64(1), res.Streams)
	assert.Equal(t, int64(3), res.Chunks)
	assert.InDelta(t, 1.0/60, res.StreamsPerSec, 1e-9)
	assert.InDelta(t, 22, res.TTFTMs.P50, 3)
	assert.InDelta(t, 2, res.TTFTOverheadMs.P50, 3)
	// Gaps of 10ms and 20ms: the median is the first, the tail the second.
	assert.InDelta(t, 10, res.ChunkGapMs.P50, 3)
	assert.InDelta(t, 20, res.ChunkGapMs.Max, 3)
	assert.InDelta(t, 1, res.ChunkLagMs.P99, 0.01)
	// 52ms against an ideal of 20 + 2*10 = 40ms.
	// The real end of the stream follows the last sleep, which may run late.
	assert.GreaterOrEqual(t, res.Stretch.P50, 1.29)
	assert.Less(t, res.Stretch.P50, 2.5)
}

func TestStreamRecorderKeepsTheWindow(t *testing.T) {
	rec := &streamRecorder{shape: genShape{Chunks: 1}}
	gen := fakeGenerator{arrivals: []time.Duration{0}}
	call := rec.call(gen, nil)

	require.NoError(t, call(context.Background()))
	windowStart := time.Now()
	require.NoError(t, call(context.Background()))
	require.NoError(t, call(context.Background()))

	res := rec.result(windowStart, time.Minute)
	require.NotNil(t, res)
	assert.Equal(t, int64(2), res.Streams, "the stream that ended before the window is left out")
	assert.Nil(t, rec.result(time.Now().Add(time.Hour), time.Minute), "no stream in the window")
}

func TestStreamRecorderRejectsShortAndFailedStreams(t *testing.T) {
	rec := &streamRecorder{shape: genShape{Chunks: 3}}

	err := rec.call(fakeGenerator{arrivals: []time.Duration{0, 0}}, nil)(context.Background())
	require.ErrorIs(t, err, errShortStream)

	boom := errors.New("reset")
	err = rec.call(fakeGenerator{arrivals: []time.Duration{0}, err: boom}, nil)(context.Background())
	require.ErrorIs(t, err, boom)

	assert.Nil(t, rec.result(time.Time{}, time.Hour), "failed streams are counted by the engine, not here")
}

func TestGenShapeRequest(t *testing.T) {
	s := genShape{FirstChunkDelay: 150 * time.Millisecond, Chunks: 7, ChunkSize: 32, ChunkInterval: 25 * time.Millisecond}
	req := s.request([]byte("hi"))
	assert.Equal(t, int64(150_000), req.GetFirstChunkDelayUs())
	assert.Equal(t, int32(7), req.GetChunkCount())
	assert.Equal(t, int32(32), req.GetChunkSize())
	assert.Equal(t, int64(25_000), req.GetChunkIntervalUs())
	assert.Equal(t, []byte("hi"), req.GetPrompt())
	assert.Equal(t, 300*time.Millisecond, s.ideal())
}

func TestStreamRecorderDephasesOnlyTheFirstCalls(t *testing.T) {
	rec := &streamRecorder{shape: genShape{FirstChunkDelay: time.Hour, Chunks: 1}, dephase: 1}
	call := rec.call(fakeGenerator{arrivals: []time.Duration{0}}, nil)

	// The first call waits a random part of an hour; a canceled context ends
	// the wait.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, call(ctx), context.DeadlineExceeded)

	// Later calls start at once.
	start := time.Now()
	require.NoError(t, call(context.Background()))
	assert.Less(t, time.Since(start), time.Second)
}

func TestStreamVerdict(t *testing.T) {
	b := &bench{streams: &streamRecorder{}}
	v := b.streamVerdict(&Verdict{Bottleneck: "neither", Reason: "look for contention"})
	assert.Contains(t, v.Reason, "waiting on their schedule")
	assert.Equal(t, "server", b.streamVerdict(&Verdict{Bottleneck: "server", Reason: "x"}).Bottleneck)
	assert.Equal(t, "look for contention", (&bench{}).streamVerdict(&Verdict{Bottleneck: "neither", Reason: "look for contention"}).Reason)
}
