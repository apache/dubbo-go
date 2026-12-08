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
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

import (
	hessian "github.com/apache/dubbo-go-hessian2"
	"github.com/apache/dubbo-go-hessian2/java_exception"

	"google.golang.org/protobuf/proto"
)

import (
	"dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol/internal/assert"
	"dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol/internal/interoperability"
)

// encodeHessianUnknownException produces valid Hessian2 bytes for a Java
// Throwable subclass that is not registered in dubbo-go-hessian2, so decoding
// yields *hessian.UnknownException just like org.apache.dubbo.rpc.RpcException
// sent by Dubbo Java.
func encodeHessianUnknownException(t *testing.T, className, detailMessage string) []byte {
	t.Helper()

	baseEnc := hessian.NewEncoder()
	assert.Nil(t, baseEnc.Encode(java_exception.NewThrowable(detailMessage)))
	raw := baseEnc.Buffer()

	oldClassEnc := hessian.NewEncoder()
	assert.Nil(t, oldClassEnc.Encode("java.lang.Throwable"))
	oldClass := append([]byte{'C'}, oldClassEnc.Buffer()...)

	newClassEnc := hessian.NewEncoder()
	assert.Nil(t, newClassEnc.Encode(className))
	newClass := append([]byte{'C'}, newClassEnc.Buffer()...)

	assert.True(t, bytes.HasPrefix(raw, oldClass))
	out := append(newClass, raw[len(oldClass):]...)

	decoded, err := hessian.NewDecoder(out).Decode()
	assert.Nil(t, err)
	unknown, ok := decoded.(*hessian.UnknownException)
	assert.True(t, ok, assert.Sprintf("decoded %T, want *hessian.UnknownException", decoded))
	assert.Equal(t, unknown.DetailMessage, detailMessage)
	return out
}

func frameTripleWrapperResponse(t *testing.T, serializeType string, innerPayload []byte) []byte {
	t.Helper()
	wrapperBytes, err := proto.Marshal(&interoperability.TripleResponseWrapper{
		SerializeType: serializeType,
		Data:          innerPayload,
	})
	assert.Nil(t, err)
	framed := make([]byte, 5+len(wrapperBytes))
	binary.BigEndian.PutUint32(framed[1:5], uint32(len(wrapperBytes)))
	copy(framed[5:], wrapperBytes)
	return framed
}

