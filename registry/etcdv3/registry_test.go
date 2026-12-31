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

package etcdv3

import (
	"path"
	"sync"
	"testing"
	"time"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/registry"
	"dubbo.apache.org/dubbo-go/v3/remoting"
	"dubbo.apache.org/dubbo-go/v3/remoting/etcdv3"
)

func newTestEtcdV3RegistryWithServer(t *testing.T) (*etcdV3Registry, *fakeEtcdServer) {
	t.Helper()
	srv := startFakeEtcdServer(t)

	url, _ := common.NewURL("dubbo://" + srv.addr)
	reg, err := newETCDV3Registry(url)
	require.NoError(t, err)
	r := reg.(*etcdV3Registry)
	t.Cleanup(func() { r.Destroy() })
	return r, srv
}

func newTestEtcdV3Registry(t *testing.T) *etcdV3Registry {
	t.Helper()
	r, _ := newTestEtcdV3RegistryWithServer(t)
	return r
}

func newInMemoryEtcdV3Registry() *etcdV3Registry {
	return &etcdV3Registry{
		listener:     etcdv3.NewEventListener(nil),
		dataListener: NewRegistryDataListener(),
	}
}

func assertNilListener(t *testing.T, listener registry.Listener) {
	t.Helper()
	if listener != nil {
		t.Fatalf("expected a nil Listener interface, got %T", listener)
	}
}

type recordingNotifyListener struct {
	events chan *registry.ServiceEvent
}

func newRecordingNotifyListener() *recordingNotifyListener {
	return &recordingNotifyListener{
		events: make(chan *registry.ServiceEvent, 32),
	}
}

func (l *recordingNotifyListener) Notify(event *registry.ServiceEvent) {
	l.events <- event
}

func (l *recordingNotifyListener) NotifyAll(events []*registry.ServiceEvent, callback func()) {
	for _, event := range events {
		l.Notify(event)
	}
	if callback != nil {
		callback()
	}
}

func (l *recordingNotifyListener) waitEvent(t *testing.T, timeout time.Duration) *registry.ServiceEvent {
	t.Helper()
	select {
	case ev := <-l.events:
		return ev
	case <-time.After(timeout):
		t.Fatal("timeout waiting for NotifyListener event")
		return nil
	}
}

// ---------- DoRegister tests ----------

func TestDoRegister(t *testing.T) {
	r := newTestEtcdV3Registry(t)

	root := "/dubbo/com.example.Service/providers"
	node := "dubbo%3A%2F%2F127.0.0.1%3A20000%2Fcom.example.Service%3Finterface%3Dcom.example.Service"
	key := path.Join(root, node)
	defer r.client.Delete(key)

	err := r.DoRegister(root, node)
	require.NoError(t, err)

	// Verify the key was created in etcd with a lease
	val, err := r.client.Get(key)
	require.NoError(t, err)
	assert.Empty(t, val)
}

// ---------- DoUnregister tests ----------

func TestDoUnregister(t *testing.T) {
	r := newTestEtcdV3Registry(t)

	root := "/dubbo/com.example.Service/providers"
	node := "test-node"
	key := path.Join(root, node)

	// Pre-create the key via the etcd client
	err := r.client.Put(key, "")
	require.NoError(t, err)

	// Verify it exists first
	_, err = r.client.Get(key)
	require.NoError(t, err)

	err = r.DoUnregister(root, node)
	require.NoError(t, err)

	// Verify the key was deleted from etcd (Get now returns error)
	_, err = r.client.Get(key)
	require.Error(t, err)
}

func TestDoUnregisterNilClient(t *testing.T) {
	r := &etcdV3Registry{}
	err := r.DoUnregister("/dubbo/com.example.Service/providers", "test-node")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "etcd client is not valid")
}

// ---------- DoSubscribe tests ----------

func TestDoSubscribe(t *testing.T) {
	r := newTestEtcdV3Registry(t)

	conf, _ := common.NewURL("dubbo://127.0.0.1:20000/com.example.Service?interface=com.example.Service")

	// Put a provider key before subscribing so ListenServiceEvent's initial
	// GetChildren finds it and fires a DataChange event.
	providerKey := "/dubbo/com.example.Service/providers/dubbo%3A%2F%2F127.0.0.1%3A20000%2Fcom.example.Service%3Finterface%3Dcom.example.Service"
	err := r.client.Put(providerKey, "")
	require.NoError(t, err)
	defer r.client.Delete(providerKey)

	listener, err := r.DoSubscribe(conf)
	require.NoError(t, err)
	require.NotNil(t, listener)

	// The GetChildren call inside ListenServiceEvent should fire DataChange
	// for the existing provider key, which propagates to listener.Next().
	done := make(chan struct{})
	var se *registry.ServiceEvent
	go func() {
		se, err = listener.Next()
		close(done)
	}()

	select {
	case <-done:
		require.NoError(t, err)
		assert.NotNil(t, se)
		assert.Equal(t, remoting.EventTypeAdd, se.Action)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for subscribe event")
	}
}

func TestDoSubscribeReusesExistingListener(t *testing.T) {
	r := newTestEtcdV3Registry(t)

	conf, _ := common.NewURL("dubbo://127.0.0.1:20000/com.example.Service?interface=com.example.Service")

	providerKey := "/dubbo/com.example.Service/providers/dubbo%3A%2F%2F127.0.0.1%3A20000%2Fcom.example.Service%3Finterface%3Dcom.example.Service"
	err := r.client.Put(providerKey, "")
	require.NoError(t, err)
	defer r.client.Delete(providerKey)

	listener1, err := r.DoSubscribe(conf)
	require.NoError(t, err)

	// Consume the initial GetChildren event
	done := make(chan struct{})
	var nextErr error
	go func() {
		_, nextErr = listener1.Next()
		close(done)
	}()
	select {
	case <-done:
		require.NoError(t, nextErr)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for initial subscribe event")
	}

	// Second subscribe should return the same listener
	listener2, err := r.DoSubscribe(conf)
	require.NoError(t, err)
	assert.Same(t, listener1, listener2)
}

