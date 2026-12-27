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

// Package base implements invoker for the manipulation of cluster strategy.
package base

import (
	"context"
	"fmt"
	"net"
	"slices"
	"sync"
)

import (
	"github.com/dubbogo/gost/log/logger"

	uberatomic "go.uber.org/atomic"
)

import (
	cluster "dubbo.apache.org/dubbo-go/v3/cluster/cluster"
	"dubbo.apache.org/dubbo-go/v3/cluster/directory"
	"dubbo.apache.org/dubbo-go/v3/cluster/loadbalance"
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
)

type BaseClusterInvoker struct {
	Directory      directory.Directory
	AvailableCheck bool
	Destroyed      *uberatomic.Bool
	StickyInvoker  base.Invoker

	// stickyLock guards StickyInvoker against the data race between IsAvailable
	// (read) and DoSelect (read/write). It is unexported so the public field and
	// constructor signatures stay source-compatible across the v3.x line.
	stickyLock sync.RWMutex
}

func NewBaseClusterInvoker(directory directory.Directory) BaseClusterInvoker {
	return BaseClusterInvoker{
		Directory:      directory,
		AvailableCheck: true,
		Destroyed:      uberatomic.NewBool(false),
	}
}

func (invoker *BaseClusterInvoker) GetURL() *common.URL {
	return invoker.Directory.GetURL()
}

func (invoker *BaseClusterInvoker) Destroy() {
	// this is must atom operation
	if invoker.Destroyed.CompareAndSwap(false, true) {
		invoker.Directory.Destroy()
	}
}

func (invoker *BaseClusterInvoker) IsAvailable() bool {
	if sticky := invoker.getStickyInvoker(); sticky != nil {
		return sticky.IsAvailable()
	}
	return invoker.Directory.IsAvailable()
}

// getStickyInvoker returns the sticky invoker under a read lock.
func (invoker *BaseClusterInvoker) getStickyInvoker() base.Invoker {
	invoker.stickyLock.RLock()
	defer invoker.stickyLock.RUnlock()
	return invoker.StickyInvoker
}

// setStickyInvoker replaces the sticky invoker under a write lock.
func (invoker *BaseClusterInvoker) setStickyInvoker(v base.Invoker) {
	invoker.stickyLock.Lock()
	defer invoker.stickyLock.Unlock()
	invoker.StickyInvoker = v
}

// CheckInvokers checks invokers' status if is available or not
func (invoker *BaseClusterInvoker) CheckInvokers(invokers []base.Invoker, invocation base.Invocation) error {
	if len(invokers) == 0 {
		ip := common.GetLocalIp()
		url := invoker.Directory.GetURL()
		var service, registry string
		if url != nil {
			serviceURL := url
			if url.SubURL != nil {
				serviceURL = url.SubURL
			}
			service, registry = serviceURL.ServiceKey(), url.Location
		}
		return fmt.Errorf("failed to invoke the method %v. No provider available for the service %v from "+
			"registry %v on the consumer %v using the dubbo version %v .Please check if the providers have been started and registered",
			invocation.MethodName(), service, registry, ip, constant.Version)
	}
	return nil
}

// CheckWhetherDestroyed checks if cluster invoker was destroyed or not
func (invoker *BaseClusterInvoker) CheckWhetherDestroyed() error {
	if invoker.Destroyed.Load() {
		ip := common.GetLocalIp()
		return fmt.Errorf("rpc cluster invoker for %v on consumer %v use dubbo version %v is now destroyed! can not invoke any more",
			invoker.Directory.GetURL().Service(), ip, constant.Version)
	}
	return nil
}

func (invoker *BaseClusterInvoker) DoSelect(lb loadbalance.LoadBalance, invocation base.Invocation, invokers []base.Invoker, invoked []base.Invoker) base.Invoker {
	var selectedInvoker base.Invoker
	if len(invokers) <= 0 {
		return selectedInvoker
	}

	url := invokers[0].GetURL()
	sticky := url.GetParamBool(constant.StickyKey, false)
	// Get the service method sticky config if have
	sticky = url.GetMethodParamBool(invocation.MethodName(), constant.StickyKey, sticky)

	stickyInvoker := invoker.getStickyInvoker()
	if stickyInvoker != nil && !isInvoked(stickyInvoker, invokers) {
		invoker.setStickyInvoker(nil)
		stickyInvoker = nil
	}

	if sticky && invoker.AvailableCheck &&
		stickyInvoker != nil && stickyInvoker.IsAvailable() &&
		(invoked == nil || !isInvoked(stickyInvoker, invoked)) {
		return stickyInvoker
	}

	selectedInvoker = invoker.doSelectInvoker(lb, invocation, invokers, invoked)
	if sticky {
		invoker.setStickyInvoker(selectedInvoker)
	}
	return selectedInvoker
}

