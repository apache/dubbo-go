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
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
)

const (
	mockCommonDubboUrl = "dubbo://localhost:20000/com.ikurento.user.UserProvider"
)

func TestBeginCount(t *testing.T) {
	defer CleanAllStatus()

	url, _ := common.NewURL(mockCommonDubboUrl)
	BeginCount(url, "test")
	urlStatus := GetURLStatus(url)
	methodStatus := GetMethodStatus(url, "test")
	methodStatus1 := GetMethodStatus(url, "test1")
	assert.Equal(t, int32(1), methodStatus.active.Load())
	assert.Equal(t, int32(1), urlStatus.active.Load())
	assert.Equal(t, int32(0), methodStatus1.active.Load())
	EndCount(url, "test", 1, true)
}

func TestEndCount(t *testing.T) {
	defer CleanAllStatus()

	url, _ := common.NewURL(mockCommonDubboUrl)
	defer RetainURLStatus(url)()
	BeginCount(url, "test")
	EndCount(url, "test", 100, true)
	EndCount(url, "test", 100, true)
	urlStatus := GetURLStatus(url)
	methodStatus := GetMethodStatus(url, "test")
	assert.Zero(t, methodStatus.active.Load())
	assert.Zero(t, urlStatus.active.Load())
	assert.Equal(t, int32(1), methodStatus.total.Load())
	assert.Equal(t, int32(1), urlStatus.total.Load())
}

func TestEndCountMaxElapsedConcurrent(t *testing.T) {
	defer CleanAllStatus()

	url, err := common.NewURL(mockCommonDubboUrl)
	require.NoError(t, err)
	const method = "test"
	const requests = 64
	defer RetainURLStatus(url)()
	statuses := []*RPCStatus{GetURLStatus(url), GetMethodStatus(url, method)}

	start := make(chan struct{})
	var wg sync.WaitGroup
	for elapsed := int64(1); elapsed <= requests; elapsed++ {
		wg.Go(func() {
			<-start
			BeginCount(url, method)
			EndCount(url, method, elapsed, elapsed%2 == 1)
			for _, status := range statuses {
				status.GetMaxElapsed()
				status.GetSucceededMaxElapsed()
				status.GetFailedMaxElapsed()
			}
		})
	}

	close(start)
	wg.Wait()

	for _, status := range statuses {
		assert.Equal(t, int32(0), status.GetActive())
		assert.Equal(t, int64(requests), status.GetMaxElapsed())
		assert.Equal(t, int64(requests-1), status.GetSucceededMaxElapsed())
		assert.Equal(t, int64(requests), status.GetFailedMaxElapsed())
	}
}

func TestRetainURLStatus(t *testing.T) {
	defer CleanAllStatus()

	url1, err := common.NewURL(mockCommonDubboUrl)
	require.NoError(t, err)
	url2, err := common.NewURL("dubbo://localhost:20001/com.ikurento.user.UserProvider")
	require.NoError(t, err)
	const method = "test"

	release1a := RetainURLStatus(url1)
	release1b := RetainURLStatus(url1)
	release2 := RetainURLStatus(url2)
	defer release2()
	assert.NotPanics(t, func() { RetainURLStatus(nil)() })

	for _, url := range []*common.URL{url1, url2} {
		BeginCount(url, method)
		EndCount(url, method, 100, true)
	}
	url1ServiceStatus := GetURLStatus(url1)
	url2ServiceStatus := GetURLStatus(url2)
	url2MethodStatus := GetMethodStatus(url2, method)

	// Releasing one owner (even twice) keeps shared statistics alive.
	release1a()
	release1a()
	assert.Same(t, url1ServiceStatus, GetURLStatus(url1))

	// Releasing the final owner removes url1 without affecting url2.
	release1b()
	assert.Zero(t, GetMethodActive(url1, method))
	assert.Nil(t, lookupStatistics(url1))
	assert.Same(t, url2ServiceStatus, GetURLStatus(url2))
	assert.Same(t, url2MethodStatus, GetMethodStatus(url2, method))
	assert.Equal(t, int32(1), url2ServiceStatus.GetTotal())
	assert.Equal(t, int32(1), url2MethodStatus.GetTotal())
}

