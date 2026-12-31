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
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
)

import (
	"github.com/stretchr/testify/assert"
)

import (
	clusterpkg "dubbo.apache.org/dubbo-go/v3/cluster/cluster"
	"dubbo.apache.org/dubbo-go/v3/cluster/loadbalance/random"
	"dubbo.apache.org/dubbo-go/v3/common"
	protocolbase "dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
)

const (
	baseClusterInvokerMethodName = "getUser"
	baseClusterInvokerFormat     = "dubbo://192.168.1.%v:20000/com.ikurento.user.UserProvider"
)

func TestStickyNormal(t *testing.T) {
	var invokers []protocolbase.Invoker
	for i := range 10 {
		url, _ := common.NewURL(fmt.Sprintf(baseClusterInvokerFormat, i))
		url.SetParam("sticky", "true")
		invokers = append(invokers, clusterpkg.NewMockInvoker(url, 1))
	}
	base := &BaseClusterInvoker{}
	base.AvailableCheck = true
	var invoked []protocolbase.Invoker

	tmpRandomBalance := random.NewRandomLoadBalance()
	tmpInvocation := invocation.NewRPCInvocation(baseClusterInvokerMethodName, nil, nil)
	result := base.DoSelect(tmpRandomBalance, tmpInvocation, invokers, invoked)
	result1 := base.DoSelect(tmpRandomBalance, tmpInvocation, invokers, invoked)
	assert.Equal(t, result, result1)
}

func TestStickyNormalWhenError(t *testing.T) {
	invokers := []protocolbase.Invoker{}
	for i := range 10 {
		url, _ := common.NewURL(fmt.Sprintf(baseClusterInvokerFormat, i))
		url.SetParam("sticky", "true")
		invokers = append(invokers, clusterpkg.NewMockInvoker(url, 1))
	}
	base := &BaseClusterInvoker{}
	base.AvailableCheck = true

	var invoked []protocolbase.Invoker
	result := base.DoSelect(random.NewRandomLoadBalance(), invocation.NewRPCInvocation(baseClusterInvokerMethodName, nil, nil), invokers, invoked)
	invoked = append(invoked, result)
	result1 := base.DoSelect(random.NewRandomLoadBalance(), invocation.NewRPCInvocation(baseClusterInvokerMethodName, nil, nil), invokers, invoked)
	assert.NotEqual(t, result, result1)
}

// TestStickyConcurrentDoSelect verifies that concurrent calls to DoSelect
// with sticky enabled do not cause a data race on StickyInvoker.
func TestStickyConcurrentDoSelect(t *testing.T) {
	var invokers []protocolbase.Invoker
	for i := range 10 {
		url, _ := common.NewURL(fmt.Sprintf(baseClusterInvokerFormat, i))
		url.SetParam("sticky", "true")
		invokers = append(invokers, clusterpkg.NewMockInvoker(url, 1))
	}
	base := &BaseClusterInvoker{}
	base.AvailableCheck = true

	lb := random.NewRandomLoadBalance()
	invocation1 := invocation.NewRPCInvocation(baseClusterInvokerMethodName, nil, nil)

	const concurrency = 100
	var wg sync.WaitGroup
	wg.Add(concurrency)
	for range concurrency {
		go func() {
			defer wg.Done()
			invoked := make([]protocolbase.Invoker, 0)
			result := base.DoSelect(lb, invocation1, invokers, invoked)
			assert.NotNil(t, result)
		}()
	}
	wg.Wait()
}