func (invoker *BaseClusterInvoker) doSelectInvoker(lb loadbalance.LoadBalance, invocation base.Invocation, invokers []base.Invoker, invoked []base.Invoker) base.Invoker {
	if len(invokers) == 0 {
		return nil
	}
	go base.TryRefreshBlackList()
	if len(invokers) == 1 {
		if invokers[0].IsAvailable() {
			return invokers[0]
		}
		base.SetInvokerUnhealthyStatus(invokers[0])
		logger.Errorf("[Cluster] invoker unavailable, serviceKey=%s, reason=nil", invokers[0].GetURL().ServiceKey())
		return nil
	}

	selectedInvoker := lb.Select(invokers, invocation)

	// judge if the selected Invoker is invoked and available
	if (!selectedInvoker.IsAvailable() && invoker.AvailableCheck) || isInvoked(selectedInvoker, invoked) {
		base.SetInvokerUnhealthyStatus(selectedInvoker)
		otherInvokers := getOtherInvokers(invokers, selectedInvoker)
		// do reselect
		for range 3 {
			if len(otherInvokers) == 0 {
				// no other ivk to reselect, return to fallback
				break
			}
			reselectedInvoker := lb.Select(otherInvokers, invocation)
			if isInvoked(reselectedInvoker, invoked) {
				otherInvokers = getOtherInvokers(otherInvokers, reselectedInvoker)
				continue
			}
			if !reselectedInvoker.IsAvailable() {
				logger.Infof("[Cluster] invoker unavailable, ip=%s", invoker.GetURL().Ip)
				base.SetInvokerUnhealthyStatus(reselectedInvoker)
				otherInvokers = getOtherInvokers(otherInvokers, reselectedInvoker)
				continue
			}
			return reselectedInvoker
		}
	}

	return selectedInvoker
}

func isInvoked(selectedInvoker base.Invoker, invoked []base.Invoker) bool {
	selectedInvoker = originalInvoker(selectedInvoker)
	return slices.ContainsFunc(invoked, func(invoker base.Invoker) bool {
		return originalInvoker(invoker) == selectedInvoker
	})
}

// originalInvoker returns the invoker behind a router's wrapper. The script router wraps
// the invokers again on every call, so two wrappers of the same provider are not equal.
func originalInvoker(invoker base.Invoker) base.Invoker {
	if wrapper, ok := invoker.(interface{ Unwrap() base.Invoker }); ok {
		return wrapper.Unwrap()
	}
	return invoker
}

func GetLoadBalance(invoker base.Invoker, methodName string) loadbalance.LoadBalance {
	url := invoker.GetURL()

	// Get the service loadbalance config
	lb := url.GetParam(constant.LoadbalanceKey, constant.DefaultLoadBalance)

	// Get the service method loadbalance config if have
	if v := url.GetMethodParam(methodName, constant.LoadbalanceKey, ""); len(v) > 0 {
		lb = v
	}
	return extension.GetLoadbalance(lb)
}

func getOtherInvokers(invokers []base.Invoker, invoker base.Invoker) []base.Invoker {
	otherInvokers := make([]base.Invoker, 0)
	for _, i := range invokers {
		if i != invoker {
			otherInvokers = append(otherInvokers, i)
		}
	}
	return otherInvokers
}

// CheckInvokersWithContext reports routing failures to the current consumer
// observer while preserving CheckInvokers for existing cluster implementations.
func (invoker *BaseClusterInvoker) CheckInvokersWithContext(ctx context.Context, invokers []base.Invoker, invocation base.Invocation) error {
	err := invoker.CheckInvokers(invokers, invocation)
	if err != nil {
		if observer := cluster.DiagnosticsFromContext(ctx, invocation); observer != nil {
			observer.NoProvider()
		}
	}
	return err
}

// DoSelectWithContext records the final peer after sticky/reselection logic.
func (invoker *BaseClusterInvoker) DoSelectWithContext(ctx context.Context, lb loadbalance.LoadBalance, invocation base.Invocation, invokers, invoked []base.Invoker, attempt int) base.Invoker {
	selected := invoker.DoSelect(lb, invocation, invokers, invoked)
	if observer := cluster.DiagnosticsFromContext(ctx, invocation); observer != nil && selected != nil {
		if url := selected.GetURL(); url != nil {
			name := url.GetMethodParam(invocation.ActualMethodName(), constant.LoadbalanceKey,
				url.GetParam(constant.LoadbalanceKey, constant.DefaultLoadBalance))
			observer.Select(attempt, name, net.JoinHostPort(url.Ip, url.Port))
		}
	}
	return selected
}