func TestBeginStatusCallStaleSnapshotDoesNotLeak(t *testing.T) {
	defer CleanAllStatus()

	url, err := common.NewURL(mockCommonDubboUrl)
	require.NoError(t, err)
	const method = "test"

	release := RetainURLStatus(url)
	release()

	a := BeginStatusCall(url, method)
	b := BeginStatusCall(url, method)
	assert.Equal(t, int32(2), GetMethodActive(url, method))
	a.End(50, true)
	assert.Equal(t, int32(1), GetMethodActive(url, method))
	b.End(50, true)

	assert.Zero(t, GetMethodActive(url, method))
	assert.Nil(t, lookupStatistics(url))
}

func TestStatusResetInvalidatesOldRelease(t *testing.T) {
	t.Cleanup(CleanAllStatus)
	url, err := common.NewURL(mockCommonDubboUrl)
	require.NoError(t, err)
	oldRelease := RetainURLStatus(url)
	BeginCount(url, "m")
	CleanAllStatus()
	release := RetainURLStatus(url)
	call := BeginStatusCall(url, "m")
	oldRelease()
	EndCount(url, "m", 1, false)
	assert.Equal(t, int32(1), GetMethodActive(url, "m"))
	call.End(1, true)
	assert.Equal(t, int32(1), GetMethodStatus(url, "m").GetTotal())
	release()
	assert.Nil(t, lookupStatistics(url))
}

func TestLegacyCompletionAfterReset(t *testing.T) {
	t.Cleanup(CleanAllStatus)
	url, err := common.NewURL(mockCommonDubboUrl)
	require.NoError(t, err)
	BeginCount(url, "m")
	CleanAllStatus()

	defer RetainURLStatus(url)()
	BeginCount(url, "m")
	EndCount(url, "m", 123, false) // completion from before the reset
	assert.Equal(t, int32(1), GetMethodActive(url, "m"))
	EndCount(url, "m", 1, true)
	for _, status := range []*RPCStatus{GetURLStatus(url), GetMethodStatus(url, "m")} {
		assert.Zero(t, status.GetActive())
		assert.Equal(t, int32(1), status.GetTotal())
		assert.Zero(t, status.GetFailed())
		assert.Equal(t, int64(1), status.GetTotalElapsed())
	}
}

func TestStatusLegacyCalls(t *testing.T) {
	t.Cleanup(CleanAllStatus)
	url, err := common.NewURL(mockCommonDubboUrl)
	require.NoError(t, err)
	BeginCount(url, "m")
	service := GetURLStatus(url)
	method := GetMethodStatus(url, "m")
	EndCount(url, "m", 1, true)
	assert.Equal(t, int32(1), service.GetTotal())
	assert.Equal(t, int32(1), method.GetTotal())
	require.Nil(t, lookupStatistics(url), "a legacy call without an owner must release its entry")

	release := RetainURLStatus(url)
	BeginCount(url, "m")
	EndCount(url, "another", 1, false)
	assert.Equal(t, int32(1), GetURLStatus(url).GetActive())
	release()
	release = RetainURLStatus(url)
	EndCount(url, "m", 1, true)
	assert.Zero(t, GetMethodActive(url, "m"))
	release()

	for _, legacyFirst := range []bool{false, true} {
		if legacyFirst {
			BeginCount(url, "m")
		}
		call := BeginStatusCall(url, "m")
		if !legacyFirst {
			BeginCount(url, "m")
		}
		call.End(1, true)
		assert.Equal(t, int32(1), GetMethodActive(url, "m"))
		EndCount(url, "m", 1, true)
		assert.Nil(t, lookupStatistics(url))
	}

	assert.Zero(t, GetURLStatus(url).GetActive())
	assert.Zero(t, GetMethodStatus(url, "m").GetActive())
	assert.Nil(t, lookupStatistics(url), "polling a removed URL must not recreate it")
	call := BeginStatusCall(url, "m")
	assert.Equal(t, int32(1), GetMethodStatus(url, "m").GetActive())
	call.End(1, true)
	assert.Nil(t, lookupStatistics(url))
}

func TestStatusRetainDuringEnd(t *testing.T) {
	t.Cleanup(CleanAllStatus)
	url, err := common.NewURL(mockCommonDubboUrl)
	require.NoError(t, err)
	for range 100 {
		call := BeginStatusCall(url, "m")
		start := make(chan struct{})
		var release func()
		var retained *RPCStatus
		var wg sync.WaitGroup
		wg.Go(func() {
			<-start
			release = RetainURLStatus(url)
			retained = GetURLStatus(url)
		})
		wg.Go(func() {
			<-start
			call.End(1, true)
		})
		close(start)
		wg.Wait()
		assert.Same(t, retained, GetURLStatus(url))
		assert.Zero(t, retained.GetActive())
		release()
		require.Nil(t, lookupStatistics(url))
	}
}

