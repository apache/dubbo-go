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
	"errors"
	"net/http"
)

import (
	"github.com/dubbogo/gost/log/logger"

	"github.com/dubbogo/grpc-go"
	"github.com/dubbogo/grpc-go/metadata"
	"github.com/dubbogo/grpc-go/status"

	"github.com/golang/protobuf/proto"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	dubbo_protocol "dubbo.apache.org/dubbo-go/v3/protocol/result"
)

type MethodHandler func(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error)

type tripleCompatInterceptor struct {
	spec        Spec
	peer        Peer
	header      http.Header
	procedure   string
	interceptor Interceptor
}

// be compatible with old triple-gen code
func (t *tripleCompatInterceptor) compatUnaryServerInterceptor(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	request := NewRequest(req)
	request.spec = t.spec
	request.peer = t.peer
	request.header = t.header

	unaryFunc := func(ctx context.Context, request AnyRequest) (AnyResponse, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		typed, ok := request.(*Request)
		if !ok {
			return nil, errorf(CodeInternal, "unexpected handler request type %T", request)
		}
		dubbo3RespRaw, err := handler(ctx, typed.Any())
		if dubbo3RespRaw == nil && err == nil {
			logger.Errorf("[Triple][Handler] procedure %s unexpectedly returned both nil response and nil error, which should not happen", t.procedure)
			return nil, errorf(CodeInternal, "Procedure %s unexpectedly returned both nil response and nil error, which should not happen", t.procedure)
		}
		dubbo3Resp, ok := dubbo3RespRaw.(*dubbo_protocol.RPCResult)
		if !ok {
			logger.Errorf("[Triple][Handler] procedure %s returned an unexpected response type, expected *dubbo_protocol.RPCResult, but got %T", t.procedure, dubbo3RespRaw)
			return nil, errorf(CodeInternal, "Procedure %s returned an unexpected response type. Expected *dubbo_protocol.RPCResult, but got %T", t.procedure, dubbo3RespRaw)
		}
		dubbo3Err, ok := compatError(err)
		if ok {
			err = dubbo3Err
		}
		// todo(DMwangnima): expose API for users to write response headers and trailers
		resp := NewResponse(dubbo3Resp.Rest)
		trailer := make(http.Header)
		for key, valRaw := range dubbo3Resp.Attachments() {
			switch valRaw := valRaw.(type) {
			case string:
				trailer[key] = []string{valRaw}
			case []string:
				trailer[key] = valRaw
			default:
				logger.Warnf("[Triple][Handler] procedure %s skips unsupported trailer attachment %s with value type %T", t.procedure, key, valRaw)
			}
		}
		resp.trailer = trailer
		return resp, err
	}

	if t.interceptor != nil {
		unaryFunc = t.interceptor.WrapUnaryHandler(unaryFunc)
	}

	return unaryFunc(ctx, request)
}

func NewCompatUnaryHandler(
	procedure string,
	method string,
	srv any,
	unary MethodHandler,
	options ...HandlerOption,
) *Handler {
	config := newHandlerConfig(procedure, options)
	implementation := generateCompatUnaryHandlerFunc(procedure, method, srv, unary, config.Interceptor)
	protocolHandlers := config.newProtocolHandlers(StreamTypeUnary)

	hdl := &Handler{
		codecResources:   config.CodecResources,
		spec:             config.newSpec(StreamTypeUnary),
		implementations:  make(map[string]StreamingHandlerFunc, defaultImplementationsSize),
		protocolHandlers: protocolHandlers,
		allowMethod:      sortedAllowMethodValue(protocolHandlers),
		acceptPost:       sortedAcceptPostValue(protocolHandlers),
	}
	hdl.processImplementation(getIdentifier(config.Group, config.Version), implementation)

	return hdl
}

func generateCompatUnaryHandlerFunc(
	procedure string,
	method string,
	srv any,
	unary MethodHandler,
	interceptor Interceptor,
) StreamingHandlerFunc {
	return func(ctx context.Context, conn StreamingHandlerConn) error {
		compatInterceptor := &tripleCompatInterceptor{
			spec:        conn.Spec(),
			peer:        conn.Peer(),
			header:      conn.RequestHeader(),
			procedure:   procedure,
			interceptor: interceptor,
		}
		decodeFunc := func(req any) error {
			if err := conn.Receive(req); err != nil {
				return err
			}
			return nil
		}
		ctx = metadata.NewIncomingContext(ctx, metadata.MD(conn.ExportableHeader()))
		// staticcheck error: SA1029. dubbo3 code needs to make use of "XXX_TRIPLE_GO_METHOD_NAME"
		//nolint:staticcheck
		ctx = context.WithValue(ctx, constant.TripleGoMethodName, method)
		// staticcheck error: SA1029. Stub code generated by protoc-gen-go-triple makes use of "XXX_TRIPLE_GO_INTERFACE_NAME" directly
		//nolint:staticcheck
		ctx = context.WithValue(ctx, constant.TripleGoInterfaceName, procedure)
		// todo(DMwangnima): deal with XXX_TRIPLE_GO_GENERIC_PAYLOAD
		respRaw, err := unary(srv, ctx, decodeFunc, compatInterceptor.compatUnaryServerInterceptor)
		if resp, ok := respRaw.(*Response); ok && resp != nil {
			// merge headers even on error, so response trailers such as the
			// graceful shutdown closing flag are still sent with the error
			mergeHeaders(conn.ResponseHeader(), resp.Header())
			mergeHeaders(conn.ResponseTrailer(), resp.Trailer())
		}
		if err != nil {
			return err
		}
		resp := respRaw.(*Response)
		return conn.Send(resp.Any())
	}
}

func compatError(err error) (*Error, bool) {
	if err == nil {
		return nil, false
	}
	s, ok := status.FromError(err)
	if !ok {
		return nil, false
	}

	triErr := NewError(Code(s.Code()), errors.New(s.Message()))
	for _, detail := range s.Details() {
		// dubbo3 detail use MessageV1, we need to convert it to MessageV2
		errDetail, e := NewErrorDetail(proto.MessageV2(detail.(proto.Message)))
		if e != nil {
			return nil, false
		}
		triErr.AddDetail(errDetail)
	}

	return triErr, ok
}
