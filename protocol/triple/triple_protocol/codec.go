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
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync/atomic"
	"time"
)

import (
	hessian "github.com/apache/dubbo-go-hessian2"

	msgpack "github.com/ugorji/go/codec"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/encoding/protowire"

	"google.golang.org/protobuf/proto"

	"google.golang.org/protobuf/runtime/protoiface"
)

import (
	"dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol/internal/interoperability"
	"dubbo.apache.org/dubbo-go/v3/serialization"
)

const (
	codecNameProto           = "proto"
	codecNameJSON            = "json"
	codecNameHessian2        = "hessian2"
	codecNameMsgPack         = "msgpack"
	codecNameJSONCharsetUTF8 = codecNameJSON + "; charset=utf-8"
)

// Codec marshals structs (typically generated from a schema) to and from bytes.
type Codec = serialization.Codec

// stableCodec is an extension to Codec for serializing with stable output.
type stableCodec interface {
	Codec

	// MarshalStable marshals the given message with stable field ordering.
	//
	// MarshalStable should return the same output for a given input. Although
	// it is not guaranteed to be canonicalized, the marshaling routine for
	// MarshalStable will opt for the most normalized output available for a
	// given serialization.
	//
	// For practical reasons, it is possible for MarshalStable to return two
	// different results for two inputs considered to be "equal" in their own
	// domain, and it may change in the future with codec updates, but for
	// any given concrete value and any given version, it should return the
	// same output.
	MarshalStable(any) ([]byte, error)

	// IsBinary returns true if the marshaled data is binary for this codec.
	//
	// If this function returns false, the data returned from Marshal and
	// MarshalStable are considered valid text and may be used in contexts
	// where text is expected.
	IsBinary() bool
}

// marshalAppender is an extension to Codec for serializing into a caller-provided
// buffer. Codecs that implement it can serialize with zero allocation when the
// buffer's capacity is sufficient (protobuf fast path); otherwise the appender
// itself grows the buffer. MarshalAppend must produce output byte-identical to
// Marshal for the same message — the extension only changes where the bytes are
// written. Codecs that do not implement it are unaffected.
type marshalAppender = serialization.MarshalAppender

// protoBinaryCodec handles standard protobuf binary serialization for IDL
// calls. Non-IDL (Java Dubbo Triple generic call) wrapper handling on the
// server side is handled by tripleServerCodecSession, which delegates to
// this codec for the IDL path.
type protoBinaryCodec struct{}

var _ Codec = (*protoBinaryCodec)(nil)

func (c *protoBinaryCodec) Name() string { return codecNameProto }

func (c *protoBinaryCodec) Marshal(message any) ([]byte, error) {
	protoMessage, ok := message.(proto.Message)
	if !ok {
		return nil, errNotProto(message)
	}
	return proto.Marshal(protoMessage)
}

func (c *protoBinaryCodec) MarshalAppend(dst []byte, message any) ([]byte, error) {
	protoMessage, ok := message.(proto.Message)
	if !ok {
		return nil, errNotProto(message)
	}
	return proto.MarshalOptions{}.MarshalAppend(dst, protoMessage)
}

func (c *protoBinaryCodec) Unmarshal(data []byte, message any) error {
	protoMessage, ok := message.(proto.Message)
	if !ok {
		return errNotProto(message)
	}
	return proto.Unmarshal(data, protoMessage)
}

func (c *protoBinaryCodec) MarshalStable(message any) ([]byte, error) {
	protoMessage, ok := message.(proto.Message)
	if !ok {
		return nil, errNotProto(message)
	}
	// protobuf does not offer a canonical output today, so this format is not
	// guaranteed to match deterministic output from other protobuf libraries.
	// In addition, unknown fields may cause inconsistent output for otherwise
	// equal messages.
	// https://github.com/golang/protobuf/issues/1121
	options := proto.MarshalOptions{Deterministic: true}
	return options.Marshal(protoMessage)
}

func (c *protoBinaryCodec) IsBinary() bool {
	return true
}

type protoJSONCodec struct {
	name string
}