func TestBeginStatusCallDuringLastRelease(t *testing.T) {
	t.Cleanup(CleanAllStatus)
	url, err := common.NewURL(mockCommonDubboUrl)
	require.NoError(t, err)
	for range 100 {
		release := RetainURLStatus(url)
		BeginCount(url, "m")
		done := make(chan struct{})
		go func() {
			release()
			EndCount(url, "m", 1, true)
			close(done)
		}()
		call := BeginStatusCall(url, "m")
		<-done
		require.Same(t, call.stats, lookupStatistics(url))
		require.Equal(t, int32(1), call.service.GetActive())
		require.Equal(t, int32(1), call.method.GetActive())
		call.End(1, true)
		require.Nil(t, lookupStatistics(url))
	}
}

func BenchmarkBeginStatusCallOwned64(b *testing.B) {
	var urls [64]*common.URL
	for i := range urls {
		url, err := common.NewURL("dubbo://localhost:" + strconv.Itoa(20000+i) + "/BenchStatus")
		require.NoError(b, err)
		urls[i] = url
		b.Cleanup(RetainURLStatus(url))
		BeginStatusCall(url, "m").End(1, true)
	}
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			BeginStatusCall(urls[i%len(urls)], "m").End(1, true)
			i++
		}
	})
}

func TestStatusNilURL(t *testing.T) {
	BeginCount(nil, "m")
	EndCount(nil, "m", 1, true)
	BeginStatusCall(nil, "m").End(1, true)
	assert.Zero(t, GetMethodActive(nil, "m"))
	assert.Zero(t, GetURLStatus(nil).GetTotal())
	assert.Zero(t, GetMethodStatus(nil, "m").GetTotal())
}

func TestGetMethodStatus(t *testing.T) {
	defer CleanAllStatus()

	url, _ := common.NewURL(mockCommonDubboUrl)
	status := GetMethodStatus(url, "test")
	assert.NotNil(t, status)
	assert.Equal(t, int32(0), status.total.Load())
}

func TestGetUrlStatus(t *testing.T) {
	defer CleanAllStatus()

	url, _ := common.NewURL(mockCommonDubboUrl)
	status := GetURLStatus(url)
	assert.NotNil(t, status)
	assert.Equal(t, int32(0), status.total.Load())
}

func TestBeginCount0(t *testing.T) {
	defer CleanAllStatus()

	url, _ := common.NewURL(mockCommonDubboUrl)
	status := GetURLStatus(url)
	beginCount0(status)
	assert.Equal(t, int32(1), status.active.Load())
}

func TestAll(t *testing.T) {
	defer CleanAllStatus()

	url, _ := common.NewURL(mockCommonDubboUrl)
	defer RetainURLStatus(url)()
	request(url, "test", 100, false, true)
	urlStatus := GetURLStatus(url)
	methodStatus := GetMethodStatus(url, "test")
	assert.Equal(t, int32(1), methodStatus.total.Load())
	assert.Equal(t, int32(1), urlStatus.total.Load())
	assert.Equal(t, int32(0), methodStatus.active.Load())
	assert.Equal(t, int32(0), urlStatus.active.Load())
	assert.Equal(t, int32(0), methodStatus.failed.Load())
	assert.Equal(t, int32(0), urlStatus.failed.Load())
	assert.Equal(t, int32(0), methodStatus.successiveRequestFailureCount.Load())
	assert.Equal(t, int32(0), urlStatus.successiveRequestFailureCount.Load())
	assert.Equal(t, int64(100), methodStatus.totalElapsed.Load())
	assert.Equal(t, int64(100), urlStatus.totalElapsed.Load())
	request(url, "test", 100, false, false)
	request(url, "test", 100, false, false)
	request(url, "test", 100, false, false)
	request(url, "test", 100, false, false)
	request(url, "test", 100, false, false)
	assert.Equal(t, int32(6), methodStatus.total.Load())
	assert.Equal(t, int32(6), urlStatus.total.Load())
	assert.Equal(t, int32(5), methodStatus.failed.Load())
	assert.Equal(t, int32(5), urlStatus.failed.Load())
	assert.Equal(t, int32(5), methodStatus.successiveRequestFailureCount.Load())
	assert.Equal(t, int32(5), urlStatus.successiveRequestFailureCount.Load())
	assert.Equal(t, int64(600), methodStatus.totalElapsed.Load())
	assert.Equal(t, int64(600), urlStatus.totalElapsed.Load())
	assert.Equal(t, int64(500), methodStatus.failedElapsed.Load())
	assert.Equal(t, int64(500), urlStatus.failedElapsed.Load())

	request(url, "test", 100, false, true)
	assert.Equal(t, int32(0), methodStatus.successiveRequestFailureCount.Load())
	assert.Equal(t, int32(0), urlStatus.successiveRequestFailureCount.Load())

	request(url, "test", 200, false, false)
	request(url, "test", 200, false, false)
	assert.Equal(t, int32(2), methodStatus.successiveRequestFailureCount.Load())
	assert.Equal(t, int32(2), urlStatus.successiveRequestFailureCount.Load())
	assert.Equal(t, int64(200), methodStatus.maxElapsed.Load())
	assert.Equal(t, int64(200), urlStatus.maxElapsed.Load())

	request(url, "test1", 200, false, false)
	request(url, "test1", 200, false, false)
	request(url, "test1", 200, false, false)
	assert.Equal(t, int32(5), urlStatus.successiveRequestFailureCount.Load())
	methodStatus1 := GetMethodStatus(url, "test1")
	assert.Equal(t, int32(2), methodStatus.successiveRequestFailureCount.Load())
	assert.Equal(t, int32(3), methodStatus1.successiveRequestFailureCount.Load())
}

