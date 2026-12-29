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
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"
)

import (
	"dubbo.apache.org/dubbo-go/v3/serialization"
)

const (
	defaultImplementationsSize = 4
)

// A Handler is the server-side implementation of a single RPC defined by a
// service schema.
//
// By default, Handlers support the Triple, gRPC, and gRPC-Web protocols with
// the binary Protobuf and JSON codecs. They support gzip compression using the
// standard library's [compress/gzip].
type Handler struct {
	// Each group/version has an immutable handler view. Updating a route must
	// publish its codec policy, resources and business implementation together.
	mu                 sync.RWMutex
	variants           map[string]*Handler
	codecResources     *serialization.Resources
	serializationOwner *serialization.Resources
	spec               Spec
	// Key is group/version
	implementations  map[string]StreamingHandlerFunc
	protocolHandlers []protocolHandler
	allowMethod      string      // Allow header
	acceptPost       string      // Accept-Post header
	cors             *CorsConfig // CORS policy
}

// newHandlerContext exposes request headers and the response connection to
// the context-based metadata helpers for both unary and streaming handlers.
func newHandlerContext(ctx context.Context, conn StreamingHandlerConn) context.Context {
	ctx = newIncomingContext(ctx, conn.RequestHeader())
	return context.WithValue(ctx, handlerOutgoingKey{}, conn)
}

// NewUnaryHandler constructs a [Handler] for a request-response procedure.
func NewUnaryHandler(
	procedure string,
	reqInitFunc func() any,
	unary func(context.Context, *Request) (*Response, error),
	options ...HandlerOption,
) *Handler {
	config := newHandlerConfig(procedure, options)
	implementation := generateUnaryHandlerFunc(procedure, reqInitFunc, unary, config.Interceptor)
	protocolHandlers := config.newProtocolHandlers(StreamTypeUnary)

	hdl := &Handler{
		codecResources:     config.CodecResources,
		serializationOwner: config.SerializationOwner,
		spec:               config.newSpec(StreamTypeUnary),
		implementations:    make(map[string]StreamingHandlerFunc, defaultImplementationsSize),
		protocolHandlers:   protocolHandlers,
		allowMethod:        sortedAllowMethodValue(protocolHandlers),
		acceptPost:         sortedAcceptPostValue(protocolHandlers),
		cors:               buildCorsPolicy(config.Cors, protocolHandlers),
	}
	hdl.processImplementation(getIdentifier(config.Group, config.Version), implementation)
	return hdl
}

func generateUnaryHandlerFunc(
	procedure string,
	reqInitFunc func() any,
	unary func(context.Context, *Request) (*Response, error),
	interceptor Interceptor,
) StreamingHandlerFunc {
	// Wrap the strongly-typed implementation so we can apply interceptors.
	untyped := UnaryHandlerFunc(func(ctx context.Context, request AnyRequest) (AnyResponse, error) {
		// Honor cancellation before reading from the transport stream.
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		typed, ok := request.(*Request)
		if !ok {
			return nil, errorf(CodeInternal, "unexpected handler request type %T", request)
		}
		res, err := unary(ctx, typed)
		if res == nil && err == nil {
			// This is going to panic during serialization. Debugging is much easier
			// if we panic here instead, so we can include the procedure name.
			panic(fmt.Sprintf("%s returned nil *triple.Response and nil error", procedure)) //nolint: forbidigo
		}
		return res, err
	})
	// TODO: modify server func
	if interceptor != nil {
		untyped = interceptor.WrapUnaryHandler(untyped)
	}
	// The transport stream owns framing, decoding, and encoding. This adapter
	// receives the request, invokes the unary handler, and writes the response.
	implementation := func(ctx context.Context, conn StreamingHandlerConn) error {
		req := reqInitFunc()
		if err := conn.Receive(req); err != nil {
			return err
		}
		// Build the request envelope with stream metadata for handlers and interceptors.
		request := NewRequest(req)
		request.spec = conn.Spec()
		request.peer = conn.Peer()
		request.header = conn.RequestHeader()
		ctx = newHandlerContext(ctx, conn)

		response, err := untyped(ctx, request)

		// Propagate outgoing context values as response trailers.
		if data := ExtractFromOutgoingContext(ctx); data != nil {
			mergeHeaders(conn.ResponseTrailer(), data)
		}

		if err != nil {
			return err
		}

		// Propagate application headers and trailers before sending the payload.
		mergeHeaders(conn.ResponseHeader(), response.Header())
		mergeHeaders(conn.ResponseTrailer(), response.Trailer())
		return conn.Send(response.Any())
	}

	return implementation
}