var _ Codec = (*protoJSONCodec)(nil)

func (c *protoJSONCodec) Name() string { return c.name }

func (c *protoJSONCodec) Marshal(message any) ([]byte, error) {
	protoMessage, ok := message.(proto.Message)
	if !ok {
		return nil, errNotProto(message)
	}
	var options = protojson.MarshalOptions{
		UseProtoNames: true,
	}
	return options.Marshal(protoMessage)
}

func (c *protoJSONCodec) Unmarshal(binary []byte, message any) error {
	protoMessage, ok := message.(proto.Message)
	if !ok {
		return errNotProto(message)
	}
	if len(binary) == 0 {
		return errors.New("zero-length payload is not a valid JSON object")
	}
	var options protojson.UnmarshalOptions
	return options.Unmarshal(binary, protoMessage)
}

func (c *protoJSONCodec) MarshalStable(message any) ([]byte, error) {
	// protojson does not offer a "deterministic" field ordering, but fields
	// are still ordered consistently by their index. However, protojson can
	// output inconsistent whitespace for some reason, therefore it is
	// suggested to use a formatter to ensure consistent formatting.
	// https://github.com/golang/protobuf/issues/1373
	messageJSON, err := c.Marshal(message)
	if err != nil {
		return nil, err
	}
	compactedJSON := bytes.NewBuffer(messageJSON[:0])
	if err = json.Compact(compactedJSON, messageJSON); err != nil {
		return nil, err
	}
	return compactedJSON.Bytes(), nil
}

func (c *protoJSONCodec) IsBinary() bool {
	return false
}

// WrapperCodec is an interface for codecs that use a protobuf wrapper format
// (TripleRequestWrapper/TripleResponseWrapper) on the wire. This is required for
// interoperability with Java Dubbo Triple protocol in non-IDL mode.
//
// Codecs implementing this interface:
// - Use protobuf as the wire format (Content-Type: application/proto)
// - Wrap data in TripleRequestWrapper (for requests) or TripleResponseWrapper (for responses)
// - Use an inner codec (e.g., hessian2) for the actual data serialization
type WrapperCodec interface {
	Codec
	// WireCodecName returns "proto" because the wire format is protobuf.
	WireCodecName() string
}

// getWireCodecName returns the codec name to use for Content-Type on the wire.
// If the codec implements WrapperCodec, its WireCodecName() is used.
// Otherwise, the codec's Name() is used.
func getWireCodecName(codec Codec) string {
	if wrapper, ok := codec.(WrapperCodec); ok {
		return wrapper.WireCodecName()
	}
	return codec.Name()
}

// protoWrapperCodec wraps an inner codec (e.g., hessian2) in protobuf wrapper format.
// This is used for interoperability with Java Dubbo Triple protocol in non-IDL mode.
//
// Wire format:
//   - Requests use TripleRequestWrapper (multiple args, argTypes)
//   - Responses use TripleResponseWrapper (single data field)
//
// The Content-Type is "application/proto" because the outer format is protobuf.
// The inner serialization type (e.g., "hessian2") is stored in the wrapper's serializeType field.
type protoWrapperCodec struct {
	innerCodec    Codec
	runtimeCodecs map[string]Codec
}

var _ WrapperCodec = (*protoWrapperCodec)(nil)

// Name returns the inner codec name (e.g., "hessian2") for codec registration and lookup.
func (c *protoWrapperCodec) Name() string {
	return c.innerCodec.Name()
}

// WireCodecName returns "proto" because the wire format is protobuf.
// This ensures the correct Content-Type (application/proto) is used.
func (c *protoWrapperCodec) WireCodecName() string {
	return codecNameProto
}

// Marshal wraps the message in TripleRequestWrapper format for requests.
func (c *protoWrapperCodec) Marshal(message any) ([]byte, error) {
	wrapperReq, err := c.requestWrapper(message)
	if err != nil {
		return nil, err
	}
	return proto.Marshal(wrapperReq)
}