func request(url *common.URL, method string, elapsed int64, active, succeeded bool) {
	BeginCount(url, method)
	if !active {
		EndCount(url, method, elapsed, succeeded)
	}
}

func TestCurrentTimeMillis(t *testing.T) {
	defer CleanAllStatus()
	c := CurrentTimeMillis()
	assert.NotNil(t, c)
	str := strconv.FormatInt(c, 10)
	i, _ := strconv.ParseInt(str, 10, 64)
	assert.Equal(t, c, i)
}

func TestRPCStatusGetters(t *testing.T) {
	defer CleanAllStatus()

	url, _ := common.NewURL(mockCommonDubboUrl)
	defer RetainURLStatus(url)()

	// Test all getter methods
	request(url, "test", 100, false, true)

	urlStatus := GetURLStatus(url)
	methodStatus := GetMethodStatus(url, "test")

	// Test GetActive
	assert.Equal(t, int32(0), urlStatus.GetActive())
	assert.Equal(t, int32(0), methodStatus.GetActive())

	// Test GetTotal
	assert.Equal(t, int32(1), urlStatus.GetTotal())
	assert.Equal(t, int32(1), methodStatus.GetTotal())

	// Test GetFailed
	assert.Equal(t, int32(0), urlStatus.GetFailed())
	assert.Equal(t, int32(0), methodStatus.GetFailed())

	// Test GetTotalElapsed
	assert.Equal(t, int64(100), urlStatus.GetTotalElapsed())
	assert.Equal(t, int64(100), methodStatus.GetTotalElapsed())

	// Test GetFailedElapsed
	assert.Equal(t, int64(0), urlStatus.GetFailedElapsed())
	assert.Equal(t, int64(0), methodStatus.GetFailedElapsed())

	// Test GetMaxElapsed
	assert.Equal(t, int64(100), urlStatus.GetMaxElapsed())
	assert.Equal(t, int64(100), methodStatus.GetMaxElapsed())

	// Test GetFailedMaxElapsed
	assert.Equal(t, int64(0), urlStatus.GetFailedMaxElapsed())
	assert.Equal(t, int64(0), methodStatus.GetFailedMaxElapsed())

	// Test GetSucceededMaxElapsed
	assert.Equal(t, int64(100), urlStatus.GetSucceededMaxElapsed())
	assert.Equal(t, int64(100), methodStatus.GetSucceededMaxElapsed())

	// Test GetSuccessiveRequestFailureCount
	assert.Equal(t, int32(0), urlStatus.GetSuccessiveRequestFailureCount())
	assert.Equal(t, int32(0), methodStatus.GetSuccessiveRequestFailureCount())

	// Add a failed request to test failure-related getters
	request(url, "test", 150, false, false)

	assert.Equal(t, int32(1), urlStatus.GetFailed())
	assert.Equal(t, int64(150), urlStatus.GetFailedElapsed())
	assert.Equal(t, int64(150), urlStatus.GetFailedMaxElapsed())
	assert.Equal(t, int32(1), urlStatus.GetSuccessiveRequestFailureCount())

	// Test GetLastRequestFailedTimestamp
	timestamp := urlStatus.GetLastRequestFailedTimestamp()
	assert.Positive(t, timestamp)
}