func TestDoSubscribeExistingListenerClosed(t *testing.T) {
	r := newInMemoryEtcdV3Registry()

	conf, _ := common.NewURL("dubbo://127.0.0.1:20000/com.example.Service?interface=com.example.Service")
	cl := NewConfigurationListener(r, conf)
	cl.Close()
	r.dataListener.SubscribeURL(conf, cl)

	_, err := r.DoSubscribe(conf)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "configListener already been closed")
	r.WaitGroup().Wait()
}

func TestDoSubscribeErrorDoesNotLeakWaitGroup(t *testing.T) {
	conf, _ := common.NewURL("dubbo://127.0.0.1:20000/com.example.Service?interface=com.example.Service")

	// Case 1: listener and client are nil
	r1 := &etcdV3Registry{dataListener: NewRegistryDataListener()}
	listener, err := r1.DoSubscribe(conf)
	require.Error(t, err)
	assertNilListener(t, listener)
	assert.Contains(t, err.Error(), "etcd client broken")
	r1.WaitGroup().Wait()

	// Case 2: dataListener is already closed
	r2 := &etcdV3Registry{dataListener: NewRegistryDataListener()}
	r2.dataListener.Close()
	_, err = r2.DoSubscribe(conf)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "dataListener already been closed")
	r2.WaitGroup().Wait()
}

// ---------- DoUnsubscribe tests ----------

func TestDoUnsubscribe(t *testing.T) {
	r := newTestEtcdV3Registry(t)

	conf, _ := common.NewURL("dubbo://127.0.0.1:20000/com.example.Service?interface=com.example.Service")

	providerKey := "/dubbo/com.example.Service/providers/dubbo%3A%2F%2F127.0.0.1%3A20000%2Fcom.example.Service%3Finterface%3Dcom.example.Service"
	err := r.client.Put(providerKey, "")
	require.NoError(t, err)
	defer r.client.Delete(providerKey)

	_, err = r.DoSubscribe(conf)
	require.NoError(t, err)

	cl, err := r.DoUnsubscribe(conf)
	require.NoError(t, err)
	assert.NotNil(t, cl)
	assert.True(t, cl.(*configurationListener).isClosed.Load())

	// Verify removed from dataListener
	assert.NotContains(t, r.dataListener.subscribed, conf.ServiceKey())
}

func TestDoUnsubscribeCancelsWatchers(t *testing.T) {
	r, srv := newTestEtcdV3RegistryWithServer(t)

	conf, _ := common.NewURL("dubbo://127.0.0.1:20000/com.example.WatchCancelService?interface=com.example.WatchCancelService")
	for range 3 {
		_, err := r.DoSubscribe(conf)
		require.NoError(t, err)

		require.Eventually(t, func() bool {
			return srv.activeWatcherCount() == 1
		}, 5*time.Second, 20*time.Millisecond)

		_, err = r.DoUnsubscribe(conf)
		require.NoError(t, err)

		require.Eventually(t, func() bool {
			return srv.activeWatcherCount() == 0
		}, 5*time.Second, 20*time.Millisecond)
	}
}

func TestDoSubscribeImmediateUnsubscribeNoWatcherLeak(t *testing.T) {
	r, srv := newTestEtcdV3RegistryWithServer(t)

	conf, _ := common.NewURL("dubbo://127.0.0.1:20000/com.example.ImmediateUnsubService?interface=com.example.ImmediateUnsubService")
	for range 20 {
		_, err := r.DoSubscribe(conf)
		require.NoError(t, err)

		// Unsubscribe immediately without waiting for async watch setup.
		_, err = r.DoUnsubscribe(conf)
		require.NoError(t, err)
	}

	// Give any already-scheduled goroutines a brief moment to settle, then verify zero leaked watchers.
	require.Eventually(t, func() bool {
		return srv.activeWatcherCount() == 0
	}, 5*time.Second, 20*time.Millisecond)
	assert.Zero(t, srv.activeWatcherCount())
}

func TestDoUnsubscribeAndResubscribe(t *testing.T) {
	r := newTestEtcdV3Registry(t)

	conf, _ := common.NewURL("dubbo://127.0.0.1:20000/com.example.ResubService?interface=com.example.ResubService")
	providerKey := "/dubbo/com.example.ResubService/providers/dubbo%3A%2F%2F127.0.0.1%3A20000%2Fcom.example.ResubService%3Finterface%3Dcom.example.ResubService"
	err := r.client.Put(providerKey, "")
	require.NoError(t, err)
	defer r.client.Delete(providerKey)

	// First subscribe
	l1, err := r.DoSubscribe(conf)
	require.NoError(t, err)
	done1 := make(chan struct{})
	var se1 *registry.ServiceEvent
	var err1 error
	go func() {
		se1, err1 = l1.Next()
		close(done1)
	}()
	select {
	case <-done1:
		require.NoError(t, err1)
		require.NotNil(t, se1)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for initial subscribe event")
	}

	// Unsubscribe
	_, err = r.DoUnsubscribe(conf)
	require.NoError(t, err)

	// Re-subscribe should trigger GetChildren again and receive the existing provider
	l2, err := r.DoSubscribe(conf)
	require.NoError(t, err)
	assert.NotSame(t, l1, l2)

	done2 := make(chan struct{})
	var se2 *registry.ServiceEvent
	var err2 error
	go func() {
		se2, err2 = l2.Next()
		close(done2)
	}()
	select {
	case <-done2:
		require.NoError(t, err2)
		assert.NotNil(t, se2)
		assert.Equal(t, remoting.EventTypeAdd, se2.Action)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for re-subscribe event")
	}
}

