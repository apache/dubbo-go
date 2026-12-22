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
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/textproto"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

import (
	hessian "github.com/apache/dubbo-go-hessian2"

	"github.com/dubbogo/gost/log/logger"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
)

import (
	"dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol/internal/proto/connectext/grpc/status/v1"
)

// protocol specification headers
const (
	grpcHeaderCompression       = "Grpc-Encoding"
	grpcHeaderAcceptCompression = "Grpc-Accept-Encoding"
	grpcHeaderTimeout           = "Grpc-Timeout"
	grpcHeaderStatus            = "Grpc-Status"
	grpcHeaderMessage           = "Grpc-Message"
	grpcHeaderDetails           = "Grpc-Status-Details-Bin"

	// grpcTrailerStatusKey is the response header key that net/http sends as
	// the Grpc-Status trailer.
	grpcTrailerStatusKey = http.TrailerPrefix + grpcHeaderStatus

	grpcFlagEnvelopeTrailer = 0b10000000

	grpcTimeoutMaxHours = math.MaxInt64 / int64(time.Hour) // how many hours fit into a time.Duration?
	grpcMaxTimeoutChars = 8                                // from gRPC protocol

	grpcContentTypeDefault = "application/grpc"
	grpcContentTypePrefix  = grpcContentTypeDefault + "+"
)

// Dubbo Triple exception response header and status mapping.
const (
	triHeaderExceptionCode = "Tri-Exception-Code"

	// Dubbo Java writes RpcException.BIZ_EXCEPTION (3) in tri-exception-code
	// when TriRpcStatus.getStatus(throwable).code is UNKNOWN.
	dubboJavaBizExceptionCode = 3
)

var (
	grpcTimeoutUnits = []struct {
		size time.Duration
		char byte
	}{
		{time.Nanosecond, 'n'},
		{time.Microsecond, 'u'},
		{time.Millisecond, 'm'},
		{time.Second, 'S'},
		{time.Minute, 'M'},
		{time.Hour, 'H'},
	}
	grpcTimeoutUnitLookup = make(map[byte]time.Duration)
	grpcAllowedMethods    = map[string]struct{}{
		http.MethodPost: {},
	}
	errTrailersWithoutGRPCStatus = fmt.Errorf("gRPC protocol error: no %s trailer", grpcHeaderStatus)

	// defaultGrpcUserAgent follows
	// https://github.com/grpc/grpc/blob/master/doc/PROTOCOL-HTTP2.md#user-agents:
	//
	//	While the protocol does not require a user-agent to function it is recommended
	//	that clients provide a structured user-agent string that provides a basic
	//	description of the calling library, version & platform to facilitate issue diagnosis
	//	in heterogeneous environments. The following structure is recommended to library developers:
	//
	//	User-Agent → "grpc-" Language ?("-" Variant) "/" Version ?( " ("  *(AdditionalProperty ";") ")" )
	defaultGrpcUserAgent = fmt.Sprintf("grpc-go-triple/%s (%s)", Version, runtime.Version())
)

func init() {
	for _, pair := range grpcTimeoutUnits {
		grpcTimeoutUnitLookup[pair.char] = pair.size
	}
}

type protocolGRPC struct{}

// for server side

// NewHandler implements protocol, so it must return an interface.
func (g *protocolGRPC) NewHandler(params *protocolHandlerParams) protocolHandler {
	bare, prefix := grpcContentTypeDefault, grpcContentTypePrefix
	contentTypes := make(map[string]struct{})
	for _, name := range params.Codecs.Names() {
		contentTypes[canonicalizeContentType(prefix+name)] = struct{}{}
	}
	// default codec
	if params.Codecs.Get(codecNameProto) != nil {
		contentTypes[bare] = struct{}{}
	}
	return &grpcHandler{
		protocolHandlerParams: *params,
		accept:                contentTypes,
	}
}

// for client side

// NewClient implements protocol, so it must return an interface.
func (g *protocolGRPC) NewClient(params *protocolClientParams) (protocolClient, error) {
	peer := newPeerFromURL(params.URL, ProtocolGRPC)
	return &grpcClient{
		protocolClientParams: *params,
		peer:                 peer,
		contentType:          grpcContentTypeFromCodecName(getWireCodecName(params.Codec)),
	}, nil
}

type grpcHandler struct {
	protocolHandlerParams

	accept map[string]struct{}
}

func (g *grpcHandler) Methods() map[string]struct{} {
	return grpcAllowedMethods
}

func (g *grpcHandler) ContentTypes() map[string]struct{} {
	return g.accept
}

func (*grpcHandler) SetTimeout(request *http.Request) (context.Context, context.CancelFunc, error) {
	timeout, err := grpcParseTimeout(getHeaderCanonical(request.Header, grpcHeaderTimeout))
	// not set or great than the threshold
	if err != nil && !errors.Is(err, errNoTimeout) {
		// Errors here indicate that the client sent an invalid timeout header, so
		// the error text is safe to send back.
		return nil, nil, NewError(CodeInvalidArgument, err)
	} else if err != nil {
		// err wraps errNoTimeout, nothing to do.
		return request.Context(), nil, nil //nolint:nilerr
	}
	ctx, cancel := context.WithTimeout(request.Context(), timeout)
	return ctx, cancel, nil
}

func (g *grpcHandler) CanHandlePayload(request *http.Request, contentType string) bool {
	_, ok := g.accept[contentType]
	return ok
}

