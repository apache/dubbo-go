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
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"time"
)

import (
	hessian "github.com/apache/dubbo-go-hessian2"

	"github.com/dubbogo/gost/log/logger"

	perrors "github.com/pkg/errors"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/rpcerror"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/dubbo/impl"
	invct "dubbo.apache.org/dubbo-go/v3/protocol/invocation"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
	"dubbo.apache.org/dubbo-go/v3/remoting"
	"dubbo.apache.org/dubbo-go/v3/serialization"
)

// SerialID serial ID
type SerialID byte

func init() {
	codec := &DubboCodec{}
	remoting.RegistryCodec("dubbo", codec)
	remoting.MustRegisterCodec(remoting.CodecRegistration{Protocol: "dubbo", Name: "dubbo", New: newConfiguredDubboCodec})
}

// DubboCodec  implements remoting.Codec
type DubboCodec struct {
	resources      *serialization.Resources
	serializers    map[byte]impl.Serializer
	names          map[string]byte
	selectedID     byte
	sendSerializer impl.Serializer
}

// EncodeRequest encodes request for transport
func (c *DubboCodec) EncodeRequest(request *remoting.Request) (*bytes.Buffer, error) {
	if c.resources.HasClosers() {
		if !c.resources.Begin() {
			return nil, fmt.Errorf("dubbo codec is closed")
		}
		defer c.resources.End()
	}
	if request.Event {
		return c.encodeHeartbeatRequest(request)
	}

	invoc, ok := request.Data.(*base.Invocation)
	if !ok {
		err := fmt.Errorf("encode request failed for parameter type :%+v", request)
		logger.Errorf("[Dubbo][Codec] decode failed, err=%v", err)
		return nil, err
	}
	invocation := *invoc

	svc := impl.Service{}
	svc.Path = invocation.GetAttachmentWithDefaultValue(constant.PathKey, "")
	svc.Interface = invocation.GetAttachmentWithDefaultValue(constant.InterfaceKey, "")
	svc.Version = invocation.GetAttachmentWithDefaultValue(constant.VersionKey, "")
	svc.Group = invocation.GetAttachmentWithDefaultValue(constant.GroupKey, "")
	svc.Method = invocation.MethodName()
	timeout, err := strconv.Atoi(invocation.GetAttachmentWithDefaultValue(constant.TimeoutKey, strconv.Itoa(constant.DefaultRemotingTimeout)))
	if err != nil {
		// it will be wrapped in readwrite.Write .
		return nil, perrors.WithStack(err)
	}
	svc.Timeout = time.Duration(timeout) * time.Millisecond

	header := impl.DubboHeader{}
	serialization := invocation.GetAttachmentWithDefaultValue(constant.SerializationKey, constant.Hessian2Serialization)
	if c.serializers != nil {
		header.SerialID = c.selectedID
	} else if serialization == constant.ProtobufSerialization {
		header.SerialID = constant.SProto
	} else {
		header.SerialID = constant.SHessian2
	}

	header.ID = request.ID
	if request.TwoWay {
		header.Type = impl.PackageRequest_TwoWay
	} else {
		header.Type = impl.PackageRequest
	}

	pkg := &impl.DubboPackage{
		Header:  header,
		Service: svc,
		Body:    impl.NewRequestPayload(invocation.Arguments(), invocation.Attachments()),
		Err:     nil,
		Codec:   c.newPackage(nil).Codec,
	}

	if err := c.loadSerializer(pkg); err != nil {
		return nil, perrors.WithStack(err)
	}

	return pkg.Marshal()
}

// encode heartbeat request
func (c *DubboCodec) encodeHeartbeatRequest(request *remoting.Request) (*bytes.Buffer, error) {
	header := impl.DubboHeader{
		Type:     impl.PackageHeartbeat,
		SerialID: c.heartbeatID(),
		ID:       request.ID,
	}

	pkg := &impl.DubboPackage{
		Header:  header,
		Service: impl.Service{},
		Body:    impl.NewRequestPayload([]any{}, nil),
		Err:     nil,
		Codec:   c.newPackage(nil).Codec,
	}

	if err := c.loadSerializer(pkg); err != nil {
		return nil, err
	}
	return pkg.Marshal()
}

