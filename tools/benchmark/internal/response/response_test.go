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

package response

import (
	"math"
	"testing"
)

import (
	"github.com/stretchr/testify/assert"

	"google.golang.org/protobuf/proto"
)

import (
	benchmark "dubbo.apache.org/dubbo-go/v3/tools/benchmark/proto"
)

func TestMaxSizeFitsTheMessageLimit(t *testing.T) {
	payload := make([]byte, MaxSize)
	req := &benchmark.BenchmarkRequest{Payload: payload, ResponseSize: math.MaxInt32}
	assert.LessOrEqual(t, proto.Size(req), MessageLimit)
	assert.LessOrEqual(t, proto.Size(&benchmark.BenchmarkResponse{Payload: payload}), MessageLimit)
}

func TestPayload(t *testing.T) {
	assert.Len(t, Payload(&benchmark.BenchmarkRequest{ResponseSize: 100}), 100)
	assert.Len(t, Payload(&benchmark.BenchmarkRequest{ResponseSize: math.MaxInt32}), MaxSize)
	echo := []byte("echo")
	assert.Equal(t, echo, Payload(&benchmark.BenchmarkRequest{Payload: echo}))
}