// TestStickyConcurrentIsAvailableAndDoSelect verifies that concurrent
// IsAvailable and DoSelect calls do not cause a data race on StickyInvoker.
func TestStickyConcurrentIsAvailableAndDoSelect(t *testing.T) {
	var invokers []protocolbase.Invoker
	for i := range 10 {
		url, _ := common.NewURL(fmt.Sprintf(baseClusterInvokerFormat, i))
		url.SetParam("sticky", "true")
		invokers = append(invokers, clusterpkg.NewMockInvoker(url, 1))
	}

	// Use NewBaseClusterInvoker so that Directory is initialized,
	// allowing IsAvailable() to work without panicking.
	dir := newMockDirectory(invokers)
	base := NewBaseClusterInvoker(dir)
	base.AvailableCheck = true

	lb := random.NewRandomLoadBalance()
	invocation1 := invocation.NewRPCInvocation(baseClusterInvokerMethodName, nil, nil)

	// First DoSelect to set the sticky invoker so IsAvailable uses the sticky path
	invoked := make([]protocolbase.Invoker, 0)
	base.DoSelect(lb, invocation1, invokers, invoked)

	const concurrency = 100
	var wg sync.WaitGroup
	wg.Add(concurrency * 2)
	for range concurrency {
		go func() {
			defer wg.Done()
			base.IsAvailable()
		}()
		go func() {
			defer wg.Done()
			base.DoSelect(lb, invocation1, invokers, invoked)
		}()
	}
	wg.Wait()
}

func TestDoSelectReselectsInvokedHealthyInvoker(t *testing.T) {
	firstURL, _ := common.NewURL(fmt.Sprintf(baseClusterInvokerFormat, 1))
	secondURL, _ := common.NewURL(fmt.Sprintf(baseClusterInvokerFormat, 2))
	first := protocolbase.NewBaseInvoker(firstURL)
	second := protocolbase.NewBaseInvoker(secondURL)
	invokers := []protocolbase.Invoker{first, second}
	t.Cleanup(protocolbase.CleanAllStatus)

	clusterInvoker := &BaseClusterInvoker{AvailableCheck: true}
	call := invocation.NewRPCInvocation(baseClusterInvokerMethodName, nil, nil)
	selected := clusterInvoker.DoSelect(firstInvokerLoadBalance{}, call, invokers, invokers[:1])

	assert.Same(t, second, selected)
	assert.True(t, protocolbase.GetInvokerHealthyStatus(first))
}

func TestDoSelectBlacklistsUnavailableInvoker(t *testing.T) {
	firstURL, _ := common.NewURL(fmt.Sprintf(baseClusterInvokerFormat, 1))
	secondURL, _ := common.NewURL(fmt.Sprintf(baseClusterInvokerFormat, 2))
	first := protocolbase.NewBaseInvoker(firstURL)
	first.SetAvailable(false)
	second := protocolbase.NewBaseInvoker(secondURL)
	invokers := []protocolbase.Invoker{first, second}
	t.Cleanup(protocolbase.CleanAllStatus)

	clusterInvoker := &BaseClusterInvoker{AvailableCheck: true}
	call := invocation.NewRPCInvocation(baseClusterInvokerMethodName, nil, nil)
	selected := clusterInvoker.DoSelect(firstInvokerLoadBalance{}, call, invokers, nil)

	assert.Same(t, second, selected)
	assert.False(t, protocolbase.GetInvokerHealthyStatus(first))
}

type recordingBalance struct {
	pools [][]protocolbase.Invoker
}

func (lb *recordingBalance) Select(pool []protocolbase.Invoker, _ protocolbase.Invocation) protocolbase.Invoker {
	lb.pools = append(lb.pools, pool)
	return pool[0]
}

func TestDoSelectExcludesBlacklistedBeforeLoadBalance(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t.Cleanup(protocolbase.CleanAllStatus)
		var pool []protocolbase.Invoker
		for i := range 3 {
			url, _ := common.NewURL(fmt.Sprintf(baseClusterInvokerFormat, i))
			pool = append(pool, protocolbase.NewBaseInvoker(url))
		}
		first := pool[0].(*protocolbase.BaseInvoker)
		first.SetAvailable(false)
		protocolbase.SetInvokerUnhealthyStatus(first)
		cluster := NewBaseClusterInvoker(newMockDirectory(pool))
		call := invocation.NewRPCInvocation(baseClusterInvokerMethodName, nil, nil)
		lb := &recordingBalance{}

		got := cluster.DoSelect(lb, call, pool, nil)
		assert.Same(t, pool[1], got)
		assert.Equal(t, [][]protocolbase.Invoker{pool[1:]}, lb.pools)
		// Exhausting the healthy subset can reuse a peer, but must not
		// put the blacklisted peer back into the reselect pool.
		lb.pools = nil
		got = cluster.DoSelect(lb, call, pool, pool[1:])
		assert.Same(t, pool[1], got)
		assert.Equal(t, [][]protocolbase.Invoker{pool[1:], pool[2:]}, lb.pools)
		synctest.Wait()

		first.SetAvailable(true)
		protocolbase.TryRefreshBlackList()
		assert.Same(t, first, cluster.DoSelect(lb, call, pool, nil))
	})
}