func TestDoUnsubscribeNilEventListener(t *testing.T) {
	conf, _ := common.NewURL("dubbo://127.0.0.1:20000/com.example.Service?interface=com.example.Service")
	r := &etcdV3Registry{dataListener: NewRegistryDataListener()}
	cl := NewConfigurationListener(r, conf)
	r.dataListener.SubscribeURL(conf, cl)

	listener, err := r.DoUnsubscribe(conf)
	require.Error(t, err)
	assertNilListener(t, listener)
	assert.Contains(t, err.Error(), "etcd event listener is null")
	// Should not have closed or removed the subscribed listener when failing pre-check
	assert.False(t, cl.isClosed.Load())
	assert.Contains(t, r.dataListener.subscribed, conf.ServiceKey())

	cl.Close()
	r.WaitGroup().Wait()
}

func TestDoUnsubscribeNotSubscribed(t *testing.T) {
	r := newInMemoryEtcdV3Registry()

	conf, _ := common.NewURL("dubbo://127.0.0.1:20000/com.example.Service?interface=com.example.Service")

	listener, err := r.DoUnsubscribe(conf)
	require.NoError(t, err)
	// BaseRegistry.UnSubscribe uses this comparison before calling Close.
	assertNilListener(t, listener)
}

func TestUnsubscribeTwice(t *testing.T) {
	r := newTestEtcdV3Registry(t)
	conf, err := common.NewURL("dubbo://127.0.0.1:20000/com.example.Service?interface=com.example.Service")
	require.NoError(t, err)
	_, err = r.DoSubscribe(conf)
	require.NoError(t, err)
	require.NoError(t, r.UnSubscribe(conf, nil))
	require.NoError(t, r.UnSubscribe(conf, nil))
}

func TestDoUnsubscribeAlreadyClosed(t *testing.T) {
	r := newInMemoryEtcdV3Registry()

	conf, _ := common.NewURL("dubbo://127.0.0.1:20000/com.example.Service?interface=com.example.Service")
	cl := NewConfigurationListener(r, conf)
	r.dataListener.SubscribeURL(conf, cl)
	cl.Close()

	// Unsubscribe should error because the existing listener is already closed
	_, err := r.DoUnsubscribe(conf)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "configListener for service com.example.Service has already been closed")
	r.WaitGroup().Wait()
}

// ---------- InitListeners tests ----------

func TestInitListeners(t *testing.T) {
	r := &etcdV3Registry{}
	r.InitListeners()

	assert.NotNil(t, r.listener)
	assert.NotNil(t, r.dataListener)
	assert.NotNil(t, r.dataListener.subscribed)
}

func TestReconnectPreservesSubscriber(t *testing.T) {
	r, srv := newTestEtcdV3RegistryWithServer(t)

	conf, err := common.NewURL("dubbo://127.0.0.1:20000/com.example.RecoverService?interface=com.example.RecoverService")
	require.NoError(t, err)

	notify := newRecordingNotifyListener()
	subDone := make(chan error, 1)
	go func() {
		subDone <- r.Subscribe(conf, notify)
	}()

	// 1. Wait for initial watch to be established.
	require.Eventually(t, func() bool {
		return srv.activeWatcherCount() >= 1
	}, 5*time.Second, 10*time.Millisecond)

	// 2. Register Provider A and verify original NotifyListener receives Add A.
	providerA := "/dubbo/com.example.RecoverService/providers/dubbo%3A%2F%2F127.0.0.1%3A20001%2Fcom.example.RecoverService%3Finterface%3Dcom.example.RecoverService"
	require.NoError(t, r.client.Put(providerA, ""))
	evA := notify.waitEvent(t, 5*time.Second)
	assert.Equal(t, remoting.EventTypeAdd, evA.Action)
	assert.Equal(t, "20001", evA.Service.Port)

	// 3. Simulate reconnect recovery via InitListeners without re-subscribing.
	createsBefore := srv.totalWatchCreateCount()
	r.InitListeners()

	// 4. Wait for new watch to be established and old one canceled.
	require.Eventually(t, func() bool {
		return srv.totalWatchCreateCount() >= createsBefore+1 && srv.activeWatcherCount() == 1
	}, 5*time.Second, 10*time.Millisecond)

	// Verify the original Subscribe goroutine is still alive.
	select {
	case err := <-subDone:
		t.Fatalf("expected Subscribe goroutine to remain active across reconnect, exited with: %v", err)
	default:
	}

	// 5. Register Provider B and verify the SAME NotifyListener receives Add B.
	providerB := "/dubbo/com.example.RecoverService/providers/dubbo%3A%2F%2F127.0.0.1%3A20002%2Fcom.example.RecoverService%3Finterface%3Dcom.example.RecoverService"
	require.NoError(t, r.client.Put(providerB, ""))
	require.Eventually(t, func() bool {
		for {
			select {
			case ev := <-notify.events:
				if ev.Action == remoting.EventTypeAdd && ev.Service.Port == "20002" {
					return true
				}
			default:
				return false
			}
		}
	}, 5*time.Second, 10*time.Millisecond)

	// 6. UnSubscribe should cleanly terminate the original Subscribe goroutine.
	require.NoError(t, r.UnSubscribe(conf, notify))
	select {
	case err := <-subDone:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for Subscribe goroutine to exit after UnSubscribe")
	}
}