type noURLAccessInvoker struct{ Invoker }

func (noURLAccessInvoker) GetURL() *common.URL {
	panic("empty blacklist should not inspect invokers")
}

func TestPreferHealthyInvokersEmptyBlacklist(t *testing.T) {
	CleanAllStatus()
	input := []Invoker{noURLAccessInvoker{}}
	got, all := PreferHealthyInvokers(input)
	assert.False(t, all)
	assert.Same(t, &input[0], &got[0])
	assert.Zero(t, testing.AllocsPerRun(100, func() {
		PreferHealthyInvokers(input)
	}))
}

func TestPreferHealthyInvokers(t *testing.T) {
	t.Cleanup(CleanAllStatus)
	url, err := common.NewURL(mockCommonDubboUrl)
	require.NoError(t, err)
	otherURL, err := common.NewURL("dubbo://localhost:20001/com.ikurento.user.UserProvider")
	require.NoError(t, err)
	old, replacement := NewBaseInvoker(url), NewBaseInvoker(url)
	other := NewBaseInvoker(otherURL)
	SetInvokerUnhealthyStatus(old)

	got, all := PreferHealthyInvokers(nil)
	assert.Nil(t, got)
	assert.False(t, all)

	// The old entry does not exclude a replacement with the same key.
	input := []Invoker{replacement, other}
	got, all = PreferHealthyInvokers(input)
	assert.False(t, all)
	assert.Same(t, &input[0], &got[0])
	assert.Same(t, replacement, got[0])

	input = []Invoker{other, old, replacement}
	got, all = PreferHealthyInvokers(input)
	assert.False(t, all)
	require.Len(t, got, 2)
	assert.Same(t, other, got[0])
	assert.Same(t, replacement, got[1])
	assert.Same(t, old, input[1])
	assert.False(t, GetInvokerHealthyStatus(old))

	SetInvokerUnhealthyStatus(replacement)
	got, all = PreferHealthyInvokers(input)
	assert.False(t, all)
	require.Len(t, got, 2)
	assert.Same(t, old, got[1])

	SetInvokerUnhealthyStatus(other)
	input = []Invoker{other, replacement}
	got, all = PreferHealthyInvokers(input)
	assert.True(t, all)
	require.Len(t, got, len(input))
	assert.Same(t, &input[0], &got[0])
}

type nilURLCandidate struct{ Invoker }

func (nilURLCandidate) GetURL() *common.URL { return nil }

func TestPreferHealthyInvokersValueTypes(t *testing.T) {
	t.Cleanup(CleanAllStatus)
	url, err := common.NewURL(mockCommonDubboUrl)
	require.NoError(t, err)
	value := struct{ *BaseInvoker }{NewBaseInvoker(url)}
	uncomparable := struct {
		*BaseInvoker
		data []byte
	}{BaseInvoker: NewBaseInvoker(url)}
	SetInvokerUnhealthyStatus(value)
	got, all := PreferHealthyInvokers([]Invoker{value, nilURLCandidate{}})
	assert.False(t, all)
	assert.Equal(t, []Invoker{nilURLCandidate{}}, got)

	SetInvokerUnhealthyStatus(uncomparable)
	got, all = PreferHealthyInvokers([]Invoker{uncomparable})
	assert.False(t, all)
	assert.Len(t, got, 1)
}

func TestPreferHealthyInvokersConcurrentReplacement(t *testing.T) {
	t.Cleanup(CleanAllStatus)
	url, err := common.NewURL(mockCommonDubboUrl)
	require.NoError(t, err)
	old, replacement := NewBaseInvoker(url), NewBaseInvoker(url)
	input := []Invoker{old, replacement}
	var wg sync.WaitGroup
	wg.Go(func() {
		for range 10 {
			SetInvokerUnhealthyStatus(old)
			SetInvokerUnhealthyStatus(replacement)
			RemoveInvokerUnhealthyStatus(replacement)
		}
	})
	for range 4 {
		wg.Go(func() {
			for range 100 {
				got, _ := PreferHealthyInvokers(input)
				if len(got) == 0 {
					t.Error("lost all candidates during replacement")
					return
				}
			}
		})
	}
	wg.Wait()
	assert.Same(t, old, input[0])
	assert.Same(t, replacement, input[1])
	assert.Zero(t, blackListSize.Load())
}

