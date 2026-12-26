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

package triple_protocol

import (
	"net/http"
	"testing"
	"time"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// AllocsPerRun may not run in parallel tests, so these do not.
func TestIsReservedHeaderIgnoresCase(t *testing.T) {
	for hdr, want := range map[string]bool{
		"content-type":               true,
		"Content-Type":               true,
		"GRPC-STATUS":                true,
		"Grpc-Status-Details-Bin":    true,
		"Te":                         true,
		":path":                      true,
		"":                           false,
		"T":                          false,
		"Grpc-Previous-Rpc-Attempts": false,
		"X-Custom":                   false,
		"Content-Type-X":             false,
	} {
		assert.Equal(t, want, IsReservedHeader(hdr), hdr)
	}
	assert.Zero(t, testing.AllocsPerRun(100, func() { _ = IsReservedHeader("Grpc-Status") }))
	assert.Zero(t, testing.AllocsPerRun(100, func() { _ = IsReservedHeader("X-Custom") }))
}

func TestGRPCEncodeTimeoutAllocatesOnce(t *testing.T) {
	assert.LessOrEqual(t, testing.AllocsPerRun(100, func() { _, _ = grpcEncodeTimeout(3 * time.Second) }), 1.0)
}

func TestAdoptHeaders(t *testing.T) {
	t.Parallel()
	from := http.Header{"A": {"1", "2"}, "B": {"3"}}
	into := http.Header{"B": {"0"}}
	adoptHeaders(into, from)
	assert.Equal(t, http.Header{"A": {"1", "2"}, "B": {"0", "3"}}, into)

	// Appending to an adopted value copies it, leaving from untouched.
	into["A"] = append(into["A"], "x")
	from["A"] = append(from["A"], "y")
	assert.Equal(t, []string{"1", "2", "x"}, into["A"])
	assert.Equal(t, []string{"1", "2", "y"}, from["A"])
}

// TestWriteRequestHeaderValuesAreIndependent checks that the request header
// values written from one array stay independent: appending to one header
// leaves the others as they were.
func TestWriteRequestHeaderValuesAreIndependent(t *testing.T) {
	t.Parallel()
	for name, opts := range map[string][]ClientOption{
		"grpc":   {WithCompressMinBytes(1), WithSendGzip()},
		"triple": {WithTriple()},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client := NewClient(http.DefaultClient, "http://127.0.0.1:1/svc", opts...)
			require.NoError(t, client.err)
			header := make(http.Header)
			client.protocolClient.WriteRequestHeader(StreamTypeUnary, header)
			want := header.Clone()
			require.NotEmpty(t, want)
			for key := range header {
				header[key] = append(header[key], "extra")
				for other, vals := range want {
					if other != key {
						assert.Equal(t, vals, header[other], "%s after appending to %s", other, key)
					}
				}
				header[key] = want[key]
			}
		})
	}
}

func TestWriteRequestHeaderContentType(t *testing.T) {
	t.Parallel()
	grpcHeader := make(http.Header)
	NewClient(http.DefaultClient, "http://127.0.0.1:1/svc").protocolClient.WriteRequestHeader(StreamTypeUnary, grpcHeader)
	assert.Equal(t, "application/grpc+proto", grpcHeader.Get(headerContentType))
	assert.Equal(t, "trailers", grpcHeader.Get("Te"))
	assert.Equal(t, defaultGrpcUserAgent, grpcHeader.Get(headerUserAgent))

	tripleHeader := http.Header{headerUserAgent: {"custom"}}
	NewClient(http.DefaultClient, "http://127.0.0.1:1/svc", WithTriple(), WithCodec(&protoJSONCodec{codecNameJSON})).
		protocolClient.WriteRequestHeader(StreamTypeUnary, tripleHeader)
	assert.Equal(t, "application/json", tripleHeader.Get(headerContentType))
	assert.Equal(t, "custom", tripleHeader.Get(headerUserAgent))
}