func TestReconnectIgnoresStaleEvents(t *testing.T) {
	dl := NewRegistryDataListener()
	conf, err := common.NewURL("dubbo://127.0.0.1:20000/com.example.StaleService?interface=com.example.StaleService")
	require.NoError(t, err)

	mock := &mockConfigListener{}
	servicePath := "/dubbo/com.example.StaleService/providers"
	providerEvent := remoting.Event{
		Path:   servicePath + "/dubbo://127.0.0.1:20001/com.example.StaleService?interface=com.example.StaleService",
		Action: remoting.EventTypeAdd,
	}

	dl.mutex.Lock()
	dl.SubscribeURL(conf, mock)
	staleScoped := dl.activateWatch(servicePath)
	// Simulate reconnect incrementing generation.
	newScoped := dl.activateWatch(servicePath)
	dl.mutex.Unlock()

	// Stale watch event must be dropped.
	assert.False(t, staleScoped.DataChange(providerEvent))
	assert.Empty(t, mock.events)

	// Active watch event must be delivered.
	assert.True(t, newScoped.DataChange(providerEvent))
	assert.Len(t, mock.events, 1)

	// Simulate unsubscribe + re-subscribe (ABA check): old generations must never be reused.
	dl.mutex.Lock()
	dl.deactivateWatch(servicePath)
	resubScoped := dl.activateWatch(servicePath)
	dl.mutex.Unlock()

	assert.Greater(t, resubScoped.generation, newScoped.generation)
	assert.False(t, staleScoped.DataChange(providerEvent))
	assert.False(t, newScoped.DataChange(providerEvent))
	assert.Len(t, mock.events, 1)
	assert.True(t, resubScoped.DataChange(providerEvent))
	assert.Len(t, mock.events, 2)
}

func TestReconnectSharedServiceWatch(t *testing.T) {
	r, srv := newTestEtcdV3RegistryWithServer(t)

	confA, err := common.NewURL("dubbo://127.0.0.1:20000/com.example.SharedService?interface=com.example.SharedService&group=groupA")
	require.NoError(t, err)
	confB, err := common.NewURL("dubbo://127.0.0.1:20000/com.example.SharedService?interface=com.example.SharedService&group=groupB")
	require.NoError(t, err)

	providerA := "/dubbo/com.example.SharedService/providers/dubbo%3A%2F%2F127.0.0.1%3A20001%2Fcom.example.SharedService%3Fgroup%3DgroupA%26interface%3Dcom.example.SharedService"
	providerB := "/dubbo/com.example.SharedService/providers/dubbo%3A%2F%2F127.0.0.1%3A20002%2Fcom.example.SharedService%3Fgroup%3DgroupB%26interface%3Dcom.example.SharedService"
	require.NoError(t, r.client.Put(providerA, ""))
	require.NoError(t, r.client.Put(providerB, ""))

	notifyA := newRecordingNotifyListener()
	doneA := make(chan error, 1)
	go func() { doneA <- r.Subscribe(confA, notifyA) }()

	evA := notifyA.waitEvent(t, 5*time.Second)
	assert.Equal(t, "20001", evA.Service.Port)
	require.Eventually(t, func() bool {
		return srv.activeWatcherCount() == 1
	}, 5*time.Second, 10*time.Millisecond)

	// Subscribe groupB after watch is already established: must receive providerB from snapshot
	// without spawning duplicate watches.
	notifyB := newRecordingNotifyListener()
	doneB := make(chan error, 1)
	go func() { doneB <- r.Subscribe(confB, notifyB) }()

	evB := notifyB.waitEvent(t, 5*time.Second)
	assert.Equal(t, "20002", evB.Service.Port)
	assert.Equal(t, int32(1), srv.activeWatcherCount())

	// Reconnect: still only 1 shared watch, and both consumers remain alive.
	createsBefore := srv.totalWatchCreateCount()
	r.InitListeners()
	require.Eventually(t, func() bool {
		return srv.totalWatchCreateCount() >= createsBefore+1 && srv.activeWatcherCount() == 1
	}, 5*time.Second, 10*time.Millisecond)

	providerB2 := "/dubbo/com.example.SharedService/providers/dubbo%3A%2F%2F127.0.0.1%3A20003%2Fcom.example.SharedService%3Fgroup%3DgroupB%26interface%3Dcom.example.SharedService"
	require.NoError(t, r.client.Put(providerB2, ""))
	require.Eventually(t, func() bool {
		for {
			select {
			case ev := <-notifyB.events:
				if ev.Action == remoting.EventTypeAdd && ev.Service.Port == "20003" {
					return true
				}
			default:
				return false
			}
		}
	}, 5*time.Second, 10*time.Millisecond)

	require.NoError(t, r.UnSubscribe(confA, notifyA))
	// groupB is still subscribed, so shared watch remains active.
	assert.Equal(t, int32(1), srv.activeWatcherCount())
	require.NoError(t, r.UnSubscribe(confB, notifyB))
	require.Eventually(t, func() bool {
		return srv.activeWatcherCount() == 0
	}, 5*time.Second, 10*time.Millisecond)

	select {
	case err := <-doneA:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for groupA Subscribe goroutine to exit")
	}
	select {
	case err := <-doneB:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for groupB Subscribe goroutine to exit")
	}
}

