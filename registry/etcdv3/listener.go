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
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

import (
	"github.com/dubbogo/gost/log/logger"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/config_center"
	"dubbo.apache.org/dubbo-go/v3/registry"
	"dubbo.apache.org/dubbo-go/v3/remoting"
)

type dataListener struct {
	mutex      sync.Mutex
	subscribed map[string]config_center.ConfigurationListener
	watches    map[string]*serviceWatch
	nextGen    uint64
	closed     bool
}

type serviceWatch struct {
	generation uint64
	providers  map[string]providerEntry
}

type providerEntry struct {
	url   *common.URL
	value string
}

type scopedDataListener struct {
	owner       *dataListener
	servicePath string
	generation  uint64
}

func (s *scopedDataListener) DataChange(eventType remoting.Event) bool {
	return s.owner.dataChangeScoped(s.servicePath, s.generation, eventType)
}

func (s *scopedDataListener) ReconcileSnapshot(events []remoting.Event) {
	s.owner.reconcileSnapshotScoped(s.servicePath, s.generation, events)
}

// NewRegistryDataListener creates a data listener for etcd
func NewRegistryDataListener() *dataListener {
	return &dataListener{
		subscribed: make(map[string]config_center.ConfigurationListener),
		watches:    make(map[string]*serviceWatch),
	}
}

// SubscribeURL is used to set a watch listener for url.
// Caller must hold l.mutex.
func (l *dataListener) SubscribeURL(url *common.URL, listener config_center.ConfigurationListener) {
	if l.closed {
		return
	}
	l.subscribed[url.ServiceKey()] = listener
}

// UnSubscribeURL is used to unset a watch listener for url.
// Caller must hold l.mutex.
func (l *dataListener) UnSubscribeURL(url *common.URL) config_center.ConfigurationListener {
	if l.closed {
		return nil
	}
	listener := l.subscribed[url.ServiceKey()]
	if listener == nil {
		return nil
	}
	if cl, ok := listener.(*configurationListener); ok {
		cl.Close()
	}
	delete(l.subscribed, url.ServiceKey())
	return listener
}

// hasService reports whether any subscribed entry still watches the given service interface.
// Caller must hold l.mutex.
func (l *dataListener) hasService(service string) bool {
	for serviceKey := range l.subscribed {
		intf, _, _ := common.ParseServiceKey(serviceKey)
		if intf == service {
			return true
		}
	}
	return false
}

// hasWatch reports whether an active watch exists for servicePath.
// Caller must hold l.mutex.
func (l *dataListener) hasWatch(servicePath string) bool {
	_, ok := l.watches[servicePath]
	return ok
}

// activateWatch assigns a strictly monotonic generation to servicePath and returns
// a scopedDataListener bound to that generation. Any existing provider snapshot is
// preserved so reconnects can reconcile against prior state.
// Caller must hold l.mutex.
func (l *dataListener) activateWatch(servicePath string) *scopedDataListener {
	l.nextGen++
	gen := l.nextGen
	w := l.watches[servicePath]
	if w == nil {
		w = &serviceWatch{
			generation: gen,
			providers:  make(map[string]providerEntry),
		}
		l.watches[servicePath] = w
	} else {
		w.generation = gen
	}
	return &scopedDataListener{
		owner:       l,
		servicePath: servicePath,
		generation:  gen,
	}
}

// deactivateWatch invalidates and removes the watch state for servicePath.
// Because nextGen is monotonic across the dataListener, a subsequent re-subscribe
// will never reuse a prior generation.
// Caller must hold l.mutex.
func (l *dataListener) deactivateWatch(servicePath string) {
	delete(l.watches, servicePath)
}

// activeServicePaths returns the sorted unique provider paths for all active subscriptions.
// Caller must hold l.mutex.
func (l *dataListener) activeServicePaths() []string {
	seen := make(map[string]struct{}, len(l.subscribed))
	paths := make([]string, 0, len(l.subscribed))
	for serviceKey, listener := range l.subscribed {
		if cl, ok := listener.(*configurationListener); ok && cl.isClosed.Load() {
			continue
		}
		intf, _, _ := common.ParseServiceKey(serviceKey)
		if intf == "" {
			continue
		}
		servicePath := fmt.Sprintf(providerPathTemplate, intf)
		if _, ok := seen[servicePath]; ok {
			continue
		}
		seen[servicePath] = struct{}{}
		paths = append(paths, servicePath)
	}
	sort.Strings(paths)
	return paths
}

