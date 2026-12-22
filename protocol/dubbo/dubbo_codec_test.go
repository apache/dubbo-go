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

package dubbo

import (
	"bytes"
	"testing"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/protocol/dubbo/impl"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
	"dubbo.apache.org/dubbo-go/v3/remoting"
)

// TestIsRequest tests isRequest with various bit patterns
func TestIsRequest(t *testing.T) {
	codec := &DubboCodec{}

	tests := []struct {
		desc     string
		data     []byte
		expected bool
	}{
		{
			desc:     "request with 0x80 at position 2",
			data:     []byte{0x00, 0x00, 0x80, 0x00, 0x00, 0x00, 0x00, 0x00},
			expected: true,
		},
		{
			desc:     "request with 0xFF at position 2",
			data:     []byte{0x00, 0x00, 0xFF, 0x00, 0x00, 0x00, 0x00, 0x00},
			expected: true,
		},
		{
			desc:     "response with 0x00 at position 2",
			data:     []byte{0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00},
			expected: false,
		},
		{
			desc:     "response with 0x7F at position 2",
			data:     []byte{0x00, 0x00, 0x7F, 0x00, 0x00, 0x00, 0x00, 0x00},
			expected: false,
		},
	}

	for _, test := range tests {
		t.Run(test.desc, func(t *testing.T) {
			result := codec.isRequest(test.data)
			assert.Equal(t, test.expected, result)
		})
	}
}

// TestDecodeWithInsufficientData tests decode with insufficient header data
func TestDecodeWithInsufficientData(t *testing.T) {
	codec := &DubboCodec{}

	// Data shorter than header length
	data := []byte{0x01, 0x02}

	decodeResult, length, err := codec.Decode(data)
	assert.Nil(t, decodeResult)
	assert.Equal(t, 0, length)
	require.NoError(t, err)
}

// TestDecodeWithEmptyData tests decode with empty data
func TestDecodeWithEmptyData(t *testing.T) {
	codec := &DubboCodec{}

	data := []byte{}

	decodeResult, length, err := codec.Decode(data)
	assert.Nil(t, decodeResult)
	assert.Equal(t, 0, length)
	require.NoError(t, err)
}

func BenchmarkDubboCodecDecode(b *testing.B) {
	codec := &DubboCodec{}
	// A response without a pending call isolates framing from deserialization.
	response, err := codec.EncodeResponse(&remoting.Response{
		ID:       remoting.SequenceID(),
		SerialID: constant.SHessian2,
		Status:   impl.Response_OK,
		Result:   result.RPCResult{Rest: make([]byte, 512<<10)},
	})
	require.NoError(b, err)
	frame := response.Bytes()
	b.Run("Complete", func(b *testing.B) {
		benchmarkDubboDecodeStep(b, codec, len(frame), frame)
	})
	b.Run("Fragmented4KiB", func(b *testing.B) {
		benchmarkDubboDecodeStep(b, codec, 4<<10, frame)
	})

	heartbeat, err := codec.EncodeRequest(&remoting.Request{ID: 1, Event: true})
	require.NoError(b, err)
	b.Run("Coalesced240", func(b *testing.B) {
		benchmarkDubboDecodeCoalesced(b, codec, bytes.Repeat(heartbeat.Bytes(), 240), heartbeat.Len())
	})
}

func benchmarkDubboDecodeStep(b *testing.B, codec *DubboCodec, step int, frame []byte) {
	var partials [][]byte
	for end := step; end < len(frame); end += step {
		partials = append(partials, frame[:end])
	}
	b.ReportAllocs()
	b.SetBytes(int64(len(frame)))
	var (
		decoded *remoting.DecodeResult
		n       int
		err     error
	)
	for b.Loop() {
		for _, partial := range partials {
			decoded, n, err = codec.Decode(partial)
			if err != nil || decoded != nil || n != len(frame) {
				b.Fatalf("partial frame: length=%d, err=%v", n, err)
			}
		}
		decoded, n, err = codec.Decode(frame)
		if err != nil || decoded == nil || n != len(frame) {
			b.Fatalf("complete frame: length=%d, err=%v", n, err)
		}
	}
}

func benchmarkDubboDecodeCoalesced(b *testing.B, codec *DubboCodec, batch []byte, frameLen int) {
	b.ReportAllocs()
	b.SetBytes(int64(len(batch)))
	for b.Loop() {
		for data := batch; len(data) > 0; {
			decoded, n, err := codec.Decode(data)
			if err != nil || decoded == nil || n != frameLen {
				b.Fatalf("coalesced frame: length=%d, err=%v", n, err)
			}
			data = data[n:]
		}
	}
}

// TestCodecType tests that DubboCodec is properly instantiated
func TestCodecType(t *testing.T) {
	codec := &DubboCodec{}

	// Verify codec implements the expected interface by checking it has the methods
	assert.NotNil(t, codec.EncodeRequest)
	assert.NotNil(t, codec.EncodeResponse)
	assert.NotNil(t, codec.Decode)
	assert.NotNil(t, codec.encodeHeartbeatRequest)
}