// MarshalAppend appends the TripleRequestWrapper encoding of message to dst.
// The inner payloads still come from innerCodec.Marshal, so the output is
// byte-identical to Marshal; only the outer wrapper encoding moves into the
// caller-provided buffer. This is what brings the client-side non-IDL
// (Java interop / generic call) request path onto the marshalAppender fast
// path.
func (c *protoWrapperCodec) MarshalAppend(dst []byte, message any) ([]byte, error) {
	wrapperReq, err := c.requestWrapper(message)
	if err != nil {
		return nil, err
	}
	return proto.MarshalOptions{}.MarshalAppend(dst, wrapperReq)
}

// requestWrapper builds the TripleRequestWrapper for message, marshaling each
// argument with the inner codec. It is the shared tail of Marshal and
// MarshalAppend, so the two paths can never drift.
func (c *protoWrapperCodec) requestWrapper(message any) (*interoperability.TripleRequestWrapper, error) {
	reqs, ok := message.([]any)
	if !ok {
		reqs = []any{message}
	}

	var declared []string
	if args, ok := message.(SerializationArguments); ok {
		reqs, declared = args.Values, args.TypeNames
	}
	if len(declared) > 0 && len(declared) != len(reqs) {
		return nil, fmt.Errorf("wrapper codec: declared type count %d differs from argument count %d", len(declared), len(reqs))
	}
	reqsLen := len(reqs)
	reqsBytes := make([][]byte, reqsLen)
	reqsTypes := make([]string, reqsLen)
	for i, req := range reqs {
		reqBytes, err := c.innerCodec.Marshal(req)
		if err != nil {
			return nil, err
		}
		reqsBytes[i] = reqBytes
		if len(declared) > 0 {
			reqsTypes[i] = declared[i]
		} else if resolver, ok := c.innerCodec.(serialization.ArgumentTypeResolver); ok {
			reqsTypes[i], err = resolver.ArgumentType(req)
			if err != nil {
				return nil, fmt.Errorf("argument type %d: %w", i, err)
			}
		} else {
			reqsTypes[i] = getArgType(req)
			if c.runtimeCodecs != nil && c.innerCodec.Name() != "hessian2" && c.innerCodec.Name() != "msgpack" && reqsTypes[i] == "java.lang.Object" {
				return nil, fmt.Errorf("wrapper codec: argument %d (%T) needs a declared type or ArgumentTypeResolver", i, req)
			}
		}
		if reqsTypes[i] == "" {
			return nil, fmt.Errorf("wrapper codec: empty argument type at %d", i)
		}
	}

	return &interoperability.TripleRequestWrapper{
		SerializeType: c.innerCodec.Name(),
		Args:          reqsBytes,
		ArgTypes:      reqsTypes,
	}, nil
}