// NewConn is the key function which is responsible for marshal and unmarshal
func (g *grpcHandler) NewConn(
	responseWriter http.ResponseWriter,
	request *http.Request,
) (handlerConnCloser, bool) {
	// We need to parse metadata before entering the interceptor stack; we'll
	// send the error to the client later on.
	requestCompression, responseCompression, failed := negotiateCompression(
		g.CompressionPools,
		getHeaderCanonical(request.Header, grpcHeaderCompression),
		getHeaderCanonical(request.Header, grpcHeaderAcceptCompression),
		g.CompressAcceptedResponses,
	)
	if failed == nil {
		failed = checkServerStreamsCanFlush(g.Spec, responseWriter)
	}

	// keep ready for headers of response

	// Write any remaining headers here:
	// (1) any writes to the stream will implicitly send the headers, so we
	// should get all of gRPC's required response headers ready.
	// (2) interceptors should be able to see these headers.
	//
	// Since we know that these header keys are already in canonical form, we can
	// skip the normalization in Header.Set.
	header := responseWriter.Header()
	header[headerContentType] = []string{getHeaderCanonical(request.Header, headerContentType)}
	header[grpcHeaderAcceptCompression] = []string{g.CompressionPools.CommaSeparatedNames()}
	if request.ProtoMajor == 2 {
		// Leave out the headers net/http adds by itself, which gRPC clients do
		// not read: a Date, and a Content-Length for a response that is
		// complete when the handler returns.
		header[headerDate] = nil
		header[headerContentLength] = nil
	}
	// A unary response has a single message, so announce its compression only
	// once that message turns out to be compressed. Streams may compress a
	// later message after the headers are sent, so they announce it upfront.
	var encodingHeader http.Header
	if responseCompression != compressionIdentity {
		if g.Spec.StreamType&StreamTypeServer == 0 {
			encodingHeader = header
		} else {
			header[grpcHeaderCompression] = []string{responseCompression}
		}
	}

	// content-type -> codecName -> codec
	codecName := grpcCodecFromContentType(getHeaderCanonical(request.Header, headerContentType))
	codec := g.Codecs.Get(codecName) // handler.go guarantees this is not nil
	backupCodec := g.Codecs.Get(g.FallbackCodecName)
	if g.InnerCodecs != nil {
		codec = &tripleServerCodecSession{delegate: codec, runtimeCodecs: g.InnerCodecs, messageCodecs: g.MessageCodecs}
		backupCodec = nil
	}

	protocolName := ProtocolGRPC
	conn := wrapHandlerConnWithCodedErrors(&grpcHandlerConn{
		spec: g.Spec,
		peer: Peer{
			Addr:     request.RemoteAddr,
			Protocol: protocolName,
		},
		bufferPool:  g.BufferPool,
		protobuf:    g.Codecs.Protobuf(), // for errors
		sendTimeout: streamSendTimeout(g.Spec, g.StreamSendTimeout),
		marshaler: grpcMarshaler{
			envelopeWriter: envelopeWriter{
				writer:           responseWriter,
				compressionPool:  g.CompressionPools.Get(responseCompression),
				codec:            codec,
				backupCodec:      backupCodec,
				compressMinBytes: g.CompressMinBytes,
				bufferPool:       g.BufferPool,
				sendMaxBytes:     g.SendMaxBytes,
				encodingHeader:   encodingHeader,
				encodingKey:      grpcHeaderCompression,
				encodingName:     responseCompression,
			},
		},
		responseWriter:  responseWriter,
		responseHeader:  make(http.Header),
		responseTrailer: make(http.Header),
		request:         request,
		unmarshaler: grpcUnmarshaler{
			envelopeReader: envelopeReader{
				ctx:             request.Context(),
				reader:          request.Body,
				codec:           codec,
				backupCodec:     backupCodec,
				compressionPool: g.CompressionPools.Get(requestCompression),
				bufferPool:      g.BufferPool,
				readMaxBytes:    g.ReadMaxBytes,
			},
		},
	})
	if failed != nil {
		// Negotiation failed, so we can't establish a stream.
		_ = conn.Close(failed)
		return nil, false
	}
	return conn, true
}

type grpcClient struct {
	protocolClientParams

	peer Peer
	// contentType is the request content type, set by NewClient.
	contentType string
}

func (g *grpcClient) Peer() Peer {
	return g.peer
}

func (g *grpcClient) WriteRequestHeader(_ StreamType, header http.Header) {
	// We know these header keys are in canonical form, so we can bypass all the
	// checks in Header.Set. The values share one array; see headerValues.
	values := make(headerValues, 0, 6)
	if getHeaderCanonical(header, headerUserAgent) == "" {
		header[headerUserAgent] = values.add(defaultGrpcUserAgent)
	}
	contentType := g.contentType
	if contentType == "" {
		// A client built without NewClient.
		contentType = grpcContentTypeFromCodecName(getWireCodecName(g.Codec))
	}
	header[headerContentType] = values.add(contentType)
	// gRPC handles compression on a per-message basis, so we don't want to
	// compress the whole stream. By default, http.Client will ask the server
	// to gzip the stream if we don't set Accept-Encoding.
	header["Accept-Encoding"] = values.add(compressionIdentity)
	if g.CompressionName != "" && g.CompressionName != compressionIdentity {
		header[grpcHeaderCompression] = values.add(g.CompressionName)
	}
	if acceptCompression := g.CompressionPools.CommaSeparatedNames(); acceptCompression != "" {
		header[grpcHeaderAcceptCompression] = values.add(acceptCompression)
	}
	// The gRPC-HTTP2 specification requires this - it flushes out proxies that
	// don't support HTTP trailers.
	header["Te"] = values.add("trailers")
}

