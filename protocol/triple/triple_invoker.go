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

package triple

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
)

import (
	"github.com/dubbogo/gost/log/logger"

	grpc_health_v1 "google.golang.org/grpc/health/grpc_health_v1"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	gracefulshutdown "dubbo.apache.org/dubbo-go/v3/graceful_shutdown"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
	tri "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol"
)

var triAttachmentKeys = []string{
	constant.InterfaceKey, constant.TokenKey, constant.TimeoutKey,
}

type TripleInvoker struct {
	base.BaseInvoker
	quitOnce      sync.Once
	clientGuard   *sync.RWMutex
	clientManager *clientManager
	watchCancel   context.CancelFunc
}

func (ti *TripleInvoker) setClientManager(cm *clientManager) {
	ti.clientGuard.Lock()
	defer ti.clientGuard.Unlock()

	ti.clientManager = cm
}

func (ti *TripleInvoker) getClientManager() *clientManager {
	ti.clientGuard.RLock()
	defer ti.clientGuard.RUnlock()

	return ti.clientManager
}

// Invoke is used to call client-side method.
func (ti *TripleInvoker) Invoke(ctx context.Context, invocation base.Invocation) result.Result {
	var result result.RPCResult

	if !ti.BaseInvoker.IsAvailable() {
		// Generally, the case will not happen, because the invoker has been removed
		// from the invoker list before destroy,so no new request will enter the destroyed invoker
		logger.Warn("[Triple][Invoker] tripleInvoker is destroyed")
		result.SetError(base.ErrDestroyedInvoker)
		return &result
	}

	ti.clientGuard.RLock()
	defer ti.clientGuard.RUnlock()

	if ti.clientManager == nil {
		result.SetError(base.ErrClientClosed)
		return &result
	}

	callType, inRaw, method, err := parseInvocation(ctx, ti.GetURL(), invocation)
	if err != nil {
		result.SetError(err)
		return &result
	}

	ctx, err = mergeAttachmentToOutgoing(ctx, invocation)
	if err != nil {
		result.SetError(err)
		return &result
	}

	inRawLen := len(inRaw)

	responseHeader, responseTrailer := responseMetadataTargets(invocation)

	if !ti.clientManager.isIDL {
		switch callType {
		case constant.CallUnary:
			// todo(DMwangnima): consider inRawLen == 0
			var args any = inRaw[0 : inRawLen-1]
			if names := invocation.ParameterTypeNames(); len(names) > 0 {
				args = tri.SerializationArguments{Values: inRaw[0 : inRawLen-1], TypeNames: names}
			}
			var trailer http.Header
			if err := ti.clientManager.callUnary(ctx, method, args, inRaw[inRawLen-1], responseHeader, &trailer); err != nil {
				dropResponseOnlyErrorMeta(err)
				result.SetError(err)
			}
			publishResponseTrailer(&result, trailer, responseTrailer)
		default:
			result.SetError(fmt.Errorf("triple only supports unary invocation for non-IDL mode"))
		}
		return &result
	}
	switch callType {
	case constant.CallUnary:
		if len(inRaw) != 2 {
			panic(fmt.Sprintf("Wrong parameter Values number for CallUnary, want 2, but got %d", inRawLen))
		}
		var trailer http.Header
		if err := ti.clientManager.callUnary(ctx, method, inRaw[0], inRaw[1], responseHeader, &trailer); err != nil {
			dropResponseOnlyErrorMeta(err)
			result.SetError(err)
		}
		publishResponseTrailer(&result, trailer, responseTrailer)
	case constant.CallClientStream:
		stream, err := openStream(ctx, invocation, func(ctx context.Context) (any, error) {
			return ti.clientManager.callClientStream(ctx, method)
		})
		if err != nil {
			result.SetError(err)
		}
		result.SetResult(stream)
	case constant.CallServerStream:
		if inRawLen != 1 {
			panic(fmt.Sprintf("Wrong parameter Values number for CallServerStream, want 1, but got %d", inRawLen))
		}
		stream, err := openStream(ctx, invocation, func(ctx context.Context) (any, error) {
			return ti.clientManager.callServerStream(ctx, method, inRaw[0])
		})
		if err != nil {
			result.Err = err
		}
		result.SetResult(stream)
	case constant.CallBidiStream:
		stream, err := openStream(ctx, invocation, func(ctx context.Context) (any, error) {
			return ti.clientManager.callBidiStream(ctx, method)
		})
		if err != nil {
			result.Err = err
		}
		result.SetResult(stream)
	default:
		panic(fmt.Sprintf("Unsupported CallType: %s", callType))
	}

	return &result
}

