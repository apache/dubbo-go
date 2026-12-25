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

package impl

import (
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
	"time"
)

import (
	hessian "github.com/apache/dubbo-go-hessian2"
	"github.com/apache/dubbo-go-hessian2/java_exception"

	"github.com/dubbogo/gost/log/logger"

	perrors "github.com/pkg/errors"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/protocol/dubbo/hessian2"
)

type HessianSerializer struct{}

func (h HessianSerializer) Marshal(p DubboPackage) ([]byte, error) {
	encoder := hessian.NewEncoder()
	if p.IsRequest() {
		return marshalRequest(encoder, p)
	}
	return marshalResponse(encoder, p)
}

func (h HessianSerializer) Unmarshal(input []byte, p *DubboPackage) error {
	if p.IsHeartBeat() {
		return nil
	}
	if p.IsRequest() {
		return unmarshalRequestBody(input, p)
	}
	return unmarshalResponseBody(input, p)
}

func marshalResponse(encoder *hessian.Encoder, p DubboPackage) ([]byte, error) {
	response := EnsureResponsePayload(p.Body)
	if err := encodeResponse(encoder, p, response); err != nil {
		return nil, err
	}
	bs := encoder.Buffer()
	// encNull
	bs = append(bs, byte('N'))
	return bs, nil
}

type valueEncoder interface{ Encode(any) error }
type valueDecoder interface{ Decode() (any, error) }

func encodeResponse(encoder valueEncoder, p DubboPackage, response *ResponsePayload) error {
	if p.Header.ResponseStatus != Response_OK {
		if response.Exception != nil {
			return encodeHessianValue(encoder, response.Exception.Error(), "response exception message")
		}
		return encodeHessianValue(encoder, response.RspObj, "response value")
	}
	if p.IsHeartBeat() {
		return encodeHessianValue(encoder, nil, "heartbeat response")
	}

	var version string
	if attachmentVersion, ok := response.Attachments[DUBBO_VERSION_KEY]; ok {
		version = attachmentVersion.(string)
	}
	withAttachments := isSupportResponseAttachment(version)
	resWithException, resValue, resNullValue := responseTypes(withAttachments)

	if err := encodeResponsePayload(encoder, response, resWithException, resValue, resNullValue); err != nil {
		return err
	}
	if withAttachments {
		return encodeHessianValue(encoder, response.Attachments, "response attachments")
	}
	return nil
}

func encodeResponsePayload(encoder valueEncoder, response *ResponsePayload, resWithException, resValue, resNullValue int32) error {
	if response.Exception != nil {
		return encodeExceptionResponse(encoder, response.Exception, resWithException)
	}
	if response.RspObj == nil {
		return encodeHessianValue(encoder, resNullValue, "null response type")
	}
	if err := encodeHessianValue(encoder, resValue, "response value type"); err != nil {
		return err
	}
	return encodeHessianValue(encoder, response.RspObj, "response value")
}

func responseTypes(withAttachments bool) (int32, int32, int32) {
	if withAttachments {
		return RESPONSE_WITH_EXCEPTION_WITH_ATTACHMENTS, RESPONSE_VALUE_WITH_ATTACHMENTS, RESPONSE_NULL_VALUE_WITH_ATTACHMENTS
	}
	return RESPONSE_WITH_EXCEPTION, RESPONSE_VALUE, RESPONSE_NULL_VALUE
}

func encodeResponseException(encoder valueEncoder, exception error) error {
	if generic, ok := encoder.(interface{ EncodeException(error) error }); ok {
		return generic.EncodeException(exception)
	}
	var value any
	switch ex := exception.(type) {
	case *hessian.GenericException:
		value = java_exception.NewDubboGenericException(ex.ExceptionClass, ex.ExceptionMessage)
	case hessian.GenericException:
		value = java_exception.NewDubboGenericException(ex.ExceptionClass, ex.ExceptionMessage)
	case java_exception.Throwabler:
		value = ex
	default:
		value = java_exception.NewRuntimeException(exception.Error())
	}
	return encodeHessianValue(encoder, value, "response exception")
}

func encodeExceptionResponse(encoder valueEncoder, exception error, responseType int32) error {
	if err := encodeHessianValue(encoder, responseType, "response exception type"); err != nil {
		return err
	}
	return encodeResponseException(encoder, exception)
}

func encodeHessianValue(encoder valueEncoder, value any, description string) error {
	if err := encoder.Encode(value); err != nil {
		return fmt.Errorf("failed to encode %s: %w", description, err)
	}
	return nil
}