// headerTrackingConn observes the first Send, including a header-only Send(nil).
// Keep this state private so existing StreamingHandlerConn implementations
// and interceptor wrappers don't need to implement another method.
type headerTrackingConn struct {
	StreamingHandlerConn
	headerSent bool
}

func (c *headerTrackingConn) Send(msg any) error {
	// A failed send may already have committed the headers to the transport.
	c.headerSent = true
	return c.StreamingHandlerConn.Send(msg)
}

func (c *headerTrackingConn) checkHeaderWrite() error {
	// Unary handlers use the same header helpers without a stream tracker.
	if c != nil && c.headerSent {
		return errorf(CodeInternal, "triple: response headers already sent")
	}
	return nil
}

type streamHeaderKey struct{}

func streamHeaderTracker(ctx context.Context) *headerTrackingConn {
	tracked, _ := ctx.Value(streamHeaderKey{}).(*headerTrackingConn)
	return tracked
}

func wrapStreamingHandler(implementation StreamingHandlerFunc, interceptor Interceptor) StreamingHandlerFunc {
	if interceptor != nil {
		implementation = interceptor.WrapStreamingHandler(implementation)
	}
	return func(ctx context.Context, conn StreamingHandlerConn) error {
		// Track sends before invoking interceptors. Keep the tracker in the
		// context because an interceptor can wrap the connection passed to next.
		tracked := &headerTrackingConn{StreamingHandlerConn: conn}
		return implementation(context.WithValue(ctx, streamHeaderKey{}, tracked), tracked)
	}
}

// NewClientStreamHandler constructs a [Handler] for a client streaming procedure.
// After [SendHeader], leave the returned [Response] headers empty. Returning
// additional headers fails the RPC with [CodeInternal]. Use [Response.Trailer]
// for metadata that becomes available after sending headers.
func NewClientStreamHandler(
	procedure string,
	streamFunc func(context.Context, *ClientStream) (*Response, error),
	options ...HandlerOption,
) *Handler {
	config := newHandlerConfig(procedure, options)
	implementation := generateClientStreamHandlerFunc(procedure, streamFunc, config.Interceptor)
	protocolHandlers := config.newProtocolHandlers(StreamTypeClient)

	hdl := &Handler{
		codecResources:     config.CodecResources,
		serializationOwner: config.SerializationOwner,
		spec:               config.newSpec(StreamTypeClient),
		implementations:    make(map[string]StreamingHandlerFunc, defaultImplementationsSize),
		protocolHandlers:   protocolHandlers,
		allowMethod:        sortedAllowMethodValue(protocolHandlers),
		acceptPost:         sortedAcceptPostValue(protocolHandlers),
		cors:               buildCorsPolicy(config.Cors, protocolHandlers),
	}
	hdl.processImplementation(getIdentifier(config.Group, config.Version), implementation)

	return hdl
}

func generateClientStreamHandlerFunc(
	procedure string,
	streamFunc func(context.Context, *ClientStream) (*Response, error),
	interceptor Interceptor,
) StreamingHandlerFunc {
	implementation := func(ctx context.Context, conn StreamingHandlerConn) error {
		stream := &ClientStream{conn: conn}
		ctx = newHandlerContext(ctx, conn)
		res, err := streamFunc(ctx, stream)

		if outgoingData := ExtractFromOutgoingContext(ctx); outgoingData != nil {
			mergeHeaders(conn.ResponseTrailer(), outgoingData)
		}

		if err != nil {
			return err
		}
		if res == nil {
			// This is going to panic during serialization. Debugging is much easier
			// if we panic here instead, so we can include the procedure name.
			panic(fmt.Sprintf("%s returned nil *triple.Response and nil error", procedure)) //nolint: forbidigo
		}

		mergeHeaders(conn.ResponseTrailer(), res.trailer)
		if len(res.header) > 0 {
			if err := SetHeader(ctx, res.header); err != nil {
				return err
			}
		}
		return conn.Send(res.Msg)
	}
	return wrapStreamingHandler(implementation, interceptor)
}