// Unmarshal handles both TripleResponseWrapper (for responses) and TripleRequestWrapper (for requests).
// It determines the format by checking if message is a slice (request) or not (response).
func (c *protoWrapperCodec) Unmarshal(binary []byte, message any) error {
	// Check if message is a slice - if so, it's a request with multiple args
	if params, isSlice := message.([]any); isSlice {
		// Request format: TripleRequestWrapper with multiple args
		var wrapperReq interoperability.TripleRequestWrapper
		if err := proto.Unmarshal(binary, &wrapperReq); err != nil {
			return err
		}
		if len(wrapperReq.Args) != len(params) {
			return fmt.Errorf("wrapper codec: expected %d params, got %d args", len(params), len(wrapperReq.Args))
		}

		inner, err := resolveRuntimeInner(c.runtimeCodecs, wrapperReq.SerializeType)
		if err != nil {
			return fmt.Errorf("wrapper codec: %w", err)
		}
		for i, arg := range wrapperReq.Args {
			if err := inner.Unmarshal(arg, params[i]); err != nil {
				return err
			}
		}
		return nil
	}

	// A single-value legacy request wrapper and a response wrapper carry the
	// same payload in field 2. Field 3 is also shared (argTypes/type), so it
	// cannot identify either layout. Decode both as responses, but reject
	// repeated payloads before protobuf's singular-field decoding drops values.
	if c.runtimeCodecs != nil {
		values := 0
		for rest := binary; len(rest) > 0; {
			number, kind, tagSize := protowire.ConsumeTag(rest)
			if tagSize < 0 {
				return fmt.Errorf("wrapper codec: invalid response wrapper")
			}
			rest = rest[tagSize:]
			valueSize := protowire.ConsumeFieldValue(number, kind, rest)
			if valueSize < 0 {
				return fmt.Errorf("wrapper codec: invalid response wrapper")
			}
			if number == 2 && kind == protowire.BytesType {
				values++
				if values > 1 {
					return fmt.Errorf("wrapper codec: response contains multiple values")
				}
			}
			rest = rest[valueSize:]
		}
	}
	// Response format: TripleResponseWrapper with single data field
	var wrapperResp interoperability.TripleResponseWrapper
	if err := proto.Unmarshal(binary, &wrapperResp); err == nil {
		inner, err := resolveRuntimeInner(c.runtimeCodecs, wrapperResp.SerializeType)
		if err != nil {
			return fmt.Errorf("wrapper codec: %w", err)
		}
		// Non-empty Data: decode the single return value.
		if len(wrapperResp.Data) > 0 {
			return inner.Unmarshal(wrapperResp.Data, message)
		}
		// Empty Data with a validated SerializeType is a null/void response.
		return nil
	}

	if c.runtimeCodecs != nil {
		return fmt.Errorf("wrapper codec: invalid response wrapper")
	}
	// Fallback: try as single-arg request (not a response wrapper)
	var wrapperReq interoperability.TripleRequestWrapper
	if err := proto.Unmarshal(binary, &wrapperReq); err != nil {
		return fmt.Errorf("wrapper codec: failed to unmarshal as request or response wrapper")
	}
	if len(wrapperReq.Args) != 1 {
		return fmt.Errorf("wrapper codec: expected 1 arg for single param, got %d", len(wrapperReq.Args))
	}
	inner, err := resolveRuntimeInner(c.runtimeCodecs, wrapperReq.SerializeType)
	if err != nil {
		return fmt.Errorf("wrapper codec: %w", err)
	}
	return inner.Unmarshal(wrapperReq.Args[0], message)
}

func newProtoWrapperCodec(innerCodec Codec) *protoWrapperCodec {
	return &protoWrapperCodec{innerCodec: innerCodec}
}

// todo(DMwangnima): add unit tests
type hessian2Codec struct{}

func (h *hessian2Codec) Name() string {
	return codecNameHessian2
}

func (c *hessian2Codec) Marshal(message any) ([]byte, error) {
	encoder := hessian.NewEncoder()
	if err := encoder.Encode(message); err != nil {
		return nil, err
	}

	return encoder.Buffer(), nil
}

// remoteException is a private unmarshal target used on the tri-exception path
// so hessian2Codec can also recover the wire Java class name when an
// unregistered Java Throwable decodes into *hessian.UnknownException without
// altering the normal decode path.
type remoteException struct {
	value any
	class string
}

func (c *hessian2Codec) Unmarshal(binary []byte, message any) error {
	decoder := hessian.NewDecoder(binary)
	val, err := decoder.Decode()
	if err != nil {
		return err
	}
	if target, ok := message.(*remoteException); ok {
		if target == nil {
			return fmt.Errorf("@out is nil pointer")
		}
		target.value = val
		if u, ok := val.(*hessian.UnknownException); ok && u != nil && u.JavaClassName() == "" {
			target.class = hessianObjectClassName(binary)
		}
		return nil
	}
	return reflectResponse(val, message)
}

func hessianObjectClassName(data []byte) string {
	if len(data) < 2 || data[0] != 'C' {
		return ""
	}
	v, err := hessian.NewDecoder(data[1:]).Decode()
	if err != nil {
		return ""
	}
	s, _ := v.(string)
	return s
}

type msgpackCodec struct{}

// The handle caches type information and is safe to share once configured.
var msgpackHandle = new(msgpack.MsgpackHandle)

func (c *msgpackCodec) Name() string {
	return codecNameMsgPack
}