// replayProviders replays cached provider entries matching subURL to a newly attached listener.
// Caller must hold l.mutex.
func (l *dataListener) replayProviders(servicePath string, subURL *common.URL, listener config_center.ConfigurationListener) {
	w := l.watches[servicePath]
	if w == nil || len(w.providers) == 0 {
		return
	}
	keys := make([]string, 0, len(w.providers))
	for k := range w.providers {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	serviceKey := subURL.ServiceKey()
	for _, key := range keys {
		entry := w.providers[key]
		if matchesServiceKey(serviceKey, entry.url) {
			listener.Process(&config_center.ConfigChangeEvent{
				Key:        key,
				Value:      entry.url.Clone(),
				ConfigType: remoting.EventTypeAdd,
			})
		}
	}
}

func parseProviderURL(eventPath string) (*common.URL, bool) {
	_, rawURL, ok := strings.Cut(eventPath, "/providers/")
	if !ok {
		logger.Warnf("[Registry][Etcdv3] listen with no url, event.path=%v", eventPath)
		return nil, false
	}
	serviceURL, err := common.NewURL(rawURL)
	if err != nil {
		logger.Warnf("[Registry][Etcdv3] listen NewURL, path=%s err=%v", eventPath, err)
		return nil, false
	}
	return serviceURL, true
}

func matchesServiceKey(serviceKey string, serviceURL *common.URL) bool {
	if serviceURL.ServiceKey() == serviceKey {
		return true
	}
	intf, group, version := common.ParseServiceKey(serviceKey)
	return common.IsAnyCondition(intf, group, version, serviceURL)
}

func (l *dataListener) dispatchEventLocked(eventPath string, serviceURL *common.URL, action remoting.EventType) bool {
	match := false
	for serviceKey, listener := range l.subscribed {
		if matchesServiceKey(serviceKey, serviceURL) {
			listener.Process(
				&config_center.ConfigChangeEvent{
					Key:        eventPath,
					Value:      serviceURL.Clone(),
					ConfigType: action,
				},
			)
			match = true
		}
	}
	return match
}

func countInvokerKeys(providers map[string]providerEntry) map[string]int {
	counts := make(map[string]int, len(providers))
	for _, entry := range providers {
		counts[entry.url.GetCacheInvokerMapKey()]++
	}
	return counts
}

func sortedProviderKeys(providers map[string]providerEntry) []string {
	keys := make([]string, 0, len(providers))
	for k := range providers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func parseSnapshotProviders(events []remoting.Event) map[string]providerEntry {
	current := make(map[string]providerEntry, len(events))
	for _, ev := range events {
		serviceURL, ok := parseProviderURL(ev.Path)
		if !ok {
			continue
		}
		current[ev.Path] = providerEntry{
			url:   serviceURL,
			value: ev.Content,
		}
	}
	return current
}

func (l *dataListener) findReplacementByInvokerKey(providers map[string]providerEntry, invokerKey string) (string, providerEntry, bool) {
	for _, k := range sortedProviderKeys(providers) {
		entry := providers[k]
		if entry.url.GetCacheInvokerMapKey() == invokerKey {
			return k, entry, true
		}
	}
	return "", providerEntry{}, false
}

func (l *dataListener) dispatchSnapshotDeletionsLocked(
	previous, current map[string]providerEntry,
	curInvokerCounts map[string]int,
) {
	for _, key := range sortedProviderKeys(previous) {
		if _, exists := current[key]; exists {
			continue
		}
		prevEntry := previous[key]
		if curInvokerCounts[prevEntry.url.GetCacheInvokerMapKey()] == 0 {
			l.dispatchEventLocked(key, prevEntry.url, remoting.EventTypeDel)
		}
	}
}

func (l *dataListener) dispatchSnapshotUpsertsLocked(
	previous, current map[string]providerEntry,
	prevInvokerCounts map[string]int,
) {
	for _, key := range sortedProviderKeys(current) {
		curEntry := current[key]
		if prevEntry, existed := previous[key]; existed {
			if curEntry.value != prevEntry.value {
				l.dispatchEventLocked(key, curEntry.url, remoting.EventTypeUpdate)
			}
			continue
		}
		action := remoting.EventTypeAdd
		if prevInvokerCounts[curEntry.url.GetCacheInvokerMapKey()] > 0 {
			action = remoting.EventTypeUpdate
		}
		l.dispatchEventLocked(key, curEntry.url, action)
	}
}

func (l *dataListener) reconcileSnapshotScoped(servicePath string, gen uint64, events []remoting.Event) {
	current := parseSnapshotProviders(events)

	l.mutex.Lock()
	defer l.mutex.Unlock()
	if l.closed {
		return
	}
	w := l.watches[servicePath]
	if w == nil || w.generation != gen {
		return
	}

	previous := w.providers
	l.dispatchSnapshotDeletionsLocked(previous, current, countInvokerKeys(current))
	l.dispatchSnapshotUpsertsLocked(previous, current, countInvokerKeys(previous))
	w.providers = current
}

func (l *dataListener) dataChangeScoped(servicePath string, gen uint64, eventType remoting.Event) bool {
	serviceURL, ok := parseProviderURL(eventType.Path)
	if !ok {
		return false
	}
	l.mutex.Lock()
	defer l.mutex.Unlock()
	if l.closed {
		return false
	}
	w := l.watches[servicePath]
	if w == nil || w.generation != gen {
		return false
	}
	if eventType.Action == remoting.EventTypeDel {
		delete(w.providers, eventType.Path)
		if repKey, repEntry, found := l.findReplacementByInvokerKey(w.providers, serviceURL.GetCacheInvokerMapKey()); found {
			return l.dispatchEventLocked(repKey, repEntry.url, remoting.EventTypeUpdate)
		}
		return l.dispatchEventLocked(eventType.Path, serviceURL, remoting.EventTypeDel)
	}
	w.providers[eventType.Path] = providerEntry{
		url:   serviceURL.Clone(),
		value: eventType.Content,
	}
	return l.dispatchEventLocked(eventType.Path, serviceURL, eventType.Action)
}

// DataChange processes the data change event from registry center of etcd
func (l *dataListener) DataChange(eventType remoting.Event) bool {
	serviceURL, ok := parseProviderURL(eventType.Path)
	if !ok {
		return false
	}
	l.mutex.Lock()
	defer l.mutex.Unlock()
	if l.closed {
		return false
	}
	return l.dispatchEventLocked(eventType.Path, serviceURL, eventType.Action)
}

// Close all subscribed listeners
func (l *dataListener) Close() {
	l.mutex.Lock()
	defer l.mutex.Unlock()
	l.closed = true
	l.watches = make(map[string]*serviceWatch)
	for _, listener := range l.subscribed {
		if cl, ok := listener.(*configurationListener); ok {
			cl.Close()
		}
	}
}

type configurationListener struct {
	registry     *etcdV3Registry
	subscribeURL *common.URL
	mu           sync.Mutex
	events       []*config_center.ConfigChangeEvent
	notify       chan struct{}
	isClosed     atomic.Bool
	close        chan struct{}
	closeOnce    sync.Once
}

// NewConfigurationListener for listening the event of etcdv3.
func NewConfigurationListener(reg *etcdV3Registry, subscribeURL *common.URL) *configurationListener {
	// add a new waiter
	reg.WaitGroup().Add(1)
	return &configurationListener{
		registry:     reg,
		subscribeURL: subscribeURL,
		notify:       make(chan struct{}, 1),
		close:        make(chan struct{}),
	}
}

// Process data change event from config center of etcd
func (l *configurationListener) Process(configType *config_center.ConfigChangeEvent) {
	l.mu.Lock()
	if l.isClosed.Load() {
		l.mu.Unlock()
		return
	}
	l.events = append(l.events, configType)
	l.mu.Unlock()

	select {
	case l.notify <- struct{}{}:
	default:
	}
}

func (l *configurationListener) popEvent() (*config_center.ConfigChangeEvent, bool, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.isClosed.Load() {
		return nil, false, true
	}
	if len(l.events) == 0 {
		return nil, false, false
	}
	ev := l.events[0]
	l.events[0] = nil
	l.events = l.events[1:]
	if len(l.events) == 0 {
		l.events = nil
	}
	return ev, true, false
}

// Next returns next service event once received
func (l *configurationListener) Next() (*registry.ServiceEvent, error) {
	for {
		if ev, ok, closed := l.popEvent(); closed {
			logger.Warn("[Registry][Etcdv3] listener has been closed")
			return nil, errors.New("listener has been closed")
		} else if ok {
			logger.Infof("[Registry][Etcdv3] got etcd event %#v", ev)
			return &registry.ServiceEvent{Action: ev.ConfigType, Service: ev.Value.(*common.URL)}, nil
		}

		select {
		case <-l.close:
			logger.Warn("[Registry][Etcdv3] listener has been closed")
			return nil, errors.New("listener has been closed")
		case <-l.registry.Done():
			logger.Warn("[Registry][Etcdv3] listener's etcd client connection is broken, so etcd event listener exit now")
			return nil, errors.New("listener stopped")
		case <-l.notify:
		}
	}
}

// Close closes the listener only once and drops any queued unread events.
func (l *configurationListener) Close() {
	// ensure that the listener will be closed at most once.
	l.closeOnce.Do(func() {
		l.mu.Lock()
		l.isClosed.Store(true)
		l.events = nil
		close(l.close)
		l.mu.Unlock()
		l.registry.WaitGroup().Done()
	})
}