func TestDoSelectBlacklistAndSticky(t *testing.T) {
	for _, tc := range []struct {
		name           string
		availableCheck bool
		blacklisted    []int
		want           int
		wantSticky     bool
	}{
		{"skip sticky", true, []int{0}, 1, true},
		{"keep sticky and refresh others", true, []int{1}, 0, true},
		{"all blacklisted", true, []int{0, 1}, 1, false},
		{"check disabled", false, []int{1}, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				t.Cleanup(protocolbase.CleanAllStatus)
				var pool []protocolbase.Invoker
				for i := range 2 {
					url, _ := common.NewURL(fmt.Sprintf(baseClusterInvokerFormat, i))
					url.SetParam("sticky", "true")
					pool = append(pool, protocolbase.NewBaseInvoker(url))
				}
				cluster := NewBaseClusterInvoker(newMockDirectory(pool))
				cluster.AvailableCheck = tc.availableCheck
				cluster.setStickyInvoker(pool[0])
				// These peers are available again but haven't been probed yet.
				for _, index := range tc.blacklisted {
					protocolbase.SetInvokerUnhealthyStatus(pool[index])
				}
				call := invocation.NewRPCInvocation(baseClusterInvokerMethodName, nil, nil)
				got := cluster.DoSelect(firstInvokerLoadBalance{}, call,
					[]protocolbase.Invoker{pool[1], pool[0]}, nil)
				assert.Same(t, pool[tc.want], got)
				if tc.wantSticky {
					assert.Same(t, got, cluster.getStickyInvoker())
				} else {
					assert.Nil(t, cluster.getStickyInvoker())
				}
				synctest.Wait()
				assert.Empty(t, protocolbase.GetBlackListInvokers(2))
			})
		})
	}
}

func BenchmarkDoSelectEmptyBlacklist(b *testing.B) {
	b.ReportAllocs()
	protocolbase.CleanAllStatus()
	firstURL, _ := common.NewURL(fmt.Sprintf(baseClusterInvokerFormat, 1))
	secondURL, _ := common.NewURL(fmt.Sprintf(baseClusterInvokerFormat, 2))
	invokers := []protocolbase.Invoker{protocolbase.NewBaseInvoker(firstURL), protocolbase.NewBaseInvoker(secondURL)}
	clusterInvoker := &BaseClusterInvoker{AvailableCheck: true}
	call := invocation.NewRPCInvocation(baseClusterInvokerMethodName, nil, nil)
	lb := firstInvokerLoadBalance{}

	for b.Loop() {
		clusterInvoker.DoSelect(lb, call, invokers, nil)
	}
}

type firstInvokerLoadBalance struct{}

func (firstInvokerLoadBalance) Select(invokers []protocolbase.Invoker, _ protocolbase.Invocation) protocolbase.Invoker {
	return invokers[0]
}

// mockDirectory is a minimal directory.Directory implementation for testing.
type mockDirectory struct {
	invokers []protocolbase.Invoker
	url      *common.URL
}

func newMockDirectory(invokers []protocolbase.Invoker) *mockDirectory {
	url, _ := common.NewURL(baseClusterInvokerFormat)
	url.SetParam("sticky", "true")
	return &mockDirectory{invokers: invokers, url: url}
}

func (d *mockDirectory) GetURL() *common.URL                                 { return d.url }
func (d *mockDirectory) IsAvailable() bool                                   { return true }
func (d *mockDirectory) Destroy()                                            {}
func (d *mockDirectory) List(protocolbase.Invocation) []protocolbase.Invoker { return d.invokers }
func (d *mockDirectory) Subscribe(*common.URL) error                         { return nil }
