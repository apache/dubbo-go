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

package nacos

import (
	"errors"
	"sync"
	"testing"
	"testing/synctest"
)

import (
	gxset "github.com/dubbogo/gost/container/set"
	nacosClient "github.com/dubbogo/gost/database/kv/nacos"
	"github.com/dubbogo/gost/gof/observer"

	"github.com/nacos-group/nacos-sdk-go/v2/clients/naming_client/naming_cache"
	"github.com/nacos-group/nacos-sdk-go/v2/model"
	"github.com/nacos-group/nacos-sdk-go/v2/vo"

	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/registry"
)

type callbackClient struct {
	mockClient
	callbacks      *naming_cache.SubscribeCallback
	mu             sync.Mutex
	attempts       int
	failFirst      bool
	unsubscribeErr error
	block          chan struct{}
}

// Use the SDK's callback registry and match callbacks by address, as NamingClient does.
func callbackFor(p *vo.SubscribeParam) *naming_cache.SubscribeCallbackFuncWrapper {
	return naming_cache.NewSubscribeCallbackFuncWrapper(naming_cache.NewClusterSelector(p.Clusters), &p.SubscribeCallback)
}

func (c *callbackClient) Subscribe(p *vo.SubscribeParam) error {
	c.mu.Lock()
	c.attempts++
	c.callbacks.AddCallbackFunc(p.GroupName+"@@"+p.ServiceName, "", callbackFor(p))
	fail := c.failFirst && c.attempts == 1
	c.mu.Unlock()
	if c.block != nil {
		<-c.block
	}
	if fail {
		return errors.New("subscribe failed")
	}
	return nil
}

func (c *callbackClient) Unsubscribe(p *vo.SubscribeParam) error {
	if c.unsubscribeErr != nil {
		return c.unsubscribeErr
	}
	c.callbacks.RemoveCallbackFunc(p.GroupName+"@@"+p.ServiceName, "", callbackFor(p))
	return nil
}

type countingInstanceListener struct {
	registry.ServiceInstancesChangedListener
	names *gxset.HashSet
	count int
	err   error
}

func (l *countingInstanceListener) GetServiceNames() *gxset.HashSet { return l.names }

func (l *countingInstanceListener) OnEvent(observer.Event) error { l.count++; return l.err }

func newCallbackDiscovery() (*nacosServiceDiscovery, *callbackClient) {
	c := &callbackClient{callbacks: naming_cache.NewSubscribeCallback()}
	n := &nacosServiceDiscovery{
		group:        "test",
		namingClient: &nacosClient.NacosNamingClient{},
	}
	n.namingClient.SetClient(c)
	return n, c
}

func TestOverlappingServiceSubscriptions(t *testing.T) {
	n, c := newCallbackDiscovery()
	a := &countingInstanceListener{names: gxset.NewSet("A")}
	b := &countingInstanceListener{names: gxset.NewSet("A", "B")}
	require.NoError(t, n.AddListener(a))
	require.NoError(t, n.AddListener(b))
	c.callbacks.ServiceChanged("test@@B", &model.Service{Hosts: []model.Instance{{Ip: "127.0.0.1", Port: 20001}}})
	require.Equal(t, []int{0, 1}, []int{a.count, b.count})
	a.count, b.count = 0, 0
	c.callbacks.ServiceChanged("test@@A", &model.Service{Hosts: []model.Instance{{Ip: "127.0.0.1", Port: 20000}}})
	t.Logf("one A change: deliveries=[%d,%d]", a.count, b.count)
	require.Equal(t, []int{1, 1}, []int{a.count, b.count})
}

func TestServiceSubscriptionRetry(t *testing.T) {
	n, c := newCallbackDiscovery()
	c.failFirst = true
	l := &countingInstanceListener{names: gxset.NewSet("A")}
	require.Error(t, n.AddListener(l))
	require.NoError(t, n.AddListener(l))
	c.callbacks.ServiceChanged("test@@A", &model.Service{})
	t.Logf("after retry: deliveries=%d", l.count)
	require.Equal(t, 1, l.count)
	require.NoError(t, n.Destroy())
	require.False(t, c.callbacks.IsSubscribed("test@@A", ""))
}