// EncodeResponse encodes response
func (c *DubboCodec) EncodeResponse(response *remoting.Response) (*bytes.Buffer, error) {
	if c.resources.HasClosers() {
		if !c.resources.Begin() {
			return nil, fmt.Errorf("dubbo codec is closed")
		}
		defer c.resources.End()
	}
	ptype := impl.PackageResponse
	if response.IsHeartbeat() {
		ptype = impl.PackageHeartbeat
	}
	resp := &impl.DubboPackage{
		Header: impl.DubboHeader{
			SerialID:       response.SerialID,
			Type:           ptype,
			ID:             response.ID,
			ResponseStatus: response.Status,
		},
	}
	if !response.IsHeartbeat() {
		rpcResult, err := rpcResultFromResponse(response.Result)
		if err != nil {
			return nil, err
		}
		payload := &impl.ResponsePayload{
			RspObj:      rpcResult.Rest,
			Exception:   rpcResult.Err,
			Attachments: rpcResult.Attrs,
		}
		// Only doHandleRequest creates a serviceError, at the top level of the
		// result, so a direct type assertion is enough and an errors.As would
		// also match one wrapped by some other path.
		if se, ok := rpcResult.Err.(*serviceError); ok {
			resp.Header.ResponseStatus = impl.Response_SERVICE_ERROR
			payload.Exception = se.cause
		}
		resp.Body = payload
	}

	codec := c.newPackage(nil).Codec
	if c.serializers != nil {
		serializer, ok := c.serializers[resp.Header.SerialID]
		if !ok {
			return nil, fmt.Errorf("unsupported response serialization ID %d", resp.Header.SerialID)
		}
		codec.SetSerializer(serializer)
	}

	pkg, err := codec.Encode(*resp)
	if err != nil {
		return nil, perrors.WithStack(err)
	}

	return bytes.NewBuffer(pkg), nil
}

// serviceError is a provider failure that Java Dubbo throws out of the filter
// chain, such as an ExecuteLimitFilter rejection. The codec writes it as a
// SERVICE_ERROR response whose body is a string, as Java's
// HeaderExchangeHandler does, so Java consumers fail over to another provider.
// The string is the error text only; Java writes StringUtils.toString of the
// exception, with its class name and stack trace.
type serviceError struct{ cause error }

func (e *serviceError) Error() string { return e.cause.Error() }
func (e *serviceError) Unwrap() error { return e.cause }

func rpcResultFromResponse(value any) (result.RPCResult, error) {
	switch rpcResult := value.(type) {
	case result.RPCResult:
		return rpcResult, nil
	case *result.RPCResult:
		if rpcResult == nil {
			return result.RPCResult{}, errors.New("dubbo response result is a nil *result.RPCResult")
		}
		return *rpcResult, nil
	default:
		return result.RPCResult{}, fmt.Errorf("dubbo response result has unexpected type %T", value)
	}
}

// Decode data, including request and response.
func (c *DubboCodec) Decode(data []byte) (*remoting.DecodeResult, int, error) {
	if c.resources.HasClosers() {
		if !c.resources.Begin() {
			return nil, 0, fmt.Errorf("dubbo codec is closed")
		}
		defer c.resources.End()
	}
	dataLen := len(data)
	if dataLen < impl.HEADER_LENGTH { // check whether header bytes is enough or not
		return nil, 0, nil
	}

	// Limit the reader's copy to the first frame. Keep only the header for partial frames.
	frameLen := impl.HEADER_LENGTH + uint64(binary.BigEndian.Uint32(data[12:]))
	if frameLen > uint64(dataLen) {
		frameLen = impl.HEADER_LENGTH
	}
	data = data[:frameLen]

	if c.isRequest(data) {
		req, length, err := c.decodeRequest(data)
		if err != nil {
			return nil, length, perrors.WithStack(err)
		}
		if req == ((*remoting.Request)(nil)) {
			return nil, length, err
		}
		return &remoting.DecodeResult{IsRequest: true, Result: req}, length, perrors.WithStack(err)
	}

	rsp, length, err := c.decodeResponse(data)
	if err != nil {
		return nil, length, perrors.WithStack(err)
	}
	if rsp == ((*remoting.Response)(nil)) {
		return nil, length, err
	}
	return &remoting.DecodeResult{IsRequest: false, Result: rsp}, length, perrors.WithStack(err)
}

func (c *DubboCodec) isRequest(data []byte) bool {
	return data[2]&byte(0x80) != 0x00
}