// NewServerStreamHandler constructs a [Handler] for a server streaming procedure.
func NewServerStreamHandler(
	procedure string,
	reqInitFunc func() any,
	streamFunc func(context.Context, *Request, *ServerStream) error,
	options ...HandlerOption,
) *Handler {
	config := newHandlerConfig(procedure, options)
	implementation := generateServerStreamHandlerFunc(procedure, reqInitFunc, streamFunc, config.Interceptor)
	protocolHandlers := config.newProtocolHandlers(StreamTypeServer)

	hdl := &Handler{
		codecResources:     config.CodecResources,
		serializationOwner: config.SerializationOwner,
		spec:               config.newSpec(StreamTypeServer),
		implementations:    make(map[string]StreamingHandlerFunc, defaultImplementationsSize),
		protocolHandlers:   protocolHandlers,
		allowMethod:        sortedAllowMethodValue(protocolHandlers),
		acceptPost:         sortedAcceptPostValue(protocolHandlers),
		cors:               buildCorsPolicy(config.Cors, protocolHandlers),
	}
	hdl.processImplementation(getIdentifier(config.Group, config.Version), implementation)

	return hdl
}

func generateServerStreamHandlerFunc(
	procedure string,
	reqInitFunc func() any,
	streamFunc func(context.Context, *Request, *ServerStream) error,
	interceptor Interceptor,
) StreamingHandlerFunc {
	implementation := func(ctx context.Context, conn StreamingHandlerConn) error {
		req := reqInitFunc()
		if err := conn.Receive(req); err != nil {
			return err
		}
		ctx = newHandlerContext(ctx, conn)
		err := streamFunc(
			ctx,
			&Request{
				Msg:    req,
				spec:   conn.Spec(),
				peer:   conn.Peer(),
				header: conn.RequestHeader(),
			},
			&ServerStream{conn: conn},
		)
		if err != nil {
			return err
		}
		if outgoingData := ExtractFromOutgoingContext(ctx); outgoingData != nil {
			mergeHeaders(conn.ResponseTrailer(), outgoingData)
		}
		return nil
	}
	return wrapStreamingHandler(implementation, interceptor)
}

// NewBidiStreamHandler constructs a [Handler] for a bidirectional streaming procedure.
func NewBidiStreamHandler(
	procedure string,
	streamFunc func(context.Context, *BidiStream) error,
	options ...HandlerOption,
) *Handler {
	config := newHandlerConfig(procedure, options)
	implementation := generateBidiStreamHandlerFunc(procedure, streamFunc, config.Interceptor)
	protocolHandlers := config.newProtocolHandlers(StreamTypeBidi)

	hdl := &Handler{
		codecResources:     config.CodecResources,
		serializationOwner: config.SerializationOwner,
		spec:               config.newSpec(StreamTypeBidi),
		implementations:    make(map[string]StreamingHandlerFunc, defaultImplementationsSize),
		protocolHandlers:   protocolHandlers,
		allowMethod:        sortedAllowMethodValue(protocolHandlers),
		acceptPost:         sortedAcceptPostValue(protocolHandlers),
		cors:               buildCorsPolicy(config.Cors, protocolHandlers),
	}
	hdl.processImplementation(getIdentifier(config.Group, config.Version), implementation)

	return hdl
}

func generateBidiStreamHandlerFunc(
	procedure string,
	streamFunc func(context.Context, *BidiStream) error,
	interceptor Interceptor,
) StreamingHandlerFunc {
	implementation := func(ctx context.Context, conn StreamingHandlerConn) error {
		ctx = newHandlerContext(ctx, conn)
		err := streamFunc(ctx, &BidiStream{conn: conn})
		if err != nil {
			return err
		}
		if outgoingData := ExtractFromOutgoingContext(ctx); outgoingData != nil {
			mergeHeaders(conn.ResponseTrailer(), outgoingData)
		}
		return nil
	}
	return wrapStreamingHandler(implementation, interceptor)
}

func (h *Handler) processImplementation(identifier string, implementation StreamingHandlerFunc) {
	h.implementations[identifier] = implementation
	if h.variants == nil {
		h.variants = make(map[string]*Handler, defaultImplementationsSize)
	}
	h.variants[identifier] = h
}

// newHandlerRouter holds no service implementation or plugin binding itself.
// Retiring its variants must allow the service's complete context to be freed.
func newHandlerRouter(next *Handler) *Handler {
	config := newHandlerConfig(next.spec.Procedure, nil)
	protocols := config.newProtocolHandlers(next.spec.StreamType)
	// Preflights carry header names, not service group/version values. Keep
	// the procedure's original CORS policy as independent routing metadata,
	// matching the historical first-registration policy without retaining the
	// originating handler or its plugin instances.
	router := &Handler{spec: next.spec, variants: make(map[string]*Handler), protocolHandlers: protocols, allowMethod: sortedAllowMethodValue(protocols), acceptPost: sortedAcceptPostValue(protocols), cors: buildCorsPolicy(next.cors, next.protocolHandlers)}
	router.replaceVariants(next)
	return router
}

