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

package generic

import (
	"context"
	"fmt"
	"net/url"
	"testing"
	"time"
)

import (
	hessian "github.com/apache/dubbo-go-hessian2"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.uber.org/mock/gomock"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/rpcerror"
	"dubbo.apache.org/dubbo-go/v3/filter/generic/generalizer"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
	"dubbo.apache.org/dubbo-go/v3/protocol/mock"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
)

type MockHelloService struct{}

func (s *MockHelloService) Hello(who string) (string, error) {
	return fmt.Sprintf("hello, %s", who), nil
}

func (s *MockHelloService) JavaClassName() string {
	return "org.apache.dubbo.hello"
}

func (s *MockHelloService) Reference() string {
	return "org.apache.dubbo.test"
}

func (s *MockHelloService) HelloPB(req *generalizer.RequestType) (*generalizer.ResponseType, error) {
	if req.GetId() == 1 {
		return &generalizer.ResponseType{
			Code:    200,
			Id:      1,
			Name:    "xavierniu",
			Message: "Nice to meet you",
		}, nil
	}
	return nil, fmt.Errorf("people not found")
}

func (s *MockHelloService) HelloVariadic(prefix string, names ...string) (string, error) {
	return prefix, nil
}

func (s *MockHelloService) EchoVariadic(args ...any) ([]any, error) {
	return args, nil
}

func (s *MockHelloService) BytesVariadic(args ...[]byte) ([][]byte, error) {
	return args, nil
}

func (s *MockHelloService) NestedStringVariadic(args ...[]string) ([][]string, error) {
	return args, nil
}

