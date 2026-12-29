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
	"context"
	"errors"
	"io"
	"net/url"
	"strconv"
	"testing"
)

import (
	hessian "github.com/apache/dubbo-go-hessian2"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/common/rpcerror"
	"dubbo.apache.org/dubbo-go/v3/filter"
	_ "dubbo.apache.org/dubbo-go/v3/filter/exec_limit"
	_ "dubbo.apache.org/dubbo-go/v3/filter/generic"
	_ "dubbo.apache.org/dubbo-go/v3/filter/handler"
	_ "dubbo.apache.org/dubbo-go/v3/filter/tps"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/dubbo/impl"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
	"dubbo.apache.org/dubbo-go/v3/remoting"
)

// chainInvoker runs provider filters in order in front of a service that
// returns "ok", or bizErr when it is set.
type chainInvoker struct {
	*base.BaseInvoker
	filters []filter.Filter
	bizErr  error
}

func (i *chainInvoker) Invoke(ctx context.Context, inv base.Invocation) result.Result {
	if len(i.filters) == 0 {
		if i.bizErr != nil {
			return &result.RPCResult{Err: i.bizErr}
		}
		return &result.RPCResult{Rest: "ok"}
	}
	next := &chainInvoker{BaseInvoker: i.BaseInvoker, filters: i.filters[1:], bizErr: i.bizErr}
	return i.filters[0].Invoke(ctx, next, inv)
}

type rejectAllTpsLimiter struct{}

func (rejectAllTpsLimiter) IsAllowable(*common.URL, base.Invocation) bool { return false }

type successRejectedHandler struct{}

func (successRejectedHandler) RejectedExecution(*common.URL, base.Invocation) result.Result {
	return &result.RPCResult{Rest: "fallback"}
}

// LimitGreeter is the service generic calls resolve their method against.
type LimitGreeter struct{}

func (*LimitGreeter) Greet(_ context.Context, name string) (string, error) { return name, nil }

func init() {
	extension.SetTpsLimiter("limit-reject-status-test", func() filter.TpsLimiter { return rejectAllTpsLimiter{} })
	extension.SetRejectedExecutionHandler("limit-reject-status-success", func() filter.RejectedExecutionHandler {
		return successRejectedHandler{}
	})
}

type limitCase struct {
	filters []string
	params  []common.Option
	bizErr  error
	generic bool
}

// handleAndEncode exports the filtered service, handles one request the way the
// Getty server does, and encodes the response with both the legacy DubboCodec
// and the configured codec that server.NewServer uses. Both must produce the
// same frame, which it returns.
func handleAndEncode(t *testing.T, id int64, tc limitCase) (frame []byte, service string) {
	t.Helper()
	service = "limit.reject.Service" + strconv.FormatInt(id, 10)
	opts := append([]common.Option{
		common.WithProtocol(DUBBO),
		common.WithParams(url.Values{}),
		common.WithParamsValue(constant.InterfaceKey, service),
	}, tc.params...)
	ivkURL := common.NewURLWithOptions(opts...)
	chain := &chainInvoker{BaseInvoker: base.NewBaseInvoker(ivkURL), bizErr: tc.bizErr}
	for _, key := range tc.filters {
		f, ok := extension.GetFilter(key)
		require.True(t, ok, key)
		chain.filters = append(chain.filters, f)
	}

	dp := GetProtocol().(*DubboProtocol)
	key := ivkURL.ServiceKey()
	dp.SetExporterMap(key, NewDubboExporter(key, chain, dp.ExporterMap()))
	t.Cleanup(func() { dp.ExporterMap().Delete(key) })

	attachments := map[string]any{constant.InterfaceKey: service}
	inv := invocation.NewRPCInvocation("Greet", []any{"world"}, attachments)
	if tc.generic {
		_, err := common.ServiceMap.Register(service, DUBBO, "", "", &LimitGreeter{})
		require.NoError(t, err)
		t.Cleanup(func() { _ = common.ServiceMap.UnRegister(service, DUBBO, key) })
		attachments[constant.GenericKey] = "true"
		inv = invocation.NewRPCInvocation(constant.Generic,
			[]any{"Greet", []string{"java.lang.String"}, []hessian.Object{"world"}}, attachments)
	}

	rpcResult := doHandleRequest(inv)
	newResponse := func() *remoting.Response {
		response := remoting.NewResponse(id, "2.0.2")
		response.SerialID = constant.SHessian2
		response.Status = impl.Response_OK
		response.Result = rpcResult
		return response
	}
	legacy, err := (&DubboCodec{}).EncodeResponse(newResponse())
	require.NoError(t, err)

	codecURL := common.NewURLWithOptions(common.WithProtocol(DUBBO), common.WithParams(url.Values{}),
		common.WithParamsValue(constant.SerializationKey, constant.Hessian2Serialization))
	configured, err := remoting.NewCodec(codecURL)
	require.NoError(t, err)
	if closer, ok := configured.(io.Closer); ok {
		t.Cleanup(func() { _ = closer.Close() })
	}
	production, err := configured.EncodeResponse(newResponse())
	require.NoError(t, err)
	require.Equal(t, legacy.Bytes(), production.Bytes(), "legacy and configured codecs must write the same frame")
	return production.Bytes(), service
}

