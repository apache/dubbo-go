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
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/tools/benchmark/internal/rtstats"
)

func TestSampleServer(t *testing.T) {
	srv := httptest.NewServer(rtstats.Mux())
	defer srv.Close()
	// The test process stands in for the server.
	stop := sampleServer(context.Background(), 20*time.Millisecond, os.Getpid(), srv.URL)
	time.Sleep(100 * time.Millisecond)
	points := stop()
	require.GreaterOrEqual(t, len(points), 2)
	for i, p := range points {
		assert.Positive(t, p.Goroutines)
		assert.Positive(t, p.RSSMB)
		if i > 0 {
			assert.Greater(t, p.T, points[i-1].T)
		}
	}
}

func TestSampleServerSkipsUnreadablePoints(t *testing.T) {
	srv := httptest.NewServer(rtstats.Mux())
	srv.Close() // nothing listens any more
	stop := sampleServer(context.Background(), 10*time.Millisecond, 0, srv.URL)
	time.Sleep(50 * time.Millisecond)
	assert.Empty(t, stop())
}