func TestServiceFilter_Invoke(t *testing.T) {
	filter := &genericServiceFilter{}

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockInvoker := mock.NewMockInvoker(ctrl)

	// methodName is not "$invoke"
	inv1 := invocation.NewRPCInvocation("test", nil, nil)
	mockInvoker.EXPECT().Invoke(gomock.Any(), gomock.Eq(inv1))
	_ = filter.Invoke(context.Background(), mockInvoker, inv1)
	// arguments are nil
	inv2 := invocation.NewRPCInvocation(constant.Generic, nil, nil)
	mockInvoker.EXPECT().Invoke(gomock.Any(), gomock.Eq(inv2))
	_ = filter.Invoke(context.Background(), mockInvoker, inv2)
	// the number of arguments is not 3
	inv3 := invocation.NewRPCInvocation(constant.Generic, []any{"hello"}, nil)
	mockInvoker.EXPECT().Invoke(gomock.Any(), gomock.Eq(inv3))
	_ = filter.Invoke(context.Background(), mockInvoker, inv3)

	// hello service
	service := &MockHelloService{}
	// invoke URL
	ivkUrl := common.NewURLWithOptions(
		common.WithProtocol("test"),
		common.WithParams(url.Values{}),
		common.WithParamsValue(constant.InterfaceKey, service.Reference()),
		common.WithParamsValue(constant.GenericKey, constant.GenericSerializationDefault))
	// registry RPC service
	_, err := common.ServiceMap.Register(ivkUrl.GetParam(constant.InterfaceKey, ""),
		ivkUrl.Protocol,
		"",
		"",
		service)
	require.NoError(t, err)

	// mock
	mockInvoker.EXPECT().GetURL().Return(ivkUrl).Times(4)

	// invoke a method without errors using default generalization
	invocation4 := invocation.NewRPCInvocation(constant.Generic,
		[]any{
			"Hello",
			[]string{"java.lang.String"},
			[]hessian.Object{"world"},
		}, map[string]any{
			constant.GenericKey: "true",
		})
	// invoke a non-existed method
	invocation5 := invocation.NewRPCInvocation(constant.Generic,
		[]any{
			"hello11",
			[]string{"java.lang.String"},
			[]hessian.Object{"world"},
		}, map[string]any{
			constant.GenericKey: "true",
		})
	// invoke a method with incorrect arguments
	invocation6 := invocation.NewRPCInvocation(constant.Generic,
		[]any{
			"Hello",
			[]string{"java.lang.String", "java.lang.String"},
			[]hessian.Object{"world", "haha"},
		}, map[string]any{
			constant.GenericKey: "true",
		})
	// invoke a legacy Triple generic call with protobuf transport marker and Hessian args
	invocation7 := invocation.NewRPCInvocation(constant.Generic,
		[]any{
			"Hello",
			[]string{"java.lang.String"},
			[]hessian.Object{"world"},
		}, map[string]any{
			constant.GenericKey: constant.GenericSerializationProtobuf,
		})
	// invoke a method without errors using protobuf-json generalization
	//invocation7 := invocation.NewRPCInvocation(constant.Generic,
	//	[]any{
	//		"HelloPB",
	//		[]string{},
	//		[]hessian.Object{"{\"id\":1}"},
	//	}, map[string]any{
	//		constant.GenericKey: constant.GenericSerializationProtobuf,
	//	})

	mockInvoker.EXPECT().Invoke(gomock.Any(), gomock.All(
		gomock.Not(inv1),
		gomock.Not(inv2),
		gomock.Not(inv3),
	)).DoAndReturn(
		func(ctx context.Context, invocation base.Invocation) result.Result {
			switch invocation.MethodName() {
			case "Hello":
				who := invocation.Arguments()[0].(string)
				res, _ := service.Hello(who)
				return &result.RPCResult{
					Rest: res,
				}
			case "HelloPB":
				req := invocation.Arguments()[0].(*generalizer.RequestType)
				res, _ := service.HelloPB(req)
				return &result.RPCResult{
					Rest: res,
				}
			default:
				panic("this branch shouldn't be reached")
			}
		}).AnyTimes()

	invokeResult := filter.Invoke(context.Background(), mockInvoker, invocation4)
	require.NoError(t, invokeResult.Error())
	assert.Equal(t, "hello, world", invokeResult.Result())

	invokeResult = filter.Invoke(context.Background(), mockInvoker, invocation5)
	assert.Equal(t,
		fmt.Sprintf("\"hello11\" method is not found, service key: %s", ivkUrl.ServiceKey()),
		fmt.Sprintf("%v", invokeResult.Error()))

	invokeResult = filter.Invoke(context.Background(), mockInvoker, invocation6)
	assert.Equal(t,
		"the number of args(=2) is not matched with \"Hello\" method",
		fmt.Sprintf("%v", invokeResult.Error()))

	invokeResult = filter.Invoke(context.Background(), mockInvoker, invocation7)
	require.NoError(t, invokeResult.Error())
	assert.Equal(t, "hello, world", invokeResult.Result())

	//result = filter.Invoke(context.Background(), mockInvoker, invocation7)
	//assert.Equal(t, int64(200), result.Result().(*generalizer.ResponseType).GetCode())
	//assert.Equal(t, int64(1), result.Result().(*generalizer.ResponseType).GetId())
	//assert.Equal(t, "xavierniu", result.Result().(*generalizer.ResponseType).GetName())
	//assert.Equal(t, "Nice to meet you", result.Result().(*generalizer.ResponseType).GetMessage())

}

func TestServiceFilter_OnResponse(t *testing.T) {
	filter := &genericServiceFilter{}

	// invoke a method without errors
	invocation1 := invocation.NewRPCInvocation(constant.Generic,
		[]any{
			"hello",
			[]any{"java.lang.String"},
			[]any{"world"},
		}, map[string]any{
			constant.GenericKey: "true",
		})

	rpcResult := &result.RPCResult{
		Rest: "result",
	}

	response := filter.OnResponse(context.Background(), rpcResult, nil, invocation1)
	assert.Equal(t, "result", response.Result())
}