func (g *grpcClient) NewConn(
	ctx context.Context,
	spec Spec,
	header http.Header,
) StreamingClientConn {
	if deadline, ok := ctx.Deadline(); ok {
		if encodedDeadline, err := grpcEncodeTimeout(time.Until(deadline)); err == nil {
			// Tests verify that the error in encodeTimeout is unreachable, so we
			// don't need to handle the error case.
			header[grpcHeaderTimeout] = []string{encodedDeadline}
		}
	}
	var call unaryClientCall
	if spec.StreamType == StreamTypeUnary && g.UnaryFastPath {
		// Unary fast path: no io.Pipe, no per-request goroutine. Streaming
		// calls always keep using duplexHTTPCall.
		call = newUnaryFastPathCall(
			ctx,
			g.HTTPClient,
			g.URL,
			spec,
			header,
			g.BufferPool,
		)
	} else {
		call = newDuplexHTTPCall(ctx, g.HTTPClient, g.URL, spec, header, g.WriteBuffering)
	}
	conn := &grpcClientConn{
		spec:             spec,
		peer:             g.Peer(),
		call:             call,
		compressionPools: g.CompressionPools,
		bufferPool:       g.BufferPool,
		protobuf:         g.Protobuf,
		marshaler: grpcMarshaler{
			envelopeWriter: envelopeWriter{
				writer:           call,
				compressionPool:  g.CompressionPools.Get(g.CompressionName),
				codec:            g.Codec,
				compressMinBytes: g.CompressMinBytes,
				bufferPool:       g.BufferPool,
				sendMaxBytes:     g.SendMaxBytes,
			},
		},
		unmarshaler: grpcUnmarshaler{
			envelopeReader: envelopeReader{
				validateEmpty: g.ValidateEmptyMessages,
				reader:        call,
				codec:         g.Codec,
				bufferPool:    g.BufferPool,
				readMaxBytes:  g.ReadMaxBytes,
			},
		},
		responseHeader:  make(http.Header),
		responseTrailer: make(http.Header),
	}
	if _, ok := call.(*duplexHTTPCall); ok && spec.StreamType != StreamTypeUnary && g.StreamSendTimeout > 0 {
		// The send timeout bounds stream Sends only; unary calls have their
		// own deadline.
		conn.sendTimeout = g.StreamSendTimeout
	}
	call.SetValidateResponse(conn.validateResponse)
	return wrapClientConnWithCodedErrors(conn)
}

// grpcClientConn works for both gRPC and gRPC-Web.
type grpcClientConn struct {
	spec             Spec
	peer             Peer
	call             unaryClientCall
	sendTimeout      time.Duration
	compressionPools readOnlyCompressionPools
	bufferPool       *bufferPool
	protobuf         Codec // for errors
	marshaler        grpcMarshaler
	unmarshaler      grpcUnmarshaler
	responseHeader   http.Header
	responseTrailer  http.Header
	// readToEOF records that receiving stopped at the end of the response
	// body, which leaves nothing to discard before reading the trailers.
	readToEOF bool
}

// readTrailers returns the HTTP trailers of the response, which needs the
// body read to its end.
func (cc *grpcClientConn) readTrailers() http.Header {
	if !cc.readToEOF {
		_ = discard(cc.call)
	}
	return cc.call.ResponseTrailer()
}

func (cc *grpcClientConn) Spec() Spec {
	return cc.spec
}

func (cc *grpcClientConn) Peer() Peer {
	return cc.peer
}

func (cc *grpcClientConn) Send(msg any) error {
	send := func() *Error { return cc.marshaler.Marshal(msg) }
	var err *Error
	if call, ok := cc.call.(*duplexHTTPCall); ok && cc.sendTimeout > 0 {
		err = call.sendWithin(cc.sendTimeout, send)
	} else {
		err = send()
	}
	if err != nil {
		return err
	}
	return nil // must be a literal nil: nil *Error is a non-nil error
}

func (cc *grpcClientConn) RequestHeader() http.Header {
	return cc.call.Header()
}

func (cc *grpcClientConn) CloseRequest() error {
	return cc.call.CloseWrite()
}

func (cc *grpcClientConn) Receive(msg any) error {
	cc.call.BlockUntilResponseReady()
	if code, ok := triExceptionCode(cc.responseHeader); ok {
		return cc.receiveTriException(code)
	}
	err := cc.unmarshaler.Unmarshal(msg)
	if err == nil {
		return nil
	}
	if getHeaderCanonical(cc.responseHeader, grpcHeaderStatus) != "" {
		// We got what gRPC calls a trailers-only response, which puts the trailing
		// metadata (including errors) into HTTP headers. validateResponse has
		// already extracted the error.
		return err
	}
	// See if the server sent an explicit error in the HTTP or gRPC-Web trailers.
	cc.readToEOF = err.err == io.EOF
	adoptHeaders(cc.responseTrailer, cc.readTrailers())
	serverErr := grpcErrorFromTrailer(cc.bufferPool, cc.protobuf, cc.responseTrailer)
	if serverErr != nil && (errors.Is(err, io.EOF) || !errors.Is(serverErr, errTrailersWithoutGRPCStatus)) {
		// We've either:
		//   - Cleanly read until the end of the response body and *not* received
		//   gRPC status trailers, which is a protocol error, or
		//   - Received an explicit error from the server.
		//
		// This is expected from a protocol perspective, but receiving trailers
		// means that we're _not_ getting a message. For users to realize that
		// the stream has ended, Receive must return an error.
		serverErr.meta = cc.responseHeader.Clone()
		mergeHeaders(serverErr.meta, cc.responseTrailer)
		cc.call.SetError(serverErr)
		return serverErr
	}
	// This was probably an error converting the bytes to a message or an error
	// reading from the network. We're going to return it to the
	// user, but we also want to setResponseError so Send errors out.
	cc.call.SetError(err)
	return err
}