// publishResponseTrailer adds the response trailers of a unary call to the
// result as attachments, and copies them to target if the caller asked for them.
// The provider sends the attachments of its result as trailers. Keys are
// lowercased and values kept as []string, as the provider does for request
// attachments.
//
// The attachments come from this call's own trailers: target can be shared by
// concurrent calls of the same invocation, such as the forking cluster's, and
// the incoming context of ctx holds the request headers of an enclosing server
// call, if any.
func publishResponseTrailer(res *result.RPCResult, trailer http.Header, target *http.Header) {
	if target != nil {
		*target = trailer.Clone()
	}
	for key, vals := range trailer {
		if tri.IsReservedHeader(key) {
			continue
		}
		res.AddAttachment(strings.ToLower(key), append([]string(nil), vals...))
	}
}

func responseMetadataTargets(invocation base.Invocation) (*http.Header, *http.Header) {
	var responseHeader *http.Header
	if headerRaw, ok := invocation.GetAttribute(constant.ResponseHeaderKey); ok {
		if header, ok := headerRaw.(*http.Header); ok {
			responseHeader = header
		} else if headerRaw != nil {
			logger.Warnf("[Triple][Invoker] invocation attribute %s should be *http.Header, got %T", constant.ResponseHeaderKey, headerRaw)
		}
	}

	var responseTrailer *http.Header
	if trailerRaw, ok := invocation.GetAttribute(constant.ResponseTrailerKey); ok {
		if trailer, ok := trailerRaw.(*http.Header); ok {
			responseTrailer = trailer
		} else if trailerRaw != nil {
			logger.Warnf("[Triple][Invoker] invocation attribute %s should be *http.Header, got %T", constant.ResponseTrailerKey, trailerRaw)
		}
	}

	return responseHeader, responseTrailer
}

func mergeAttachmentToOutgoing(ctx context.Context, inv base.Invocation) (context.Context, error) {
	// Todo(finalt) Temporarily solve the problem that the timeout time is not valid
	// An unset call timeout still shadows a timeout inherited through ctx, so
	// only the call's own timeout or the client's default sets the deadline;
	// without one to shadow, ctx needs no new value.
	if timeout, ok := inv.GetAttachment(constant.TimeoutKey); ok && (timeout != "" || ctx.Value(tri.TimeoutKey{}) != nil) {
		ctx = context.WithValue(ctx, tri.TimeoutKey{}, timeout)
	}
	attachments := inv.Attachments()
	header := cloneOutgoingHeader(tri.ExtractFromOutgoingContext(ctx), len(attachments))
	for key, valRaw := range attachments {
		lowerKey := strings.ToLower(key)
		if str, ok := valRaw.(string); ok {
			if str == "" && isCallOption(lowerKey) {
				// The call left the option unset: nothing to send.
				delete(header, lowerKey)
				continue
			}
			header[lowerKey] = []string{str}
			continue
		}
		if strs, ok := valRaw.([]string); ok {
			header[lowerKey] = append([]string(nil), strs...)
			continue
		}
		return ctx, fmt.Errorf("triple attachments value with key = %s is invalid, which should be string or []string", key)
	}
	// A provider can send request attachments back with its result, for example
	// the reflection proxy invoker or the echo filter, so the consumer never sends
	// the keys it reads from responses. A nested call can inherit them from the
	// enclosing request.
	for key := range header {
		if isResponseOnlyAttachment(key) {
			delete(header, key)
		}
	}
	return tri.NewOutgoingContext(ctx, header), nil
}

// responseOnlyAttachmentKeys are attachments a provider reports to the consumer
// with its result, and the consumer acts on: the remaining capacity read by the
// adaptive service cluster, and the closing flag read by the graceful-shutdown
// filter.
var responseOnlyAttachmentKeys = []string{
	constant.AdaptiveServiceRemainingKey,
	constant.GracefulShutdownClosingKey,
}

// isResponseOnlyAttachment reports whether key, in any case, is one of
// responseOnlyAttachmentKeys.
func isResponseOnlyAttachment(key string) bool {
	for _, k := range responseOnlyAttachmentKeys {
		if strings.EqualFold(key, k) {
			return true
		}
	}
	return false
}

// dropResponseOnlyErrorMeta removes responseOnlyAttachmentKeys from the metadata
// of an error received from the provider. A provider that returns this error
// from its own handler, as calling services often do, writes the error metadata
// into its own response trailers, so the downstream provider's report would
// otherwise reach the upstream consumer as this provider's. The result
// attachments come from the response trailers and keep these keys.
func dropResponseOnlyErrorMeta(err error) {
	var triErr *tri.Error
	if !errors.As(err, &triErr) {
		return
	}
	meta := triErr.Meta()
	for key := range meta {
		if isResponseOnlyAttachment(key) {
			delete(meta, key)
		}
	}
}

// isCallOption reports whether key is an attachment that carries a call
// option, which is empty when the call does not set the option.
func isCallOption(key string) bool {
	return key == constant.TimeoutKey || key == constant.RetriesKey
}