func TestConcurrentServiceSubscriptions(t *testing.T) {
	n, c := newCallbackDiscovery()
	const size = 16
	errs := make(chan error, size)
	start := make(chan struct{})
	listeners := make([]*countingInstanceListener, size)
	for i := range listeners {
		l := &countingInstanceListener{names: gxset.NewSet("A")}
		listeners[i] = l
		go func() { <-start; errs <- n.AddListener(l) }()
	}
	close(start)
	for range listeners {
		require.NoError(t, <-errs)
	}
	t.Logf("16 callers: SDK subscriptions=%d", c.attempts)
	require.Equal(t, 1, c.attempts)
	c.callbacks.ServiceChanged("test@@A", &model.Service{})
	for _, l := range listeners {
		require.Equal(t, 1, l.count)
	}
}

func TestConcurrentServiceSubscriptionFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n, c := newCallbackDiscovery()
		c.block = make(chan struct{})
		c.failFirst = true
		results := make(chan error, 2)
		for range 2 {
			go func() { results <- n.AddListener(&countingInstanceListener{names: gxset.NewSet("A")}) }()
		}
		synctest.Wait()
		close(c.block)
		first, second := <-results, <-results
		require.Error(t, first)
		require.Error(t, second)
		require.Equal(t, 1, c.attempts)
		require.False(t, c.callbacks.IsSubscribed("test@@A", ""))
	})
}

func TestDestroyDuringServiceSubscription(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n, c := newCallbackDiscovery()
		c.block = make(chan struct{})
		l := &countingInstanceListener{names: gxset.NewSet("A")}
		added := make(chan error, 1)
		go func() { added <- n.AddListener(l) }()
		synctest.Wait()
		destroyed := make(chan error, 1)
		go func() { destroyed <- n.Destroy() }()
		synctest.Wait()
		close(c.block)
		require.NoError(t, <-added)
		require.NoError(t, <-destroyed)
		require.False(t, c.callbacks.IsSubscribed("test@@A", ""))
		require.Error(t, n.AddListener(l))
	})
}

func TestStaleCallbackAfterFailedUnsubscribe(t *testing.T) {
	n, c := newCallbackDiscovery()
	c.failFirst = true
	c.unsubscribeErr = errors.New("unsubscribe failed")
	stale := &countingInstanceListener{names: gxset.NewSet("A")}
	require.Error(t, n.AddListener(stale))
	require.True(t, c.callbacks.IsSubscribed("test@@A", ""))

	current := &countingInstanceListener{names: gxset.NewSet("A")}
	require.NoError(t, n.AddListener(current))
	c.callbacks.ServiceChanged("test@@A", &model.Service{})
	require.Zero(t, stale.count)
	require.Equal(t, 1, current.count)

	require.NoError(t, n.Destroy())
	require.NoError(t, n.Destroy())
	c.callbacks.ServiceChanged("test@@A", &model.Service{})
	require.Zero(t, stale.count)
	require.Equal(t, 1, current.count)
}

func TestServiceSubscriptionRecoversFromCallbackErrors(t *testing.T) {
	n, c := newCallbackDiscovery()
	l := &countingInstanceListener{names: gxset.NewSet("A"), err: errors.New("listener failed")}
	require.NoError(t, n.AddListener(l))
	n.subscriptions["A"].param.SubscribeCallback(nil, errors.New("notification failed"))
	before := l.count
	l.err = nil
	c.callbacks.ServiceChanged("test@@A", &model.Service{})
	require.Equal(t, before+1, l.count)
	require.Equal(t, 1, c.attempts)
}

func TestInvalidServiceNameDoesNotSubscribe(t *testing.T) {
	n, c := newCallbackDiscovery()
	require.Error(t, n.AddListener(&countingInstanceListener{names: gxset.NewSet(42)}))
	require.Zero(t, c.attempts)
}