func (cc *grpcClientConn) receiveTriException(code Code) error {
	var decoded remoteException
	unmarshalErr := cc.unmarshaler.Unmarshal(&decoded)
	if unmarshalErr != nil && IsWireError(unmarshalErr) {
		return unmarshalErr
	}
	mergeHeaders(
		cc.responseTrailer,
		cc.readTrailers(),
	)
	if trailerErr := grpcErrorFromTrailer(cc.bufferPool, cc.protobuf, cc.responseTrailer); trailerErr != nil &&
		!errors.Is(trailerErr, errTrailersWithoutGRPCStatus) {
		trailerErr.meta = cc.responseHeader.Clone()
		mergeHeaders(trailerErr.meta, cc.responseTrailer)
		cc.call.SetError(trailerErr)
		return trailerErr
	}
	var underlying error
	if unmarshalErr != nil {
		underlying = fmt.Errorf("decode remote exception: %w", unmarshalErr)
	} else {
		underlying = tripleExceptionFromValue(decoded.value, decoded.class)
	}
	serverErr := NewWireError(code, underlying)
	serverErr.meta = cc.responseHeader.Clone()
	mergeHeaders(serverErr.meta, cc.responseTrailer)
	cc.call.SetError(serverErr)
	return serverErr
}

func triExceptionCode(h http.Header) (Code, bool) {
	raw := strings.TrimSpace(getHeaderCanonical(h, triHeaderExceptionCode))
	if raw == "" {
		return 0, false
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return CodeUnknown, true
	}
	if n == 0 {
		return 0, false
	}
	if n == dubboJavaBizExceptionCode {
		return CodeBizError, true
	}
	if n >= int64(minCode) && n <= int64(maxCode) {
		return Code(n), true
	}
	return CodeUnknown, true
}

func tripleExceptionFromValue(val any, className string) error {
	if val == nil {
		return errors.New("remote exception")
	}
	if u, ok := val.(*hessian.UnknownException); ok {
		if u == nil {
			return errors.New("remote exception")
		}
		if class := u.JavaClassName(); class != "" {
			className = class
		}
		return &hessian.GenericException{
			ExceptionClass:   className,
			ExceptionMessage: u.DetailMessage,
		}
	}
	if generic, ok := hessian.ToGenericException(val); ok {
		return generic
	}
	if err, ok := val.(error); ok {
		return err
	}
	return fmt.Errorf("got exception: %+v", val)
}

func (cc *grpcClientConn) ResponseHeader() http.Header {
	cc.call.BlockUntilResponseReady()
	return cc.responseHeader
}

func (cc *grpcClientConn) ResponseTrailer() http.Header {
	cc.call.BlockUntilResponseReady()
	return cc.responseTrailer
}

func (cc *grpcClientConn) CloseResponse() error {
	err := cc.call.CloseRead()
	if err != nil {
		return err
	}
	if trailer := cc.call.ResponseTrailer(); len(trailer) > 0 && !equalHeaders(cc.responseTrailer, trailer) {
		cc.responseTrailer = trailer.Clone()
	}
	return nil
}

func (cc *grpcClientConn) validateResponse(response *http.Response) *Error {
	if err := grpcValidateResponse(
		response,
		cc.responseHeader,
		cc.responseTrailer,
		cc.compressionPools,
		cc.bufferPool,
		cc.protobuf,
	); err != nil {
		return err
	}
	compression := getHeaderCanonical(response.Header, grpcHeaderCompression)
	cc.unmarshaler.envelopeReader.compressionPool = cc.compressionPools.Get(compression)
	return nil
}

// connection based on compression, codec
type grpcHandlerConn struct {
	spec            Spec
	peer            Peer
	web             bool
	bufferPool      *bufferPool
	protobuf        Codec // for errors
	marshaler       grpcMarshaler
	responseWriter  http.ResponseWriter
	responseHeader  http.Header
	responseTrailer http.Header
	wroteToBody     bool
	request         *http.Request
	unmarshaler     grpcUnmarshaler
	sendTimeout     time.Duration
}

func (hc *grpcHandlerConn) Spec() Spec {
	return hc.spec
}

func (hc *grpcHandlerConn) Peer() Peer {
	return hc.peer
}

// Receive delegated receive and unmarshal processes to unmarshaler
func (hc *grpcHandlerConn) Receive(msg any) error {
	if err := hc.unmarshaler.Unmarshal(msg); err != nil {
		return err // already coded
	}
	return nil // must be a literal nil: nil *Error is a non-nil error
}

func (hc *grpcHandlerConn) RequestHeader() http.Header {
	return hc.request.Header
}

func (hc *grpcHandlerConn) ExportableHeader() http.Header {
	// todo(DMwangnima): check out whether res should be cached
	res := make(http.Header)
	hdr := hc.request.Header
	for key, vals := range hdr {
		// Exported attachments stay lowercase to match Dubbo/gRPC metadata keys.
		key = strings.ToLower(key)
		if IsReservedHeader(key) && !IsWhitelistedHeader(key) {
			continue
		}
		cloneVals := make([]string, len(vals))
		copy(cloneVals, vals)
		res[key] = cloneVals
	}

	return res
}

// isReservedHeader checks whether hdr belongs to HTTP2 headers
// reserved by gRPC protocol. Any other headers are classified as the
// user-specified metadata.
func IsReservedHeader(hdr string) bool {
	if hdr != "" && hdr[0] == ':' {
		return true
	}
	// Compare without case, so that canonical keys such as Grpc-Status need
	// no lower-cased copy.
	for _, reserved := range reservedHeaders {
		if strings.EqualFold(hdr, reserved) {
			return true
		}
	}
	return false
}

