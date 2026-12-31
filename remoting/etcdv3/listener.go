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
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
)

import (
	gxetcd "github.com/dubbogo/gost/database/kv/etcd/v3"
	"github.com/dubbogo/gost/log/logger"

	"go.etcd.io/etcd/api/v3/mvccpb"

	clientv3 "go.etcd.io/etcd/client/v3"
)

import (
	"dubbo.apache.org/dubbo-go/v3/remoting"
)

const (
	watchRetryInitialBackoff = 50 * time.Millisecond
	watchRetryMaxBackoff     = time.Second
)

// SnapshotDataListener is an optional extension of remoting.DataListener that
// supports full snapshot reconciliation for revision-based watch recovery.
type SnapshotDataListener interface {
	remoting.DataListener
	ReconcileSnapshot(events []remoting.Event)
}

// EventListener watches etcd keys and forwards events to DataListener.
type EventListener struct {
	client     *gxetcd.Client
	keyMapLock sync.RWMutex
	keyMap     map[string]chan struct{}
	wg         sync.WaitGroup
}

// NewEventListener returns a EventListener instance
func NewEventListener(client *gxetcd.Client) *EventListener {
	return &EventListener{
		client: client,
		keyMap: make(map[string]chan struct{}),
	}
}

// ListenServiceNodeEvent Listen on a spec key.It will return true when spec key deleted,
// and return false when deep layer connection lose
func (l *EventListener) ListenServiceNodeEvent(key string, listener ...remoting.DataListener) bool {
	return l.listenServiceNodeEvent(key, nil, listener...)
}

func (l *EventListener) watch(ctx context.Context, key string, opts ...clientv3.OpOption) (clientv3.WatchChan, error) {
	if rawClient := l.client.GetRawClient(); rawClient != nil {
		return rawClient.Watch(ctx, key, opts...), nil
	}
	if len(opts) > 0 {
		return l.client.WatchWithPrefix(key)
	}
	return l.client.Watch(key)
}

func (l *EventListener) newWatchContext() (context.Context, context.CancelFunc) {
	parentCtx := l.client.GetCtx()
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	return context.WithCancel(parentCtx)
}

func (l *EventListener) listenServiceNodeEvent(key string, stopCh <-chan struct{}, listener ...remoting.DataListener) bool {
	defer l.wg.Done()
	watchCtx, cancel := l.newWatchContext()
	defer cancel()

	wc, err := l.watch(watchCtx, key)
	if err != nil {
		logger.Warnf("[Remoting][Etcdv3] WatchExist, key=%s err=%v", key, err)
		return false
	}

	for {
		select {
		case <-stopCh:
			logger.Infof("[Remoting][Etcdv3] stop listening service node event, key=%s", key)
			return false

		// client stopped
		case <-l.client.Done():
			logger.Warn("[Remoting][Etcdv3] etcd client stopped")
			return false

		// client ctx stop
		case <-watchCtx.Done():
			logger.Warn("[Remoting][Etcdv3] etcd client ctx cancel")
			return false

		// handle etcd events
		case e, ok := <-wc:
			if !ok {
				logger.Warn("[Remoting][Etcdv3] etcd watch-chan closed")
				return false
			}

			if e.Err() != nil {
				logger.Errorf("[Remoting][Etcdv3] etcd watch error, err=%s", e.Err())
				continue
			}
			for _, event := range e.Events {
				if l.handleEvents(event, listener...) {
					// if event is delete
					return true
				}
			}
		}
	}
}

// return true means the event type is DELETE
// return false means the event type is CREATE || UPDATE
func (l *EventListener) handleEvents(event *clientv3.Event, listeners ...remoting.DataListener) bool {
	logger.Infof("[Remoting][Etcdv3] got a etcd event, type=%s key=%s", event.Type, event.Kv.Key)

	switch event.Type {
	// the etcdv3 event just include PUT && DELETE
	case mvccpb.PUT:
		for _, listener := range listeners {
			switch event.IsCreate() {
			case true:
				logger.Infof("[Remoting][Etcdv3] etcd get event, key=%s action=created", event.Kv.Key)
				listener.DataChange(remoting.Event{
					Path:    string(event.Kv.Key),
					Action:  remoting.EventTypeAdd,
					Content: string(event.Kv.Value),
				})
			case false:
				logger.Infof("[Remoting][Etcdv3] etcd get event, key=%s action=changed", event.Kv.Key)
				listener.DataChange(remoting.Event{
					Path:    string(event.Kv.Key),
					Action:  remoting.EventTypeUpdate,
					Content: string(event.Kv.Value),
				})
			}
		}
		return false
	case mvccpb.DELETE:
		logger.Warnf("[Remoting][Etcdv3] etcd get event, key=%s action=deleted", event.Kv.Key)
		for _, listener := range listeners {
			listener.DataChange(remoting.Event{
				Path:    string(event.Kv.Key),
				Action:  remoting.EventTypeDel,
				Content: string(event.Kv.Value),
			})
		}
		return true

	default:
		return false
	}
}

