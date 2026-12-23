/*
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements.  See the NOTICE file distributed with
 * this work for additional information regarding copyright ownership.
 * The ASF licenses this file to You under the Apache License, Version 2.0
 * (the "License"); you may not use this file except in compliance with
 * the License.  You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package triple_protocol_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

import (
	triple "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol"
	pingv1 "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol/internal/gen/proto/connect/ping/v1"
	"dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol/internal/gen/proto/connect/ping/v1/pingv1connect"
)

type sendLimitBenchVariant struct {
	name string
	opts []triple.ClientOption
}

var sendLimitBenchVariants = []sendLimitBenchVariant{
	{
		name: "Triple_FastPath_Proto",
		opts: []triple.ClientOption{triple.WithTriple()},
	},
	{
		name: "Triple_FastPath_JSON",
		opts: []triple.ClientOption{triple.WithTriple(), triple.WithProtoJSON()},
	},
	{
		name: "Triple_FastPath_Gzip",
		opts: []triple.ClientOption{triple.WithTriple(), triple.WithSendGzip()},
	},
	{
		name: "Triple_Duplex_Proto",
		opts: []triple.ClientOption{triple.WithTriple(), triple.WithoutUnaryFastPath()},
	},
	{
		name: "GRPC_FastPath_Proto",
		opts: nil,
	},
	{
		name: "GRPC_Duplex_Proto",
		opts: []triple.ClientOption{triple.WithoutUnaryFastPath()},
	},
}

var sendLimitBenchSizes = []int{
	128,
	1024,
	16 * 1024,
	256 * 1024,
}

func newCountingPingBenchmarkServer(b *testing.B) (*httptest.Server, *http.Client, *atomic.Int64) {
	b.Helper()
	var requests atomic.Int64
	mux := http.NewServeMux()
	mux.Handle(pingv1connect.NewPingServiceHandler(pingServer{}))
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		mux.ServeHTTP(w, r)
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	b.Cleanup(server.Close)

	httpClient := server.Client()
	if tr, ok := httpClient.Transport.(*http.Transport); ok {
		tr.DisableCompression = true
	}
	return server, httpClient, &requests
}

// BenchmarkUnaryRejectedBySendLimit measures unary calls rejected locally by
// WithSendMaxBytes across wire protocols, transport paths, codecs, compression,
// and payload sizes, reporting HTTP requests per op alongside
// latency and allocations.
func BenchmarkUnaryRejectedBySendLimit(b *testing.B) {
	for _, variant := range sendLimitBenchVariants {
		b.Run(variant.name, func(b *testing.B) {
			for _, size := range sendLimitBenchSizes {
				// Vary the text so the compressed payload also exceeds the send limit.
				payload := buildBenchPayload(size)
				b.Run(sizeLabel(size), func(b *testing.B) {
					server, httpClient, requests := newCountingPingBenchmarkServer(b)
					opts := append(append([]triple.ClientOption{}, variant.opts...), triple.WithSendMaxBytes(16))
					client := pingv1connect.NewPingServiceClient(httpClient, server.URL, opts...)
					b.ReportAllocs()
					b.ResetTimer()
					b.RunParallel(func(pb *testing.PB) {
						for pb.Next() {
							req := pingv1.PingRequest{Text: payload}
							res := pingv1.PingResponse{}
							err := client.Ping(
								context.Background(),
								triple.NewRequest(&req),
								triple.NewResponse(&res),
							)
							if triple.CodeOf(err) != triple.CodeResourceExhausted {
								b.Errorf("expected resource_exhausted, got %v", err)
								return
							}
						}
					})
					b.StopTimer()
					server.Close()
					b.ReportMetric(float64(requests.Load())/float64(b.N), "http_requests/op")
				})
			}
		})
	}
}

// BenchmarkUnaryAcceptedNormalPath measures latency and allocations for
// successful calls across wire protocols, transport paths, codecs,
// compression, and payload sizes.
func BenchmarkUnaryAcceptedNormalPath(b *testing.B) {
	for _, variant := range sendLimitBenchVariants {
		b.Run(variant.name, func(b *testing.B) {
			server, httpClient, _ := newCountingPingBenchmarkServer(b)
			client := pingv1connect.NewPingServiceClient(httpClient, server.URL, variant.opts...)

			for _, size := range sendLimitBenchSizes {
				payload := strings.Repeat("a", size)
				b.Run(sizeLabel(size), func(b *testing.B) {
					b.ReportAllocs()
					b.ResetTimer()
					b.RunParallel(func(pb *testing.PB) {
						for pb.Next() {
							req := pingv1.PingRequest{Text: payload}
							res := pingv1.PingResponse{}
							if err := client.Ping(
								context.Background(),
								triple.NewRequest(&req),
								triple.NewResponse(&res),
							); err != nil {
								b.Errorf("ping: %v", err)
								return
							}
						}
					})
				})
			}
		})
	}
}

func buildBenchPayload(size int) string {
	const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_"
	buf := make([]byte, size)
	x := uint32(0x9e3779b9)
	for i := range buf {
		x ^= x << 13
		x ^= x >> 17
		x ^= x << 5
		buf[i] = alphabet[x&63]
	}
	return string(buf)
}