func TestReconnectRecreatesInvalidClient(t *testing.T) {
	r, srv := newTestEtcdV3RegistryWithServer(t)

	providerURL, err := common.NewURL(
		"dubbo://127.0.0.1:20001/com.example.ClientRebuildService",
		common.WithParamsValue(constant.InterfaceKey, "com.example.ClientRebuildService"),
		common.WithParamsValue(constant.RegistryRoleKey, "3"),
		common.WithMethods([]string{"SayHello"}),
	)
	require.NoError(t, err)
	require.NoError(t, r.Register(providerURL))

	conf, err := common.NewURL("dubbo://127.0.0.1:20000/com.example.ClientRebuildService?interface=com.example.ClientRebuildService")
	require.NoError(t, err)

	notify := newRecordingNotifyListener()
	subDone := make(chan error, 1)
	go func() { subDone <- r.Subscribe(conf, notify) }()

	// Initial provider registration arrives on NotifyListener.
	ev1 := notify.waitEvent(t, 5*time.Second)
	assert.Equal(t, remoting.EventTypeAdd, ev1.Action)
	assert.Equal(t, "20001", ev1.Service.Port)

	oldClient := r.clientSnapshot()
	createsBefore := srv.totalWatchCreateCount()

	// Expire the etcd session; HandleClientRestart must rebuild the client,
	// re-register providerURL, and rebuild watches while keeping the subscriber alive.
	srv.expireSessions()

	require.Eventually(t, func() bool {
		cur := r.clientSnapshot()
		return cur != nil && cur != oldClient && cur.Valid() && srv.totalWatchCreateCount() >= createsBefore+1
	}, 5*time.Second, 20*time.Millisecond)

	// New provider published after client rebuild must be delivered to the original NotifyListener.
	providerB := "/dubbo/com.example.ClientRebuildService/providers/dubbo%3A%2F%2F127.0.0.1%3A20002%2Fcom.example.ClientRebuildService%3Finterface%3Dcom.example.ClientRebuildService"
	require.NoError(t, r.clientSnapshot().Put(providerB, ""))
	require.Eventually(t, func() bool {
		for {
			select {
			case ev := <-notify.events:
				if ev.Action == remoting.EventTypeAdd && ev.Service.Port == "20002" {
					return true
				}
			default:
				return false
			}
		}
	}, 5*time.Second, 10*time.Millisecond)

	require.NoError(t, r.UnSubscribe(conf, notify))
	select {
	case err := <-subDone:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for Subscribe goroutine to exit")
	}
}

func TestReconnectRetriesIncompleteRecovery(t *testing.T) {
	r, srv := newTestEtcdV3RegistryWithServer(t)

	prov1, err := common.NewURL(
		"dubbo://127.0.0.1:20011/com.example.RetryRecoverService",
		common.WithParamsValue(constant.InterfaceKey, "com.example.RetryRecoverService"),
		common.WithParamsValue(constant.RegistryRoleKey, "3"),
		common.WithMethods([]string{"SayHello"}),
	)
	require.NoError(t, err)
	prov2, err := common.NewURL(
		"dubbo://127.0.0.1:20012/com.example.RetryRecoverService",
		common.WithParamsValue(constant.InterfaceKey, "com.example.RetryRecoverService"),
		common.WithParamsValue(constant.RegistryRoleKey, "3"),
		common.WithMethods([]string{"SayHello"}),
	)
	require.NoError(t, err)
	require.NoError(t, r.Register(prov1))
	require.NoError(t, r.Register(prov2))

	conf, err := common.NewURL("dubbo://127.0.0.1:20000/com.example.RetryRecoverService?interface=com.example.RetryRecoverService")
	require.NoError(t, err)
	notify := newRecordingNotifyListener()
	subDone := make(chan error, 1)
	go func() { subDone <- r.Subscribe(conf, notify) }()

	require.Eventually(t, func() bool {
		return srv.activeWatcherCount() == 1
	}, 5*time.Second, 10*time.Millisecond)

	// Record leased puts before reconnect (2 from initial registration).
	putsBefore := srv.leasedPutCount()
	createsBefore := srv.totalWatchCreateCount()

	// Inject 1 failure during re-registration: client rebuild succeeds, first registration attempt
	// fails partway through, and RestartCallBack must retry until both providers and watches recover
	// without duplicating leases for already-registered nodes.
	srv.setFailLeasedPuts(1)
	srv.expireSessions()

	require.Eventually(t, func() bool {
		return srv.totalWatchCreateCount() >= createsBefore+1 && srv.leasedPutCount() >= putsBefore+2
	}, 5*time.Second, 20*time.Millisecond)

	// Verify both providers are present in etcd and no extra duplicate leased puts occurred.
	children, _, err := r.clientSnapshot().GetChildren("/dubbo/com.example.RetryRecoverService/providers")
	require.NoError(t, err)
	assert.Len(t, children, 2)
	assert.Equal(t, putsBefore+2, srv.leasedPutCount())

	require.NoError(t, r.UnSubscribe(conf, notify))
	select {
	case err := <-subDone:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for Subscribe goroutine to exit")
	}
}

func TestDestroyDuringReconnect(t *testing.T) {
	srv := startFakeEtcdServer(t)

	regURL, err := common.NewURL("dubbo://" + srv.addr + "?registry.timeout=200ms")
	require.NoError(t, err)
	reg, err := newETCDV3Registry(regURL)
	require.NoError(t, err)
	r := reg.(*etcdV3Registry)

	// Stop the fake server and expire the session so reconnect enters its retry/backoff loop.
	srv.expireSessions()
	srv.stop()

	destroyDone := make(chan struct{})
	go func() {
		r.Destroy()
		close(destroyDone)
	}()

	select {
	case <-destroyDone:
	case <-time.After(5 * time.Second):
		t.Fatal("Destroy deadlocked during reconnect recovery")
	}
	assert.Nil(t, r.clientSnapshot())
}

