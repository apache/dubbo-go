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

package base

import (
	"sync"
	"sync/atomic"
	"time"
)

import (
	"github.com/dubbogo/gost/log/logger"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
)

var (
	rpcStatistics       sync.Map // URL key -> *urlStatistics
	statusOwnersMu      sync.Mutex
	statusOwners        = make(map[string]int)
	invokerBlackList    sync.Map     // store unhealthy url blackList
	blackListCacheDirty atomic.Bool  // store if the cache in chain is not refreshed by blacklist
	blackListRefreshing atomic.Int32 // store if the refresing method is processing
)

type urlStatistics struct {
	service RPCStatus
	methods sync.Map // method name -> *RPCStatus
}

// RPCStatus is URL statistics.
type RPCStatus struct {
	active                        atomic.Int32
	failed                        atomic.Int32
	total                         atomic.Int32
	totalElapsed                  atomic.Int64
	failedElapsed                 atomic.Int64
	maxElapsed                    atomic.Int64
	failedMaxElapsed              atomic.Int64
	succeededMaxElapsed           atomic.Int64
	successiveRequestFailureCount atomic.Int32
	lastRequestFailedTimestamp    atomic.Int64
}

// GetActive gets active.
func (rpc *RPCStatus) GetActive() int32 {
	return rpc.active.Load()
}

// GetFailed gets failed.
func (rpc *RPCStatus) GetFailed() int32 {
	return rpc.failed.Load()
}

// GetTotal gets total.
func (rpc *RPCStatus) GetTotal() int32 {
	return rpc.total.Load()
}

// GetTotalElapsed gets total elapsed.
func (rpc *RPCStatus) GetTotalElapsed() int64 {
	return rpc.totalElapsed.Load()
}

// GetFailedElapsed gets failed elapsed.
func (rpc *RPCStatus) GetFailedElapsed() int64 {
	return rpc.failedElapsed.Load()
}

// GetMaxElapsed gets max elapsed.
func (rpc *RPCStatus) GetMaxElapsed() int64 {
	return rpc.maxElapsed.Load()
}

// GetFailedMaxElapsed gets failed max elapsed.
func (rpc *RPCStatus) GetFailedMaxElapsed() int64 {
	return rpc.failedMaxElapsed.Load()
}

// GetSucceededMaxElapsed gets succeeded max elapsed.
func (rpc *RPCStatus) GetSucceededMaxElapsed() int64 {
	return rpc.succeededMaxElapsed.Load()
}

// GetLastRequestFailedTimestamp gets last request failed timestamp.
func (rpc *RPCStatus) GetLastRequestFailedTimestamp() int64 {
	return rpc.lastRequestFailedTimestamp.Load()
}

// GetSuccessiveRequestFailureCount gets successive request failure count.
func (rpc *RPCStatus) GetSuccessiveRequestFailureCount() int32 {
	return rpc.successiveRequestFailureCount.Load()
}

func getStatistics(key string) *urlStatistics {
	stats, found := rpcStatistics.Load(key)
	if !found {
		stats, _ = rpcStatistics.LoadOrStore(key, &urlStatistics{})
	}
	return stats.(*urlStatistics)
}

func (s *urlStatistics) methodStatus(methodName string) *RPCStatus {
	rpcStatus, found := s.methods.Load(methodName)
	if !found {
		rpcStatus, _ = s.methods.LoadOrStore(methodName, &RPCStatus{})
	}
	return rpcStatus.(*RPCStatus)
}

// GetURLStatus gets or creates URL RPC status.
func GetURLStatus(url *common.URL) *RPCStatus {
	return &getStatistics(url.Key()).service
}

// GetMethodStatus gets or creates method RPC status.
func GetMethodStatus(url *common.URL, methodName string) *RPCStatus {
	return getStatistics(url.Key()).methodStatus(methodName)
}

// GetMethodActive returns the active count without creating a status entry.
func GetMethodActive(url *common.URL, methodName string) int32 {
	stats, found := rpcStatistics.Load(url.Key())
	if !found {
		return 0
	}
	status, found := stats.(*urlStatistics).methods.Load(methodName)
	if !found {
		return 0
	}
	return status.(*RPCStatus).GetActive()
}

// RPCStatusCall holds the counters used by a single invocation.
type RPCStatusCall struct {
	service *RPCStatus
	method  *RPCStatus
}

// BeginStatusCall starts an invocation against one generation of URL statistics.
func BeginStatusCall(url *common.URL, methodName string) RPCStatusCall {
	stats := getStatistics(url.Key())
	call := RPCStatusCall{service: &stats.service, method: stats.methodStatus(methodName)}
	beginCount0(call.service)
	beginCount0(call.method)
	return call
}

// End completes the invocation against the same counters used at start.
func (call RPCStatusCall) End(elapsed int64, succeeded bool) {
	endCount0(call.service, elapsed, succeeded)
	endCount0(call.method, elapsed, succeeded)
}

// BeginCount gets begin count.
func BeginCount(url *common.URL, methodName string) {
	BeginStatusCall(url, methodName)
}

// EndCount gets end count.
func EndCount(url *common.URL, methodName string, elapsed int64, succeeded bool) {
	stats := getStatistics(url.Key())
	endCount0(&stats.service, elapsed, succeeded)
	endCount0(stats.methodStatus(methodName), elapsed, succeeded)
}