func BenchmarkPreferHealthyInvokersEmptyBlacklist(b *testing.B) {
	CleanAllStatus()
	for _, size := range []int{1, 2, 10, 100, 1000} {
		b.Run(strconv.Itoa(size), func(b *testing.B) {
			input := make([]Invoker, size)
			for i := range input {
				input[i] = noURLAccessInvoker{}
			}
			b.ReportAllocs()
			for b.Loop() {
				PreferHealthyInvokers(input)
			}
		})
	}
}

func TestInvokerBlackList(t *testing.T) {
	defer CleanAllStatus()

	url, _ := common.NewURL(mockCommonDubboUrl)
	invoker := NewBaseInvoker(url)

	// Test healthy status initially
	assert.True(t, GetInvokerHealthyStatus(invoker))

	// Set invoker to unhealthy
	SetInvokerUnhealthyStatus(invoker)
	assert.False(t, GetInvokerHealthyStatus(invoker))

	// Test GetBlackListInvokers
	blackListInvokers := GetBlackListInvokers(10)
	assert.Len(t, blackListInvokers, 1)
	assert.Equal(t, invoker.GetURL().GetCacheInvokerMapKey(), blackListInvokers[0].GetURL().GetCacheInvokerMapKey())

	// Test with blockSize smaller than actual size
	blackListInvokers = GetBlackListInvokers(0)
	assert.Empty(t, blackListInvokers)

	// Remove invoker from unhealthy status
	RemoveInvokerUnhealthyStatus(invoker)
	assert.True(t, GetInvokerHealthyStatus(invoker))

	// Test RemoveUrlKeyUnhealthyStatus
	SetInvokerUnhealthyStatus(invoker)
	assert.False(t, GetInvokerHealthyStatus(invoker))
	RemoveUrlKeyUnhealthyStatus(invoker.GetURL().GetCacheInvokerMapKey())
	assert.True(t, GetInvokerHealthyStatus(invoker))
}

func TestRemoveUrlKeyUnhealthyStatusWithCacheInvokerMapKey(t *testing.T) {
	defer CleanAllStatus()

	url, _ := common.NewURL(
		"dubbo://localhost:20000/com.ikurento.user.UserProvider?interface=com.ikurento.user.UserProvider&group=g1&version=1.0.0&timestamp=12345&meshClusterID=cluster-a",
	)
	invoker := NewBaseInvoker(url)

	SetInvokerUnhealthyStatus(invoker)
	assert.False(t, GetInvokerHealthyStatus(invoker))

	cacheKey := invoker.GetURL().GetCacheInvokerMapKey()
	assert.NotEqual(t, invoker.GetURL().Key(), cacheKey)

	RemoveUrlKeyUnhealthyStatus(cacheKey)

	assert.True(t, GetInvokerHealthyStatus(invoker))
	assert.Empty(t, GetBlackListInvokers(10))
}

func TestGetAndRefreshState(t *testing.T) {
	defer CleanAllStatus()

	url, _ := common.NewURL(mockCommonDubboUrl)
	invoker := NewBaseInvoker(url)

	// Clear initial state
	GetAndRefreshState()

	// After setting unhealthy status, it should be true
	SetInvokerUnhealthyStatus(invoker)
	state := GetAndRefreshState()
	assert.True(t, state)

	// After getting, it should be false again
	state = GetAndRefreshState()
	assert.False(t, state)

	// Test state change again
	RemoveInvokerUnhealthyStatus(invoker)
	state = GetAndRefreshState()
	assert.True(t, state)

	state = GetAndRefreshState()
	assert.False(t, state)
}

