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
	"hash/maphash"
	"reflect"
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
	ownedStatistics     sync.Map // fast index of entries with cache owners
	statusSeed          = maphash.MakeSeed()
	statusShards        [64]statusShard
	invokerBlackList    sync.Map     // store unhealthy url blackList
	blackListCacheDirty atomic.Bool  // store if the cache in chain is not refreshed by blacklist
	blackListRefreshing atomic.Int32 // guards both synchronous and asynchronous refreshes

	blackListMu   sync.Mutex // keeps blacklist mutations and size updates in sync
	blackListSize atomic.Int64
)

// Each URL has one authoritative entry in its shard. Cache owners also publish
// it in ownedStatistics so regular calls can start without taking the lock.
type statusShard struct {
	sync.Mutex
	entries     map[string]*urlStatistics
	invalidated map[legacyCall]int
}

type legacyCall struct {
	key, method string
}

func shardForStatus(key string) *statusShard {
	return &statusShards[maphash.String(statusSeed, key)%uint64(len(statusShards))]
}

type urlStatistics struct {
	service      RPCStatus
	methods      sync.Map // method name -> *RPCStatus
	owners       atomic.Int32
	legacyActive map[string]int // pending BeginCount calls by method, guarded by the URL lock
	firstMethod  string
	firstStatus  RPCStatus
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

// Called with the URL lock held. Keep the first method inline so a short-lived
// direct call does not allocate a separate method map entry.
func (shard *statusShard) getStatistics(key, methodName string) *urlStatistics {
	if stats := shard.entries[key]; stats != nil {
		return stats
	}
	if shard.entries == nil {
		shard.entries = make(map[string]*urlStatistics)
	}
	stats := &urlStatistics{firstMethod: methodName}
	shard.entries[key] = stats
	return stats
}

func (s *urlStatistics) methodStatus(methodName string) *RPCStatus {
	if methodName == s.firstMethod {
		return &s.firstStatus
	}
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
	key := url.Key()
	if raw, ok := ownedStatistics.Load(key); ok {
		return raw.(*urlStatistics)
	}
	shard := shardForStatus(key)
	shard.Lock()
	stats := shard.entries[key]
	shard.Unlock()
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
	if methodName == stats.firstMethod {
		return stats.firstStatus.GetActive()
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
	stats := beginService(key, methodName)
	method := stats.methodStatus(methodName)
	beginCount0(method)
	return RPCStatusCall{
		key:     key,
		stats:   stats,
		service: &stats.service,
		method:  method,
	}
}

func beginService(key, methodName string) *urlStatistics {
	if raw, ok := ownedStatistics.Load(key); ok {
		stats := raw.(*urlStatistics)
		beginCount0(&stats.service)
		// The last owner may have removed or retired this generation.
		if current, _ := ownedStatistics.Load(key); current == stats && stats.owners.Load() > 0 {
			return stats
		}
		stats.service.active.Add(-1)
	}

	// Exclude final cleanup until the temporary entry has an active call.
	shard := shardForStatus(key)
	shard.Lock()
	stats := shard.getStatistics(key, methodName)
	beginCount0(&stats.service)
	shard.Unlock()
	return stats
}

// End completes the invocation against the same counters used at start.
func (call RPCStatusCall) End(elapsed int64, succeeded bool) {
	if call.stats == nil {
		return
	}
	endCount0(call.service, elapsed, succeeded)
	endCount0(call.method, elapsed, succeeded)
	if call.stats.owners.Load() == 0 && call.service.GetActive() == 0 {
		shard := shardForStatus(call.key)
		shard.Lock()
		if shard.entries[call.key] == call.stats && call.stats.owners.Load() == 0 && call.service.GetActive() == 0 {
			delete(shard.entries, call.key)
		}
		shard.Unlock()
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
	shard := shardForStatus(key)
	shard.Lock()
	defer shard.Unlock()
	stats := shard.getStatistics(key, methodName)
	if stats.legacyActive == nil {
		stats.legacyActive = make(map[string]int)
	}
	stats.legacyActive[methodName]++
	beginCount0(&stats.service)
	beginCount0(stats.methodStatus(methodName))
}

// EndCount completes a matching legacy call. For a given URL and method,
// pre-reset legacy calls must finish before post-reset legacy calls. The
// legacy API has no call identifier to distinguish out-of-order responses.
//
// Deprecated: Use BeginStatusCall and RPCStatusCall.End instead.
func EndCount(url *common.URL, methodName string, elapsed int64, succeeded bool) {
	if url == nil {
		return
	}
	key := url.Key()
	shard := shardForStatus(key)
	shard.Lock()
	defer shard.Unlock()
	call := legacyCall{key, methodName}
	if pending := shard.invalidated[call]; pending > 0 {
		if pending == 1 {
			delete(shard.invalidated, call)
		} else {
			shard.invalidated[call]--
		}
		return
	}
	stats := shard.entries[key]
	if stats == nil {
		return
	}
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
	if stats.owners.Load() == 0 && stats.service.GetActive() == 0 {
		delete(shard.entries, key)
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

// CleanAllStatus resets counters and invalidates outstanding owner releases.
// Every BeginCount still needs a matching EndCount, even across a reset.
func CleanAllStatus() {
	for i := range statusShards {
		statusShards[i].Lock()
	}
	// Remember only the number of legacy completions to discard, never the
	// old counters or owner handles.
	for i := range statusShards {
		shard := &statusShards[i]
		for key, stats := range shard.entries {
			for method, count := range stats.legacyActive {
				if shard.invalidated == nil {
					shard.invalidated = make(map[legacyCall]int)
				}
				shard.invalidated[legacyCall{key, method}] += count
			}
		}
		shard.entries = nil
	}
	ownedStatistics.Clear()
	for i := range statusShards {
		statusShards[i].Unlock()
	}
	blackListMu.Lock()
	invokerBlackList.Clear()
	blackListSize.Store(0)
	blackListMu.Unlock()
}

// RetainURLStatus adds a cache owner for the URL. Call the release function when
// the invoker leaves the cache.
func RetainURLStatus(url *common.URL) func() {
	if url == nil {
		return func() {}
	}
	key := url.Key()
	shard := shardForStatus(key)
	shard.Lock()
	stats := shard.getStatistics(key, "")
	if stats.owners.Add(1) == 1 {
		ownedStatistics.Store(key, stats)
	}
	shard.Unlock()
	return sync.OnceFunc(func() {
		shard.Lock()
		defer shard.Unlock()
		if shard.entries[key] != stats {
			return
		}
		if stats.owners.Add(-1) == 0 {
			ownedStatistics.Delete(key)
			if len(stats.legacyActive) == 0 {
				delete(shard.entries, key)
			}
		}
	})
}

// GetInvokerHealthyStatus get invoker's conn healthy status
func GetInvokerHealthyStatus(invoker Invoker) bool {
	_, found := invokerBlackList.Load(invoker.GetURL().GetCacheInvokerMapKey())
	return !found
}

// PreferHealthyInvokers preserves candidate order and returns the original
// slice if none or all are blacklisted. The bool reports the all-blacklisted
// fallback for a nonempty input. Callers must treat the result as read-only.
func PreferHealthyInvokers(invokers []Invoker) ([]Invoker, bool) {
	if len(invokers) == 0 || blackListSize.Load() == 0 {
		return invokers, false
	}

	var healthy []Invoker
	for i, ivk := range invokers {
		if isBlacklistedInstance(ivk) {
			if healthy == nil {
				healthy = make([]Invoker, i, len(invokers)-1)
				copy(healthy, invokers[:i])
			}
			continue
		}
		if healthy != nil {
			healthy = append(healthy, ivk)
		}
	}
	if healthy == nil {
		return invokers, false
	}
	if len(healthy) == 0 {
		return invokers, true
	}
	return healthy, false
}

func isBlacklistedInstance(ivk Invoker) bool {
	if ivk == nil {
		return false
	}
	url := ivk.GetURL()
	if url == nil {
		return false
	}
	// A directory can replace an invoker without changing the cache key.
	stored, found := invokerBlackList.Load(url.GetCacheInvokerMapKey())
	return found && reflect.TypeOf(ivk).Comparable() && stored == ivk
}

// SetInvokerUnhealthyStatus add target invoker to black list
func SetInvokerUnhealthyStatus(invoker Invoker) {
	key := invoker.GetURL().GetCacheInvokerMapKey()
	blackListMu.Lock()
	if _, loaded := invokerBlackList.Swap(key, invoker); !loaded {
		blackListSize.Add(1)
	}
	blackListMu.Unlock()
	logger.Infof("[Protocol] add invoker to black list, ip=%s", invoker.GetURL().Location)
	blackListCacheDirty.Store(true)
}

// RemoveInvokerUnhealthyStatus remove unhealthy status of target invoker from blacklist
func RemoveInvokerUnhealthyStatus(invoker Invoker) {
	deleteBlackListInvoker(invoker.GetURL().GetCacheInvokerMapKey())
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
	deleteBlackListInvoker(key)
	logger.Infof("[Protocol] remove invoker from black list, key=%s", key)
	blackListCacheDirty.Store(true)
}

func deleteBlackListInvoker(key string) {
	blackListMu.Lock()
	if _, loaded := invokerBlackList.LoadAndDelete(key); loaded {
		blackListSize.Add(-1)
	}
	blackListMu.Unlock()
}

func removeRecoveredInvoker(invoker Invoker) {
	url := invoker.GetURL()
	key := url.GetCacheInvokerMapKey()
	// A different invoker may have replaced this one during IsAvailable.
	blackListMu.Lock()
	removed := invokerBlackList.CompareAndDelete(key, invoker)
	if removed {
		blackListSize.Add(-1)
	}
	blackListMu.Unlock()
	if removed {
		blackListCacheDirty.Store(true)
		logger.Infof("[Protocol] remove invoker from black list, ip=%s", url.Location)
	}
}

func GetAndRefreshState() bool {
	state := blackListCacheDirty.Load()
	blackListCacheDirty.Store(false)
	return state
}

// TryRefreshBlackList refreshes the blacklist synchronously if no refresh is running.
func TryRefreshBlackList() {
	if blackListRefreshing.CompareAndSwap(0, 1) {
		refreshBlackList()
	}
}

// TryRefreshBlackListAsync starts a refresh if the blacklist is nonempty and no refresh is running.
func TryRefreshBlackListAsync() {
	if blackListSize.Load() == 0 {
		return
	}
	if blackListRefreshing.CompareAndSwap(0, 1) {
		go refreshBlackList()
	}
}

func refreshBlackList() {
	defer blackListRefreshing.Store(0)

	ivks := GetBlackListInvokers(constant.DefaultBlackListRecoverBlock)
	if len(ivks) == 0 {
		return
	}
	logger.Debugf("[Protocol] blackList len=%d", len(ivks))

	var wg sync.WaitGroup
	for i := range 3 {
		wg.Go(func() {
			for j := i; j < len(ivks); j += 3 {
				if ivks[j].IsAvailable() {
					removeRecoveredInvoker(ivks[j])
				}
			}
		})
	}
	wg.Wait()
}