func TestUnregisterNotifiesSubscriber(t *testing.T) {
	r, srv := newTestEtcdV3RegistryWithServer(t)

	providerURL, err := common.NewURL(
		"dubbo://127.0.0.1:20021/com.example.UnregNotifyService",
		common.WithParamsValue(constant.InterfaceKey, "com.example.UnregNotifyService"),
		common.WithParamsValue(constant.RegistryRoleKey, "3"),
		common.WithMethods([]string{"SayHello"}),
	)
	require.NoError(t, err)
	require.NoError(t, r.Register(providerURL))

	conf, err := common.NewURL("dubbo://127.0.0.1:20000/com.example.UnregNotifyService?interface=com.example.UnregNotifyService")
	require.NoError(t, err)
	notify := newRecordingNotifyListener()
	subDone := make(chan error, 1)
	go func() { subDone <- r.Subscribe(conf, notify) }()

	evAdd := notify.waitEvent(t, 5*time.Second)
	assert.Equal(t, remoting.EventTypeAdd, evAdd.Action)
	assert.Equal(t, "20021", evAdd.Service.Port)
	require.Eventually(t, func() bool {
		return srv.activeWatcherCount() == 1
	}, 5*time.Second, 10*time.Millisecond)

	// UnRegister deletes the etcd key; subscriber must receive EventTypeDel.
	require.NoError(t, r.UnRegister(providerURL))
	evDel := notify.waitEvent(t, 5*time.Second)
	assert.Equal(t, remoting.EventTypeDel, evDel.Action)
	assert.Equal(t, "20021", evDel.Service.Port)

	require.NoError(t, r.UnSubscribe(conf, notify))
	select {
	case err := <-subDone:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for Subscribe goroutine to exit")
	}
}

func TestReconnectReconcilesProviders(t *testing.T) {
	r, srv := newTestEtcdV3RegistryWithServer(t)

	prefix := "/dubbo/com.example.ReconcileService/providers"
	provA := prefix + "/dubbo%3A%2F%2F127.0.0.1%3A20031%2Fcom.example.ReconcileService%3Finterface%3Dcom.example.ReconcileService"
	provB := prefix + "/dubbo%3A%2F%2F127.0.0.1%3A20032%2Fcom.example.ReconcileService%3Finterface%3Dcom.example.ReconcileService"
	provC := prefix + "/dubbo%3A%2F%2F127.0.0.1%3A20033%2Fcom.example.ReconcileService%3Finterface%3Dcom.example.ReconcileService"
	srv.serverPut(provA, "")
	srv.serverPut(provB, "")

	conf, err := common.NewURL("dubbo://127.0.0.1:20000/com.example.ReconcileService?interface=com.example.ReconcileService")
	require.NoError(t, err)
	notify := newRecordingNotifyListener()
	subDone := make(chan error, 1)
	go func() { subDone <- r.Subscribe(conf, notify) }()

	// Track active ports via NotifyListener (mirrors RegistryDirectory's incremental state).
	activePorts := make(map[string]bool)
	for range 2 {
		ev := notify.waitEvent(t, 5*time.Second)
		assert.Equal(t, remoting.EventTypeAdd, ev.Action)
		activePorts[ev.Service.Port] = true
	}
	assert.Equal(t, map[string]bool{"20031": true, "20032": true}, activePorts)
	require.Eventually(t, func() bool {
		return srv.activeWatcherCount() == 1
	}, 5*time.Second, 10*time.Millisecond)

	// Stop current watch to simulate disconnect window where B disappears and C appears.
	r.listenerLock.Lock()
	r.listener.StopListenServiceEvent(prefix)
	r.listenerLock.Unlock()
	require.Eventually(t, func() bool {
		return srv.activeWatcherCount() == 0
	}, 5*time.Second, 10*time.Millisecond)

	srv.serverDelete(provB)
	srv.serverPut(provC, "")

	// Reconnect: snapshot reconciliation must emit Del B and Add C (leaving A, C).
	r.InitListeners()

	for range 2 {
		ev := notify.waitEvent(t, 5*time.Second)
		switch ev.Action {
		case remoting.EventTypeDel:
			delete(activePorts, ev.Service.Port)
		case remoting.EventTypeAdd, remoting.EventTypeUpdate:
			activePorts[ev.Service.Port] = true
		}
	}
	assert.Equal(t, map[string]bool{"20031": true, "20033": true}, activePorts)

	require.NoError(t, r.UnSubscribe(conf, notify))
	select {
	case err := <-subDone:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for Subscribe goroutine to exit")
	}
}

func TestReconnectReconcilesSameInvokerKeyParamChange(t *testing.T) {
	dl := NewRegistryDataListener()
	conf, err := common.NewURL("dubbo://127.0.0.1:20000/com.example.WeightService?interface=com.example.WeightService")
	require.NoError(t, err)

	mock := &mockConfigListener{}
	servicePath := "/dubbo/com.example.WeightService/providers"

	dl.mutex.Lock()
	dl.SubscribeURL(conf, mock)
	scoped := dl.activateWatch(servicePath)
	dl.mutex.Unlock()

	oldKey := servicePath + "/dubbo://127.0.0.1:20041/com.example.WeightService?interface=com.example.WeightService&weight=100"
	newKey := servicePath + "/dubbo://127.0.0.1:20041/com.example.WeightService?interface=com.example.WeightService&weight=200"

	scoped.ReconcileSnapshot([]remoting.Event{{Path: oldKey, Action: remoting.EventTypeAdd}})
	require.Len(t, mock.events, 1)
	assert.Equal(t, remoting.EventTypeAdd, mock.events[0].ConfigType)

	// Reconnect snapshot replaces weight=100 key with weight=200 key (same GetCacheInvokerMapKey).
	// Must emit EventTypeUpdate without emitting EventTypeDel that would delete the updated invoker.
	scoped.ReconcileSnapshot([]remoting.Event{{Path: newKey, Action: remoting.EventTypeAdd}})
	require.Len(t, mock.events, 2)
	assert.Equal(t, remoting.EventTypeUpdate, mock.events[1].ConfigType)
	updatedURL := mock.events[1].Value.(*common.URL)
	assert.Equal(t, "200", updatedURL.GetParam("weight", ""))
}