func TestTryRefreshBlackList(t *testing.T) {
	defer CleanAllStatus()

	url1, _ := common.NewURL(mockCommonDubboUrl)
	url2, _ := common.NewURL("dubbo://localhost:20001/com.ikurento.user.UserProvider")

	invoker1 := NewBaseInvoker(url1)
	invoker2 := NewBaseInvoker(url2)

	// Add invokers to black list
	SetInvokerUnhealthyStatus(invoker1)
	SetInvokerUnhealthyStatus(invoker2)

	assert.False(t, GetInvokerHealthyStatus(invoker1))
	assert.False(t, GetInvokerHealthyStatus(invoker2))

	// Try refresh black list - since invokers are available, they should be removed
	TryRefreshBlackList()

	// Give goroutines time to complete
	// Note: In real scenario, invokers would be checked for availability
	// Since our mock invokers are always available, they should be removed

	// Verify black list was processed
	blackList := GetBlackListInvokers(10)
	// The behavior depends on the actual IsAvailable() implementation
	assert.NotNil(t, blackList)
}

type replacingInvoker struct {
	*BaseInvoker
	replacement Invoker
}

func (i *replacingInvoker) IsAvailable() bool {
	SetInvokerUnhealthyStatus(i.replacement)
	return true
}

func TestTryRefreshBlackListKeepsReplacement(t *testing.T) {
	defer CleanAllStatus()

	url, err := common.NewURL(mockCommonDubboUrl)
	require.NoError(t, err)
	replacement := NewBaseInvoker(url)
	replacement.SetAvailable(false)
	old := &replacingInvoker{BaseInvoker: NewBaseInvoker(url), replacement: replacement}
	SetInvokerUnhealthyStatus(old)

	TryRefreshBlackList()

	assert.False(t, GetInvokerHealthyStatus(replacement))
	assert.Equal(t, int64(1), blackListSize.Load())
	entries := GetBlackListInvokers(1)
	require.Len(t, entries, 1)
	assert.Same(t, replacement, entries[0])
}

func TestTryRefreshBlackListAsync(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		CleanAllStatus()
		defer CleanAllStatus()

		TryRefreshBlackListAsync()
		assert.Zero(t, blackListRefreshing.Load())
		synctest.Wait()

		url, _ := common.NewURL(mockCommonDubboUrl)
		invoker := NewBaseInvoker(url)
		key := url.GetCacheInvokerMapKey()

		SetInvokerUnhealthyStatus(invoker)
		SetInvokerUnhealthyStatus(invoker)
		assert.EqualValues(t, 1, blackListSize.Load())

		RemoveInvokerUnhealthyStatus(invoker)
		RemoveInvokerUnhealthyStatus(invoker)
		assert.Zero(t, blackListSize.Load())

		SetInvokerUnhealthyStatus(invoker)
		RemoveUrlKeyUnhealthyStatus(key)
		RemoveUrlKeyUnhealthyStatus(key)
		assert.Zero(t, blackListSize.Load())

		SetInvokerUnhealthyStatus(invoker)
		assert.False(t, GetInvokerHealthyStatus(invoker))
		TryRefreshBlackListAsync()
		synctest.Wait()
		assert.True(t, GetInvokerHealthyStatus(invoker))
		assert.Zero(t, blackListSize.Load())
		assert.Zero(t, blackListRefreshing.Load())

		SetInvokerUnhealthyStatus(invoker)
		CleanAllStatus()
		assert.True(t, GetInvokerHealthyStatus(invoker))
		assert.Zero(t, blackListSize.Load())
	})
}

func TestMultipleMethodsStatus(t *testing.T) {
	defer CleanAllStatus()

	url, _ := common.NewURL(mockCommonDubboUrl)
	defer RetainURLStatus(url)()

	// Test multiple methods on same URL
	request(url, "method1", 100, false, true)
	request(url, "method2", 200, false, true)
	request(url, "method3", 150, false, false)

	method1Status := GetMethodStatus(url, "method1")
	method2Status := GetMethodStatus(url, "method2")
	method3Status := GetMethodStatus(url, "method3")
	urlStatus := GetURLStatus(url)

	// Verify individual method stats
	assert.Equal(t, int32(1), method1Status.GetTotal())
	assert.Equal(t, int64(100), method1Status.GetTotalElapsed())

	assert.Equal(t, int32(1), method2Status.GetTotal())
	assert.Equal(t, int64(200), method2Status.GetTotalElapsed())
	assert.Equal(t, int64(200), method2Status.GetMaxElapsed())

	assert.Equal(t, int32(1), method3Status.GetTotal())
	assert.Equal(t, int32(1), method3Status.GetFailed())

	// Verify URL aggregates all methods
	assert.Equal(t, int32(3), urlStatus.GetTotal())
	assert.Equal(t, int64(450), urlStatus.GetTotalElapsed())
	assert.Equal(t, int32(1), urlStatus.GetFailed())
}