func TestServiceFilter_InvokeWithUnsupportedGenericMode(t *testing.T) {
	filter := &genericServiceFilter{}
	for _, generic := range []string{"unsupported_type"} {
		t.Run(generic, func(t *testing.T) {
			inv := invocation.NewRPCInvocation(constant.Generic,
				[]any{
					"Hello",
					[]string{"java.lang.String"},
					[]hessian.Object{"world"},
				}, map[string]any{
					constant.GenericKey: generic,
				})

			ctrl := gomock.NewController(t)
			mockInvoker := mock.NewMockInvoker(ctrl)
			mockInvoker.EXPECT().Invoke(gomock.Any(), gomock.Any()).Times(0)

			res := filter.Invoke(context.Background(), mockInvoker, inv)

			require.EqualError(t, res.Error(), `unsupported generic mode "`+generic+`"`)
			assert.Nil(t, res.Result())
		})
	}
}

// TestServiceFilter_InvokeRejectsMalformedArgs ensures a $invoke with wrong-typed
// arguments returns an error instead of panicking. See service_filter.go:79,82.
func TestServiceFilter_InvokeRejectsMalformedArgs(t *testing.T) {
	filter := &genericServiceFilter{}

	cases := []struct {
		name string
		args []any
		want string
	}{
		{
			name: "arg0-not-string",
			args: []any{123, []string{}, []hessian.Object{}},
			want: "$invoke: arg[0] must be string, got int",
		},
		{
			name: "arg0-nil",
			args: []any{nil, []string{}, []hessian.Object{}},
			want: "$invoke: arg[0] must be string, got <nil>",
		},
		{
			name: "arg2-not-hessian-slice",
			args: []any{"Hello", []string{}, "not-a-slice"},
			want: "$invoke: arg[2] must be []hessian.Object, got string",
		},
		{
			name: "arg2-nil",
			args: []any{"Hello", []string{}, nil},
			want: "$invoke: arg[2] must be []hessian.Object, got <nil>",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inv := invocation.NewRPCInvocation(constant.Generic, tc.args,
				map[string]any{constant.GenericKey: "true"})

			ctrl := gomock.NewController(t)
			mockInvoker := mock.NewMockInvoker(ctrl)
			mockInvoker.EXPECT().Invoke(gomock.Any(), gomock.Any()).Times(0)

			res := filter.Invoke(context.Background(), mockInvoker, inv)

			require.EqualError(t, res.Error(), tc.want)
			assert.Nil(t, res.Result())
		})
	}
}

func TestServiceFilter_InvokeWithEmptyGenericModeUsesDefault(t *testing.T) {
	filter := &genericServiceFilter{}
	service := &MockHelloService{}
	ivkURL := common.NewURLWithOptions(
		common.WithProtocol("test-empty-generic"),
		common.WithParams(url.Values{}),
		common.WithParamsValue(constant.InterfaceKey, service.Reference()),
		common.WithParamsValue(constant.GenericKey, constant.GenericSerializationDefault),
	)
	_, err := common.ServiceMap.Register(ivkURL.GetParam(constant.InterfaceKey, ""),
		ivkURL.Protocol,
		"",
		"",
		service)
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = common.ServiceMap.UnRegister(ivkURL.GetParam(constant.InterfaceKey, ""), ivkURL.Protocol, ivkURL.ServiceKey())
	})

	inv := invocation.NewRPCInvocation(constant.Generic,
		[]any{
			"Hello",
			[]string{"java.lang.String"},
			[]hessian.Object{"world"},
		}, map[string]any{
			constant.GenericKey: "",
		})

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockInvoker := mock.NewMockInvoker(ctrl)
	mockInvoker.EXPECT().GetURL().Return(ivkURL).AnyTimes()
	mockInvoker.EXPECT().Invoke(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, outgoing base.Invocation) result.Result {
			assert.Equal(t, "Hello", outgoing.MethodName())
			assert.Equal(t, "world", outgoing.Arguments()[0])
			return &result.RPCResult{Rest: "hello, world"}
		},
	)

	res := filter.Invoke(context.Background(), mockInvoker, inv)

	require.NoError(t, res.Error())
	assert.Equal(t, "hello, world", res.Result())
}