// decode request
func (c *DubboCodec) decodeRequest(data []byte) (*remoting.Request, int, error) {
	var request *remoting.Request
	buf := bytes.NewBuffer(data)
	pkg := c.newPackage(buf)
	pkg.SetBody(make([]any, 7))
	err := pkg.Unmarshal()
	if err != nil {
		if errors.Is(err, hessian.ErrHeaderNotEnough) { // this is impossible, as dubbo_codec.go:DubboCodec::Decode() line 167
			return nil, 0, nil
		}
		if errors.Is(err, hessian.ErrBodyNotEnough) {
			return nil, hessian.HEADER_LENGTH + pkg.GetBodyLen(), nil
		}
		logger.Errorf("[Dubbo][Codec] pkg.Unmarshal failed, dataLen=%d, err=%v", buf.Len(), err)

		return request, 0, perrors.WithStack(err)
	}
	request = &remoting.Request{
		ID:       pkg.Header.ID,
		SerialID: pkg.Header.SerialID,
		TwoWay:   pkg.Header.Type&impl.PackageRequest_TwoWay != 0x00,
		Event:    pkg.Header.Type&impl.PackageHeartbeat != 0x00,
	}
	if (pkg.Header.Type & impl.PackageHeartbeat) == 0x00 {
		// convert params of request
		req := pkg.Body.(map[string]any)

		// invocation := request.Data.(*invocation.RPCInvocation)
		var methodName string
		var args []any
		attachments := make(map[string]any)
		if req[impl.DubboVersionKey] != nil {
			// dubbo version
			request.Version = req[impl.DubboVersionKey].(string)
		}
		// path
		attachments[constant.PathKey] = pkg.Service.Path
		// version
		attachments[constant.VersionKey] = pkg.Service.Version
		// method
		methodName = pkg.Service.Method
		args = req[impl.ArgsKey].([]any)
		attachments = req[impl.AttachmentsKey].(map[string]any)
		invoc := invct.NewRPCInvocationWithOptions(invct.WithAttachments(attachments),
			invct.WithArguments(args), invct.WithMethodName(methodName))
		request.Data = invoc

	}
	return request, hessian.HEADER_LENGTH + pkg.Header.BodyLen, nil
}

// decode response
func (c *DubboCodec) decodeResponse(data []byte) (*remoting.Response, int, error) {
	buf := bytes.NewBuffer(data)
	pkg := c.newPackage(buf)
	err := pkg.Unmarshal()
	if err != nil {
		// if the data is very big, so the receive need much times.
		if errors.Is(err, hessian.ErrHeaderNotEnough) { // this is impossible, as dubbo_codec.go:DubboCodec::Decode() line 167
			return nil, 0, nil
		}
		if errors.Is(err, hessian.ErrBodyNotEnough) {
			return nil, hessian.HEADER_LENGTH + pkg.GetBodyLen(), nil
		}

		logger.Warnf("[Dubbo][Codec] pkg.Unmarshal failed, dataLen=%d, err=%v", buf.Len(), err)
		if pkg.Codec.HasResponseHeader() {
			err = &remoting.ResponseDecodeError{RequestID: pkg.Header.ID, Cause: err}
		}
		return nil, 0, perrors.WithStack(err)
	}
	response := &remoting.Response{
		ID: pkg.Header.ID,
		// Version:  pkg.Header.,
		SerialID: pkg.Header.SerialID,
		Status:   pkg.Header.ResponseStatus,
		Event:    (pkg.Header.Type & impl.PackageHeartbeat) != 0,
	}
	var pkgerr error
	if pkg.Header.Type&impl.PackageHeartbeat != 0x00 {
		if pkg.Header.Type&impl.PackageResponse != 0x00 {
			logger.Debugf("[Dubbo][Codec] get rpc heartbeat response, header=%#v, body=%#v", pkg.Header, pkg.Body)
			if pkg.Err != nil {
				logger.Errorf("[Dubbo][Codec] rpc heartbeat response, err=%v", pkg.Err)
				pkgerr = pkg.Err
			}
		} else {
			logger.Debugf("[Dubbo][Codec] get rpc heartbeat request, header=%#v, service=%#v, body=%#v", pkg.Header, pkg.Service, pkg.Body)
			response.Status = hessian.Response_OK
			// reply(session, p, hessian.PackageHeartbeat)
		}
		return response, hessian.HEADER_LENGTH + pkg.Header.BodyLen, pkgerr
	}
	logger.Debugf("[Dubbo][Codec] get rpc response, header=%#v, body=%#v", pkg.Header, pkg.Body)
	rpcResult := &result.RPCResult{}
	response.Result = rpcResult
	if pkg.Header.Type&impl.PackageRequest == 0x00 {
		if pkg.Err != nil {
			rpcResult.Err = pkg.Err
		} else if pkg.Body.(*impl.ResponsePayload).Exception != nil {
			// Keep the decoded exception as is: sync results and async callbacks
			// may assert its concrete type. The category travels separately.
			rpcResult.Err = pkg.Body.(*impl.ResponsePayload).Exception
			response.Error = rpcResult.Err
			response.Kind = responseExceptionKind(response.Status)
		}
		rpcResult.Attrs = pkg.Body.(*impl.ResponsePayload).Attachments
		rpcResult.Rest = pkg.Body.(*impl.ResponsePayload).RspObj
	}

	return response, hessian.HEADER_LENGTH + pkg.Header.BodyLen, nil
}

