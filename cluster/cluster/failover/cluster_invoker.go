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

package failover

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
)

import (
	"github.com/dubbogo/gost/log/logger"
)

import (
	cluster "dubbo.apache.org/dubbo-go/v3/cluster/cluster"
	"dubbo.apache.org/dubbo-go/v3/cluster/cluster/base"
	"dubbo.apache.org/dubbo-go/v3/cluster/directory"
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/rpcerror"
	dubboLogger "dubbo.apache.org/dubbo-go/v3/logger"
	protocolbase "dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
	"dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol"
)

type failoverClusterInvoker struct {
	base.BaseClusterInvoker
}

func newFailoverClusterInvoker(directory directory.Directory) protocolbase.Invoker {
	return &failoverClusterInvoker{
		BaseClusterInvoker: base.NewBaseClusterInvoker(directory),
	}
}

func (invoker *failoverClusterInvoker) Invoke(ctx context.Context, invocation protocolbase.Invocation) result.Result {
	var (
		res      result.Result
		retryErr error
		invoked  []protocolbase.Invoker
		failures int
		ivk      protocolbase.Invoker
	)
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return &result.RPCResult{Err: err}
	}

	invokers := invoker.Directory.List(invocation)
	if err := ctx.Err(); err != nil {
		return &result.RPCResult{Err: err}
	}
	if err := invoker.CheckInvokersWithContext(ctx, invokers, invocation); err != nil {
		return &result.RPCResult{Err: err}
	}

	methodName := invocation.ActualMethodName()
	retries := getRetries(invokers, methodName, invocation)
	loadBalance := base.GetLoadBalance(invokers[0], methodName)
	var retryAttempt int

	for i := 0; i <= retries; i++ {
		if err := ctx.Err(); err != nil {
			return canceledResult(res, err)
		}
		// Reselect before retry to avoid a change of candidate `invokers`.
		// NOTE: if `invokers` changed, then `invoked` also lose accuracy.
		if i > 0 {
			if err := invoker.CheckWhetherDestroyed(); err != nil {
				return &result.RPCResult{Err: err}
			}

			invokers = invoker.Directory.List(invocation)
			if err := ctx.Err(); err != nil {
				return canceledResult(res, err)
			}
			if err := invoker.CheckInvokersWithContext(ctx, invokers, invocation); err != nil {
				return &result.RPCResult{Err: err}
			}
		}
		// Publish Retry and Select together only after routing has finished.
		ivk = invoker.DoSelect(loadBalance, invocation, invokers, invoked)
		if err := ctx.Err(); err != nil {
			return canceledResult(res, err)
		}
		if ivk == nil {
			continue
		}
		invoked = append(invoked, ivk)
		// The metrics filter counts an attempt of the invocation marked in its
		// context as a retry. Attempts of the same invocation inside an enclosing
		// retry, such as a group failover inside a multi-group failover, inherit
		// the mark; other RPCs started with this context do not match it.
		attemptCtx := ctx
		if len(invoked) > 1 {
			attemptCtx = protocolbase.WithRetryAttempt(ctx, invocation)
		}
		if err := ctx.Err(); err != nil {
			return canceledResult(res, err)
		}
		if observer := cluster.DiagnosticsFromContext(ctx, invocation); observer != nil {
			if retryErr != nil {
				observer.Retry(retryAttempt, retryErr)
			}
			if url := ivk.GetURL(); url != nil {
				name := url.GetMethodParam(methodName, constant.LoadbalanceKey,
					url.GetParam(constant.LoadbalanceKey, constant.DefaultLoadBalance))
				observer.Select(i+1, name, net.JoinHostPort(url.Ip, url.Port))
			}
		}
		if err := ctx.Err(); err != nil {
			return canceledResult(res, err)
		}
		res = ivk.Invoke(attemptCtx, invocation)
		err := res.Error()
		if err == nil || ctx.Err() != nil || isNonRetryableError(err) {
			return res
		}
		failures++
		retryErr = err
		retryAttempt = i + 2 // Keep the original retry number across skipped selections.
	}
	ip := common.GetLocalIp()
	invokerSvc := invoker.GetURL().Service()
	invokerUrl := invoker.Directory.GetURL()
	if ivk == nil {
		if observer := cluster.DiagnosticsFromContext(ctx, invocation); observer != nil {
			observer.NoProvider()
		}
		logger.CtxErrorf(ctx, "[Cluster][Failover] no provider available, method=%s service=%s", methodName, invokerSvc)
		return &result.RPCResult{
			Err: fmt.Errorf("failed to invoke the method %s of the service %s .No provider is available because can't connect server",
				methodName, invokerSvc),
		}
	}

	// The registry URL can hold credentials and the error text can hold remote
	// data, so the span gets the method, service and counts only. The log line
	// keeps the rest.
	spanErr := fmt.Errorf("[Cluster][Failover] invoke failed after retries, method=%s service=%s retries=%d providers=%d/%d",
		methodName, invokerSvc, retries, failures, len(invokers))
	logger.CtxErrorf(dubboLogger.WithSpanError(ctx, spanErr),
		"[Cluster][Failover] invoke failed after retries, method=%s service=%s retries=%d providers=%d/%d registry=%s consumer=%s version=%s lastErr=%v",
		methodName, invokerSvc, retries, failures, len(invokers), invokerUrl, ip, constant.Version, res.Error().Error())

	return res
}

// A provider timeout can still fail over while the caller's context is live.
// Keep retrying unclassified failures for compatibility with other protocols.
func isNonRetryableError(err error) bool {
	classification := rpcerror.Classify(err)
	switch triple_protocol.Code(classification.ProtocolCode) {
	case triple_protocol.CodeCanceled, triple_protocol.CodeInvalidArgument,
		triple_protocol.CodeNotFound, triple_protocol.CodeAlreadyExists,
		triple_protocol.CodePermissionDenied, triple_protocol.CodeFailedPrecondition,
		triple_protocol.CodeOutOfRange, triple_protocol.CodeUnimplemented,
		triple_protocol.CodeDataLoss, triple_protocol.CodeUnauthenticated, triple_protocol.CodeBizError:
		return true
	case 0:
		// Classify drops conflicting evidence. Preserve the existing wire business error rule.
		if triple_protocol.CodeOf(err) == triple_protocol.CodeBizError && triple_protocol.IsWireError(err) {
			return true
		}
		if errors.Is(err, context.Canceled) {
			return true
		}
	}
	return classification.Category == rpcerror.CategoryBusiness || classification.Category == rpcerror.CategoryCodec
}

func canceledResult(res result.Result, err error) result.Result {
	if res != nil {
		return res
	}
	return &result.RPCResult{Err: err}
}

func getRetries(invokers []protocolbase.Invoker, methodName string, invocation protocolbase.Invocation) int {
	// Todo(finalt) Temporarily solve the problem that the retries is not valid
	// An unset retries attachment is empty; skip it without a failed parse.
	if retries, ok := invocation.GetAttachment(constant.RetriesKey); ok && retries != "" {
		if rInt, err := strconv.Atoi(retries); err == nil {
			return rInt
		}
	}
	if len(invokers) <= 0 {
		return constant.DefaultRetriesInt
	}
	url := invokers[0].GetURL()

	retries := url.GetMethodParamIntValue(methodName, constant.RetriesKey,
		url.GetParamByIntValue(constant.RetriesKey, constant.DefaultRetriesInt))

	if retries < 0 {
		return constant.DefaultRetriesInt
	}
	return retries
}