func (c *msgpackCodec) Marshal(message any) ([]byte, error) {
	var out []byte
	encoder := msgpack.NewEncoderBytes(&out, msgpackHandle)
	return out, encoder.Encode(message)
}

func (c *msgpackCodec) Unmarshal(binary []byte, message any) error {
	decoder := msgpack.NewDecoderBytes(binary, msgpackHandle)
	return decoder.Decode(message)
}

// readOnlyCodecs is a read-only interface to a map of named codecs.
type readOnlyCodecs interface {
	// Get gets the Codec with the given name.
	Get(string) Codec
	// Protobuf gets the user-supplied protobuf codec, falling back to the default
	// implementation if necessary.
	//
	// This is helpful in the gRPC protocol, where the wire protocol requires
	// marshaling protobuf structs to binary even if the RPC procedures were
	// generated from a different IDL.
	Protobuf() Codec
	// Names returns a copy of the registered codec names. The returned slice is
	// safe for the caller to mutate.
	Names() []string
}

func newReadOnlyCodecs(nameToCodec map[string]Codec) readOnlyCodecs {
	return &codecMap{
		nameToCodec: nameToCodec,
	}
}

type codecMap struct {
	nameToCodec map[string]Codec
}

func (m *codecMap) Get(name string) Codec {
	return m.nameToCodec[name]
}

func (m *codecMap) Protobuf() Codec {
	if pb, ok := m.nameToCodec[codecNameProto]; ok {
		return pb
	}
	return &protoBinaryCodec{}
}

func (m *codecMap) Names() []string {
	names := make([]string, 0, len(m.nameToCodec))
	for name := range m.nameToCodec {
		names = append(names, name)
	}
	return names
}

func errNotProto(message any) error {
	if _, ok := message.(protoiface.MessageV1); ok {
		return fmt.Errorf("%T uses github.com/golang/protobuf, but triple only supports google.golang.org/protobuf: see https://go.dev/blog/protobuf-apiv2", message)
	}
	return fmt.Errorf("%T doesn't implement proto.Message", message)
}

// Definitions from dubbogo/grpc-go
func getArgType(v any) string {
	if v == nil {
		return "V"
	}

	switch v := v.(type) {
	// Serialized tags for base types
	case bool:
		return "boolean"
	case []bool:
		return "[Z"
	case byte:
		return "byte"
	case []byte:
		return "[B"
	case int8:
		return "byte"
	case []int8:
		return "[B"
	case int16:
		return "short"
	case []int16:
		return "[S"
	case uint16: // Equivalent to Char of Java
		return "char"
	case []uint16:
		return "[C"
	case int: // Equivalent to Long of Java
		return "long"
	case []int:
		return "[J"
	case int32:
		return "int"
	case []int32:
		return "[I"
	case int64:
		return "long"
	case []int64:
		return "[J"
	case time.Time:
		return "java.util.Date"
	case []time.Time:
		return "[Ljava.util.Date"
	case float32:
		return "float"
	case []float32:
		return "[F"
	case float64:
		return "double"
	case []float64:
		return "[D"
	case string:
		return "java.lang.String"
	case []string:
		return "[Ljava.lang.String;"
	case []hessian.Object:
		return "[Ljava.lang.Object;"
	case map[any]any:
		// return  "java.util.HashMap"
		return "java.util.Map"
	case hessian.POJOEnum:
		return v.JavaClassName()
	//  Serialized tags for complex types
	default:
		t := reflect.TypeOf(v)
		if reflect.Pointer == t.Kind() {
			t = t.Elem()
		}
		switch t.Kind() {
		case reflect.Struct:
			v, ok := v.(hessian.POJO)
			if ok {
				return v.JavaClassName()
			}
			return "java.lang.Object"
		case reflect.Slice, reflect.Array:
			if t.Elem().Kind() == reflect.Struct {
				return "[Ljava.lang.Object;"
			}
			// return "java.util.ArrayList"
			return "java.util.List"
		case reflect.Map: // Enter here, map may be map[string]int
			return "java.util.Map"
		default:
			return ""
		}
	}
}

