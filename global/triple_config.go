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

package global

// TODO: Find an ideal way to separate the triple config of server and client.

// TripleConfig represents the config of triple protocol.
type TripleConfig struct {
	WireProtocol string `yaml:"wire-protocol" json:"wire-protocol,omitempty" property:"wire-protocol"`
	//
	// for server
	//
	// ServerCompressMinBytes skips compression of responses whose serialized size
	// is below this value. Responses at or above it are compressed when
	// compression was negotiated. Zero compresses every response; nil uses the
	// default of 512 bytes. A value above the server send limit is capped to that
	// limit plus one so the send limit is checked against the compressed size.
	// Service-level parameters take precedence over this setting.
	ServerCompressMinBytes *int `yaml:"server-compress-min-bytes" json:"server-compress-min-bytes,omitempty"`
	// ServerCompressOnAccept makes the server compress responses with an
	// algorithm the caller accepts (Grpc-Accept-Encoding or Accept-Encoding),
	// also when the request is uncompressed. Unset or false, a response uses
	// the compression of its request, as in grpc-go, grpc-java and Dubbo Java.
	// Turn it on for links where bandwidth costs more than CPU, such as
	// browsers calling the server directly. ServerCompressMinBytes applies
	// either way. Service-level parameters take precedence over this setting.
	ServerCompressOnAccept *bool `yaml:"server-compress-on-accept" json:"server-compress-on-accept,omitempty"`
	// MaxServerSendMsgSize defines the maximum size of messages sent by server.
	// Supported units include 1mb=1000kb=1000000b and 1mib=1024kb=1048576b.
	// For more details, see https://pkg.go.dev/github.com/dustin/go-humanize#pkg-constants.
	MaxServerSendMsgSize string `yaml:"max-server-send-msg-size" json:"max-server-send-msg-size,omitempty"`

	// MaxServerRecvMsgSize defines the maximum size of messages received by server.
	MaxServerRecvMsgSize string `yaml:"max-server-recv-msg-size" json:"max-server-recv-msg-size,omitempty"`

	// Http3 holds the HTTP/3 transport configuration for server and client.
	Http3 *Http3Config `yaml:"http3" json:"http3,omitempty"`

	// Cors configures CORS for Triple protocol handlers on server.
	Cors *CorsConfig `yaml:"cors" json:"cors,omitempty"`

	// OpenAPI configures OpenAPI documentation generation for server.
	OpenAPI *OpenAPIConfig `yaml:"openapi" json:"openapi,omitempty"`

	//
	// for client
	//
	// KeepAliveInterval is how long an HTTP/2 connection may receive nothing
	// before it is pinged. It applies to the server as well, where it ends the
	// handlers of a consumer that went away without closing its connection.
	// Defaults to 10s; 0 or less disables the pings.
	KeepAliveInterval string `yaml:"keep-alive-interval" json:"keep-alive-interval,omitempty" property:"keep-alive-interval"`

	// KeepAliveTimeout is how long to wait for a ping reply before closing the
	// connection, on the client and the server. Defaults to 20s; 0 or less uses
	// the HTTP/2 library's default of 15s.
	KeepAliveTimeout string `yaml:"keep-alive-timeout" json:"keep-alive-timeout,omitempty" property:"keep-alive-timeout"`

	// StreamSendTimeout bounds how long one Send on a stream may wait for the
	// peer to read, on the side whose Send it is: the server for its responses,
	// the client for its requests. When a Send cannot hand its message to the
	// transport in time, it fails with deadline_exceeded and the stream is
	// reset. The time to encode and compress the message counts. Unset, 0 or
	// less, Send waits for as long as the peer applies backpressure, which is
	// the default.
	StreamSendTimeout string `yaml:"stream-send-timeout" json:"stream-send-timeout,omitempty" property:"stream-send-timeout"`
	// RequestCompression compresses the consumer's request messages with this
	// algorithm: "gzip", or "identity" (the default) for none. dubbo-go and
	// grpc-go providers answer a gzipped request with gzipped responses of at
	// least their compression threshold; grpc-java and Dubbo Java providers
	// answer uncompressed unless the service selects compression.
	RequestCompression string `yaml:"request-compression" json:"request-compression,omitempty" property:"request-compression"`

	// UnaryFastPath enables the unary fast path for client, on by default.
	// It applies to unary calls on both the gRPC and the Triple (connect)
	// wire formats; streaming calls always use duplexHTTPCall.
	// A nil value means the field is not explicitly set, and the default
	// (enabled) applies.
	UnaryFastPath *bool `default:"true" yaml:"unary-fast-path" json:"unary-fast-path,omitempty" property:"unary-fast-path"`

	// WriteBuffering enables aggregation of small messages in the streaming
	// client write path, on by default. It applies to every call routed
	// through duplexHTTPCall, on both the gRPC and the Triple (connect) wire
	// formats; the unary fast path does not go through io.Pipe and is
	// unaffected.
	// A nil value means the field is not explicitly set, and the default
	// (enabled) applies.
	WriteBuffering *bool `default:"true" yaml:"write-buffering" json:"write-buffering,omitempty" property:"write-buffering"`
}

// DefaultTripleConfig returns a default TripleConfig instance.
func DefaultTripleConfig() *TripleConfig {
	unaryFastPath := true
	writeBuffering := true
	return &TripleConfig{
		Http3:          DefaultHttp3Config(),
		Cors:           DefaultCorsConfig(),
		OpenAPI:        DefaultOpenAPIConfig(),
		UnaryFastPath:  &unaryFastPath,
		WriteBuffering: &writeBuffering,
	}
}

// Clone a new TripleConfig
func (t *TripleConfig) Clone() *TripleConfig {
	if t == nil {
		return nil
	}

	var newUnaryFastPath *bool
	if t.UnaryFastPath != nil {
		newUnaryFastPath = new(bool)
		*newUnaryFastPath = *t.UnaryFastPath
	}

	var newWriteBuffering *bool
	if t.WriteBuffering != nil {
		newWriteBuffering = new(bool)
		*newWriteBuffering = *t.WriteBuffering
	}
	var newServerCompressMinBytes *int
	if t.ServerCompressMinBytes != nil {
		newServerCompressMinBytes = new(int)
		*newServerCompressMinBytes = *t.ServerCompressMinBytes
	}
	var newServerCompressOnAccept *bool
	if t.ServerCompressOnAccept != nil {
		newServerCompressOnAccept = new(bool)
		*newServerCompressOnAccept = *t.ServerCompressOnAccept
	}

	return &TripleConfig{
		WireProtocol:           t.WireProtocol,
		ServerCompressMinBytes: newServerCompressMinBytes,
		ServerCompressOnAccept: newServerCompressOnAccept,
		MaxServerSendMsgSize:   t.MaxServerSendMsgSize,
		MaxServerRecvMsgSize:   t.MaxServerRecvMsgSize,
		Http3:                  t.Http3.Clone(),
		Cors:                   t.Cors.Clone(),
		OpenAPI:                t.OpenAPI.Clone(),

		KeepAliveInterval:  t.KeepAliveInterval,
		KeepAliveTimeout:   t.KeepAliveTimeout,
		StreamSendTimeout:  t.StreamSendTimeout,
		RequestCompression: t.RequestCompression,
		UnaryFastPath:      newUnaryFastPath,
		WriteBuffering:     newWriteBuffering,
	}
}