func decodeFrame(t *testing.T, id int64, frame []byte) (*remoting.Response, *result.RPCResult) {
	t.Helper()
	pending := remoting.NewPendingResponse(id)
	pending.Reply = new(string)
	remoting.AddPendingResponse(pending)
	defer remoting.RemovePendingResponse(remoting.SequenceType(id))
	decoded, _, err := (&DubboCodec{}).Decode(frame)
	require.NoError(t, err)
	rsp, ok := decoded.Result.(*remoting.Response)
	require.True(t, ok)
	rpcResult, ok := rsp.Result.(*result.RPCResult)
	require.True(t, ok)
	return rsp, rpcResult
}

// serviceErrorBody is the body Java's ExchangeCodec reads with readUTF: one
// Hessian string, followed by the legacy Hessian terminator.
func serviceErrorBody(t *testing.T, text string) []byte {
	t.Helper()
	encoder := hessian.NewEncoder()
	require.NoError(t, encoder.Encode(text))
	return append(encoder.Buffer(), 'N')
}

func rejectionText(service string) string {
	return "unavailable: the invocation was rejected by the provider, service=" + service + " method=Greet"
}

// An execute limit rejection is written as SERVICE_ERROR with the error text,
// as Java's HeaderExchangeHandler writes the exception ExecuteLimitFilter
// throws, and a Dubbo consumer reports it as a network failure. The decoded
// error is a plain error with the "java exception:" prefix and carries no
// response attachments.
func TestExecuteLimitRejectionWritesServiceError(t *testing.T) {
	for name, tc := range map[string]limitCase{
		"plain call": {
			filters: []string{constant.ExecuteLimitFilterKey},
			params:  []common.Option{common.WithParamsValue(constant.ExecuteLimitKey, "0")},
		},
		// generic_service runs before execute and rebuilds the invocation.
		"generic call through generic_service": {
			filters: []string{constant.GenericServiceFilterKey, constant.ExecuteLimitFilterKey},
			params:  []common.Option{common.WithParamsValue(constant.ExecuteLimitKey, "0")},
			generic: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			id := int64(9701 + len(name))
			frame, service := handleAndEncode(t, id, tc)
			assert.Equal(t, impl.Response_SERVICE_ERROR, frame[3])
			assert.Equal(t, serviceErrorBody(t, rejectionText(service)), frame[impl.HEADER_LENGTH:])

			rsp, rpcResult := decodeFrame(t, id, frame)
			assert.Equal(t, impl.Response_SERVICE_ERROR, rsp.Status)
			assert.Equal(t, rpcerror.KindNetwork, rsp.Kind)
			require.Error(t, rpcResult.Err)
			assert.Equal(t, "java exception:"+rejectionText(service), rpcResult.Err.Error())
			assert.Empty(t, rpcResult.Attrs)
			assert.Equal(t, rpcerror.CategoryNetwork, rpcerror.Classify(rpcerror.WithKind(rpcResult.Err, rsp.Kind)).Category)
		})
	}
}

// Responses that Java writes as OK keep the OK status: a rejected execution
// handler that answers with a result, a TPS rejection (Java's TpsLimitFilter
// returns its RpcException as the result), a call under the limit, and a
// business error of a call under the limit.
func TestLimitResponsesThatStayOK(t *testing.T) {
	bizErr := errors.New("insufficient balance")
	for name, tc := range map[string]struct {
		limitCase
		rest, errText string
		kind          rpcerror.Kind
	}{
		"rejection answered by handler": {limitCase: limitCase{
			filters: []string{constant.ExecuteLimitFilterKey},
			params: []common.Option{
				common.WithParamsValue(constant.ExecuteLimitKey, "0"),
				common.WithParamsValue(constant.ExecuteRejectedExecutionHandlerKey, "limit-reject-status-success"),
			},
		}, rest: "fallback"},
		"tps rejection": {limitCase: limitCase{
			filters: []string{constant.TpsLimitFilterKey},
			params:  []common.Option{common.WithParamsValue(constant.TPSLimiterKey, "limit-reject-status-test")},
		}, errText: "unavailable: the invocation was rejected by the provider", kind: rpcerror.KindBusiness},
		"admitted call": {limitCase: limitCase{
			filters: []string{constant.ExecuteLimitFilterKey},
			params:  []common.Option{common.WithParamsValue(constant.ExecuteLimitKey, "10")},
		}, rest: "ok"},
		"business error under the limit": {limitCase: limitCase{
			filters: []string{constant.ExecuteLimitFilterKey},
			params:  []common.Option{common.WithParamsValue(constant.ExecuteLimitKey, "10")},
			bizErr:  bizErr,
		}, errText: bizErr.Error(), kind: rpcerror.KindBusiness},
	} {
		t.Run(name, func(t *testing.T) {
			id := int64(9801 + len(name))
			frame, _ := handleAndEncode(t, id, tc.limitCase)
			assert.Equal(t, impl.Response_OK, frame[3])

			rsp, rpcResult := decodeFrame(t, id, frame)
			if tc.errText == "" {
				require.NoError(t, rpcResult.Err)
				assert.Equal(t, tc.rest, *rpcResult.Rest.(*string))
				return
			}
			require.Error(t, rpcResult.Err)
			assert.Contains(t, rpcResult.Err.Error(), tc.errText)
			assert.Equal(t, tc.kind, rsp.Kind)
		})
	}
}
