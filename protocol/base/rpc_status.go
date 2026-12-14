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
	statusOwnersMu      sync.RWMutex
	statusOwners        = make(map[string]int)
	invokerBlackList    sync.Map     // store unhealthy url blackList
	blackListCacheDirty atomic.Bool  // store if the cache in chain is not refreshed by blacklist
	blackListRefreshing atomic.Int32 // store if the refresing method is processing
)

type urlStatistics struct {
	service      RPCStatus
	methods      sync.Map // method name -> *RPCStatus
	ephemeral    atomic.Bool
	legacyActive map[string]int // pending BeginCount calls by method, guarded by statusOwnersMu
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
		// Only RetainURLStatus can publish an entry as owned.
		fresh := &urlStatistics{}
		fresh.ephemeral.Store(true)
		stats, _ = rpcStatistics.LoadOrStore(key, fresh)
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

func lookupStatistics(url *common.URL) *urlStatistics {
	if url == nil {
		return nil
	}
	raw, _ := rpcStatistics.Load(url.Key())
	stats, _ := raw.(*urlStatistics)
	return stats
}

// GetURLStatus returns live counters for an existing URL. A missing URL gets
// a detached zero value, so polling a removed provider cannot recreate it.
// Use RetainURLStatus to observe a URL before its first call.
func GetURLStatus(url *common.URL) *RPCStatus {
	if stats := lookupStatistics(url); stats != nil {
		return &stats.service
	}
	return &RPCStatus{}
}

// GetMethodStatus returns live method counters or a detached zero value if
// the URL is absent.
func GetMethodStatus(url *common.URL, methodName string) *RPCStatus {
	if stats := lookupStatistics(url); stats != nil {
		return stats.methodStatus(methodName)
	}
	return &RPCStatus{}
}

// GetMethodActive returns the active count without creating a status entry.
func GetMethodActive(url *common.URL, methodName string) int32 {
	stats := lookupStatistics(url)
	if stats == nil {
		return 0
	}
	status, found := stats.methods.Load(methodName)
	if !found {
		return 0
	}
	return status.(*RPCStatus).GetActive()
}

// RPCStatusCall holds the counters used by a single invocation.
type RPCStatusCall struct {
	key     string
	stats   *urlStatistics
	service *RPCStatus
	method  *RPCStatus
}

// BeginStatusCall starts an invocation against one generation of URL statistics.
// If the URL has no active cache owner (for example, a stale invoker snapshot
// after removal or an unmanaged direct invoker), the temporary entry is removed
// automatically when its last in-flight call finishes.
func BeginStatusCall(url *common.URL, methodName string) RPCStatusCall {
	if url == nil {
		return RPCStatusCall{}
	}
	key := url.Key()
	stats := beginService(key)
	method := stats.methodStatus(methodName)
	beginCount0(method)
	return RPCStatusCall{
		key:     key,
		stats:   stats,
		service: &stats.service,
		method:  method,
	}
}

func beginService(key string) *urlStatistics {
	if raw, ok := rpcStatistics.Load(key); ok {
		stats := raw.(*urlStatistics)
		if !stats.ephemeral.Load() {
			beginCount0(&stats.service)
			// The last owner may have removed or retired this generation.
			if current, _ := rpcStatistics.Load(key); current == stats && !stats.ephemeral.Load() {
				return stats
			}
			stats.service.active.Add(-1)
		}
	}

	// Exclude final cleanup until the temporary entry has an active call.
	statusOwnersMu.RLock()
	stats := getStatistics(key)
	beginCount0(&stats.service)
	statusOwnersMu.RUnlock()
	return stats
}

// End completes the invocation against the same counters used at start.
func (call RPCStatusCall) End(elapsed int64, succeeded bool) {
	if call.stats == nil {
		return
	}
	endCount0(call.service, elapsed, succeeded)
	endCount0(call.method, elapsed, succeeded)
	if call.stats.ephemeral.Load() && call.service.GetActive() == 0 {
		statusOwnersMu.Lock()
		if statusOwners[call.key] == 0 && call.stats.ephemeral.Load() && call.service.GetActive() == 0 {
			rpcStatistics.CompareAndDelete(call.key, call.stats)
		}
		statusOwnersMu.Unlock()
	}
}

// BeginCount starts a legacy call. Pin its generation until EndCount because
// the legacy API only passes a URL and method back to the completion path.
// Without a cache owner, the last completion releases the entry.
//
// Deprecated: Use BeginStatusCall and RPCStatusCall.End instead.
func BeginCount(url *common.URL, methodName string) {
	if url == nil {
		return
	}
	key := url.Key()
	statusOwnersMu.Lock()
	defer statusOwnersMu.Unlock()
	stats := getStatistics(key)
	if stats.legacyActive == nil {
		stats.legacyActive = make(map[string]int)
	}
	stats.legacyActive[methodName]++
	beginCount0(&stats.service)
	beginCount0(stats.methodStatus(methodName))
}

// EndCount completes a matching legacy call. Ignore unmatched completions,
// including ones invalidated by CleanAllStatus.
//
// Deprecated: Use BeginStatusCall and RPCStatusCall.End instead.
func EndCount(url *common.URL, methodName string, elapsed int64, succeeded bool) {
	if url == nil {
		return
	}
	key := url.Key()
	statusOwnersMu.Lock()
	defer statusOwnersMu.Unlock()
	raw, found := rpcStatistics.Load(key)
	if !found {
		return
	}
	stats := raw.(*urlStatistics)
	switch stats.legacyActive[methodName] {
	case 0:
		return
	case 1:
		delete(stats.legacyActive, methodName)
	default:
		stats.legacyActive[methodName]--
	}
	endCount0(&stats.service, elapsed, succeeded)
	endCount0(stats.methodStatus(methodName), elapsed, succeeded)
	if stats.ephemeral.Load() && stats.service.GetActive() == 0 {
		rpcStatistics.Delete(key)
	}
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

// CleanAllStatus resets all generations and invalidates outstanding owner releases.
func CleanAllStatus() {
	statusOwnersMu.Lock()
	clear(statusOwners)
	rpcStatistics.Clear()
	statusOwnersMu.Unlock()
	delete3 := func(key, _ any) bool {
		invokerBlackList.Delete(key)
		return true
	}
	invokerBlackList.Range(delete3)
}

// RetainURLStatus adds a cache owner for the URL. Call the release function when
// the invoker leaves the cache.
func RetainURLStatus(url *common.URL) func() {
	if url == nil {
		return func() {}
	}
	key := url.Key()
	statusOwnersMu.Lock()
	statusOwners[key]++
	stats := getStatistics(key)
	stats.ephemeral.Store(false)
	statusOwnersMu.Unlock()
	return sync.OnceFunc(func() {
		statusOwnersMu.Lock()
		defer statusOwnersMu.Unlock()
		if current, _ := rpcStatistics.Load(key); current != stats {
			return
		}
		if statusOwners[key] > 1 {
			statusOwners[key]--
			return
		}
		delete(statusOwners, key)
		if len(stats.legacyActive) > 0 {
			stats.ephemeral.Store(true)
			return
		}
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