func reflectResponse(in any, out any) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("cannot assign decoded value of type %T to %T: %v", in, out, r)
		}
	}()
	if in == nil {
		return fmt.Errorf("@in is nil")
	}

	if out == nil {
		return fmt.Errorf("@out is nil")
	}
	outRaw := reflect.ValueOf(out)
	if outRaw.Kind() != reflect.Pointer {
		return fmt.Errorf("@out should be a pointer")
	}
	if outRaw.IsNil() {
		return fmt.Errorf("@out is nil pointer")
	}

	inValue := hessian.EnsurePackValue(in)
	outValue := hessian.EnsurePackValue(out)

	outType := outValue.Type().String()
	if outType == "interface {}" || outType == "*interface {}" {
		hessian.SetValue(outValue, inValue)
		return nil
	}

	switch inValue.Type().Kind() {
	case reflect.Slice, reflect.Array:
		return copySlice(inValue, outValue)
	case reflect.Map:
		return copyMap(inValue, outValue)
	default:
		hessian.SetValue(outValue, inValue)
	}

	return nil
}

// copySlice copy from inSlice to outSlice
func copySlice(inSlice, outSlice reflect.Value) error {
	if inSlice.IsNil() {
		return errors.New("@in is nil")
	}
	if inSlice.Kind() != reflect.Slice {
		return fmt.Errorf("@in is not slice, but %v", inSlice.Kind())
	}

	for outSlice.Kind() == reflect.Pointer {
		if outSlice.IsNil() {
			return fmt.Errorf("@out is nil pointer")
		}
		outSlice = outSlice.Elem()
	}
	if outSlice.Kind() != reflect.Slice {
		return fmt.Errorf("cannot assign decoded slice of type %s to %s", inSlice.Type(), outSlice.Type())
	}

	size := inSlice.Len()
	outSlice.Set(reflect.MakeSlice(outSlice.Type(), size, size))

	for i := range size {
		inSliceValue := inSlice.Index(i)
		if !inSliceValue.Type().AssignableTo(outSlice.Index(i).Type()) {
			return fmt.Errorf("in element type [%s] can not assign to out element type [%s]",
				inSliceValue.Type().String(), outSlice.Type().String())
		}
		outSlice.Index(i).Set(inSliceValue)
	}

	return nil
}

// tripleServerCodecSession is a per-request Codec for the triple server that
// handles both IDL and Non-IDL formats.
//
// SerializeType is request-scoped state that the Codec interface
// (Marshal/Unmarshal) has no channel to surface. The session object IS that
// channel: Unmarshal captures SerializeType from the TripleRequestWrapper in a
// single decode, and Marshal reads it to wrap the response in a
// TripleResponseWrapper.
type tripleServerCodecSession struct {
	messageMode          atomic.Bool // captured from the request; response values cannot change the encoding mode
	delegate             Codec       // IDL path codec, resolved from Content-Type
	serializeType        string      // captured by Unmarshal when Non-IDL; read by Marshal
	runtimeCodecs        map[string]Codec
	messageCodecs        map[string]Codec
	allowedSerializeType string // provider "serialization" param; effective allowlist = {hessian2} ∪ {this}. TODO: support Java's multi-valued prefer-serialization
}

var _ Codec = (*tripleServerCodecSession)(nil)

func (s *tripleServerCodecSession) Name() string { return s.delegate.Name() }

// checkAllowed enforces the provider-side serialization allowlist.
// hessian2 is always allowed (Non-IDL interop default); any other name must
// match the provider's configured serialization.
func (s *tripleServerCodecSession) checkAllowed(codecName string) error {
	if s.runtimeCodecs != nil {
		_, err := resolveRuntimeInner(s.runtimeCodecs, codecName)
		return err
	}
	if codecName == codecNameHessian2 || codecName == s.allowedSerializeType {
		return nil
	}
	return fmt.Errorf("serialize type %q not allowed by provider (allowed: %s, %s)",
		codecName, codecNameHessian2, s.allowedSerializeType)
}

func (s *tripleServerCodecSession) unmarshalEmpty(message any) error {
	return s.Unmarshal(nil, message)
}