func TestGRPCClientTriExceptionResponse(t *testing.T) {
	t.Parallel()

	rpcExPayload := encodeHessianUnknownException(
		t,
		"org.apache.dubbo.rpc.RpcException",
		"Failed to invoke method greet: execute limit exceeded",
	)
	runtimeExEnc := hessian.NewEncoder()
	assert.Nil(t, runtimeExEnc.Encode(java_exception.NewRuntimeException("boom")))
	runtimeExPayload := runtimeExEnc.Buffer()

	okEnc := hessian.NewEncoder()
	assert.Nil(t, okEnc.Encode("hello world"))
	okPayload := okEnc.Buffer()

	tests := []struct {
		name           string
		headerCode     string
		trailerStatus  string
		serializeType  string
		payload        []byte
		wantCode       Code
		wantClass      string
		wantMessageSub string
	}{
		{
			name:           "tri-exception-code 14 with unregistered RpcException",
			headerCode:     "14",
			trailerStatus:  "0",
			serializeType:  "hessian2",
			payload:        rpcExPayload,
			wantCode:       CodeUnavailable,
			wantClass:      "org.apache.dubbo.rpc.RpcException",
			wantMessageSub: "execute limit exceeded",
		},
		{
			name:           "tri-exception-code 3 (RpcException.BIZ_EXCEPTION) with RuntimeException",
			headerCode:     "3",
			trailerStatus:  "0",
			serializeType:  "hessian4",
			payload:        runtimeExPayload,
			wantCode:       CodeBizError,
			wantClass:      "java.lang.RuntimeException",
			wantMessageSub: "boom",
		},
		{
			name:           "invalid tri-exception-code falls back to CodeUnknown",
			headerCode:     "999",
			trailerStatus:  "0",
			serializeType:  "hessian2",
			payload:        runtimeExPayload,
			wantCode:       CodeUnknown,
			wantClass:      "java.lang.RuntimeException",
			wantMessageSub: "boom",
		},
		{
			name:           "non-numeric tri-exception-code falls back to CodeUnknown",
			headerCode:     "not-a-code",
			trailerStatus:  "0",
			serializeType:  "hessian2",
			payload:        runtimeExPayload,
			wantCode:       CodeUnknown,
			wantClass:      "java.lang.RuntimeException",
			wantMessageSub: "boom",
		},
		{
			name:          "non-zero grpc-status trailer takes precedence over tri-exception-code",
			headerCode:    "14",
			trailerStatus: "13",
			serializeType: "hessian2",
			payload:       rpcExPayload,
			wantCode:      CodeInternal,
		},
	}

	for _, fastPath := range []bool{true, false} {
		mode := "fastpath"
		if !fastPath {
			mode = "duplex"
		}
		for _, tc := range tests {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				framed := frameTripleWrapperResponse(t, tc.serializeType, tc.payload)
				srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/grpc")
					w.Header().Set("Tri-Exception-Code", tc.headerCode)
					w.Header().Set("Trailer", "Grpc-Status")
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write(framed)
					w.Header().Set("Grpc-Status", tc.trailerStatus)
				}))
				srv.EnableHTTP2 = true
				srv.StartTLS()
				defer srv.Close()

				opts := []ClientOption{WithHessian2()}
				if !fastPath {
					opts = append(opts, WithoutUnaryFastPath())
				}
				client := NewClient(srv.Client(), srv.URL+"/org.example.Greeter", opts...)

				reply := "untouched"
				resp := NewResponse(&reply)
				err := client.CallUnary(context.Background(), NewRequest([]any{"alice"}), "greet", resp)
				assert.NotNil(t, err)
				assert.Equal(t, reply, "untouched")
				assert.Equal(t, CodeOf(err), tc.wantCode)
				assert.True(t, IsWireError(err))

				var genErr *hessian.GenericException
				if tc.wantClass == "" {
					assert.False(t, errors.As(err, &genErr), assert.Sprintf("unexpected *hessian.GenericException in error chain: %v", genErr))
				} else {
					assert.True(t, errors.As(err, &genErr), assert.Sprintf("expected *hessian.GenericException in error chain, got %T (%v)", err, err))
					assert.Equal(t, genErr.ExceptionClass, tc.wantClass)
					assert.True(t, strings.Contains(genErr.ExceptionMessage, tc.wantMessageSub),
						assert.Sprintf("message %q does not contain %q", genErr.ExceptionMessage, tc.wantMessageSub))
					assert.True(t, strings.Contains(err.Error(), tc.wantClass),
						assert.Sprintf("err.Error() %q does not contain class %q", err.Error(), tc.wantClass))
					assert.True(t, strings.Contains(err.Error(), tc.wantMessageSub),
						assert.Sprintf("err.Error() %q does not contain message %q", err.Error(), tc.wantMessageSub))
				}
			})
		}

		t.Run(mode+"/normal response without tri-exception-code", func(t *testing.T) {
			t.Parallel()
			framed := frameTripleWrapperResponse(t, "hessian2", okPayload)
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/grpc")
				w.Header().Set("Trailer", "Grpc-Status")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(framed)
				w.Header().Set("Grpc-Status", "0")
			}))
			srv.EnableHTTP2 = true
			srv.StartTLS()
			defer srv.Close()

			opts := []ClientOption{WithHessian2()}
			if !fastPath {
				opts = append(opts, WithoutUnaryFastPath())
			}
			client := NewClient(srv.Client(), srv.URL+"/org.example.Greeter", opts...)

			var reply string
			resp := NewResponse(&reply)
			err := client.CallUnary(context.Background(), NewRequest([]any{"alice"}), "greet", resp)
			assert.Nil(t, err)
			assert.Equal(t, reply, "hello world")
		})

		t.Run(mode+"/tri-exception-code 0 decodes normally", func(t *testing.T) {
			t.Parallel()
			framed := frameTripleWrapperResponse(t, "hessian2", okPayload)
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/grpc")
				w.Header().Set("Tri-Exception-Code", "0")
				w.Header().Set("Trailer", "Grpc-Status")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(framed)
				w.Header().Set("Grpc-Status", "0")
			}))
			srv.EnableHTTP2 = true
			srv.StartTLS()
			defer srv.Close()

			opts := []ClientOption{WithHessian2()}
			if !fastPath {
				opts = append(opts, WithoutUnaryFastPath())
			}
			client := NewClient(srv.Client(), srv.URL+"/org.example.Greeter", opts...)

			var reply string
			resp := NewResponse(&reply)
			err := client.CallUnary(context.Background(), NewRequest([]any{"alice"}), "greet", resp)
			assert.Nil(t, err)
			assert.Equal(t, reply, "hello world")
		})

		t.Run(mode+"/success response into *any keeps UnknownException type", func(t *testing.T) {
			t.Parallel()
			framed := frameTripleWrapperResponse(t, "hessian2", rpcExPayload)
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/grpc")
				w.Header().Set("Trailer", "Grpc-Status")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(framed)
				w.Header().Set("Grpc-Status", "0")
			}))
			srv.EnableHTTP2 = true
			srv.StartTLS()
			defer srv.Close()

			opts := []ClientOption{WithHessian2()}
			if !fastPath {
				opts = append(opts, WithoutUnaryFastPath())
			}
			client := NewClient(srv.Client(), srv.URL+"/org.example.Greeter", opts...)

			var reply any
			resp := NewResponse(&reply)
			err := client.CallUnary(context.Background(), NewRequest([]any{"alice"}), "greet", resp)
			assert.Nil(t, err)
			unknown, ok := reply.(*hessian.UnknownException)
			assert.True(t, ok, assert.Sprintf("expected *hessian.UnknownException, got %T", reply))
			assert.Equal(t, unknown.DetailMessage, "Failed to invoke method greet: execute limit exceeded")
		})
	}
}