func (c *DubboCodec) loadSerializer(p *impl.DubboPackage) error {
	if c.serializers == nil {
		return impl.LoadSerializer(p)
	}
	serializer, ok := c.serializers[p.Header.SerialID]
	if p.Header.SerialID == c.selectedID {
		serializer, ok = c.sendSerializer, true
	}
	if !ok {
		return fmt.Errorf("unsupported serialization ID %d", p.Header.SerialID)
	}
	p.SetSerializer(serializer)
	return nil
}
func (c *DubboCodec) heartbeatID() byte {
	if c.selectedID != 0 {
		return c.selectedID
	}
	return constant.SHessian2
}

func (c *DubboCodec) Close() error { return c.resources.Close() }

func (c *DubboCodec) newPackage(data *bytes.Buffer) *impl.DubboPackage {
	if c.serializers == nil {
		return impl.NewDubboPackage(data)
	}
	return impl.NewDubboPackageWithSerializers(data, c.serializers)
}

// responseExceptionKind returns the failure kind declared by the status of a
// Dubbo response that carries an exception. The kind is reported to metrics
// through remoting.Response.Kind, so the decoded exception itself is unchanged.
//
// Java consumers turn every status other than OK, the timeouts and
// SERIALIZATION_ERROR into RpcException.NETWORK_EXCEPTION, which MetricsSupport
// counts as a network failure. The mapping follows that where the status names
// no more precise category:
//   - OK with an exception payload (RESPONSE_WITH_EXCEPTION) is thrown by the
//     provider application: business.
//   - CLIENT_TIMEOUT / SERVER_TIMEOUT: timeout.
//   - SERIALIZATION_ERROR: codec, as Java's SERIALIZATION_EXCEPTION.
//   - SERVICE_ERROR and SERVER_THREADPOOL_EXHAUSTED_ERROR: network, as in Java.
//     SERVICE_ERROR covers any provider framework failure thrown before the
//     application result exists, such as an execute limit rejection, an invalid
//     token or a missing exporter, not only limits.
//
// Deliberate deviations from Java, which counts all of these as network:
//   - BAD_REQUEST / BAD_RESPONSE: codec, because the peer failed to decode the
//     request or encode the response.
//   - SERVICE_NOT_FOUND: service unavailable.
//   - SERVER_ERROR, CLIENT_ERROR and unknown statuses: unclassified.
func responseExceptionKind(status uint8) rpcerror.Kind {
	switch status {
	case impl.Response_OK:
		return rpcerror.KindBusiness
	case impl.Response_CLIENT_TIMEOUT, impl.Response_SERVER_TIMEOUT:
		return rpcerror.KindTimeout
	case impl.Response_SERVICE_NOT_FOUND:
		return rpcerror.KindServiceUnavailable
	case impl.Response_SERIALIZATION_ERROR, impl.Response_BAD_REQUEST, impl.Response_BAD_RESPONSE:
		return rpcerror.KindCodec
	case impl.Response_SERVICE_ERROR, impl.Response_SERVER_THREADPOOL_EXHAUSTED_ERROR:
		return rpcerror.KindNetwork
	default:
		return rpcerror.KindUnknown
	}
}