// Legacy clients label their Protobuf wrapper with its inner serialization.
// These wire aliases must follow the wrapper path in both directions.
func (s *tripleServerCodecSession) usesMessageWire() bool {
	if s.runtimeCodecs == nil {
		return false
	}
	switch s.delegate.Name() {
	case codecNameProto, codecNameHessian2, codecNameMsgPack:
		return false
	default:
		return true
	}
}

func (s *tripleServerCodecSession) Unmarshal(data []byte, message any) error {
	if s.usesMessageWire() {
		if _, ok := s.messageCodecs[canonicalMessageName(s.delegate.Name())]; !ok {
			return fmt.Errorf("message serialization %q disabled", s.delegate.Name())
		}
		return s.delegate.Unmarshal(data, message)
	}
	if _, isProto := message.(proto.Message); isProto {
		// Preserve the request's message encoding even if a filter returns an
		// invalid or empty response value instead of a Protobuf message.
		s.messageMode.Store(true)
		if s.messageCodecs != nil {
			if _, ok := s.messageCodecs[canonicalMessageName(s.delegate.Name())]; !ok {
				return fmt.Errorf("message serialization %q disabled", s.delegate.Name())
			}
		}
		return s.delegate.Unmarshal(data, message)
	}
	// Non-IDL: decode the TripleRequestWrapper once, capturing SerializeType
	// for the subsequent response Marshal and decoding the inner args in the
	// same pass.
	var reqWrapper interoperability.TripleRequestWrapper
	if err := proto.Unmarshal(data, &reqWrapper); err != nil {
		return fmt.Errorf("unmarshal triple wrapper request: %w", err)
	}
	s.serializeType = reqWrapper.SerializeType
	inner, err := resolveRuntimeInner(s.runtimeCodecs, reqWrapper.SerializeType)
	if err != nil {
		return fmt.Errorf("unmarshal triple wrapper request: %w", err)
	}
	if err := s.checkAllowed(inner.Name()); err != nil {
		return fmt.Errorf("unmarshal triple wrapper request: %w", err)
	}
	return unmarshalWrapperRequestArgs(&reqWrapper, inner, message)
}

func (s *tripleServerCodecSession) Marshal(message any) ([]byte, error) {
	if s.messageMode.Load() || s.usesMessageWire() {
		return s.delegate.Marshal(message)
	}
	if _, isProto := message.(proto.Message); isProto {
		// IDL: standard proto message.
		return s.delegate.Marshal(message)
	}
	// Non-IDL: wrap the response in a TripleResponseWrapper whose Data is
	// serialized with the inner codec resolved from the request's SerializeType.
	wrapper, err := s.responseWrapper(message)
	if err != nil {
		return nil, err
	}
	return proto.Marshal(wrapper)
}

// MarshalAppend extends Marshal for the marshalAppender fast path. The IDL
// proto leg forwards to the delegate's appender (zero allocation when the
// pooled buffer's cap is sufficient); the Non-IDL leg still serializes the
// inner payload with the inner codec, but appends the outer
// TripleResponseWrapper into the caller-provided buffer instead of allocating
// a fresh slice.
func (s *tripleServerCodecSession) MarshalAppend(dst []byte, message any) ([]byte, error) {
	if s.messageMode.Load() || s.usesMessageWire() {
		if appender, ok := s.delegate.(marshalAppender); ok {
			return appender.MarshalAppend(dst, message)
		}
		raw, err := s.delegate.Marshal(message)
		return append(dst, raw...), err
	}
	if pm, isProto := message.(proto.Message); isProto {
		if appender, ok := s.delegate.(marshalAppender); ok {
			return appender.MarshalAppend(dst, pm)
		}
		// A custom proto codec without the appender extension must still
		// round-trip; fall back to a plain marshal plus append. The output is
		// byte-for-byte what Marshal would produce.
		raw, err := s.delegate.Marshal(pm)
		if err != nil {
			return nil, err
		}
		return append(dst, raw...), nil
	}
	wrapper, err := s.responseWrapper(message)
	if err != nil {
		return nil, err
	}
	return proto.MarshalOptions{}.MarshalAppend(dst, wrapper)
}