var reservedHeaders = []string{
	"content-type",
	"user-agent",
	"grpc-message-type",
	"grpc-encoding",
	"grpc-message",
	"grpc-status",
	"grpc-timeout",
	"grpc-status-details-bin",
	// Intentionally exclude grpc-previous-rpc-attempts and
	// grpc-retry-pushback-ms, which are "reserved", but their API
	// intentionally works via metadata.
	"te",
}

// isWhitelistedHeader checks whether hdr should be propagated into metadata
// visible to users, even though it is classified as "reserved", above.
func IsWhitelistedHeader(hdr string) bool {
	switch hdr {
	case ":authority", "user-agent":
		return true
	default:
		return false
	}
}

func (hc *grpcHandlerConn) Send(msg any) error {
	if hc.sendTimeout > 0 {
		return hc.sendWithin(msg)
	}
	if msg == nil || !hc.sendsOnHandlerReturn() {
		// The flush sends the headers, so they must announce the compression.
		hc.marshaler.announceEncoding()
		defer flushResponseWriter(hc.responseWriter)
	}
	if err := hc.writeMessage(msg); err != nil {
		return err
	}
	return nil // must be a literal nil: nil *Error is a non-nil error
}

// sendsOnHandlerReturn reports whether Send and Close skip their explicit
// flushes: for the single response message of a unary or client streaming
// call over HTTP/2. What is not flushed otherwise, such as by SendHeader, a
// send timeout, or a write larger than net/http's buffer, net/http sends
// together with the trailers when the handler returns. Over HTTP/1.1 an
// unflushed response loses its trailers, and HTTP/3 is left as it was, so both
// flush as before.
func (hc *grpcHandlerConn) sendsOnHandlerReturn() bool {
	return hc.spec.StreamType&StreamTypeServer == 0 && hc.request.ProtoMajor == 2 && !hc.web
}

func (hc *grpcHandlerConn) writeMessage(msg any) *Error {
	if !hc.wroteToBody {
		mergeHeaders(hc.responseWriter.Header(), hc.responseHeader)
		hc.wroteToBody = true
	}
	return hc.marshaler.Marshal(msg)
}

// sendWithin sends msg under a write deadline of hc.sendTimeout. When the
// deadline passes, the HTTP/2 servers unblock the write and reset the stream;
// over HTTP/3 the stream is reset here.
func (hc *grpcHandlerConn) sendWithin(msg any) error {
	hc.marshaler.announceEncoding()
	controller := http.NewResponseController(hc.responseWriter)
	deadline := time.Now().Add(hc.sendTimeout)
	if err := controller.SetWriteDeadline(deadline); err != nil {
		if !errors.Is(err, http.ErrNotSupported) {
			return errorf(CodeInternal, "set stream send deadline: %w", err)
		}
		warnSendTimeoutUnsupported.Do(func() {
			logger.Warnf("[Triple][Handler] stream send timeout is not enforced: the response writer does not support write deadlines")
		})
		defer flushResponseWriter(hc.responseWriter)
		if err := hc.writeMessage(msg); err != nil {
			return err
		}
		return nil
	}
	err := hc.writeMessage(msg)
	if err == nil {
		if flushErr := controller.Flush(); flushErr != nil && !errors.Is(flushErr, http.ErrNotSupported) {
			err = errorf(CodeUnknown, "flush message: %w", flushErr)
		}
	}
	// Only a write the deadline interrupted is a timeout; a peer reset or a
	// codec error keeps its own code.
	if err != nil && errors.Is(err, os.ErrDeadlineExceeded) {
		hc.resetHTTP3Stream()
		return errorf(CodeDeadlineExceeded, "stream send timed out after %v", hc.sendTimeout)
	}
	_ = controller.SetWriteDeadline(time.Time{})
	if err != nil {
		return err
	}
	return nil
}

// resetHTTP3Stream resets the stream of an HTTP/3 response, whose write
// deadline only interrupts the write.
func (hc *grpcHandlerConn) resetHTTP3Stream() {
	if streamer, ok := hc.responseWriter.(http3.HTTPStreamer); ok {
		stream := streamer.HTTPStream()
		stream.CancelWrite(quic.StreamErrorCode(http3.ErrCodeInternalError))
		stream.CancelRead(quic.StreamErrorCode(http3.ErrCodeInternalError))
	}
}

// streamSendTimeout returns the send timeout that applies to calls of spec:
// timeout for streams, none for unary calls, which have their own deadline.
func streamSendTimeout(spec Spec, timeout time.Duration) time.Duration {
	if spec.StreamType == StreamTypeUnary {
		return 0
	}
	return timeout
}

// warnSendTimeoutUnsupported logs once that a handler could not enforce its
// stream send timeout.
var warnSendTimeoutUnsupported sync.Once

func (hc *grpcHandlerConn) ResponseHeader() http.Header {
	return hc.responseHeader
}

func (hc *grpcHandlerConn) ResponseTrailer() http.Header {
	return hc.responseTrailer
}