func marshalRequest(encoder *hessian.Encoder, p DubboPackage) ([]byte, error) {
	if err := encodeRequest(encoder, p); err != nil {
		return nil, err
	}
	return encoder.Buffer(), nil
}
func encodeRequest(encoder valueEncoder, p DubboPackage) error {
	service := p.Service
	request := EnsureRequestPayload(p.Body)
	if err := encodeHessianValue(encoder, DEFAULT_DUBBO_PROTOCOL_VERSION, "dubbo protocol version"); err != nil {
		return err
	}
	if err := encodeHessianValue(encoder, service.Path, "service path"); err != nil {
		return err
	}
	if err := encodeHessianValue(encoder, service.Version, "service version"); err != nil {
		return err
	}
	if err := encodeHessianValue(encoder, service.Method, "service method"); err != nil {
		return err
	}

	args, ok := request.Params.([]any)

	if !ok {
		logger.Infof("[Dubbo] request args, params=%v", request.Params)
		return fmt.Errorf("@params is not of type: []any")
	}
	types, err := GetArgsTypeList(args)
	if err != nil {
		return fmt.Errorf(" PackRequest(args:%+v): %w", args, err)
	}
	err = encodeHessianValue(encoder, types, "argument types")
	if err != nil {
		return err
	}
	for _, v := range args {
		if e := encoder.Encode(v); e != nil {
			return fmt.Errorf("failed to encode argument: %v: %w", v, e)
		}
	}

	request.Attachments[PATH_KEY] = service.Path
	request.Attachments[VERSION_KEY] = service.Version
	if len(service.Group) > 0 {
		request.Attachments[GROUP_KEY] = service.Group
	}
	if len(service.Interface) > 0 {
		request.Attachments[INTERFACE_KEY] = service.Interface
	}
	if service.Timeout != 0 {
		request.Attachments[TIMEOUT_KEY] = strconv.Itoa(int(service.Timeout / time.Millisecond))
	}

	err = encoder.Encode(request.Attachments)
	return err
}

// https://github.com/apache/dubbo/blob/dubbo-2.7.1/dubbo-common/src/main/java/org/apache/dubbo/common/Version.java#L96
// isSupportResponseAttachment is for compatibility among some dubbo version
func isSupportResponseAttachment(version string) bool {
	if version == "" {
		return false
	}

	v := version2Int(version)
	if v == -1 {
		return false
	}

	if v >= 2001000 && v <= 2060200 { // 2.0.10 ~ 2.6.2
		return false
	}
	return v >= LOWEST_VERSION_FOR_RESPONSE_ATTACHMENT
}

func version2Int(version string) int {
	v := 0
	varr := strings.Split(version, ".")
	length := len(varr)
	for key, value := range varr {
		v0, err := strconv.Atoi(value)
		if err != nil {
			return -1
		}
		v += v0 * int(math.Pow10((length-key-1)*2))
	}
	if length == 3 {
		return v * 100
	}
	return v
}

func unmarshalRequestBody(body []byte, p *DubboPackage) error {
	return unmarshalRequestFrom(hessian.NewDecoder(body), p)
}
func unmarshalRequestFrom(decoder valueDecoder, p *DubboPackage) error {
	if p.Body == nil {
		p.SetBody(make([]any, 7))
	}
	var (
		err                                                     error
		dubboVersion, target, serviceVersion, method, argsTypes any
		args                                                    []any
	)
	req, ok := p.Body.([]any)
	if !ok {
		return fmt.Errorf("@reqObj is not of type: []any")
	}
	dubboVersion, err = decoder.Decode()
	if err != nil {
		return perrors.WithStack(err)
	}
	req[0] = dubboVersion

	target, err = decoder.Decode()
	if err != nil {
		return perrors.WithStack(err)
	}
	req[1] = target

	serviceVersion, err = decoder.Decode()
	if err != nil {
		return perrors.WithStack(err)
	}
	req[2] = serviceVersion

	method, err = decoder.Decode()
	if err != nil {
		return perrors.WithStack(err)
	}
	req[3] = method

	argsTypes, err = decoder.Decode()
	if err != nil {
		return perrors.WithStack(err)
	}
	req[4] = argsTypes

	descriptor, ok := argsTypes.(string)
	if !ok {
		return fmt.Errorf("invalid argument descriptor %T", argsTypes)
	}
	ats := hessian.DescRegex.FindAllString(descriptor, -1)
	var arg any
	for range ats {
		arg, err = decoder.Decode()
		if err != nil {
			return perrors.WithStack(err)
		}
		args = append(args, arg)
	}
	req[5] = args

	attachments, err := decoder.Decode()
	if err != nil {
		return perrors.WithStack(err)
	}

	if attachments == nil || attachments == "" {
		attachments = map[any]any{constant.InterfaceKey: target}
	}

	if v, ok := attachments.(map[any]any); ok {
		v[DUBBO_VERSION_KEY] = dubboVersion
		req[6] = ToMapStringInterface(v)
		return buildServerSidePackageBody(p)
	}
	return fmt.Errorf("get wrong attachments: %+v", attachments)
}

