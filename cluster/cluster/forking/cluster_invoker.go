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

package forking

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"
)

import (
	"dubbo.apache.org/dubbo-go/v3/cluster/cluster/base"
	"dubbo.apache.org/dubbo-go/v3/cluster/directory"
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	protocolbase "dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
)

type forkingClusterInvoker struct {
	base.BaseClusterInvoker
}

func newForkingClusterInvoker(directory directory.Directory) protocolbase.Invoker {
	return &forkingClusterInvoker{
		BaseClusterInvoker: base.NewBaseClusterInvoker(directory),
	}
}

func (invoker *forkingClusterInvoker) Invoke(ctx context.Context, invocation protocolbase.Invocation) result.Result {
	if err := invoker.CheckWhetherDestroyed(); err != nil {
		return &result.RPCResult{Err: err}
	}

	invokers := invoker.Directory.List(invocation)
	if err := invoker.CheckInvokers(invokers, invocation); err != nil {
		return &result.RPCResult{Err: err}
	}

	var selected []protocolbase.Invoker
	// Read the reference settings from an invoker URL: with a registry, the
	// directory URL is the registry URL and does not carry them.
	url := invokers[0].GetURL()
	forks := url.GetParamByIntValue(constant.ForksKey, constant.DefaultForks)
	timeout := getTimeout(url, invocation)
	if forks < 0 || forks > len(invokers) {
		selected = invokers
	} else {
		loadBalance := base.GetLoadBalance(invokers[0], invocation.ActualMethodName())
		for range forks {
			// Reselection can reuse a peer once the healthy subset is exhausted.
			ivk := invoker.DoSelect(loadBalance, invocation, invokers, selected)
			if ivk != nil && !slices.Contains(selected, ivk) {
				selected = append(selected, ivk)
			}
		}
	}

	if err := ctx.Err(); err != nil {
		return &result.RPCResult{Err: err}
	}
	if len(selected) == 0 {
		return &result.RPCResult{Err: errors.New("forking invocation selected no providers")}
	}

	// Each fork can send its result even if Invoke has already returned.
	resCh := make(chan forkResult, len(selected))
	forkCtx, cancel := context.WithCancel(ctx)
	// Cancellation is best-effort: providers must honor the context to stop early.
	defer cancel()

	for _, ivk := range selected {
		fork := cloneForFork(invocation)
		go func(k protocolbase.Invoker, f *forkInvocation) {
			resCh <- forkResult{res: k.Invoke(forkCtx, f.invocation), fork: f}
		}(ivk, fork)
	}

	// A non-positive timeout disables the Forking timer.
	var timeoutCh <-chan time.Time
	if timeout > 0 {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		timeoutCh = timer.C
	}
	var providerErrs []error
	for range selected {
		select {
		case fr := <-resCh:
			// A provider may send its result as the caller's context is canceled.
			if err := ctx.Err(); err != nil {
				return &result.RPCResult{Err: err}
			}
			if fr.res == nil {
				providerErrs = append(providerErrs, errors.New("forking provider returned a nil result"))
				continue
			}
			err := fr.res.Error()
			if err == nil {
				fr.fork.commit(fr.res)
				return fr.res
			}
			providerErrs = append(providerErrs, err)
		case <-ctx.Done():
			return &result.RPCResult{Err: ctx.Err()}
		case <-timeoutCh:
			if err := ctx.Err(); err != nil {
				return &result.RPCResult{Err: err}
			}
			return &result.RPCResult{Err: fmt.Errorf("forking invocation timed out after %s", timeout)}
		}
	}
	return &result.RPCResult{Err: fmt.Errorf("all forked providers failed: %w", errors.Join(providerErrs...))}
}

// getTimeout returns how long to wait for a successful forked result.
// It uses the per-call timeout if set, otherwise the reference timeout.
// Both are duration strings such as "3s".
func getTimeout(url *common.URL, invocation protocolbase.Invocation) time.Duration {
	if v, ok := invocation.GetAttachment(constant.TimeoutKey); ok {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
	}
	return url.GetParamDuration(constant.TimeoutKey, strconv.Itoa(constant.DefaultTimeout)+"ms")
}
