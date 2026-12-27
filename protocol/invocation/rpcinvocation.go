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

package invocation

import (
	"context"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol"
)

var _ base.Invocation = (*RPCInvocation)(nil)

// todo: is it necessary to separate fields of consumer(provider) from RPCInvocation
// RPCInvocation carries method, parameters, attachments and invocation metadata.
type RPCInvocation struct {
	methodName string
	// Parameter Type Names. It is used to specify the parameterType
	parameterTypeNames []string
	parameterTypes     []reflect.Type

	parameterValues    []reflect.Value
	parameterRawValues []any
	arguments          []any
	reply              any
	callBack           any
	ctx                context.Context
	attachments        map[string]any
	// Refer to dubbo 2.7.6.  It is different from attachment. It is used in internal process.
	attributes map[string]any
	invoker    base.Invoker
	lock       sync.RWMutex
}

// NewRPCInvocation creates a RPC invocation.
func NewRPCInvocation(methodName string, arguments []any, attachments map[string]any) *RPCInvocation {
	return &RPCInvocation{
		methodName:  methodName,
		arguments:   arguments,
		attachments: attachments,
		attributes:  make(map[string]any, 8),
	}
}

// NewRPCInvocationWithOptions creates a RPC invocation with @opts.
func NewRPCInvocationWithOptions(opts ...option) *RPCInvocation {
	invo := &RPCInvocation{}
	for _, opt := range opts {
		opt(invo)
	}
	if invo.attributes == nil {
		invo.attributes = make(map[string]any)
	}
	return invo
}

// Clone returns a copy of r with its own lock, attachments map (including
// cloned []string values), attributes map, parameterTypeNames slice, and
// parameterRawValues slice so concurrent calls can mutate per-call metadata
// without racing on r. Shared reference fields such as reply, arguments, and
// attribute values are kept as-is; callers running invocations concurrently
// must isolate mutable response targets themselves.
func (r *RPCInvocation) Clone() *RPCInvocation {
	if r == nil {
		return nil
	}
	r.lock.RLock()
	defer r.lock.RUnlock()

	var attachments map[string]any
	if r.attachments != nil {
		attachments = make(map[string]any, len(r.attachments))
		for k, v := range r.attachments {
			if ss, ok := v.([]string); ok {
				attachments[k] = slices.Clone(ss)
				continue
			}
			attachments[k] = v
		}
	}

	attributes := make(map[string]any, len(r.attributes))
	maps.Copy(attributes, r.attributes)

	return &RPCInvocation{
		methodName:         r.methodName,
		parameterTypeNames: slices.Clone(r.parameterTypeNames),
		parameterTypes:     r.parameterTypes,
		parameterValues:    r.parameterValues,
		parameterRawValues: slices.Clone(r.parameterRawValues),
		arguments:          r.arguments,
		reply:              r.reply,
		callBack:           r.callBack,
		ctx:                r.ctx,
		attachments:        attachments,
		attributes:         attributes,
		invoker:            r.invoker,
	}
}

// MethodName gets RPC invocation method name.
func (r *RPCInvocation) MethodName() string {
	return r.methodName
}

// ActualMethodName gets actual invocation method name. It returns the method name been called if it's a generic call
func (r *RPCInvocation) ActualMethodName() string {
	if r.IsGenericInvocation() {
		// IsGenericInvocation only guarantees len(Arguments)==3, not the element types;
		// guard the assertion so a malformed $invoke falls back to MethodName() instead of panicking.
		args := r.Arguments()
		mtdName, ok := args[0].(string)
		if !ok {
			return r.MethodName()
		}
		return mtdName
	}
	return r.MethodName()
}

// IsGenericInvocation gets if this is a generic invocation
func (r *RPCInvocation) IsGenericInvocation() bool {
	return (r.MethodName() == constant.Generic ||
		r.MethodName() == constant.GenericAsync) &&
		r.Arguments() != nil &&
		len(r.Arguments()) == 3
}

// ParameterTypes gets RPC invocation parameter types.
func (r *RPCInvocation) ParameterTypes() []reflect.Type {
	return r.parameterTypes
}

