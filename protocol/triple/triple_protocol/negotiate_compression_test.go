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
	"testing"
)

func TestNegotiateCompression(t *testing.T) {
	config := newHandlerConfig("/test.Negotiate/Echo", nil)
	pools := newReadOnlyCompressionPools(config.CompressionPools, config.CompressionNames)
	for _, tc := range []struct {
		name             string
		sent, accept     string
		compressAccepted bool
		wantRequest      string
		wantResponse     string
		wantErr          bool
	}{
		{"uncompressed request", "", "gzip", false, compressionIdentity, compressionIdentity, false},
		{"identity request", compressionIdentity, "gzip", false, compressionIdentity, compressionIdentity, false},
		{"gzip request", compressionGzip, "", false, compressionGzip, compressionGzip, false},
		{"gzip request, compress accepted", compressionGzip, "gzip", true, compressionGzip, compressionGzip, false},
		{"compress accepted", "", "gzip", true, compressionIdentity, compressionGzip, false},
		{"compress accepted, first supported", "", "br, gzip", true, compressionIdentity, compressionGzip, false},
		{"compress accepted, none supported", "", "br", true, compressionIdentity, compressionIdentity, false},
		{"compress accepted, nothing accepted", "", "", true, compressionIdentity, compressionIdentity, false},
		{"unknown request compression", "br", "gzip", false, "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request, response, err := negotiateCompression(pools, tc.sent, tc.accept, tc.compressAccepted)
			if tc.wantErr {
				if err == nil || err.Code() != CodeUnimplemented {
					t.Fatalf("want an unimplemented error, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if request != tc.wantRequest || response != tc.wantResponse {
				t.Fatalf("got request %q response %q, want %q %q", request, response, tc.wantRequest, tc.wantResponse)
			}
		})
	}
}