func TestEncodeResponseAcceptsRPCResultPointer(t *testing.T) {
	response := remoting.NewResponse(1, "2.0.2")
	response.SerialID = constant.SHessian2
	response.Result = &result.RPCResult{}

	require.NotPanics(t, func() {
		_, err := (&DubboCodec{}).EncodeResponse(response)
		require.NoError(t, err)
	})
}

func TestEncodeResponseRejectsUnexpectedResultType(t *testing.T) {
	response := remoting.NewResponse(1, "2.0.2")
	response.SerialID = constant.SHessian2
	response.Result = "not-an-rpc-result"

	require.NotPanics(t, func() {
		_, err := (&DubboCodec{}).EncodeResponse(response)
		require.Error(t, err)
	})
}

// TestIsRequestEdgeCases tests isRequest with edge case bit patterns
func TestIsRequestEdgeCases(t *testing.T) {
	codec := &DubboCodec{}

	tests := []struct {
		desc     string
		data     []byte
		expected bool
	}{
		{
			desc:     "bit 0 only",
			data:     []byte{0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00},
			expected: false,
		},
		{
			desc:     "bit 1 only",
			data:     []byte{0x00, 0x00, 0x02, 0x00, 0x00, 0x00, 0x00, 0x00},
			expected: false,
		},
		{
			desc:     "bit 2 only",
			data:     []byte{0x00, 0x00, 0x04, 0x00, 0x00, 0x00, 0x00, 0x00},
			expected: false,
		},
		{
			desc:     "multiple bits set including bit 7",
			data:     []byte{0xFF, 0xFF, 0x80, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF},
			expected: true,
		},
		{
			desc:     "all bits set except bit 7 (no request bit)",
			data:     []byte{0xFF, 0xFF, 0x7F, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF},
			expected: false,
		},
	}

	for _, test := range tests {
		t.Run(test.desc, func(t *testing.T) {
			result := codec.isRequest(test.data)
			assert.Equal(t, test.expected, result)
		})
	}
}

// TestCodecMultipleInstances tests that multiple codec instances work independently
func TestCodecMultipleInstances(t *testing.T) {
	codec1 := &DubboCodec{}
	codec2 := &DubboCodec{}

	// Both should produce the same results independently
	testData := []byte{0x00, 0x00, 0x80, 0x00, 0x00, 0x00, 0x00, 0x00}

	result1 := codec1.isRequest(testData)
	result2 := codec2.isRequest(testData)

	assert.Equal(t, result1, result2)
	assert.True(t, result1)
}

// TestDecodeDataLength tests various data lengths
func TestDecodeDataLength(t *testing.T) {
	codec := &DubboCodec{}

	tests := []struct {
		desc            string
		dataLen         int
		shouldReturnNil bool
	}{
		{
			desc:            "1 byte",
			dataLen:         1,
			shouldReturnNil: true,
		},
		{
			desc:            "5 bytes",
			dataLen:         5,
			shouldReturnNil: true,
		},
		{
			desc:            "15 bytes",
			dataLen:         15,
			shouldReturnNil: true,
		},
	}

	for _, test := range tests {
		t.Run(test.desc, func(t *testing.T) {
			data := make([]byte, test.dataLen)
			decodeResult, _, err := codec.Decode(data)

			if test.shouldReturnNil {
				assert.Nil(t, decodeResult)
			}
			require.NoError(t, err)
		})
	}
}

// TestIsRequestConsistency tests that isRequest gives consistent results
func TestIsRequestConsistency(t *testing.T) {
	codec := &DubboCodec{}
	data := []byte{0x00, 0x00, 0x80, 0x00, 0x00, 0x00, 0x00, 0x00}

	// Call multiple times, should get same result
	result1 := codec.isRequest(data)
	result2 := codec.isRequest(data)
	result3 := codec.isRequest(data)

	assert.Equal(t, result1, result2)
	assert.Equal(t, result2, result3)
	assert.True(t, result1)
}

// TestRequestBitMask tests the request bit mask logic
func TestRequestBitMask(t *testing.T) {
	codec := &DubboCodec{}

	// Test boundary values for byte at position 2 with bit 7 (0x80) set
	tests := []struct {
		desc      string
		byteValue byte
		expected  bool
	}{
		{
			desc:      "0x00 - no bits set",
			byteValue: 0x00,
			expected:  false,
		},
		{
			desc:      "0x01 - only bit 0 set",
			byteValue: 0x01,
			expected:  false,
		},
		{
			desc:      "0x7F - bits 0-6 set",
			byteValue: 0x7F,
			expected:  false,
		},
		{
			desc:      "0x80 - only bit 7 set",
			byteValue: 0x80,
			expected:  true,
		},
		{
			desc:      "0x81 - bits 0 and 7 set",
			byteValue: 0x81,
			expected:  true,
		},
		{
			desc:      "0xFF - all bits set",
			byteValue: 0xFF,
			expected:  true,
		},
	}

	for _, test := range tests {
		t.Run(test.desc, func(t *testing.T) {
			data := []byte{0x00, 0x00, test.byteValue, 0x00, 0x00, 0x00, 0x00, 0x00}
			result := codec.isRequest(data)
			assert.Equal(t, test.expected, result)
		})
	}
}