// ParameterTypeNames gets RPC invocation parameter types of string expression.
func (r *RPCInvocation) ParameterTypeNames() []string {
	return r.parameterTypeNames
}

// ParameterValues gets RPC invocation parameter values.
func (r *RPCInvocation) ParameterValues() []reflect.Value {
	return r.parameterValues
}

func (r *RPCInvocation) ParameterRawValues() []any {
	return r.parameterRawValues
}

// Arguments gets RPC arguments.
func (r *RPCInvocation) Arguments() []any {
	return r.arguments
}

// Reply gets response of RPC request.
func (r *RPCInvocation) Reply() any {
	return r.reply
}

// SetReply sets response of RPC request.
func (r *RPCInvocation) SetReply(reply any) {
	r.reply = reply
}

// Attachments gets all attachments of RPC.
func (r *RPCInvocation) Attachments() map[string]any {
	return r.attachments
}

// GetAttachmentInterface returns the corresponding value from dubbo's attachment with the given key.
func (r *RPCInvocation) GetAttachmentInterface(key string) any {
	r.lock.RLock()
	defer r.lock.RUnlock()
	if r.attachments == nil {
		return nil
	}
	return r.attachments[key]
}

// Attributes gets all attributes of RPC.
func (r *RPCInvocation) Attributes() map[string]any {
	return r.attributes
}

// Invoker gets the invoker in current context.
func (r *RPCInvocation) Invoker() base.Invoker {
	return r.invoker
}

// SetInvoker sets the invoker in current context (thread-safe).
func (r *RPCInvocation) SetInvoker(invoker base.Invoker) {
	r.lock.Lock()
	defer r.lock.Unlock()
	r.invoker = invoker
}

// CallBack sets RPC callback method.
func (r *RPCInvocation) CallBack() any {
	return r.callBack
}

// SetCallBack sets RPC callback method.
func (r *RPCInvocation) SetCallBack(c any) {
	r.callBack = c
}