func (hc *grpcHandlerConn) Close(err error) (retErr error) {
	defer func() {
		// We don't want to copy unread portions of the body to /dev/null here: if
		// the client hasn't closed the request body, we'll block until the server
		// timeout kicks in. This could happen because the client is malicious, but
		// a well-intentioned client may just not expect the server to be returning
		// an error for a streaming RPC. Better to accept that we can't always reuse
		// TCP connections.
		closeErr := hc.request.Body.Close()
		if retErr == nil {
			retErr = closeErr
		}
	}()
	if !hc.sendsOnHandlerReturn() {
		defer flushResponseWriter(hc.responseWriter)
	}
	// If we haven't written the headers yet, do so.
	if !hc.wroteToBody {
		mergeHeaders(hc.responseWriter.Header(), hc.responseHeader)
	}
	if err == nil && hc.wroteToBody && !hc.web && len(hc.responseTrailer) == 0 {
		// The common successful response: its only trailer is the OK status.
		hc.responseWriter.Header()[grpcTrailerStatusKey] = []string{"0"}
		return nil
	}
	// gRPC always sends the error's code, message, details, and metadata as
	// trailing metadata. The Triple protocol doesn't do this, so we don't want
	// to mutate the trailers map that the user sees.
	mergedTrailers := make(
		http.Header,
		len(hc.responseTrailer)+2, // always make space for status & message
	)
	mergeHeaders(mergedTrailers, hc.responseTrailer)
	grpcErrorToTrailer(hc.bufferPool, mergedTrailers, hc.protobuf, err)
	if hc.web && !hc.wroteToBody {
		// We're using gRPC-Web and we haven't yet written to the body. Since we're
		// not sending any response messages, the gRPC specification calls this a
		// "trailers-only" response. Under those circumstances, the gRPC-Web spec
		// says that implementations _may_ send trailing metadata as HTTP headers
		// instead. Envoy is the canonical implementation of the gRPC-Web protocol,
		// so we emulate Envoy's behavior and put the trailing metadata in the HTTP
		// headers.
		mergeHeaders(hc.responseWriter.Header(), mergedTrailers)
		return nil
	}
	if hc.web {
		// We're using gRPC-Web and we've already sent the headers, so we write
		// trailing metadata to the HTTP body.
		if err := hc.marshaler.MarshalWebTrailers(mergedTrailers); err != nil {
			return err
		}
		return nil // must be a literal nil: nil *Error is a non-nil error
	}
	// We're using standard gRPC. Even if we haven't written to the body and
	// we're sending a "trailers-only" response, we must send trailing metadata
	// as HTTP trailers. (If we had frame-level control of the HTTP/2 layer, we
	// could send trailers-only responses as a single HEADER frame and no DATA
	// frames, but net/http doesn't expose APIs that low-level.)
	if !hc.wroteToBody {
		// This block works around a bug in x/net/http2. Until Go 1.20, trailers
		// written using http.TrailerPrefix were only sent if either (1) there's
		// data in the body, or (2) the innermost http.ResponseWriter is flushed.
		// To ensure that we always send a valid gRPC response, even if the user
		// has wrapped the response writer in net/http middleware that doesn't
		// implement http.Flusher, we must pre-declare our HTTP trailers. We can
		// remove this when Go 1.21 ships and we drop support for Go 1.19.
		for key := range mergedTrailers {
			addHeaderCanonical(hc.responseWriter.Header(), headerTrailer, key)
		}
		hc.responseWriter.WriteHeader(http.StatusOK)
		for key, values := range mergedTrailers {
			for _, value := range values {
				// These are potentially user-supplied, so we can't assume they're in
				// canonical form. Don't use addHeaderCanonical.
				hc.responseWriter.Header().Add(key, value)
			}
		}
		return nil
	}
	// In net/http's ResponseWriter API, we send HTTP trailers by writing to the
	// headers map with a special prefix. This prefixing is an implementation
	// detail, so we should hide it and _not_ mutate the user-visible headers.
	//
	// Note that this is _very_ finicky and difficult to test with net/http,
	// since correctness depends on low-level framing details. Breaking this
	// logic breaks Envoy's gRPC-Web translation.
	for key, values := range mergedTrailers {
		for _, value := range values {
			// These are potentially user-supplied, so we can't assume they're in
			// canonical form. Don't use addHeaderCanonical.
			hc.responseWriter.Header().Add(http.TrailerPrefix+key, value)
		}
	}
	return nil
}

type grpcMarshaler struct {
	envelopeWriter
}

func (m *grpcMarshaler) MarshalWebTrailers(trailer http.Header) *Error {
	raw := m.bufferPool.Get()
	defer m.bufferPool.Put(raw)
	for key, values := range trailer {
		// Per the Go specification, keys inserted during iteration may be produced
		// later in the iteration or may be skipped. For safety, avoid mutating the
		// map if the key is already lower-cased.
		lower := strings.ToLower(key)
		if key == lower {
			continue
		}
		delete(trailer, key)
		trailer[lower] = values
	}
	if err := trailer.Write(raw); err != nil {
		return errorf(CodeInternal, "format trailers: %w", err)
	}
	return m.Write(&envelope{
		Data:  raw,
		Flags: grpcFlagEnvelopeTrailer,
	})
}

type grpcUnmarshaler struct {
	envelopeReader envelopeReader
	webTrailer     http.Header
}

func (u *grpcUnmarshaler) Unmarshal(message any) *Error {
	// delegate read packet and unmarshal processes to envelopeReader
	err := u.envelopeReader.Unmarshal(message)
	if err == nil {
		return nil
	}
	if !errors.Is(err, errSpecialEnvelope) {
		return err
	}
	// for special envelope
	env := u.envelopeReader.last
	// for non-web grpc, last envelope needs to set grpcFlagEnvelopeTrailer
	if !env.IsSet(grpcFlagEnvelopeTrailer) {
		return errorf(CodeInternal, "protocol error: invalid envelope flags %d", env.Flags)
	}

	// Per the gRPC-Web specification, trailers should be encoded as an HTTP/1
	// headers block _without_ the terminating newline. To make the headers
	// parseable by net/textproto, we need to add the newline.
	if err := env.Data.WriteByte('\n'); err != nil {
		return errorf(CodeInternal, "unmarshal web trailers: %w", err)
	}
	bufferedReader := bufio.NewReader(env.Data)
	mimeReader := textproto.NewReader(bufferedReader)
	mimeHeader, mimeErr := mimeReader.ReadMIMEHeader()
	if mimeErr != nil {
		return errorf(
			CodeInternal,
			"gRPC-Web protocol error: trailers invalid: %w",
			mimeErr,
		)
	}
	u.webTrailer = http.Header(mimeHeader)
	return errSpecialEnvelope
}

