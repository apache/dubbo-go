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

package generic_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
)

import (
	hessian "github.com/apache/dubbo-go-hessian2"
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/filter/generic"
	"dubbo.apache.org/dubbo-go/v3/protocol/dubbo/hessian2"
)

func TestGenericExceptionPublicAlias(t *testing.T) {
	remote := &hessian.GenericException{
		ExceptionClass:   "com.example.UserNotFoundException",
		ExceptionMessage: "用户不存在",
	}
	service := generic.NewGenericService("UserService")
	service.Invoke = func(context.Context, string, []string, []hessian.Object) (any, error) {
		return nil, fmt.Errorf("rpc: %w", remote)
	}
	var reply struct{ Name string }
	err := service.InvokeWithType(context.Background(), "getUser", nil, nil, &reply)
	var business *generic.GenericException
	require.ErrorAs(t, err, &business)
	require.Same(t, remote, business)
	require.Equal(t, "com.example.UserNotFoundException", business.ExceptionClass)
	require.Equal(t, "用户不存在", business.ExceptionMessage)
	var decoding *generic.ResultDecodingError
	require.False(t, errors.As(err, &decoding))
}

func TestInvokeWithTypeDistinguishesResultDecoding(t *testing.T) {
	service := generic.NewGenericService("UserService")
	require.NoError(t, service.SetGenericType("gson"))
	service.Invoke = func(context.Context, string, []string, []hessian.Object) (any, error) {
		return `{"age":`, nil
	}
	var reply struct{ Age int }
	err := service.InvokeWithType(context.Background(), "getUser", nil, nil, &reply)
	var decoding *generic.ResultDecodingError
	require.ErrorAs(t, fmt.Errorf("admin: %w", err), &decoding)
	require.Equal(t, reflect.TypeOf(reply), decoding.TargetType)
	require.NotNil(t, decoding.Unwrap())
	require.ErrorIs(t, err, decoding.Err)
	var business *generic.GenericException
	require.False(t, errors.As(err, &business))
}

func TestInvokeWithTypePreservesTimeout(t *testing.T) {
	service := generic.NewGenericService("UserService")
	service.Invoke = func(context.Context, string, []string, []hessian.Object) (any, error) {
		return nil, fmt.Errorf("rpc: %w", context.DeadlineExceeded)
	}
	var reply string
	err := service.InvokeWithType(context.Background(), "getUser", nil, nil, &reply)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	var business *generic.GenericException
	require.False(t, errors.As(err, &business))
	var decoding *generic.ResultDecodingError
	require.False(t, errors.As(err, &decoding))
}

func TestGenericExceptionHessianCodecRoundTrip(t *testing.T) {
	for _, remote := range []error{
		&generic.GenericException{ExceptionClass: "com.example.UserNotFoundException", ExceptionMessage: "用户不存在"},
		generic.GenericException{ExceptionClass: "com.example.UserNotFoundException", ExceptionMessage: "用户不存在"},
	} {
		encoded, err := hessian2.NewHessianCodec(nil).Write(hessian2.Service{}, hessian2.DubboHeader{
			SerialID: 2, Type: hessian2.PackageResponse, ResponseStatus: hessian2.Response_OK,
		}, hessian2.NewResponse(nil, remote, nil))
		require.NoError(t, err)
		codec := hessian2.NewHessianCodec(bufio.NewReader(bytes.NewReader(encoded)))
		require.NoError(t, codec.ReadHeader(&hessian2.DubboHeader{}))
		response := &hessian2.DubboResponse{}
		require.NoError(t, codec.ReadBody(response))
		var business *generic.GenericException
		require.ErrorAs(t, fmt.Errorf("rpc: %w", response.Exception), &business)
		require.Equal(t, "com.example.UserNotFoundException", business.ExceptionClass)
		require.Equal(t, "用户不存在", business.ExceptionMessage)
	}
}