func TestServiceFilter_OnResponseWithUnsupportedGenericMode(t *testing.T) {
	filter := &genericServiceFilter{}
	inv := invocation.NewRPCInvocation(constant.Generic,
		[]any{
			"Hello",
			[]string{"java.lang.String"},
			[]hessian.Object{"world"},
		}, map[string]any{
			constant.GenericKey: "unsupported_type",
		})
	rpcResult := &result.RPCResult{Rest: "result"}

	res := filter.OnResponse(context.Background(), rpcResult, nil, inv)

	require.EqualError(t, res.Error(), `unsupported generic mode "unsupported_type"`)
	assert.Nil(t, res.Result())
}

// TestServiceFilter_OnResponseJavaDate checks a time.Time result is returned as-is.
func TestServiceFilter_OnResponseJavaDate(t *testing.T) {
	filter := &genericServiceFilter{}
	want := time.UnixMilli(1762826400123)
	inv := invocation.NewRPCInvocation(constant.Generic,
		[]any{"Now", []string{}, []hessian.Object{}},
		map[string]any{constant.GenericKey: "true"})

	res := filter.OnResponse(context.Background(), &result.RPCResult{Rest: &want}, nil, inv)
	require.NoError(t, res.Error())
	assert.Equal(t, want, res.Result())
}

func TestServiceFilter_OnResponseWithEmptyGenericModeUsesDefault(t *testing.T) {
	filter := &genericServiceFilter{}
	inv := invocation.NewRPCInvocation(constant.Generic,
		[]any{
			"Hello",
			[]string{"java.lang.String"},
			[]hessian.Object{"world"},
		}, map[string]any{
			constant.GenericKey: "",
		})
	rpcResult := &result.RPCResult{Rest: "result"}

	res := filter.OnResponse(context.Background(), rpcResult, nil, inv)

	require.NoError(t, res.Error())
	assert.Equal(t, "result", res.Result())
}

func TestServiceFilter_OnResponseRejectsUnsupportedModeWithNilResult(t *testing.T) {
	filter := &genericServiceFilter{}
	inv := invocation.NewRPCInvocation(constant.Generic,
		[]any{"Hello", []string{"java.lang.String"}, []hessian.Object{"world"}},
		map[string]any{constant.GenericKey: "unsupported_type"},
	)

	res := filter.OnResponse(context.Background(), &result.RPCResult{}, nil, inv)

	require.EqualError(t, res.Error(), `unsupported generic mode "unsupported_type"`)
	assert.Nil(t, res.Result())
}