// replaceVariants publishes newly constructed contexts without mutating views
// already captured by in-flight calls.
func (h *Handler) replaceVariants(next *Handler) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for identifier := range next.implementations {
		h.variants[identifier] = next
	}
}

// ServeHTTP implements [http.Handler].
func (h *Handler) ServeHTTP(responseWriter http.ResponseWriter, request *http.Request) {
	// Preflight has no actual group/version values, even when a default
	// variant exists. Resolve its procedure policy before selecting a variant.
	if request.Method == http.MethodOptions && request.Header.Get(corsRequestMethod) != "" {
		h.serveHTTP(responseWriter, request, nil)
		return
	}
	identifier := getIdentifier(request.Header.Get(tripleServiceGroup), request.Header.Get(tripleServiceVersion))
	h.mu.RLock()
	selected := h.variants[identifier]
	h.mu.RUnlock()
	if selected == nil {
		// Preserve protocol-native unimplemented errors without acquiring a codec
		// owner from an unrelated (possibly retired) group.
		h.serveHTTP(responseWriter, request, nil)
		return
	}
	selected.serveHTTP(responseWriter, request, selected.implementations[identifier])
}

func (h *Handler) serveHTTP(responseWriter http.ResponseWriter, request *http.Request, implementation StreamingHandlerFunc) {
	if implementation != nil && h.codecResources != nil {
		if !h.codecResources.Begin() {
			http.Error(responseWriter, "serialization runtime closed", http.StatusServiceUnavailable)
			return
		}
		defer h.codecResources.End()
	}
	// We don't need to defer functions  to close the request body or read to
	// EOF: the stream we construct later on already does that, and we only
	// return early when dealing with misbehaving clients. In those cases, it's
	// okay if we can't re-use the connection.
	isBidi := (h.spec.StreamType & StreamTypeBidi) == StreamTypeBidi
	if isBidi && request.ProtoMajor < 2 {
		// Clients coded to expect full-duplex connections may hang if they've
		// mistakenly negotiated HTTP/1.1. To unblock them, we must close the
		// underlying TCP connection.
		responseWriter.Header().Set("Connection", "close")
		responseWriter.WriteHeader(http.StatusHTTPVersionNotSupported)
		return
	}

	// Apply CORS policy before protocol negotiation.
	if h.cors != nil {
		if h.handleCORS(responseWriter, request) {
			return
		}
	}

	// Filter protocol handlers by HTTP method before inspecting the payload.
	var protocolHandlers []protocolHandler
	for _, handler := range h.protocolHandlers {
		if _, ok := handler.Methods()[request.Method]; ok {
			protocolHandlers = append(protocolHandlers, handler)
		}
	}

	if len(protocolHandlers) == 0 {
		responseWriter.Header().Set("Allow", h.allowMethod)
		responseWriter.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	contentType := canonicalizeContentType(getHeaderCanonical(request.Header, headerContentType))

	// Select the protocol handler that can decode this content type.
	var protocolHdl protocolHandler
	for _, handler := range protocolHandlers {
		if handler.CanHandlePayload(request, contentType) {
			protocolHdl = handler
			break
		}
	}
	if protocolHdl == nil {
		responseWriter.Header().Set("Accept-Post", h.acceptPost)
		responseWriter.WriteHeader(http.StatusUnsupportedMediaType)
		return
	}

	// Establish a stream and serve the RPC.
	setHeaderCanonical(request.Header, headerContentType, contentType)
	// Derive the request context and deadline from the selected protocol handler.
	ctx, cancel, timeoutErr := protocolHdl.SetTimeout(request) //nolint: contextcheck
	if timeoutErr != nil {
		ctx = request.Context()
	}
	if cancel != nil {
		defer cancel()
	}
	// Create the protocol stream that owns request consumption and response writes.
	connCloser, ok := protocolHdl.NewConn(
		responseWriter,
		request.WithContext(ctx),
	)
	if !ok {
		// Failed to create stream, usually because client used an unknown
		// compression algorithm. Nothing further to do.
		return
	}
	if timeoutErr != nil {
		_ = connCloser.Close(timeoutErr)
		return
	}

	// Select the group/version implementation and invoke it on the protocol stream.
	svcGroup := request.Header.Get(tripleServiceGroup)
	svcVersion := request.Header.Get(tripleServiceVersion)
	// TODO(DMwangnima): inspect ok
	if implementation == nil {
		_ = connCloser.Close(errorf(CodeUnimplemented, "no implementation found for service group %s and service version %s", svcGroup, svcVersion))
		return
	}
	_ = connCloser.Close(implementation(ctx, connCloser))
}

type handlerConfig struct {
	SerializationOwner          *serialization.Resources
	CodecResources              *serialization.Resources
	CompressionPools            map[string]*compressionPool
	CompressionNames            []string
	Codecs                      map[string]Codec
	FallbackCodecName           string
	InnerCodecs                 map[string]Codec
	MessageCodecs               map[string]Codec
	CompressMinBytes            int
	CompressAcceptedResponses   bool
	Interceptor                 Interceptor
	Procedure                   string
	HandleGRPC                  bool
	RequireTripleProtocolHeader bool
	IdempotencyLevel            IdempotencyLevel
	BufferPool                  *bufferPool
	ReadMaxBytes                int
	SendMaxBytes                int
	StreamSendTimeout           time.Duration
	Group                       string
	Version                     string
	Cors                        *CorsConfig
}

func newHandlerConfig(procedure string, options []HandlerOption) *handlerConfig {
	protoPath := extractProtoPath(procedure)
	config := handlerConfig{
		Procedure:        protoPath,
		CompressionPools: make(map[string]*compressionPool),
		Codecs:           make(map[string]Codec),
		HandleGRPC:       true,
		BufferPool:       newBufferPool(),
	}
	withProtoBinaryCodec().applyToHandler(&config)
	withProtoJSONCodecs().applyToHandler(&config)
	withHessian2Codec().applyToHandler(&config)
	withMsgPackCodec().applyToHandler(&config)
	withGzip().applyToHandler(&config)
	for _, opt := range options {
		opt.applyToHandler(&config)
	}
	return &config
}

func (c *handlerConfig) newSpec(streamType StreamType) Spec {
	return Spec{
		Procedure:        c.Procedure,
		StreamType:       streamType,
		IdempotencyLevel: c.IdempotencyLevel,
	}
}

func (c *handlerConfig) newProtocolHandlers(streamType StreamType) []protocolHandler {
	// Build protocol candidates for this stream type.
	var protocols []protocol
	if streamType == StreamTypeUnary {
		protocols = append(protocols, &protocolTriple{})
	}
	if c.HandleGRPC {
		protocols = append(protocols, &protocolGRPC{})
	}
	handlers := make([]protocolHandler, 0, len(protocols))
	// Create read-only codec and compressor views shared by protocol handlers.
	compressors := newReadOnlyCompressionPools(
		c.CompressionPools,
		c.CompressionNames,
	)
	codecs := newReadOnlyCodecs(c.Codecs)

	for _, protocol := range protocols {
		handlers = append(handlers, protocol.NewHandler(&protocolHandlerParams{
			Spec:              c.newSpec(streamType),
			Codecs:            codecs,
			CompressionPools:  compressors,
			FallbackCodecName: c.FallbackCodecName,
			InnerCodecs:       c.InnerCodecs, MessageCodecs: c.MessageCodecs,
			// Config content
			CompressMinBytes:            c.CompressMinBytes,
			CompressAcceptedResponses:   c.CompressAcceptedResponses,
			BufferPool:                  c.BufferPool,
			ReadMaxBytes:                c.ReadMaxBytes,
			SendMaxBytes:                c.SendMaxBytes,
			StreamSendTimeout:           c.StreamSendTimeout,
			RequireTripleProtocolHeader: c.RequireTripleProtocolHeader,
			IdempotencyLevel:            c.IdempotencyLevel,
		}))
	}
	return handlers
}

func getIdentifier(group, version string) string {
	return group + "/" + version
}

// handleCORS processes CORS requests. Returns true if the request was handled and processing should stop.
func (h *Handler) handleCORS(w http.ResponseWriter, r *http.Request) bool {
	if h.cors == nil {
		return false
	}

	// Handle preflight requests
	if r.Method == http.MethodOptions && r.Header.Get(corsRequestMethod) != "" {
		return h.cors.handlePreflight(w, r)
	}

	// Handle normal requests with Origin header
	origin := r.Header.Get(corsOrigin)
	if origin == "" {
		return false
	}

	if !h.cors.matchOrigin(origin) {
		w.Header().Add(corsVary, corsOrigin)
		w.WriteHeader(http.StatusForbidden)
		return true
	}

	h.cors.addCORSHeaders(w, r)
	return false
}