func unmarshalResponseBody(body []byte, p *DubboPackage) error {
	return unmarshalResponseFrom(hessian.NewDecoder(body), p)
}
func unmarshalResponseFrom(decoder valueDecoder, p *DubboPackage) error {
	rspType, err := decoder.Decode()
	if p.Body == nil {
		p.SetBody(&ResponsePayload{})
	}
	if err != nil {
		return perrors.WithStack(err)
	}
	response := EnsureResponsePayload(p.Body)

	switch rspType {
	case RESPONSE_WITH_EXCEPTION, RESPONSE_WITH_EXCEPTION_WITH_ATTACHMENTS:
		expt, err := decoder.Decode()
		if err != nil {
			return perrors.WithStack(err)
		}
		if rspType == RESPONSE_WITH_EXCEPTION_WITH_ATTACHMENTS {
			attachments, err := decoder.Decode()
			if err != nil {
				return perrors.WithStack(err)
			}
			if v, ok := attachments.(map[any]any); ok {
				atta := ToMapStringInterface(v)
				response.Attachments = atta
			} else {
				return fmt.Errorf("get wrong attachments: %+v", attachments)
			}
		}

		if g, ok := hessian.ToGenericException(expt); ok {
			response.Exception = g
		} else if e, ok := expt.(error); ok {
			response.Exception = e
		} else {
			response.Exception = fmt.Errorf("got exception: %+v", expt)
		}
		return nil

	case RESPONSE_VALUE, RESPONSE_VALUE_WITH_ATTACHMENTS:
		rsp, err := decoder.Decode()
		if err != nil {
			return perrors.WithStack(err)
		}
		if rspType == RESPONSE_VALUE_WITH_ATTACHMENTS {
			attachments, err := decoder.Decode()
			if err != nil {
				return perrors.WithStack(err)
			}
			if v, ok := attachments.(map[any]any); ok {
				atta := ToMapStringInterface(v)
				response.Attachments = atta
			} else {
				return fmt.Errorf("get wrong attachments: %+v", attachments)
			}
		}

		return perrors.WithStack(hessian2.ReflectResponse(rsp, response.RspObj))

	case RESPONSE_NULL_VALUE, RESPONSE_NULL_VALUE_WITH_ATTACHMENTS:
		if rspType == RESPONSE_NULL_VALUE_WITH_ATTACHMENTS {
			attachments, err := decoder.Decode()
			if err != nil {
				return perrors.WithStack(err)
			}
			if v, ok := attachments.(map[any]any); ok {
				atta := ToMapStringInterface(v)
				response.Attachments = atta
			} else {
				return fmt.Errorf("get wrong attachments: %+v", attachments)
			}
		}
		return nil
	}
	return nil
}

