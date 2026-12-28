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
	"testing"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/common/rpcerror"
	_ "dubbo.apache.org/dubbo-go/v3/filter/graceful_shutdown"
	_ "dubbo.apache.org/dubbo-go/v3/filter/token"
	"dubbo.apache.org/dubbo-go/v3/graceful_shutdown"
	"dubbo.apache.org/dubbo-go/v3/protocol/dubbo/impl"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
	"dubbo.apache.org/dubbo-go/v3/remoting"
)

// An invalid token is written as SERVICE_ERROR, as Java's TokenFilter
// throws out of the provider reply. handleAndEncode sends no token
// attachment, so the configured token never matches.
func TestTokenFailureWritesServiceError(t *testing.T) {
	id := int64(9901)
	frame, _ := handleAndEncode(t, id, limitCase{
		filters: []string{constant.TokenFilterKey},
		params:  []common.Option{common.WithParamsValue(constant.TokenKey, "ori_key")},
	})
	assert.Equal(t, impl.Response_SERVICE_ERROR, frame[3])

	rsp, rpcResult := decodeFrame(t, id, frame)
	assert.Equal(t, impl.Response_SERVICE_ERROR, rsp.Status)
	assert.Equal(t, rpcerror.KindNetwork, rsp.Kind)
	require.Error(t, rpcResult.Err)
	assert.Contains(t, rpcResult.Err.Error(), "java exception:")
	assert.Empty(t, rpcResult.Attrs)
}

// A request for a service with no exporter is written as SERVICE_ERROR,
// as Java's DubboProtocol throws "Not found exported service".
func TestMissingExporterWritesServiceError(t *testing.T) {
	inv := invocation.NewRPCInvocation("Greet", []any{"world"},
		map[string]any{constant.InterfaceKey: "no.such.Service"})
	rpcResult := doHandleRequest(inv)
	require.Error(t, rpcResult.Err)

	response := remoting.NewResponse(9902, "2.0.2")
	response.SerialID = constant.SHessian2
	response.Status = impl.Response_OK
	response.Result = &rpcResult
	frame, err := (&DubboCodec{}).EncodeResponse(response)
	require.NoError(t, err)
	assert.Equal(t, impl.Response_SERVICE_ERROR, frame.Bytes()[3])

	rsp, decoded := decodeFrame(t, 9902, frame.Bytes())
	assert.Equal(t, rpcerror.KindNetwork, rsp.Kind)
	require.Error(t, decoded.Err)
	assert.Contains(t, decoded.Err.Error(), "don't have this exporter")
}

func TestGracefulShutdownRejectionWritesServiceError(t *testing.T) {
	f, ok := extension.GetFilter(constant.GracefulShutdownProviderFilterKey)
	require.True(t, ok)
	opt := graceful_shutdown.NewOptions()
	f.(interface{ Set(string, any) }).Set(constant.GracefulShutdownFilterShutdownConfig, opt.Shutdown)
	opt.Shutdown.Closing.Store(true)
	opt.Shutdown.RejectRequest.Store(true)
	t.Cleanup(func() {
		opt.Shutdown.Closing.Store(false)
		opt.Shutdown.RejectRequest.Store(false)
	})

	id := int64(9903)
	frame, _ := handleAndEncode(t, id, limitCase{
		filters: []string{constant.GracefulShutdownProviderFilterKey},
	})
	assert.Equal(t, impl.Response_SERVICE_ERROR, frame[3])

	rsp, rpcResult := decodeFrame(t, id, frame)
	assert.Equal(t, rpcerror.KindNetwork, rsp.Kind)
	require.Error(t, rpcResult.Err)
	assert.Contains(t, rpcResult.Err.Error(), "provider is closing")
	assert.Empty(t, rpcResult.Attrs)
}