// ListenServiceNodeEventWithPrefix listens on a set of key with spec prefix
func (l *EventListener) ListenServiceNodeEventWithPrefix(prefix string, listener ...remoting.DataListener) {
	l.listenServiceNodeEventWithPrefix(prefix, nil, listener...)
}

func (l *EventListener) listenServiceNodeEventWithPrefix(prefix string, stopCh <-chan struct{}, listener ...remoting.DataListener) {
	defer l.wg.Done()
	watchCtx, cancel := l.newWatchContext()
	defer cancel()

	wc, err := l.watch(watchCtx, prefix, clientv3.WithPrefix())
	if err != nil {
		logger.Warnf("[Remoting][Etcdv3] listenDirEvent(key=%s) = err=%v", prefix, err)
		return
	}

	for {
		select {
		case <-stopCh:
			logger.Infof("[Remoting][Etcdv3] stop listening service node event with prefix, key=%s", prefix)
			return

		// client stopped
		case <-l.client.Done():
			logger.Warn("[Remoting][Etcdv3] etcd client stopped")
			return

		// client ctx stop
		case <-watchCtx.Done():
			logger.Warn("[Remoting][Etcdv3] etcd client ctx cancel")
			return

		// etcd event stream
		case e, ok := <-wc:

			if !ok {
				logger.Warn("[Remoting][Etcdv3] etcd watch-chan closed")
				return
			}

			if e.Err() != nil {
				logger.Errorf("[Remoting][Etcdv3] etcd watch error, err=%s", e.Err())
				continue
			}
			for _, event := range e.Events {
				l.handleEvents(event, listener...)
			}
		}
	}
}

func (l *EventListener) registerKey(key string) (chan struct{}, bool) {
	l.keyMapLock.Lock()
	defer l.keyMapLock.Unlock()
	if _, ok := l.keyMap[key]; ok {
		logger.Warnf("[Remoting][Etcdv3] etcdv3 key %s has already been listened", key)
		return nil, false
	}
	stopCh := make(chan struct{})
	l.keyMap[key] = stopCh
	return stopCh, true
}