// Context returns the request context associated with this invocation.
func (r *RPCInvocation) Context() context.Context {
	r.lock.RLock()
	ctx := r.ctx
	r.lock.RUnlock()
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

// SetContext associates a request context with this invocation.
func (r *RPCInvocation) SetContext(ctx context.Context) {
	if ctx == nil {
		return
	}
	r.lock.Lock()
	defer r.lock.Unlock()
	r.ctx = ctx
}

func (r *RPCInvocation) ServiceKey() string {
	return common.ServiceKey(strings.TrimPrefix(r.GetAttachmentWithDefaultValue(constant.PathKey, r.GetAttachmentWithDefaultValue(constant.InterfaceKey, "")), "/"),
		r.GetAttachmentWithDefaultValue(constant.GroupKey, ""), r.GetAttachmentWithDefaultValue(constant.VersionKey, ""))
}

func (r *RPCInvocation) SetAttachment(key string, value any) {
	r.lock.Lock()
	defer r.lock.Unlock()
	if r.attachments == nil {
		r.attachments = make(map[string]any)
	}
	r.attachments[key] = value
}

func (r *RPCInvocation) GetAttachment(key string) (string, bool) {
	r.lock.RLock()
	defer r.lock.RUnlock()
	if r.attachments == nil {
		return "", false
	}
	if value, existed := r.attachments[key]; existed {
		if str, strOK := value.(string); strOK {
			return str, true
		} else if strArr, strArrOK := value.([]string); strArrOK && len(strArr) > 0 {
			// For triple protocol, the attachment value is wrapped by an array.
			return strArr[0], true
		}
	}
	return "", false
}

func (r *RPCInvocation) GetAttachmentWithDefaultValue(key string, defaultValue string) string {
	if value, ok := r.GetAttachment(key); ok {
		return value
	}
	return defaultValue
}

func (r *RPCInvocation) SetAttribute(key string, value any) {
	r.lock.Lock()
	defer r.lock.Unlock()
	if r.attributes == nil {
		r.attributes = make(map[string]any)
	}
	r.attributes[key] = value
}

func (r *RPCInvocation) GetAttribute(key string) (any, bool) {
	r.lock.RLock()
	defer r.lock.RUnlock()
	if r.attributes == nil {
		return nil, false
	}
	value, ok := r.attributes[key]
	return value, ok
}

func (r *RPCInvocation) GetAttributeWithDefaultValue(key string, defaultValue any) any {
	r.lock.RLock()
	defer r.lock.RUnlock()
	if r.attributes == nil {
		return defaultValue
	}
	if value, ok := r.attributes[key]; ok {
		return value
	}
	return defaultValue
}

func (r *RPCInvocation) GetAttachmentAsContext() context.Context {
	ctx := r.Context()
	header := cloneOutgoingHeader(triple_protocol.ExtractFromOutgoingContext(ctx))
	for k, v := range r.Attachments() {
		if str, ok := v.(string); ok {
			header.Del(k)
			header.Set(k, str)
			continue
		}
		if str, ok := v.([]string); ok {
			header.Del(k)
			for _, s := range str {
				header.Add(k, s)
			}
			continue
		}
	}
	return triple_protocol.NewOutgoingContext(ctx, header)
}

func cloneOutgoingHeader(header http.Header) http.Header {
	cloned := make(http.Header, len(header))
	for key, values := range header {
		cloned[key] = append([]string(nil), values...)
	}
	return cloned
}

func (r *RPCInvocation) MergeAttachmentFromContext(ctx context.Context) {
	header := triple_protocol.ExtractFromOutgoingContext(ctx)
	if header == nil {
		return
	}
	for k, v := range header {
		key := strings.ToLower(k)
		if len(v) == 1 {
			r.SetAttachment(key, v[0])
		} else {
			r.SetAttachment(key, v)
		}
	}
}

// /////////////////////////
// option
// /////////////////////////

type option func(invo *RPCInvocation)

// WithMethodName creates option with @methodName.
func WithMethodName(methodName string) option {
	return func(invo *RPCInvocation) {
		invo.methodName = methodName
	}
}

// WithParameterTypes creates option with @parameterTypes.
func WithParameterTypes(parameterTypes []reflect.Type) option {
	return func(invo *RPCInvocation) {
		invo.parameterTypes = parameterTypes
	}
}

// WithParameterTypeNames creates option with @parameterTypeNames.
func WithParameterTypeNames(parameterTypeNames []string) option {
	return func(invo *RPCInvocation) {
		if len(parameterTypeNames) == 0 {
			return
		}
		parameterTypeNamesTmp := make([]string, len(parameterTypeNames))
		copy(parameterTypeNamesTmp, parameterTypeNames)
		invo.parameterTypeNames = parameterTypeNamesTmp
	}
}

// WithParameterValues creates option with @parameterValues
func WithParameterValues(parameterValues []reflect.Value) option {
	return func(invo *RPCInvocation) {
		invo.parameterValues = parameterValues
	}
}

// WithParameterRawValues creates option with @parameterRawValues
func WithParameterRawValues(parameterRawValues []any) option {
	return func(invo *RPCInvocation) {
		invo.parameterRawValues = parameterRawValues
	}
}

// WithArguments creates option with @arguments function.
func WithArguments(arguments []any) option {
	return func(invo *RPCInvocation) {
		invo.arguments = arguments
	}
}

// WithReply creates option with @reply function.
func WithReply(reply any) option {
	return func(invo *RPCInvocation) {
		invo.reply = reply
	}
}

// WithCallBack creates option with @callback function.
func WithCallBack(callBack any) option {
	return func(invo *RPCInvocation) {
		invo.callBack = callBack
	}
}

// WithContext creates an option with the request context.
func WithContext(ctx context.Context) option {
	return func(invo *RPCInvocation) {
		invo.SetContext(ctx)
	}
}

// WithAttachments creates option with @attachments.
func WithAttachments(attachments map[string]any) option {
	return func(invo *RPCInvocation) {
		invo.attachments = attachments
	}
}

// WithAttachment put a key-value pair into attachments.
func WithAttachment(k string, v any) option {
	return func(invo *RPCInvocation) {
		if invo.attachments == nil {
			invo.attachments = make(map[string]any)
		}
		invo.attachments[k] = v
	}
}

// WithInvoker creates option with @invoker.
func WithInvoker(invoker base.Invoker) option {
	return func(invo *RPCInvocation) {
		invo.invoker = invoker
	}
}