func TestServiceFilter_InvokeVariadic(t *testing.T) {
	filter := &genericServiceFilter{}

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockInvoker := mock.NewMockInvoker(ctrl)
	service := &MockHelloService{}
	ivkURL := common.NewURLWithOptions(
		common.WithProtocol("test-variadic"),
		common.WithParams(url.Values{}),
		common.WithParamsValue(constant.InterfaceKey, service.Reference()),
		common.WithParamsValue(constant.GenericKey, constant.GenericSerializationDefault),
	)
	_, err := common.ServiceMap.Register(ivkURL.GetParam(constant.InterfaceKey, ""),
		ivkURL.Protocol,
		"",
		"",
		service)
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = common.ServiceMap.UnRegister(ivkURL.GetParam(constant.InterfaceKey, ""), ivkURL.Protocol, ivkURL.ServiceKey())
	})

	mockInvoker.EXPECT().GetURL().Return(ivkURL).AnyTimes()

	cases := []struct {
		name             string
		inv              *invocation.RPCInvocation
		assertInvocation func(t *testing.T, inv base.Invocation)
	}{
		{
			name: "fixed plus discrete variadic args",
			inv: invocation.NewRPCInvocation(constant.Generic, []any{
				"HelloVariadic",
				[]string{"java.lang.String", "java.lang.String", "java.lang.String"},
				[]hessian.Object{"hello", "alice", "bob"},
			}, map[string]any{
				constant.GenericKey: constant.GenericSerializationDefault,
			}),
			assertInvocation: func(t *testing.T, inv base.Invocation) {
				assert.Equal(t, "HelloVariadic", inv.MethodName())
				assert.Equal(t, []any{"hello", []string{"alice", "bob"}}, inv.Arguments())
			},
		},
		{
			name: "fixed plus single scalar variadic arg",
			inv: invocation.NewRPCInvocation(constant.Generic, []any{
				"HelloVariadic",
				[]string{"java.lang.String", "java.lang.String"},
				[]hessian.Object{"hello", "alice"},
			}, map[string]any{
				constant.GenericKey: constant.GenericSerializationDefault,
			}),
			assertInvocation: func(t *testing.T, inv base.Invocation) {
				assert.Equal(t, "HelloVariadic", inv.MethodName())
				assert.Equal(t, []any{"hello", []string{"alice"}}, inv.Arguments())
			},
		},
		{
			name: "fixed plus packed variadic array",
			inv: invocation.NewRPCInvocation(constant.Generic, []any{
				"HelloVariadic",
				[]string{"java.lang.String", "[Ljava.lang.String;"},
				[]hessian.Object{"hello", []any{"alice", "bob"}},
			}, map[string]any{
				constant.GenericKey: constant.GenericSerializationDefault,
			}),
			assertInvocation: func(t *testing.T, inv base.Invocation) {
				assert.Equal(t, "HelloVariadic", inv.MethodName())
				assert.Equal(t, []any{"hello", []string{"alice", "bob"}}, inv.Arguments())
			},
		},
		{
			name: "fixed plus packed variadic array without types",
			inv: invocation.NewRPCInvocation(constant.Generic, []any{
				"HelloVariadic",
				nil,
				[]hessian.Object{"hello", []string{"alice", "bob"}},
			}, map[string]any{
				constant.GenericKey: constant.GenericSerializationDefault,
			}),
			assertInvocation: func(t *testing.T, inv base.Invocation) {
				assert.Equal(t, "HelloVariadic", inv.MethodName())
				assert.Equal(t, []any{"hello", []string{"alice", "bob"}}, inv.Arguments())
			},
		},
		{
			name: "fixed plus packed nil variadic array",
			inv: invocation.NewRPCInvocation(constant.Generic, []any{
				"HelloVariadic",
				[]string{"java.lang.String", "[Ljava.lang.String;"},
				[]hessian.Object{"hello", nil},
			}, map[string]any{
				constant.GenericKey: constant.GenericSerializationDefault,
			}),
			assertInvocation: func(t *testing.T, inv base.Invocation) {
				assert.Equal(t, "HelloVariadic", inv.MethodName())
				assert.Equal(t, []any{"hello", []string{}}, inv.Arguments())
			},
		},
		{
			name: "zero variadic args",
			inv: invocation.NewRPCInvocation(constant.Generic, []any{
				"HelloVariadic",
				[]string{"java.lang.String"},
				[]hessian.Object{"hello"},
			}, map[string]any{
				constant.GenericKey: constant.GenericSerializationDefault,
			}),
			assertInvocation: func(t *testing.T, inv base.Invocation) {
				assert.Equal(t, "HelloVariadic", inv.MethodName())
				assert.Equal(t, []any{"hello", []string{}}, inv.Arguments())
			},
		},
		{
			name: "interface variadic keeps nil element",
			inv: invocation.NewRPCInvocation(constant.Generic, []any{
				"EchoVariadic",
				[]string{"java.lang.Object", "java.lang.Object"},
				[]hessian.Object{nil, "tail"},
			}, map[string]any{
				constant.GenericKey: constant.GenericSerializationDefault,
			}),
			assertInvocation: func(t *testing.T, inv base.Invocation) {
				assert.Equal(t, "EchoVariadic", inv.MethodName())
				assert.Equal(t, []any{[]any{nil, "tail"}}, inv.Arguments())
			},
		},
		{
			name: "interface variadic keeps a single nil element",
			inv: invocation.NewRPCInvocation(constant.Generic, []any{
				"EchoVariadic",
				[]string{"java.lang.Object"},
				[]hessian.Object{nil},
			}, map[string]any{
				constant.GenericKey: constant.GenericSerializationDefault,
			}),
			assertInvocation: func(t *testing.T, inv base.Invocation) {
				assert.Equal(t, "EchoVariadic", inv.MethodName())
				assert.Equal(t, []any{[]any{nil}}, inv.Arguments())
			},
		},
		{
			name: "slice variadic keeps a single slice element",
			inv: invocation.NewRPCInvocation(constant.Generic, []any{
				"BytesVariadic",
				[]string{"[B"},
				[]hessian.Object{[]byte("tail")},
			}, map[string]any{
				constant.GenericKey: constant.GenericSerializationDefault,
			}),
			assertInvocation: func(t *testing.T, inv base.Invocation) {
				assert.Equal(t, "BytesVariadic", inv.MethodName())
				assert.Equal(t, []any{[][]byte{[]byte("tail")}}, inv.Arguments())
			},
		},
		{
			name: "slice variadic unwraps packed values without types",
			inv: invocation.NewRPCInvocation(constant.Generic, []any{
				"BytesVariadic",
				nil,
				[]hessian.Object{[][]byte{[]byte("a"), []byte("b")}},
			}, map[string]any{
				constant.GenericKey: constant.GenericSerializationDefault,
			}),
			assertInvocation: func(t *testing.T, inv base.Invocation) {
				assert.Equal(t, "BytesVariadic", inv.MethodName())
				assert.Equal(t, []any{[][]byte{[]byte("a"), []byte("b")}}, inv.Arguments())
			},
		},
		{
			name: "slice variadic unwraps nested byte descriptor",
			inv: invocation.NewRPCInvocation(constant.Generic, []any{
				"BytesVariadic",
				[]string{"[[B"},
				[]hessian.Object{[][]byte{[]byte("a"), []byte("b")}},
			}, map[string]any{
				constant.GenericKey: constant.GenericSerializationDefault,
			}),
			assertInvocation: func(t *testing.T, inv base.Invocation) {
				assert.Equal(t, "BytesVariadic", inv.MethodName())
				assert.Equal(t, []any{[][]byte{[]byte("a"), []byte("b")}}, inv.Arguments())
			},
		},
		{
			name: "nested string variadic unwraps nested string descriptor",
			inv: invocation.NewRPCInvocation(constant.Generic, []any{
				"NestedStringVariadic",
				[]string{"[[Ljava.lang.String;"},
				[]hessian.Object{[][]string{{"a", "b"}, {"c"}}},
			}, map[string]any{
				constant.GenericKey: constant.GenericSerializationDefault,
			}),
			assertInvocation: func(t *testing.T, inv base.Invocation) {
				assert.Equal(t, "NestedStringVariadic", inv.MethodName())
				assert.Equal(t, []any{[][]string{{"a", "b"}, {"c"}}}, inv.Arguments())
			},
		},
		{
			name: "interface variadic unwraps a packed object array",
			inv: invocation.NewRPCInvocation(constant.Generic, []any{
				"EchoVariadic",
				[]string{"[Ljava.lang.Object;"},
				[]hessian.Object{[]any{"alice", "bob"}},
			}, map[string]any{
				constant.GenericKey: constant.GenericSerializationDefault,
			}),
			assertInvocation: func(t *testing.T, inv base.Invocation) {
				assert.Equal(t, "EchoVariadic", inv.MethodName())
				assert.Equal(t, []any{[]any{"alice", "bob"}}, inv.Arguments())
			},
		},
		{
			name: "interface variadic keeps packed nil object array empty",
			inv: invocation.NewRPCInvocation(constant.Generic, []any{
				"EchoVariadic",
				[]string{"[Ljava.lang.Object;"},
				[]hessian.Object{nil},
			}, map[string]any{
				constant.GenericKey: constant.GenericSerializationDefault,
			}),
			assertInvocation: func(t *testing.T, inv base.Invocation) {
				assert.Equal(t, "EchoVariadic", inv.MethodName())
				assert.Equal(t, []any{[]any{}}, inv.Arguments())
			},
		},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			mockInvoker.EXPECT().Invoke(gomock.Any(), gomock.Any()).DoAndReturn(
				func(_ context.Context, inv base.Invocation) result.Result {
					marked, ok := inv.GetAttribute(constant.GenericVariadicCallSliceKey)
					require.True(t, ok)
					useCallSlice, ok := marked.(bool)
					require.True(t, ok)
					assert.True(t, useCallSlice)
					tt.assertInvocation(t, inv)
					return &result.RPCResult{}
				},
			).Times(1)

			invokeResult := filter.Invoke(context.Background(), mockInvoker, tt.inv)
			require.NoError(t, invokeResult.Error())
		})
	}
}