func TestReflectResponseTypeMismatchReturnsError(t *testing.T) {
	t.Parallel()

	t.Run("UnknownException into *string via hessian2Codec", func(t *testing.T) {
		t.Parallel()
		raw := encodeHessianUnknownException(t, "org.apache.dubbo.rpc.RpcException", "limit exceeded")
		codec := &hessian2Codec{}
		var reply string
		err := codec.Unmarshal(raw, &reply)
		assert.NotNil(t, err)
		assert.Equal(t, reply, "")
	})

	t.Run("int64 into *string", func(t *testing.T) {
		t.Parallel()
		var reply string
		err := reflectResponse(int64(42), &reply)
		assert.NotNil(t, err)
	})

	t.Run("string into *int", func(t *testing.T) {
		t.Parallel()
		var reply int
		err := reflectResponse("not-an-int", &reply)
		assert.NotNil(t, err)
	})

	t.Run("string into *float64", func(t *testing.T) {
		t.Parallel()
		var reply float64
		err := reflectResponse("not-a-float", &reply)
		assert.NotNil(t, err)
	})

	t.Run("slice into *string", func(t *testing.T) {
		t.Parallel()
		var reply string
		err := reflectResponse([]any{"a", "b"}, &reply)
		assert.NotNil(t, err)
	})

	t.Run("map into *string", func(t *testing.T) {
		t.Parallel()
		var reply string
		err := reflectResponse(map[any]any{"k": "v"}, &reply)
		assert.NotNil(t, err)
	})

	t.Run("nil typed pointer out", func(t *testing.T) {
		t.Parallel()
		var reply *string
		err := reflectResponse("hello", reply)
		assert.NotNil(t, err)
	})

	t.Run("int64 into **int (nil *int)", func(t *testing.T) {
		t.Parallel()
		var reply *int
		err := reflectResponse(int64(42), &reply)
		assert.NotNil(t, err)
		assert.Nil(t, reply)
	})
}

func TestTriExceptionHelpers(t *testing.T) {
	t.Parallel()

	codeCases := []struct {
		raw      string
		wantCode Code
		wantOK   bool
	}{
		{raw: "", wantCode: 0, wantOK: false},
		{raw: "  ", wantCode: 0, wantOK: false},
		{raw: "0", wantCode: 0, wantOK: false},
		{raw: " +0 ", wantCode: 0, wantOK: false},
		{raw: "3", wantCode: CodeBizError, wantOK: true},
		{raw: "+14", wantCode: CodeUnavailable, wantOK: true},
		{raw: "17", wantCode: CodeUnknown, wantOK: true},
		{raw: "-1", wantCode: CodeUnknown, wantOK: true},
		{raw: "bad", wantCode: CodeUnknown, wantOK: true},
	}
	for _, tc := range codeCases {
		h := http.Header{}
		if tc.raw != "" {
			h.Set(triHeaderExceptionCode, tc.raw)
		}
		gotCode, gotOK := triExceptionCode(h)
		assert.Equal(t, gotOK, tc.wantOK)
		assert.Equal(t, gotCode, tc.wantCode)
	}

	var typedNil *hessian.UnknownException
	err := tripleExceptionFromValue(typedNil, "org.example.Boom")
	assert.NotNil(t, err)
	assert.Equal(t, err.Error(), "remote exception")
}
