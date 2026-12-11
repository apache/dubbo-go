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

// Package response builds the payload benchmark servers send back.
package response

import (
	"math/rand/v2"
	"sync"
)

import (
	benchmark "dubbo.apache.org/dubbo-go/v3/tools/benchmark/proto"
)

const (
	// MessageLimit is the message size limit of the benchmark servers and
	// clients. Triple takes it as "16MiB": its size strings use SI units,
	// so "16MB" would mean 16,000,000 bytes.
	MessageLimit = 16 << 20
	// MaxSize bounds payloads and the response_size a request may ask for.
	// It stays 64 bytes under MessageLimit, room for the other fields and
	// the length prefixes of a message.
	MaxSize = MessageLimit - 64
)

// filler holds random bytes, like the client's payloads, so compression
// gains nothing on either direction. It is allocated on first use, so echo
// runs keep their memory footprint.
var filler = sync.OnceValue(func() []byte {
	b := make([]byte, MaxSize)
	_, _ = rand.NewChaCha8([32]byte{'d', 'u', 'b', 'b', 'o'}).Read(b)
	return b
})

// Bytes returns n random bytes, at most MaxSize. Callers must not modify them.
func Bytes(n int) []byte {
	if n <= 0 {
		return nil
	}
	return filler()[:min(n, MaxSize)]
}

// Payload returns response_size bytes when the request sets it, and echoes
// the request payload otherwise.
func Payload(req *benchmark.BenchmarkRequest) []byte {
	if n := int(req.GetResponseSize()); n > 0 {
		return Bytes(n)
	}
	return req.GetPayload()
}