func (l *EventListener) newStoppableContext(stopCh <-chan struct{}) (context.Context, context.CancelFunc) {
	ctx, cancel := l.newWatchContext()
	if stopCh == nil {
		return ctx, cancel
	}
	go func() {
		select {
		case <-stopCh:
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

func waitWatchRetry(ctx context.Context, clientDone <-chan struct{}, backoff time.Duration) bool {
	timer := time.NewTimer(backoff)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-clientDone:
		return false
	case <-timer.C:
		return true
	}
}

func (l *EventListener) fetchSnapshot(ctx context.Context, rawClient *clientv3.Client, prefix string) ([]remoting.Event, int64, error) {
	resp, err := rawClient.Get(ctx, prefix, clientv3.WithPrefix())
	if err != nil {
		return nil, 0, err
	}
	childPrefix := strings.TrimSuffix(prefix, "/") + "/"
	events := make([]remoting.Event, 0, len(resp.Kvs))
	for _, kv := range resp.Kvs {
		k := string(kv.Key)
		if !strings.HasPrefix(k, childPrefix) {
			continue
		}
		events = append(events, remoting.Event{
			Path:    k,
			Action:  remoting.EventTypeAdd,
			Content: string(kv.Value),
		})
	}
	return events, resp.Header.Revision, nil
}

func (l *EventListener) watchFromRevision(
	ctx context.Context,
	rawClient *clientv3.Client,
	prefix string,
	startRev int64,
	listener remoting.DataListener,
) bool {
	childPrefix := strings.TrimSuffix(prefix, "/") + "/"
	watchCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Use a dedicated Watcher per watch lifecycle (sharing rawClient's gRPC connection)
	// so Close() tears down the watch stream cleanly even if canceled before Created arrives.
	watcher := clientv3.NewWatcher(rawClient)
	defer watcher.Close()

	wc := watcher.Watch(watchCtx, prefix, clientv3.WithPrefix(), clientv3.WithRev(startRev))
	for {
		select {
		case <-watchCtx.Done():
			return false
		case <-l.client.Done():
			return false
		case resp, ok := <-wc:
			if !ok {
				return ctx.Err() == nil && l.client.Valid()
			}
			if resp.Canceled || resp.CompactRevision != 0 || resp.Err() != nil {
				logger.Warnf("[Remoting][Etcdv3] watch ended for key=%s compactRev=%d err=%v, resyncing",
					prefix, resp.CompactRevision, resp.Err())
				return ctx.Err() == nil && l.client.Valid()
			}
			for _, event := range resp.Events {
				if !strings.HasPrefix(string(event.Kv.Key), childPrefix) {
					continue
				}
				l.handleEvents(event, listener)
			}
		}
	}
}

func (l *EventListener) listenServiceEventWithRevision(key string, stopCh chan struct{}, listener SnapshotDataListener) {
	defer l.wg.Done()
	if l.client == nil {
		return
	}
	rawClient := l.client.GetRawClient()
	if rawClient == nil {
		logger.Warnf("[Remoting][Etcdv3] raw etcd client is nil for key=%s", key)
		return
	}
	ctx, cancel := l.newStoppableContext(stopCh)
	defer cancel()

	backoff := watchRetryInitialBackoff
	for {
		if ctx.Err() != nil || !l.client.Valid() {
			return
		}
		events, rev, err := l.fetchSnapshot(ctx, rawClient, key)
		if err != nil {
			logger.Warnf("[Remoting][Etcdv3] get snapshot key=%s err=%v", key, err)
			if !waitWatchRetry(ctx, l.client.Done(), backoff) {
				return
			}
			backoff = min(backoff*2, watchRetryMaxBackoff)
			continue
		}
		backoff = watchRetryInitialBackoff
		if ctx.Err() != nil {
			return
		}
		listener.ReconcileSnapshot(events)

		if !l.watchFromRevision(ctx, rawClient, key, rev+1, listener) {
			return
		}
	}
}

// StartListenServiceEvent registers the key synchronously in keyMap and then
// starts initial snapshot loading and watch goroutines asynchronously.
// Because key registration completes before returning, a subsequent
// StopListenServiceEvent is guaranteed to observe the entry and cancel it.
func (l *EventListener) StartListenServiceEvent(key string, listener remoting.DataListener) {
	stopCh, ok := l.registerKey(key)
	if !ok {
		return
	}
	if snapshotListener, ok := listener.(SnapshotDataListener); ok {
		l.wg.Add(1)
		go l.listenServiceEventWithRevision(key, stopCh, snapshotListener)
		return
	}
	go l.listenServiceEvent(key, stopCh, listener)
}

// ListenServiceEvent is invoked by etcdv3 ConsumerRegistry::Registe/ etcdv3 ConsumerRegistry::get/etcdv3 ConsumerRegistry::getListener
// registry.go:Listen -> listenServiceEvent -> listenDirEvent -> listenServiceNodeEvent
// registry.go:Listen -> listenServiceEvent -> listenServiceNodeEvent
func (l *EventListener) ListenServiceEvent(key string, listener remoting.DataListener) {
	stopCh, ok := l.registerKey(key)
	if !ok {
		return
	}
	l.listenServiceEvent(key, stopCh, listener)
}

func (l *EventListener) listenServiceEvent(key string, stopCh chan struct{}, listener remoting.DataListener) {
	select {
	case <-stopCh:
		return
	default:
	}

	keyList, valueList, err := l.client.GetChildren(key)
	if err != nil {
		logger.Warnf("[Remoting][Etcdv3] get new node path={%v} 's content error,message is  {%v}", key, fmt.Errorf("get children: %w", err))
	}

	logger.Debugf("[Remoting][Etcdv3] get key children list, key=%s keys=%v values=%v", key, keyList, valueList)

	for i, k := range keyList {
		select {
		case <-stopCh:
			return
		default:
		}
		logger.Infof("[Remoting][Etcdv3] got children list key=%s", k)
		listener.DataChange(remoting.Event{
			Path:    k,
			Action:  remoting.EventTypeAdd,
			Content: valueList[i],
		})
	}

	select {
	case <-stopCh:
		return
	default:
	}

	logger.Debugf("[Remoting][Etcdv3] listen dubbo provider key{%s} event and wait to get all provider etcdv3 nodes", key)
	l.wg.Add(1)
	go func(key string, listener remoting.DataListener) {
		l.listenServiceNodeEventWithPrefix(key, stopCh, listener)
		logger.Warnf("[Remoting][Etcdv3] listenDirEvent(key=%s) goroutine exit now", key)
	}(key, listener)

	logger.Infof("[Remoting][Etcdv3] listen dubbo service key{%s}", key)
	l.wg.Add(1)
	go func(key string) {
		if l.listenServiceNodeEvent(key, stopCh) {
			listener.DataChange(remoting.Event{Path: key, Action: remoting.EventTypeDel})
		}
		logger.Warnf("[Remoting][Etcdv3] listenSelf(etcd key=%s) goroutine exit now", key)
	}(key)
}

// StopListenServiceEvent stops listening on the given key and removes it from keyMap
// so that a subsequent ListenServiceEvent on the same key can re-subscribe.
func (l *EventListener) StopListenServiceEvent(key string) {
	l.keyMapLock.Lock()
	stopCh, ok := l.keyMap[key]
	if ok {
		delete(l.keyMap, key)
		close(stopCh)
	}
	l.keyMapLock.Unlock()
}

// StopAll stops all active watch goroutines registered on this EventListener.
func (l *EventListener) StopAll() {
	l.keyMapLock.Lock()
	stops := l.keyMap
	l.keyMap = make(map[string]chan struct{})
	l.keyMapLock.Unlock()
	for _, stopCh := range stops {
		close(stopCh)
	}
}

// Close waits for all spawned goroutines to finish.
func (l *EventListener) Close() {
	l.wg.Wait()
}