func (u *grpcUnmarshaler) WebTrailer() http.Header {
	return u.webTrailer
}

func grpcValidateResponse(
	response *http.Response,
	header, trailer http.Header,
	availableCompressors readOnlyCompressionPools,
	bufferPool *bufferPool,
	protobuf Codec,
) *Error {
	if response.StatusCode != http.StatusOK {
		return errorf(grpcHTTPToCode(response.StatusCode), "HTTP status %v", response.Status)
	}
	if compression := getHeaderCanonical(response.Header, grpcHeaderCompression); compression != "" &&
		compression != compressionIdentity &&
		!availableCompressors.Contains(compression) {
		// Per https://github.com/grpc/grpc/blob/master/doc/compression.md, we
		// should return CodeInternal and specify acceptable compression(s) (in
		// addition to setting the Grpc-Accept-Encoding header).
		return errorf(
			CodeInternal,
			"unknown encoding %q: accepted encodings are %v",
			compression,
			availableCompressors.CommaSeparatedNames(),
		)
	}
	// When there's no body, gRPC and gRPC-Web servers may send error information
	// in the HTTP headers.
	if getHeaderCanonical(response.Header, grpcHeaderStatus) == "" {
		// Not a trailers-only response, so the headers hold no error.
		adoptHeaders(header, response.Header)
		return nil
	}
	if err := grpcErrorFromTrailer(
		bufferPool,
		protobuf,
		response.Header,
	); err != nil && !errors.Is(err, errTrailersWithoutGRPCStatus) {
		// Per the specification, only the HTTP status code and Content-Type should
		// be treated as headers. The rest should be treated as trailing metadata.
		if contentType := getHeaderCanonical(response.Header, headerContentType); contentType != "" {
			setHeaderCanonical(header, headerContentType, contentType)
		}
		mergeHeaders(trailer, response.Header)
		delHeaderCanonical(trailer, headerContentType)
		// Also set the error metadata
		err.meta = header.Clone()
		mergeHeaders(err.meta, trailer)
		return err
	}
	// The response is valid, so we should expose the headers.
	mergeHeaders(header, response.Header)
	return nil
}

func grpcHTTPToCode(httpCode int) Code {
	// https://github.com/grpc/grpc/blob/master/doc/http-grpc-status-mapping.md
	// Note that this is not just the inverse of the gRPC-to-HTTP mapping.
	switch httpCode {
	case 400:
		return CodeInternal
	case 401:
		return CodeUnauthenticated
	case 403:
		return CodePermissionDenied
	case 404:
		return CodeUnimplemented
	case 429:
		return CodeUnavailable
	case 502, 503, 504:
		return CodeUnavailable
	default:
		return CodeUnknown
	}
}

// The gRPC wire protocol specifies that errors should be serialized using the
// binary Protobuf format, even if the messages in the request/response stream
// use a different codec. Consequently, this function needs a Protobuf codec to
// unmarshal error information in the headers.
func grpcErrorFromTrailer(bufferPool *bufferPool, protobuf Codec, trailer http.Header) *Error {
	codeHeader := getHeaderCanonical(trailer, grpcHeaderStatus)
	if codeHeader == "" {
		return NewError(CodeInternal, errTrailersWithoutGRPCStatus)
	}
	if codeHeader == "0" {
		return nil
	}

	code, err := strconv.ParseUint(codeHeader, 10 /* base */, 32 /* bitsize */)
	if err != nil {
		return errorf(CodeInternal, "gRPC protocol error: invalid error code %q", codeHeader)
	}
	message := grpcPercentDecode(bufferPool, getHeaderCanonical(trailer, grpcHeaderMessage))
	retErr := NewWireError(Code(code), errors.New(message))

	detailsBinaryEncoded := getHeaderCanonical(trailer, grpcHeaderDetails)
	if len(detailsBinaryEncoded) > 0 {
		detailsBinary, err := DecodeBinaryHeader(detailsBinaryEncoded)
		if err != nil {
			return errorf(CodeInternal, "server returned invalid grpc-status-details-bin trailer: %w", err)
		}
		var status statusv1.Status
		if err := protobuf.Unmarshal(detailsBinary, &status); err != nil {
			return errorf(CodeInternal, "server returned invalid protobuf for error details: %w", err)
		}
		for _, d := range status.Details {
			retErr.details = append(retErr.details, &ErrorDetail{pb: d})
		}
		// Prefer the Protobuf-encoded data to the headers (grpc-go does this too).
		retErr.code = Code(status.Code)
		retErr.err = errors.New(status.Message)
	}

	return retErr
}

func grpcParseTimeout(timeout string) (time.Duration, error) {
	if timeout == "" {
		return 0, errNoTimeout
	}
	unit, ok := grpcTimeoutUnitLookup[timeout[len(timeout)-1]]
	if !ok {
		return 0, fmt.Errorf("gRPC protocol error: timeout %q has invalid unit", timeout)
	}
	num, err := strconv.ParseInt(timeout[:len(timeout)-1], 10 /* base */, 64 /* bitsize */)
	if err != nil || num < 0 {
		return 0, fmt.Errorf("gRPC protocol error: invalid timeout %q", timeout)
	}
	if num > 99999999 { // timeout must be ASCII string of at most 8 digits
		return 0, fmt.Errorf("gRPC protocol error: timeout %q is too long", timeout)
	}
	if unit == time.Hour && num > grpcTimeoutMaxHours {
		// Timeout is effectively unbounded, so ignore it. The grpc-go
		// implementation does the same thing.
		return 0, errNoTimeout
	}
	return time.Duration(num) * unit, nil
}

