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

package generate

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
	"dubbo.apache.org/dubbo-go/v3/tools/benchmark/internal/response"
	benchmark "dubbo.apache.org/dubbo-go/v3/tools/benchmark/proto"
)

func TestServeFollowsTheSchedule(t *testing.T) {
	req := &benchmark.GenerateRequest{
		FirstChunkDelayUs: 30_000,
		ChunkCount:        5,
		ChunkSize:         16,
		ChunkIntervalUs:   10_000,
	}
	// Keep one-time payload generation out of the scheduling measurement.
	response.Bytes(int(req.GetChunkSize()))
	start := time.Now()
	var sent []time.Duration
	var chunks []*benchmark.GenerateChunk
	err := Serve(context.Background(), req, func(c *benchmark.GenerateChunk) error {
		sent = append(sent, time.Since(start))
		chunks = append(chunks, c)
		return nil
	})
	require.NoError(t, err)
	require.Len(t, chunks, 5)
	for i, c := range chunks {
		assert.Equal(t, int32(i), c.GetIndex())
		assert.Len(t, c.GetData(), 16)
		assert.Positive(t, c.GetSentUnixNano())
		// Never early; late only by timer slack.
		assert.GreaterOrEqual(t, sent[i], Due(req, i))
		assert.Less(t, sent[i], Due(req, i)+100*time.Millisecond)
	}
}

func TestServeKeepsTheScheduleAfterASlowSend(t *testing.T) {
	req := &benchmark.GenerateRequest{ChunkCount: 4, ChunkIntervalUs: 20_000}
	start := time.Now()
	var sent []time.Duration
	err := Serve(context.Background(), req, func(c *benchmark.GenerateChunk) error {
		sent = append(sent, time.Since(start))
		if c.GetIndex() == 0 {
			time.Sleep(100 * time.Millisecond) // past the due times of chunks 1 to 3
		}
		return nil
	})
	require.NoError(t, err)
	require.Len(t, sent, 4)
	// The chunks that fell due during the slow Send go out back to back
	// instead of 20ms apart.
	assert.Less(t, sent[3]-sent[1], 15*time.Millisecond)
}

func TestServeStopsWhenTheContextEnds(t *testing.T) {
	req := &benchmark.GenerateRequest{ChunkCount: 1000, ChunkIntervalUs: 10_000}
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Millisecond)
	defer cancel()
	n := 0
	err := Serve(ctx, req, func(*benchmark.GenerateChunk) error {
		n++
		return nil
	})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Less(t, n, 10)
}

func TestServeReturnsTheSendError(t *testing.T) {
	boom := errors.New("peer gone")
	n := 0
	err := Serve(context.Background(), &benchmark.GenerateRequest{ChunkCount: 5}, func(*benchmark.GenerateChunk) error {
		n++
		if n == 2 {
			return boom
		}
		return nil
	})
	require.ErrorIs(t, err, boom)
	assert.Equal(t, 2, n)
}

func TestValidateRejectsBadRequests(t *testing.T) {
	for name, req := range map[string]*benchmark.GenerateRequest{
		"negative count":    {ChunkCount: -1},
		"too many chunks":   {ChunkCount: MaxChunks + 1},
		"negative size":     {ChunkCount: 1, ChunkSize: -1},
		"oversized chunk":   {ChunkCount: 1, ChunkSize: 1 << 30},
		"negative delay":    {ChunkCount: 1, FirstChunkDelayUs: -1},
		"negative interval": {ChunkCount: 1, ChunkIntervalUs: -1},
		"delay too long":    {ChunkCount: 1, FirstChunkDelayUs: MaxDelay.Microseconds() + 1},
		"interval too long": {ChunkCount: 2, ChunkIntervalUs: MaxDelay.Microseconds() + 1},
		"stream too long":   {ChunkCount: 26, ChunkIntervalUs: MaxDelay.Microseconds()},
	} {
		t.Run(name, func(t *testing.T) {
			require.Error(t, Validate(req))
			assert.Error(t, Serve(context.Background(), req, func(*benchmark.GenerateChunk) error { return nil }))
		})
	}
	assert.NoError(t, Validate(&benchmark.GenerateRequest{}))
}