func buildServerSidePackageBody(pkg *DubboPackage) error {
	req := pkg.GetBody().([]any) // length of body should be 7
	if len(req) > 0 {
		var dubboVersion, argsTypes string
		var args []any
		var attachments map[string]any
		var ok bool
		svc := Service{}
		// The sender controls the type of every field on the wire, so check each
		// one before using it instead of letting a type assertion panic.
		if req[0] != nil {
			if dubboVersion, ok = req[0].(string); !ok {
				return fmt.Errorf("invalid Dubbo request field \"dubboVersion\": got %T, want string", req[0])
			}
		}
		if req[1] != nil {
			if svc.Path, ok = req[1].(string); !ok {
				return fmt.Errorf("invalid Dubbo request field \"path\": got %T, want string", req[1])
			}
		}
		if req[2] != nil {
			if svc.Version, ok = req[2].(string); !ok {
				return fmt.Errorf("invalid Dubbo request field \"version\": got %T, want string", req[2])
			}
		}
		if req[3] != nil {
			if svc.Method, ok = req[3].(string); !ok {
				return fmt.Errorf("invalid Dubbo request field \"method\": got %T, want string", req[3])
			}
		}
		if req[4] != nil {
			if argsTypes, ok = req[4].(string); !ok {
				return fmt.Errorf("invalid Dubbo request field \"argsTypes\": got %T, want string", req[4])
			}
		}
		if req[5] != nil {
			if args, ok = req[5].([]any); !ok {
				return fmt.Errorf("invalid Dubbo request field \"args\": got %T, want []any", req[5])
			}
		}
		if req[6] != nil {
			if attachments, ok = req[6].(map[string]any); !ok {
				return fmt.Errorf("invalid Dubbo request field \"attachments\": got %T, want map[string]any", req[6])
			}
		}
		if svc.Path == "" && attachments[constant.PathKey] != nil {
			if svc.Path, ok = attachments[constant.PathKey].(string); !ok {
				return fmt.Errorf("invalid Dubbo request field \"attachments.path\": got %T, want string", attachments[constant.PathKey])
			}
		}
		if v, exists := attachments[constant.InterfaceKey]; exists {
			if svc.Interface, ok = v.(string); !ok {
				return fmt.Errorf("invalid Dubbo request field \"attachments.interface\": got %T, want string", v)
			}
		} else {
			svc.Interface = svc.Path
		}
		if v := attachments[constant.GroupKey]; v != nil {
			if svc.Group, ok = v.(string); !ok {
				return fmt.Errorf("invalid Dubbo request field \"attachments.group\": got %T, want string", v)
			}
		}
		pkg.SetService(svc)
		pkg.SetBody(map[string]any{
			"dubboVersion": dubboVersion,
			"argsTypes":    argsTypes,
			"args":         args,
			"service":      common.ServiceMap.GetService(DUBBO, svc.Interface, svc.Group, svc.Version), // path as a key
			"attachments":  attachments,
		})
	}
	return nil
}

func GetArgsTypeList(args []any) (string, error) {
	var (
		typ   string
		types string
	)

	for i := range args {
		typ = getArgType(args[i])
		if typ == "" {
			return types, fmt.Errorf("cat not get arg %#v type", args[i])
		}
		if !strings.Contains(typ, ".") {
			types += typ
		} else if strings.Index(typ, "[") == 0 {
			types += strings.ReplaceAll(typ, ".", "/")
		} else {
			// java.util.List -> Ljava/util/List;
			types += "L" + strings.ReplaceAll(typ, ".", "/") + ";"
		}
	}

	return types, nil
}

func getArgType(v any) string {
	if v == nil {
		return "V"
	}

	switch v := v.(type) {
	// Serialized tags for base types=
	case bool:
		return "Z"
	case []bool:
		return "[Z"
	case byte:
		return "B"
	case []byte:
		return "[B"
	case int8:
		return "B"
	case []int8:
		return "[B"
	case int16:
		return "S"
	case []int16:
		return "[S"
	case uint16: // Equivalent to Char of Java
		return "C"
	case []uint16:
		return "[C"
	// case rune:
	//	return "C"
	case int:
		return "J"
	case []int:
		return "[J"
	case int32:
		return "I"
	case []int32:
		return "[I"
	case int64:
		return "J"
	case []int64:
		return "[J"
	case time.Time:
		return "java.util.Date"
	case []time.Time:
		return "[Ljava.util.Date"
	case float32:
		return "F"
	case []float32:
		return "[F"
	case float64:
		return "D"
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
	case *int8:
		return "java.lang.Byte"
	case *int16:
		return "java.lang.Short"
	case *uint16:
		return "java.lang.Character"
	case *int:
		return "java.lang.Long"
	case *int32:
		return "java.lang.Integer"
	case *int64:
		return "java.lang.Long"
	case *float32:
		return "java.lang.Float"
	case *float64:
		return "java.lang.Double"
	//  Serialized tags for complex types
	default:
		t := reflect.TypeOf(v)
		if reflect.Pointer == t.Kind() {
			t = reflect.TypeOf(reflect.ValueOf(v).Elem())
		}
		switch t.Kind() {
		case reflect.Struct:
			p, ok := v.(hessian.Param)
			if ok {
				return p.JavaParamName()
			}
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

	// unreachable
	// return "java.lang.RuntimeException"
}

func ToMapStringInterface(origin map[any]any) map[string]any {
	dest := make(map[string]any, len(origin))
	for k, v := range origin {
		if kv, ok := k.(string); ok {
			if v == nil {
				dest[kv] = ""
				continue
			}
			dest[kv] = v
		}
	}
	return dest
}

func init() {
	SetSerializer("hessian2", HessianSerializer{})
}