func TestReconnectSnapshotWatchGap(t *testing.T) {
	r, srv := newTestEtcdV3RegistryWithServer(t)

	prefix := "/dubbo/com.example.GapService/providers"
	provA := prefix + "/dubbo%3A%2F%2F127.0.0.1%3A20051%2Fcom.example.GapService%3Finterface%3Dcom.example.GapService"
	provB := prefix + "/dubbo%3A%2F%2F127.0.0.1%3A20052%2Fcom.example.GapService%3Finterface%3Dcom.example.GapService"
	srv.serverPut(provA, "")

	// Inject mutations right after Range returns and BEFORE Watch is created.
	srv.setAfterRangeHook(func() {
		srv.serverDelete(provA)
		srv.serverPut(provB, "")
	})

	conf, err := common.NewURL("dubbo://127.0.0.1:20000/com.example.GapService?interface=com.example.GapService")
	require.NoError(t, err)
	notify := newRecordingNotifyListener()
	subDone := make(chan error, 1)
	go func() { subDone <- r.Subscribe(conf, notify) }()

	// Must receive Add A (from snapshot), then Del A and Add B (replayed from revision+1).
	activePorts := make(map[string]bool)
	for range 3 {
		ev := notify.waitEvent(t, 5*time.Second)
		switch ev.Action {
		case remoting.EventTypeAdd, remoting.EventTypeUpdate:
			activePorts[ev.Service.Port] = true
		case remoting.EventTypeDel:
			delete(activePorts, ev.Service.Port)
		}
	}
	assert.Equal(t, map[string]bool{"20052": true}, activePorts)

	require.NoError(t, r.UnSubscribe(conf, notify))
	select {
	case err := <-subDone:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for Subscribe goroutine to exit")
	}
}

func TestReconnectSnapshotFailure(t *testing.T) {
	r, srv := newTestEtcdV3RegistryWithServer(t)

	prefix := "/dubbo/com.example.SnapFailService/providers"
	provA := prefix + "/dubbo%3A%2F%2F127.0.0.1%3A20061%2Fcom.example.SnapFailService%3Finterface%3Dcom.example.SnapFailService"
	provB := prefix + "/dubbo%3A%2F%2F127.0.0.1%3A20062%2Fcom.example.SnapFailService%3Finterface%3Dcom.example.SnapFailService"
	srv.serverPut(provA, "")

	conf, err := common.NewURL("dubbo://127.0.0.1:20000/com.example.SnapFailService?interface=com.example.SnapFailService")
	require.NoError(t, err)
	notify := newRecordingNotifyListener()
	subDone := make(chan error, 1)
	go func() { subDone <- r.Subscribe(conf, notify) }()

	evA := notify.waitEvent(t, 5*time.Second)
	assert.Equal(t, remoting.EventTypeAdd, evA.Action)
	assert.Equal(t, "20061", evA.Service.Port)

	// Fail the first 2 snapshot Range calls on reconnect: existing provider A must NOT be deleted.
	srv.setFailNextRanges(2)
	createsBefore := srv.totalWatchCreateCount()
	r.InitListeners()

	require.Eventually(t, func() bool {
		return srv.totalWatchCreateCount() >= createsBefore+1 && srv.activeWatcherCount() == 1
	}, 5*time.Second, 20*time.Millisecond)

	// Publish B after recovery succeeds; verify no spurious Del A was emitted.
	srv.serverPut(provB, "")
	evB := notify.waitEvent(t, 5*time.Second)
	assert.Equal(t, remoting.EventTypeAdd, evB.Action)
	assert.Equal(t, "20062", evB.Service.Port)

	require.NoError(t, r.UnSubscribe(conf, notify))
	select {
	case err := <-subDone:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for Subscribe goroutine to exit")
	}
}

func TestReconnectCompactedRevision(t *testing.T) {
	r, srv := newTestEtcdV3RegistryWithServer(t)

	prefix := "/dubbo/com.example.CompactService/providers"
	provA := prefix + "/dubbo%3A%2F%2F127.0.0.1%3A20071%2Fcom.example.CompactService%3Finterface%3Dcom.example.CompactService"
	provB := prefix + "/dubbo%3A%2F%2F127.0.0.1%3A20072%2Fcom.example.CompactService%3Finterface%3Dcom.example.CompactService"
	provC := prefix + "/dubbo%3A%2F%2F127.0.0.1%3A20073%2Fcom.example.CompactService%3Finterface%3Dcom.example.CompactService"
	srv.serverPut(provA, "")

	// After the first Range returns, advance revision and compact past rev+1 so Watch gets ErrCompacted.
	srv.setAfterRangeHook(func() {
		srv.serverPut(provB, "")
		srv.serverDelete(provA)
		srv.compact(srv.currentRevision() + 1)
	})

	conf, err := common.NewURL("dubbo://127.0.0.1:20000/com.example.CompactService?interface=com.example.CompactService")
	require.NoError(t, err)
	notify := newRecordingNotifyListener()
	subDone := make(chan error, 1)
	go func() { subDone <- r.Subscribe(conf, notify) }()

	// Initial snapshot adds A, compacted watch forces resync which emits Del A and Add B.
	activePorts := make(map[string]bool)
	for range 3 {
		ev := notify.waitEvent(t, 5*time.Second)
		switch ev.Action {
		case remoting.EventTypeAdd, remoting.EventTypeUpdate:
			activePorts[ev.Service.Port] = true
		case remoting.EventTypeDel:
			delete(activePorts, ev.Service.Port)
		}
	}
	assert.Equal(t, map[string]bool{"20072": true}, activePorts)

	// Watch must now be active on the post-compaction revision and deliver subsequent events.
	require.Eventually(t, func() bool {
		return srv.activeWatcherCount() == 1
	}, 5*time.Second, 10*time.Millisecond)
	srv.serverPut(provC, "")
	evC := notify.waitEvent(t, 5*time.Second)
	assert.Equal(t, remoting.EventTypeAdd, evC.Action)
	assert.Equal(t, "20073", evC.Service.Port)

	require.NoError(t, r.UnSubscribe(conf, notify))
	select {
	case err := <-subDone:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for Subscribe goroutine to exit")
	}
}