// cloneOutgoingHeader copies header with lowercase keys. The copy is sized to
// also hold extra keys that the caller adds.
func cloneOutgoingHeader(header http.Header, extra int) http.Header {
	cloned := make(http.Header, len(header)+extra)
	for key, vals := range header {
		cloned[strings.ToLower(key)] = append([]string(nil), vals...)
	}
	return cloned
}

// parseInvocation retrieves information from invocation.
// it returns ctx, callType, inRaw, method, error
func parseInvocation(ctx context.Context, url *common.URL, invocation base.Invocation) (string, []any, string, error) {
	callTypeRaw, ok := invocation.GetAttribute(constant.CallTypeKey)
	if !ok {
		return "", nil, "", errors.New("miss CallType in invocation to invoke TripleInvoker")
	}
	callType, ok := callTypeRaw.(string)
	if !ok {
		return "", nil, "", fmt.Errorf("CallType should be string, but got %v", callTypeRaw)
	}
	// please refer to methods of client.Client or code generated by new triple for the usage of inRaw and inRawLen
	// e.g. Client.CallUnary(... req, resp []interface, ...)
	// inRaw represents req and resp
	inRaw := invocation.ParameterRawValues()
	method := invocation.MethodName()
	if method == "" {
		return "", nil, "", errors.New("miss MethodName in invocation to invoke TripleInvoker")
	}

	parseAttachments(ctx, url, invocation)

	return callType, inRaw, method, nil
}

// parseAttachments injects pre-defined URL attachments into invocation.
// A call-level timeout already present on the invocation is not overwritten
// by method/service URL configuration.
func parseAttachments(ctx context.Context, url *common.URL, invocation base.Invocation) {
	for _, key := range triAttachmentKeys {
		if val := url.GetParam(key, ""); len(val) > 0 {
			if key == constant.TimeoutKey {
				if _, exists := invocation.GetAttachment(key); exists {
					continue
				}
			}
			invocation.SetAttachment(key, val)
		}
	}
}

// IsAvailable get available status
func (ti *TripleInvoker) IsAvailable() bool {
	if ti.getClientManager() != nil {
		return ti.BaseInvoker.IsAvailable()
	}

	return false
}

// IsDestroyed get destroyed status. It doesn't take clientGuard, where it could
// wait for a pending Destroy, which waits for the calls in flight.
func (ti *TripleInvoker) IsDestroyed() bool {
	return ti.BaseInvoker.IsDestroyed()
}

// Destroy will destroy Triple's invoker and client, so it is only called once
func (ti *TripleInvoker) Destroy() {
	ti.quitOnce.Do(func() {
		if ti.watchCancel != nil {
			ti.watchCancel()
		}
		ti.BaseInvoker.Destroy()
		if cm := ti.getClientManager(); cm != nil {
			ti.setClientManager(nil)
			// todo:// find a better way to destroy these resources
			cm.close()
		}
	})
}

func NewTripleInvoker(url *common.URL) (*TripleInvoker, error) {
	cm, err := newClientManager(url)
	if err != nil {
		return nil, err
	}
	invoker := &TripleInvoker{
		BaseInvoker:   *base.NewBaseInvoker(url),
		quitOnce:      sync.Once{},
		clientGuard:   &sync.RWMutex{},
		clientManager: cm,
	}
	invoker.startHealthWatch(gracefulshutdown.DefaultClosingEventHandler())
	return invoker, nil
}

func (ti *TripleInvoker) startHealthWatch(handler gracefulshutdown.ClosingEventHandler) {
	if handler == nil || ti.GetURL() == nil || ti.GetURL().ServiceKey() == "" {
		return
	}

	cm := ti.getClientManager()
	if cm == nil {
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	ti.watchCancel = cancel

	go func() {
		stream, err := cm.callHealthWatch(ctx, ti.GetURL().ServiceKey())
		if err != nil {
			logger.Debugf("[Triple][Invoker] health watch start failed for %s, err=%v", ti.GetURL().String(), err)
			return
		}

		for {
			resp := new(grpc_health_v1.HealthCheckResponse)
			if ok := stream.Receive(resp); !ok {
				if ctx.Err() == nil {
					logger.Debugf("[Triple][Invoker] health watch recv failed for %s, err=%v", ti.GetURL().String(), stream.Err())
				}
				return
			}
			if ti.handleHealthStatus(resp.GetStatus(), handler) {
				return
			}
		}
	}()
}

func (ti *TripleInvoker) handleHealthStatus(status grpc_health_v1.HealthCheckResponse_ServingStatus, handler gracefulshutdown.ClosingEventHandler) bool {
	if handler == nil || ti.GetURL() == nil {
		return false
	}
	if status != grpc_health_v1.HealthCheckResponse_NOT_SERVING {
		return false
	}

	return handler.HandleClosingEvent(gracefulshutdown.ClosingEvent{
		Source:      "triple-health-watch",
		InstanceKey: ti.GetURL().GetCacheInvokerMapKey(),
		ServiceKey:  ti.GetURL().ServiceKey(),
		Address:     ti.GetURL().Location,
	})
}