// private methods
func beginCount0(rpcStatus *RPCStatus) {
	rpcStatus.active.Add(1)
}

func endCount0(rpcStatus *RPCStatus, elapsed int64, succeeded bool) {
	rpcStatus.active.Add(-1)
	rpcStatus.total.Add(1)
	rpcStatus.totalElapsed.Add(elapsed)

	updateMaxInt64(&rpcStatus.maxElapsed, elapsed)
	if succeeded {
		updateMaxInt64(&rpcStatus.succeededMaxElapsed, elapsed)
		rpcStatus.successiveRequestFailureCount.Store(0)
	} else {
		rpcStatus.lastRequestFailedTimestamp.Store(CurrentTimeMillis())
		rpcStatus.successiveRequestFailureCount.Add(1)
		rpcStatus.failed.Add(1)
		rpcStatus.failedElapsed.Add(elapsed)
		updateMaxInt64(&rpcStatus.failedMaxElapsed, elapsed)
	}
}

func updateMaxInt64(dst *atomic.Int64, val int64) {
	for {
		current := dst.Load()
		if val <= current || dst.CompareAndSwap(current, val) {
			return
		}
	}
}

// CurrentTimeMillis get current timestamp
func CurrentTimeMillis() int64 {
	return time.Now().UnixNano() / int64(time.Millisecond)
}

// CleanAllStatus is used to clean all status
func CleanAllStatus() {
	rpcStatistics.Clear()
	delete3 := func(key, _ any) bool {
		invokerBlackList.Delete(key)
		return true
	}
	invokerBlackList.Range(delete3)
}

// RemoveURLStatus removes the service and method statistics for the URL.
func RemoveURLStatus(url *common.URL) {
	if url == nil {
		return
	}
	rpcStatistics.Delete(url.Key())
}

// RetainURLStatus adds a cache owner for the URL. Call the release function when
// the invoker leaves the cache.
func RetainURLStatus(url *common.URL) func() {
	key := url.Key()
	statusOwnersMu.Lock()
	statusOwners[key]++
	statusOwnersMu.Unlock()
	return sync.OnceFunc(func() {
		statusOwnersMu.Lock()
		defer statusOwnersMu.Unlock()
		if statusOwners[key] > 1 {
			statusOwners[key]--
			return
		}
		delete(statusOwners, key)
		rpcStatistics.Delete(key)
	})
}

// GetInvokerHealthyStatus get invoker's conn healthy status
func GetInvokerHealthyStatus(invoker Invoker) bool {
	_, found := invokerBlackList.Load(invoker.GetURL().GetCacheInvokerMapKey())
	return !found
}

// SetInvokerUnhealthyStatus add target invoker to black list
func SetInvokerUnhealthyStatus(invoker Invoker) {
	invokerBlackList.Store(invoker.GetURL().GetCacheInvokerMapKey(), invoker)
	logger.Infof("[Protocol] add invoker to black list, ip=%s", invoker.GetURL().Location)
	blackListCacheDirty.Store(true)
}

// RemoveInvokerUnhealthyStatus remove unhealthy status of target invoker from blacklist
func RemoveInvokerUnhealthyStatus(invoker Invoker) {
	invokerBlackList.Delete(invoker.GetURL().GetCacheInvokerMapKey())
	logger.Infof("[Protocol] remove invoker from black list, ip=%s", invoker.GetURL().Location)
	blackListCacheDirty.Store(true)
}

// GetBlackListInvokers get at most size of blockSize invokers from black list
func GetBlackListInvokers(blockSize int) []Invoker {
	resultIvks := make([]Invoker, 0, 16)
	invokerBlackList.Range(func(k, v any) bool {
		resultIvks = append(resultIvks, v.(Invoker))
		return true
	})
	if blockSize > len(resultIvks) {
		return resultIvks
	}
	return resultIvks[:blockSize]
}

// RemoveUrlKeyUnhealthyStatus called when event of provider unregister, delete from black list
func RemoveUrlKeyUnhealthyStatus(key string) {
	invokerBlackList.Delete(key)
	logger.Infof("[Protocol] remove invoker from black list, key=%s", key)
	blackListCacheDirty.Store(true)
}

func GetAndRefreshState() bool {
	state := blackListCacheDirty.Load()
	blackListCacheDirty.Store(false)
	return state
}

// TryRefreshBlackList start 3 gr to check at most block=16 invokers in black list
// if target invoker is available, then remove it from black list
func TryRefreshBlackList() {
	if blackListRefreshing.CompareAndSwap(0, 1) {
		wg := sync.WaitGroup{}
		defer func() {
			blackListRefreshing.CompareAndSwap(1, 0)
		}()

		ivks := GetBlackListInvokers(constant.DefaultBlackListRecoverBlock)
		logger.Debugf("[Protocol] blackList len=%d", len(ivks))

		for i := range 3 {
			wg.Add(1)
			go func(ivks []Invoker, i int) {
				defer wg.Done()
				for j := range ivks {
					if j%3-i == 0 && ivks[j].IsAvailable() {
						RemoveInvokerUnhealthyStatus(ivks[j])
					}
				}
			}(ivks, i)
		}
		wg.Wait()
	}
}