func TestReconnectConcurrentUnsubscribe(t *testing.T) {
	r, srv := newTestEtcdV3RegistryWithServer(t)

	conf, err := common.NewURL("dubbo://127.0.0.1:20000/com.example.ConcUnsubService?interface=com.example.ConcUnsubService")
	require.NoError(t, err)
	notify := newRecordingNotifyListener()
	subDone := make(chan error, 1)
	go func() { subDone <- r.Subscribe(conf, notify) }()

	require.Eventually(t, func() bool {
		return srv.activeWatcherCount() == 1
	}, 5*time.Second, 10*time.Millisecond)

	var (
		wg       sync.WaitGroup
		unsubErr error
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range 5 {
			r.InitListeners()
		}
	}()
	go func() {
		defer wg.Done()
		unsubErr = r.UnSubscribe(conf, notify)
	}()
	wg.Wait()
	require.NoError(t, unsubErr)

	select {
	case err := <-subDone:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for Subscribe goroutine to exit")
	}

	// Unsubscribed service must not be resurrected by concurrent reconnects.
	r.InitListeners()
	require.Eventually(t, func() bool {
		return srv.activeWatcherCount() == 0
	}, 5*time.Second, 10*time.Millisecond)
}

func TestReconnectConcurrentSubscribe(t *testing.T) {
	r, srv := newTestEtcdV3RegistryWithServer(t)

	confA, err := common.NewURL("dubbo://127.0.0.1:20000/com.example.ConcSubA?interface=com.example.ConcSubA")
	require.NoError(t, err)
	confB, err := common.NewURL("dubbo://127.0.0.1:20000/com.example.ConcSubB?interface=com.example.ConcSubB")
	require.NoError(t, err)

	notifyA := newRecordingNotifyListener()
	doneA := make(chan error, 1)
	go func() { doneA <- r.Subscribe(confA, notifyA) }()
	require.Eventually(t, func() bool {
		return srv.activeWatcherCount() == 1
	}, 5*time.Second, 10*time.Millisecond)

	notifyB := newRecordingNotifyListener()
	doneB := make(chan error, 1)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range 5 {
			r.InitListeners()
		}
	}()
	go func() {
		defer wg.Done()
		go func() { doneB <- r.Subscribe(confB, notifyB) }()
	}()
	wg.Wait()

	// Both subscriptions must end up active and receive events.
	require.Eventually(t, func() bool {
		return srv.activeWatcherCount() == 2
	}, 5*time.Second, 10*time.Millisecond)

	provB := "/dubbo/com.example.ConcSubB/providers/dubbo%3A%2F%2F127.0.0.1%3A20082%2Fcom.example.ConcSubB%3Finterface%3Dcom.example.ConcSubB"
	srv.serverPut(provB, "")
	evB := notifyB.waitEvent(t, 5*time.Second)
	assert.Equal(t, remoting.EventTypeAdd, evB.Action)
	assert.Equal(t, "20082", evB.Service.Port)

	require.NoError(t, r.UnSubscribe(confA, notifyA))
	require.NoError(t, r.UnSubscribe(confB, notifyB))
	select {
	case err := <-doneA:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for confA Subscribe goroutine to exit")
	}
	select {
	case err := <-doneB:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for confB Subscribe goroutine to exit")
	}
}

func TestRepeatedReconnectNoWatcherLeak(t *testing.T) {
	r, srv := newTestEtcdV3RegistryWithServer(t)

	conf, err := common.NewURL("dubbo://127.0.0.1:20000/com.example.RepeatReconService?interface=com.example.RepeatReconService")
	require.NoError(t, err)
	notify := newRecordingNotifyListener()
	subDone := make(chan error, 1)
	go func() { subDone <- r.Subscribe(conf, notify) }()

	require.Eventually(t, func() bool {
		return srv.activeWatcherCount() == 1
	}, 5*time.Second, 10*time.Millisecond)

	for range 5 {
		createsBefore := srv.totalWatchCreateCount()
		r.InitListeners()
		require.Eventually(t, func() bool {
			return srv.totalWatchCreateCount() >= createsBefore+1 && srv.activeWatcherCount() == 1
		}, 5*time.Second, 10*time.Millisecond)
	}

	// Expire the session as well and confirm watcher count stabilizes at 1.
	createsBefore := srv.totalWatchCreateCount()
	srv.expireSessions()
	require.Eventually(t, func() bool {
		return srv.totalWatchCreateCount() >= createsBefore+1 && srv.activeWatcherCount() == 1
	}, 5*time.Second, 20*time.Millisecond)

	require.NoError(t, r.UnSubscribe(conf, notify))
	require.Eventually(t, func() bool {
		return srv.activeWatcherCount() == 0
	}, 5*time.Second, 10*time.Millisecond)
	select {
	case err := <-subDone:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for Subscribe goroutine to exit")
	}
}

// ---------- CloseListener tests ----------

func TestCloseListener(t *testing.T) {
	r := newInMemoryEtcdV3Registry()

	url, _ := common.NewURL("dubbo://127.0.0.1:20000/com.example.Service?interface=com.example.Service")
	cl := NewConfigurationListener(r, url)
	r.dataListener.SubscribeURL(url, cl)

	r.CloseListener()
	assert.True(t, cl.isClosed.Load())
	r.WaitGroup().Wait()
}

func TestCloseListenerNil(t *testing.T) {
	r := &etcdV3Registry{}
	// dataListener is nil, should not panic
	r.CloseListener()
}

// ---------- Registry interface conformance ----------

func TestRegistryInterface(t *testing.T) {
	var _ registry.Registry = (*etcdV3Registry)(nil)
}
