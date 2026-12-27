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

// Package generic provides generic invoke filter.
package generic

import (
	"context"
	"fmt"
	"reflect"
)

import (
	hessian "github.com/apache/dubbo-go-hessian2"

	"github.com/dubbogo/gost/log/logger"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/common/rpcerror"
	"dubbo.apache.org/dubbo-go/v3/filter"
	"dubbo.apache.org/dubbo-go/v3/internal/rpcexemplar"
	dubboLogger "dubbo.apache.org/dubbo-go/v3/logger"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
)

func init() {
	extension.SetFilter(constant.GenericFilterKey, newGenericFilter)
}

// genericFilter ensures the structs are converted to maps, this filter is for consumer
type genericFilter struct {
	captureExemplars bool
}

func newGenericFilter() filter.Filter {
	return &genericFilter{captureExemplars: rpcexemplar.Enabled()}
}

// Invoke turns the parameters to map for generic method
func (f *genericFilter) Invoke(ctx context.Context, invoker base.Invoker, inv base.Invocation) result.Result {
	configuredGeneric := invoker.GetURL().GetParam(constant.GenericKey, "")
	if isGenericDisabled(configuredGeneric) {
		return invoker.Invoke(ctx, inv)
	}

	generic, g, err := resolveGeneralizer(configuredGeneric, inv)
	if err != nil {
		return &result.RPCResult{Err: err}
	}

	if isCallingToGenericService(invoker, inv) {

		mtdName := inv.MethodName()
		oldArgs := inv.Arguments()

		types := make([]string, 0, len(oldArgs))
		args := make([]hessian.Object, 0, len(oldArgs))

		for _, arg := range oldArgs {
			typ, err := g.GetType(arg)
			if err != nil {
				// The error can quote the arguments, so the span gets the method only.
				spanErr := fmt.Errorf("[Filter][Generic] failed to get type, method=%s", mtdName)
				logger.CtxErrorf(dubboLogger.WithSpanError(ctx, spanErr), "[Filter][Generic] failed to get type, err=%v", err)
			}
			obj, err := g.Generalize(arg)
			if err != nil {
				spanErr := fmt.Errorf("[Filter][Generic] generalization failed, method=%s", mtdName)
				logger.CtxErrorf(dubboLogger.WithSpanError(ctx, spanErr), "[Filter][Generic] generalization failed, err=%v", err)
				return invoker.Invoke(ctx, inv)
			}
			types = append(types, typ)
			args = append(args, obj)
		}

		// construct a new invocation for generic call
		newArgs := []any{
			mtdName,
			types,
			args,
		}

		// For Triple protocol non-IDL mode, we need to set parameterRawValues
		// The format is [param1, param2, ..., paramN, reply] where the last element is the reply placeholder
		// Triple invoker slices as: request = inRaw[0:len-1], reply = inRaw[len-1]
		// So for generic call, we need [methodName, types, args, reply] to get request = [methodName, types, args]
		reply := inv.Reply()
		parameterRawValues := []any{mtdName, types, args, reply}

		newIvc := invocation.NewRPCInvocationWithOptions(
			invocation.WithMethodName(constant.Generic),
			invocation.WithArguments(newArgs),
			invocation.WithParameterRawValues(parameterRawValues),
			invocation.WithAttachments(inv.Attachments()),
			invocation.WithReply(reply),
		)
		newIvc.SetAttachment(constant.GenericKey, generic)

		// Copy CallType attribute from original invocation for Triple protocol support
		// If not present, set default to CallUnary for generic calls
		if callType, ok := inv.GetAttribute(constant.CallTypeKey); ok {
			newIvc.SetAttribute(constant.CallTypeKey, callType)
		} else {
			newIvc.SetAttribute(constant.CallTypeKey, constant.CallUnary)
		}

		rpcerror.RebindObservation(ctx, inv, newIvc)
		ctx = base.TransferRetryAttempt(ctx, inv, newIvc)
		if f.captureExemplars {
			ctx = rpcexemplar.Rebind(ctx, inv, newIvc)
		}
		return invoker.Invoke(ctx, newIvc)
	} else if isMakingAGenericCall(invoker, inv) {
		// Arguments format: [methodName string, types []string, args []hessian.Object]
		oldArgs := inv.Arguments()
		reply := inv.Reply()

		// For Triple protocol non-IDL mode, we need to set parameterRawValues
		// parameterRawValues format: [methodName, types, args, reply]
		// Triple invoker slices as: request = inRaw[0:len-1], reply = inRaw[len-1]
		parameterRawValues := []any{oldArgs[0], oldArgs[1], oldArgs[2], reply}

		newIvc := invocation.NewRPCInvocationWithOptions(
			invocation.WithMethodName(inv.MethodName()),
			invocation.WithArguments(oldArgs),
			invocation.WithParameterRawValues(parameterRawValues),
			invocation.WithAttachments(inv.Attachments()),
			invocation.WithReply(reply),
		)
		newIvc.SetAttachment(constant.GenericKey, generic)

		// Set CallType for Triple protocol support
		if callType, ok := inv.GetAttribute(constant.CallTypeKey); ok {
			newIvc.SetAttribute(constant.CallTypeKey, callType)
		} else {
			newIvc.SetAttribute(constant.CallTypeKey, constant.CallUnary)
		}

		rpcerror.RebindObservation(ctx, inv, newIvc)
		ctx = base.TransferRetryAttempt(ctx, inv, newIvc)
		if f.captureExemplars {
			ctx = rpcexemplar.Rebind(ctx, inv, newIvc)
		}
		return invoker.Invoke(ctx, newIvc)
	}
	return invoker.Invoke(ctx, inv)
}