func grpcEncodeTimeout(timeout time.Duration) (string, error) {
	if timeout <= 0 {
		return "0n", nil
	}
	var buf [24]byte
	for _, pair := range grpcTimeoutUnits {
		digits := strconv.AppendInt(buf[:0], int64(timeout/pair.size), 10 /* base */)
		if len(digits) < grpcMaxTimeoutChars {
			return string(append(digits, pair.char)), nil
		}
	}
	// The max time.Duration is smaller than the maximum expressible gRPC
	// timeout, so we can't reach this case.
	return "", errNoTimeout
}

func grpcCodecFromContentType(contentType string) string {
	if contentType == grpcContentTypeDefault {
		// implicitly protobuf
		return codecNameProto
	}

	return strings.TrimPrefix(contentType, grpcContentTypePrefix)
}

func grpcContentTypeFromCodecName(name string) string {
	return grpcContentTypePrefix + name
}

func grpcErrorToTrailer(bufferPool *bufferPool, trailer http.Header, protobuf Codec, err error) {
	if err == nil {
		// zero is the gRPC OK status, which needs no message; drop one that
		// forwarded trailers may carry
		setHeaderCanonical(trailer, grpcHeaderStatus, "0")
		delete(trailer, grpcHeaderMessage)
		return
	}
	status := grpcStatusFromError(err)
	code := strconv.Itoa(int(status.Code))
	bin, binErr := protobuf.Marshal(status)
	if binErr != nil {
		setHeaderCanonical(
			trailer,
			grpcHeaderStatus,
			strconv.FormatInt(int64(CodeInternal), 10 /* base */),
		)
		setHeaderCanonical(
			trailer,
			grpcHeaderMessage,
			grpcPercentEncode(
				bufferPool,
				fmt.Sprintf("marshal protobuf status: %v", binErr),
			),
		)
		return
	}
	if tripleErr, ok := asError(err); ok {
		mergeHeaders(trailer, tripleErr.meta)
	}
	setHeaderCanonical(trailer, grpcHeaderStatus, code)
	setHeaderCanonical(trailer, grpcHeaderMessage, grpcPercentEncode(bufferPool, status.Message))
	setHeaderCanonical(trailer, grpcHeaderDetails, EncodeBinaryHeader(bin))
}

func grpcStatusFromError(err error) *statusv1.Status {
	status := &statusv1.Status{
		Code:    int32(CodeUnknown),
		Message: err.Error(),
	}
	if tripleErr, ok := asError(err); ok {
		status.Code = int32(tripleErr.Code())
		status.Message = tripleErr.Message()
		status.Details = tripleErr.detailsAsAny()
	}
	return status
}

// grpcPercentEncode follows RFC 3986 Section 2.1 and the gRPC HTTP/2 spec.
// It's a variant of URL-encoding with fewer reserved characters. It's intended
// to take UTF-8 encoded text and escape non-ASCII bytes so that they're valid
// HTTP/1 headers, while still maximizing readability of the data on the wire.
//
// The grpc-message trailer (used for human-readable error messages) should be
// percent-encoded.
//
// References:
//
//	https://github.com/grpc/grpc/blob/master/doc/PROTOCOL-HTTP2.md#responses
//	https://datatracker.ietf.org/doc/html/rfc3986#section-2.1
func grpcPercentEncode(bufferPool *bufferPool, msg string) string {
	for i := 0; i < len(msg); i++ {
		// Characters that need to be escaped are defined in gRPC's HTTP/2 spec.
		// They're different from the generic set defined in RFC 3986.
		if c := msg[i]; c < ' ' || c > '~' || c == '%' {
			return grpcPercentEncodeSlow(bufferPool, msg, i)
		}
	}
	return msg
}

// msg needs some percent-escaping. Bytes before offset don't require
// percent-encoding, so they can be copied to the output as-is.
func grpcPercentEncodeSlow(bufferPool *bufferPool, msg string, offset int) string {
	out := bufferPool.Get()
	defer bufferPool.Put(out)
	out.WriteString(msg[:offset])
	for i := offset; i < len(msg); i++ {
		c := msg[i]
		if c < ' ' || c > '~' || c == '%' {
			fmt.Fprintf(out, "%%%02X", c)
			continue
		}
		out.WriteByte(c)
	}
	return out.String()
}

func grpcPercentDecode(bufferPool *bufferPool, encoded string) string {
	for i := 0; i < len(encoded); i++ {
		if c := encoded[i]; c == '%' && i+2 < len(encoded) {
			return grpcPercentDecodeSlow(bufferPool, encoded, i)
		}
	}
	return encoded
}

// Similar to percentEncodeSlow: encoded is percent-encoded, and needs to be
// decoded byte-by-byte starting at offset.
func grpcPercentDecodeSlow(bufferPool *bufferPool, encoded string, offset int) string {
	out := bufferPool.Get()
	defer bufferPool.Put(out)
	out.WriteString(encoded[:offset])
	for i := offset; i < len(encoded); i++ {
		c := encoded[i]
		if c != '%' || i+2 >= len(encoded) {
			out.WriteByte(c)
			continue
		}
		parsed, err := strconv.ParseUint(encoded[i+1:i+3], 16 /* hex */, 8 /* bitsize */)
		if err != nil {
			out.WriteRune(utf8.RuneError)
		} else {
			out.WriteByte(byte(parsed))
		}
		i += 2
	}
	return out.String()
}