func TestServiceFilterOnResponsePreservesError(t *testing.T) {
	for _, mode := range []string{"true", "gson", "bean", "protobuf-json", "unknown"} {
		t.Run(mode, func(t *testing.T) {
			inv := invocation.NewRPCInvocation(constant.Generic,
				[]any{"getUser", []string{}, []hessian.Object{}}, map[string]any{constant.GenericKey: mode})
			require.True(t, inv.IsGenericInvocation())
			remote := &hessian.GenericException{ExceptionClass: "com.example.UserNotFoundException", ExceptionMessage: "用户不存在"}
			// A non-nil result must not cause generalization to replace the error.
			rpcResult := &result.RPCResult{Err: remote, Rest: make(chan int)}
			response := (&genericServiceFilter{}).OnResponse(context.Background(), rpcResult, nil, inv)
			require.Same(t, rpcResult, response)
			require.Same(t, remote, response.Error())
		})
	}
}

func TestServiceFilterInvokeRecordsServiceError(t *testing.T) {
	filter := &genericServiceFilter{}

	for name, tc := range map[string]struct {
		inv    *invocation.RPCInvocation
		marked bool
	}{
		"arg0 not string": {
			inv: invocation.NewRPCInvocation(constant.Generic,
				[]any{123, []string{}, []hessian.Object{}},
				map[string]any{constant.GenericKey: "true"}),
			marked: true,
		},
		"arg2 not hessian slice": {
			inv: invocation.NewRPCInvocation(constant.Generic,
				[]any{"Hello", []string{}, "not-a-slice"},
				map[string]any{constant.GenericKey: "true"}),
			marked: true,
		},
		"unsupported generic mode": {
			inv: invocation.NewRPCInvocation(constant.Generic,
				[]any{"Hello", []string{"java.lang.String"}, []hessian.Object{"world"}},
				map[string]any{constant.GenericKey: "unsupported_type"}),
			marked: true,
		},
		"not a generic invocation": {
			inv: invocation.NewRPCInvocation("Hello", []any{"world"}, nil),
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockInvoker := mock.NewMockInvoker(ctrl)
			mockInvoker.EXPECT().Invoke(gomock.Any(), gomock.Any()).
				Return(&result.RPCResult{Rest: "ok"}).AnyTimes()

			ctx, marked := rpcerror.WithServiceErrorRecorder(context.Background(), tc.inv)
			res := filter.Invoke(ctx, mockInvoker, tc.inv)

			assert.Equal(t, tc.marked, marked())
			if tc.marked {
				assert.Error(t, res.Error())
			} else {
				assert.NoError(t, res.Error())
			}
		})
	}
}