// OnResponse deserializes the map result to the target struct if reply is provided.
// If inv.Reply() is a non-nil pointer to a struct, the map result will be automatically
// deserialized into it using the appropriate generalizer.
func (f *genericFilter) OnResponse(_ context.Context, res result.Result, invoker base.Invoker,
	inv base.Invocation) result.Result {
	// Only process if this is a generic call and there's no error
	if res.Error() != nil {
		return res
	}

	// Check if this is a generic invocation
	configuredGeneric := invoker.GetURL().GetParam(constant.GenericKey, "")
	if isGenericDisabled(configuredGeneric) {
		return res
	}
	generic, g, err := resolveGeneralizer(configuredGeneric, inv)
	if err != nil {
		res.SetError(err)
		res.SetResult(nil)
		return res
	}

	// Get the reply from invocation
	reply := inv.Reply()
	if reply == nil {
		return res
	}

	// Check if reply is a valid pointer
	replyValue := reflect.ValueOf(reply)
	if replyValue.Kind() != reflect.Pointer || replyValue.IsNil() {
		return res
	}

	// Get the result data
	data := res.Result()
	if data == nil {
		return res
	}
	replyElem := replyValue.Elem()
	dataValue := reflect.ValueOf(data)
	if replyElem.Kind() == reflect.Interface && dataValue.Type().AssignableTo(replyElem.Type()) {
		if dataValue.Kind() == reflect.Pointer && dataValue.Pointer() == replyValue.Pointer() {
			return res
		}
		replyElem.Set(dataValue)
		return res
	}

	if !shouldRealizeTypedResult(data, generic) {
		return res
	}

	// Get the element type that the pointer points to
	replyElemType := replyElem.Type()

	// Realize the map/slice to the target struct using shared helper
	realized, err := realizeResult(data, replyElemType, g)
	if err != nil {
		logger.Warnf("[Filter][Generic] failed to deserialize generic result, err=%v", err)
		res.SetError(err)
		res.SetResult(nil)
		return res
	}

	if err := setRealizedReply(replyValue, realized); err != nil {
		logger.Warnf("[Filter][Generic] failed to set generic result reply, err=%v", err)
		res.SetError(err)
		res.SetResult(nil)
		return res
	}

	// Update the result with the deserialized reply
	res.SetResult(reply)

	return res
}