// responseWrapper builds the TripleResponseWrapper for a Non-IDL response,
// resolving the inner codec from the SerializeType captured by Unmarshal.
func (s *tripleServerCodecSession) responseWrapper(message any) (*interoperability.TripleResponseWrapper, error) {
	inner, err := resolveRuntimeInner(s.runtimeCodecs, s.serializeType)
	if err != nil {
		return nil, fmt.Errorf("marshal triple wrapper response: %w", err)
	}
	payload := message
	var isVoid bool
	if container, ok := message.([]any); ok {
		// The production handler packs exactly one return value as
		// []any{result} (server.go wrapTripleResponse). More elements indicate
		// a programming error; fail loudly instead of silently truncating.
		switch len(container) {
		case 0:
			isVoid = true
		case 1:
			payload = container[0]
			if payload == nil {
				isVoid = true
			}
		default:
			return nil, fmt.Errorf("marshal triple wrapper response: expected at most 1 return value, got %d", len(container))
		}
	}
	var data []byte
	if !isVoid {
		data, err = inner.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("marshal triple wrapper response data: %w", err)
		}
	}
	// Use inner.Name() instead of s.serializeType so that an absent SerializeType
	// (defaulted to hessian2 by resolveInnerCodec) is normalized on the wire.
	return &interoperability.TripleResponseWrapper{
		SerializeType: inner.Name(),
		Data:          data,
	}, nil
}

// unmarshalWrapperRequestArgs decodes the inner args of a TripleRequestWrapper
// into message. message may be []any (multi-arg generic call) or a single
// value (single-arg call packed as a one-element wrapper).
func unmarshalWrapperRequestArgs(w *interoperability.TripleRequestWrapper, inner Codec, message any) error {
	if params, isSlice := message.([]any); isSlice {
		if len(w.Args) != len(params) {
			return fmt.Errorf("triple wrapper request: expected %d params, got %d args", len(params), len(w.Args))
		}
		for i, arg := range w.Args {
			if err := inner.Unmarshal(arg, params[i]); err != nil {
				return fmt.Errorf("triple wrapper request arg[%d]: %w", i, err)
			}
		}
		return nil
	}
	// Single-arg call: the wrapper carries one arg decoded into message.
	if len(w.Args) != 1 {
		return fmt.Errorf("triple wrapper request: expected 1 arg for single param, got %d", len(w.Args))
	}
	return inner.Unmarshal(w.Args[0], message)
}

// copyMap copy from in map to out map
func copyMap(inMapValue, outMapValue reflect.Value) error {
	if inMapValue.IsNil() {
		return errors.New("@in is nil")
	}
	if !inMapValue.CanInterface() {
		return errors.New("@in's Interface can not be used")
	}
	if inMapValue.Kind() != reflect.Map {
		return fmt.Errorf("@in is not map, but %v", inMapValue.Kind())
	}

	outMapType := hessian.UnpackPtrType(outMapValue.Type())
	if outMapType.Kind() != reflect.Map {
		return fmt.Errorf("cannot assign decoded map of type %s to %s", inMapValue.Type(), outMapValue.Type())
	}
	hessian.SetValue(outMapValue, reflect.MakeMap(outMapType))

	outKeyType := outMapType.Key()

	outMapValue = hessian.UnpackPtrValue(outMapValue)
	outValueType := outMapValue.Type().Elem()

	for _, inKey := range inMapValue.MapKeys() {
		inValue := inMapValue.MapIndex(inKey)

		if !inKey.Type().AssignableTo(outKeyType) {
			return fmt.Errorf("in Key:{type:%s, value:%#v} can not assign to out Key:{type:%s} ",
				inKey.Type().String(), inKey, outKeyType.String())
		}
		if !inValue.Type().AssignableTo(outValueType) {
			return fmt.Errorf("in Value:{type:%s, value:%#v} can not assign to out value:{type:%s}",
				inValue.Type().String(), inValue, outValueType.String())
		}
		outMapValue.SetMapIndex(inKey, inValue)
	}

	return nil
}
