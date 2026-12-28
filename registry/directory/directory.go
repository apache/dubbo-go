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

package directory

import (
	"fmt"
	"net/url"
	"os"
	"reflect"
	"sync"
	"time"
)

import (
	"github.com/dubbogo/gost/log/logger"
)

import (
	"dubbo.apache.org/dubbo-go/v3/cluster/directory"
	"dubbo.apache.org/dubbo-go/v3/cluster/directory/base"
	"dubbo.apache.org/dubbo-go/v3/cluster/directory/static"
	"dubbo.apache.org/dubbo-go/v3/cluster/router/chain"
	"dubbo.apache.org/dubbo-go/v3/common"
	commonConfig "dubbo.apache.org/dubbo-go/v3/common/config"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/config_center"
	_ "dubbo.apache.org/dubbo-go/v3/config_center/configurator"
	"dubbo.apache.org/dubbo-go/v3/global"
	"dubbo.apache.org/dubbo-go/v3/graceful_shutdown"
	"dubbo.apache.org/dubbo-go/v3/metrics"
	metricsRegistry "dubbo.apache.org/dubbo-go/v3/metrics/registry"
	protocolbase "dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/protocolwrapper"
	"dubbo.apache.org/dubbo-go/v3/registry"
	"dubbo.apache.org/dubbo-go/v3/remoting"
)

func init() {
	extension.SetDefaultRegistryDirectory(NewRegistryDirectory)
	extension.SetDirectory(constant.RegistryProtocol, NewRegistryDirectory)
	extension.SetDirectory(constant.ServiceRegistryProtocol, NewServiceDiscoveryRegistryDirectory)
}

// RegistryDirectory implementation of Directory:
// Invoker list returned from this Directory's list method have been filtered by Routers
type RegistryDirectory struct {
	*base.Directory
	cacheInvokers                  []protocolbase.Invoker
	invokersLock                   sync.RWMutex
	serviceType                    string
	registry                       registry.Registry
	cacheInvokersMap               *sync.Map         // use sync.map
	statusReleases                 map[string]func() // cache key -> RPC status owner release
	consumerURL                    *common.URL
	cacheOriginUrl                 *common.URL
	cachedProviderEvents           []*registry.ServiceEvent
	configurators                  []config_center.Configurator
	configuratorsLock              sync.RWMutex
	consumerConfigurationListener  *consumerConfigurationListener
	referenceConfigurationListener *referenceConfigurationListener
	refreshLock                    sync.Mutex // orders registry notifications, including slow Refer calls
	registerLock                   sync.Mutex // commits cache, status owners and router snapshots together
	subscribedUrlLock              sync.RWMutex
	SubscribedUrl                  *common.URL
	RegisteredUrl                  *common.URL
	closingTombstones              *sync.Map // map[string]closingTombstone
	closingTombstoneTTL            time.Duration
}

type closingTombstone struct {
	InstanceKey string
	ServiceKey  string
	Address     string
	// Timestamp is the export timestamp of the closing instance's URL. A re-add
	// carrying a different timestamp is a genuine restart, not a stale
	// pre-shutdown registry snapshot.
	Timestamp string
	// InstanceTimestamp is the registration timestamp of an application-level
	// instance. Its URL is rebuilt from MetadataInfo cached by revision, so
	// Timestamp stays the same across a restart; this one does not.
	InstanceTimestamp string
	Source            string
	ExpireAt          time.Time
}

// restartedSince reports whether newUrl comes from a later run of the closing
// instance rather than from a stale pre-shutdown registry snapshot.
func (t closingTombstone) restartedSince(newUrl *common.URL) bool {
	changed := func(old, cur string) bool { return old != "" && cur != "" && old != cur }
	return changed(t.InstanceTimestamp, newUrl.GetParam(constant.InstanceTimestampKey, "")) ||
		changed(t.Timestamp, newUrl.GetParam(constant.TimestampKey, ""))
}

var defaultClosingTombstoneTTL = func() time.Duration {
	if duration, err := time.ParseDuration(global.DefaultShutdownConfig().ClosingInvokerExpireTime); err == nil && duration > 0 {
		return duration
	}
	return 30 * time.Second
}()

func ensureRegistriesAttribute(url *common.URL) {
	if registries, ok := registriesFromAttribute(url); ok {
		url.SetAttribute(constant.RegistriesConfigKey, registries)
		return
	}
	if registries, ok := registriesFromAttribute(url.SubURL); ok {
		url.SetAttribute(constant.RegistriesConfigKey, registries)
		return
	}
	url.SetAttribute(constant.RegistriesConfigKey, map[string]*global.RegistryConfig{
		constant.DefaultKey: global.DefaultRegistryConfig(),
	})
}

func registriesFromAttribute(url *common.URL) (map[string]*global.RegistryConfig, bool) {
	if url == nil {
		return nil, false
	}

	registriesRaw, ok := url.GetAttribute(constant.RegistriesConfigKey)
	if !ok {
		return nil, false
	}

	switch registries := registriesRaw.(type) {
	case map[string]*global.RegistryConfig:
		if registries != nil {
			return registries, true
		}
	case map[string]global.RegistryConfig:
		if registries != nil {
			converted := make(map[string]*global.RegistryConfig, len(registries))
			for key, registryConfig := range registries {
				registryConfigCopy := registryConfig
				converted[key] = &registryConfigCopy
			}
			return converted, true
		}
	}
	return nil, false
}

// NewRegistryDirectory will create a new RegistryDirectory
func NewRegistryDirectory(url *common.URL, registry registry.Registry) (directory.Directory, error) {
	if url.SubURL == nil {
		return nil, fmt.Errorf("url is invalid, suburl can not be nil")
	}
	logger.Debugf("[Registry][Directory] new RegistryDirectory for service=%s", url.Key())

	commonConfig.EnsureApplicationAttribute(url, url.SubURL)
	ensureRegistriesAttribute(url)

	dir := &RegistryDirectory{
		Directory:           base.NewDirectory(url),
		cacheInvokers:       []protocolbase.Invoker{},
		cacheInvokersMap:    &sync.Map{},
		statusReleases:      make(map[string]func()),
		serviceType:         url.SubURL.Service(),
		registry:            registry,
		closingTombstones:   &sync.Map{},
		closingTombstoneTTL: defaultClosingTombstoneTTL,
	}

	dir.consumerURL = dir.getConsumerUrl(url.SubURL)

	if routerChain, err := chain.NewRouterChain(url); err == nil {
		dir.SetRouterChain(routerChain)
	} else {
		logger.Warnf("[Registry][Directory] fail to create router chain, url=%s err=%v", url.SubURL, err)
	}

	dir.consumerConfigurationListener = newConsumerConfigurationListener(dir, url)
	dir.consumerConfigurationListener.addNotifyListener(dir)
	dir.referenceConfigurationListener = newReferenceConfigurationListener(dir, url)
	graceful_shutdown.DefaultClosingDirectoryRegistry().Register(dir.closingServiceKey(), dir)

	if err := dir.registry.LoadSubscribeInstances(url.SubURL, dir); err != nil {
		return nil, err
	}
	metrics.Publish(metricsRegistry.NewDirectoryEvent(metricsRegistry.NumAllInc))
	return dir, nil
}

// subscribe from registry
func (dir *RegistryDirectory) Subscribe(url *common.URL) error {
	logger.Infof("[Registry][Directory] start subscribing for service=%s with a new go routine", url.Key())
	dir.setSubscribedURL(url)

	// Get the timeout time from the registration center configuration (default time 5s)
	registerUrl := dir.registry.GetURL()

	var timeoutStr string

	if registerUrl != nil {
		if val := registerUrl.GetParam(constant.RegistryTimeoutKey, ""); val != "" {
			timeoutStr = val
		}
	}

	timeout, err := time.ParseDuration(timeoutStr)
	if err != nil {
		logger.Warnf("[Registry][Directory] invalid timeout value=%s, using default=%s", timeoutStr, constant.DefaultRegTimeout)
		timeout, _ = time.ParseDuration(constant.DefaultRegTimeout)
	}

	serviceKey := url.Key()
	go func() {
		if err := dir.registry.Subscribe(url, dir); err != nil {
			logger.Errorf("[Registry][Directory] registry.Subscribe(url=%v dir=%v) = err=%v", url, dir, err)
		}
	}()

	// Registration is bounded by registry timeout (default 5s), but subscription
	// stays decoupled from registration so discovery can continue even on register error.
	if err := dir.registerConsumerWithTimeout(url, timeout, serviceKey); err != nil {
		return err
	}

	logger.Infof("[Registry][Directory] register completed successfully for service=%s", serviceKey)
	return nil
}

func (dir *RegistryDirectory) registerConsumerWithTimeout(url *common.URL, timeout time.Duration, serviceKey string) error {
	registerErrCh := make(chan error, 1)
	urlToReg := getConsumerUrlToRegistry(url.Clone())
	go func() {
		registerErrCh <- dir.registry.Register(urlToReg)
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case err := <-registerErrCh:
		if err != nil {
			registryURL := dir.registry.GetURL()
			registryURLString := ""
			if registryURL != nil {
				registryURLString = registryURL.String()
			}
			logger.Errorf("[Registry][Directory] consumer service %v register registry %v error, err=%v",
				url.String(), registryURLString, err)
			return err
		}
		return nil
	case <-timer.C:
		logger.Errorf("[Registry][Directory] register timed out for service=%s", serviceKey)
		go func() {
			err := <-registerErrCh
			if err != nil {
				return
			}
			if unRegErr := dir.registry.UnRegister(urlToReg.Clone()); unRegErr != nil {
				logger.Warnf("[Registry][Directory] register timed out for service=%s, but late unregister failed, err=%v", serviceKey, unRegErr)
			}
		}()
		return fmt.Errorf("register timed out for service: %s", serviceKey)
	}
}

// Notify monitor changes from registry,and update the cacheServices
func (dir *RegistryDirectory) Notify(event *registry.ServiceEvent) {
	if event == nil {
		return
	}
	start := time.Now()
	dir.refreshInvokers(event)
	metrics.Publish(metricsRegistry.NewNotifyEvent(start))
}

// NotifyAll notify the events that are complete Service Event List.
// After notify the address, the callback func will be invoked.
func (dir *RegistryDirectory) NotifyAll(events []*registry.ServiceEvent, callback func()) {
	dir.refreshAllInvokers(events, callback)
}

// refreshInvokers refreshes service's events.
func (dir *RegistryDirectory) refreshInvokers(event *registry.ServiceEvent) {
	if event != nil {
		logger.Debugf("[Registry][Directory] refresh invokers with %+v", event)
	} else {
		logger.Debug("[Registry][Directory] refresh invokers with nil")
	}

	var retired []protocolbase.Invoker
	func() {
		dir.refreshLock.Lock()
		defer dir.refreshLock.Unlock()
		if dir.IsDestroyed() {
			return
		}
		var candidate protocolbase.Invoker
		if event != nil && (event.Action == remoting.EventTypeAdd || event.Action == remoting.EventTypeUpdate) {
			candidate = dir.prepareInvoker(event)
		}

		dir.registerLock.Lock()
		defer dir.registerLock.Unlock()
		if dir.IsDestroyed() {
			if candidate != nil {
				retired = append(retired, candidate)
			}
			return
		}
		if candidate != nil {
			if old := dir.storeCachedInvoker(event.Key(), candidate); old != nil {
				retired = append(retired, old)
			}
		} else if event != nil && event.Action == remoting.EventTypeDel {
			retired = dir.uncacheInvoker(event)
		}
		dir.setNewInvokers()
	}()
	for _, invoker := range retired {
		if invoker != nil {
			invoker.Destroy()
		}
	}
}

// refreshAllInvokers the argument is the complete list of the service events,  we can safely assume any cached invoker
// not in the incoming list can be removed.  The Action of serviceEvent should be EventTypeUpdate or EventTypeAdd.
func (dir *RegistryDirectory) refreshAllInvokers(events []*registry.ServiceEvent, callback func()) {
	defer callback()
	dir.refreshLock.Lock()
	defer dir.refreshLock.Unlock()
	if dir.IsDestroyed() {
		return
	}
	var (
		incomingProviders []*registry.ServiceEvent
		providerEvents    []*registry.ServiceEvent
		configuratorURLs  []*common.URL
	)
	for _, event := range events {
		if event.Action != remoting.EventTypeUpdate && event.Action != remoting.EventTypeAdd {
			panic("Your implements of register center is wrong, " +
				"please check the Action of ServiceEvent should be EventTypeUpdate")
		}
		if isConfiguratorURL(event.Service) {
			configuratorURLs = append(configuratorURLs, event.Service)
			continue
		}
		incomingProviders = append(incomingProviders, event)
	}
	if configuratorURLs != nil {
		dir.replaceConfigurators(configuratorURLs)
	}
	if len(incomingProviders) > 0 {
		providerEvents = incomingProviders
		dir.cacheProviderEvents(providerEvents)
	} else if len(events) > 0 {
		providerEvents = dir.cachedProviderEventsSnapshot()
	} else {
		dir.cacheProviderEvents(nil)
	}
	if len(providerEvents) == 0 && len(events) > 0 {
		return
	}

	dir.overrideUrl(dir.GetDirectoryUrl())
	referenceUrl := dir.GetDirectoryUrl().SubURL

	// Prepare the entire batch before changing the cache. Destroy and closing
	// notifications can still retire the published snapshot while Refer blocks.
	providers := make(map[string]*registry.ServiceEvent, len(providerEvents))
	for _, event := range providerEvents {
		newURL := dir.convertUrl(event)
		if newURL == nil {
			continue
		}
		newURL = newURL.MergeURL(referenceUrl)
		dir.overrideUrl(newURL)
		event.Update(newURL)
		providers[event.Key()] = event
	}
	candidates := make(map[string]protocolbase.Invoker)
	for key, event := range providers {
		if dir.IsDestroyed() {
			break
		}
		if candidate := dir.referInvoker(event); candidate != nil {
			candidates[key] = candidate
		}
	}
	for _, invoker := range dir.commitInvokers(providers, candidates) {
		go invoker.Destroy()
	}
}

func (dir *RegistryDirectory) commitInvokers(providers map[string]*registry.ServiceEvent, candidates map[string]protocolbase.Invoker) []protocolbase.Invoker {
	dir.registerLock.Lock()
	defer dir.registerLock.Unlock()

	var retired []protocolbase.Invoker
	if dir.IsDestroyed() {
		for _, candidate := range candidates {
			retired = append(retired, candidate)
		}
		return retired
	}
	// Install replacements first so a new cache key can retain the same statistics.
	for key, candidate := range candidates {
		if old := dir.storeCachedInvoker(key, candidate); old != nil {
			retired = append(retired, old)
		}
	}
	dir.cacheInvokersMap.Range(func(k, _ any) bool {
		key, ok := k.(string)
		if !ok {
			dir.cacheInvokersMap.Delete(k)
			return true
		}
		if _, keep := providers[key]; !keep {
			if old := dir.uncacheInvokerWithKey(key); old != nil {
				retired = append(retired, old)
			}
		}
		return true
	})
	dir.setNewInvokers()
	return retired
}

// invokerCacheKey generates the key in the cache for a given ServiceEvent.
func (dir *RegistryDirectory) invokerCacheKey(event *registry.ServiceEvent) string {
	// If the url is merged, then return Event.Key() directly.
	if event.Updated() {
		return event.Key()
	}
	referenceUrl := dir.GetDirectoryUrl().SubURL
	newUrl := event.Service.MergeURL(referenceUrl)
	event.Update(newUrl)
	return event.Key()
}

// setNewInvokers groups the invokers from the cache first, then set the result to both directory and router chain.
func (dir *RegistryDirectory) setNewInvokers() {
	newInvokers := dir.toGroupInvokers()
	dir.invokersLock.Lock()
	defer dir.invokersLock.Unlock()
	dir.cacheInvokers = newInvokers
	dir.RouterChain().SetInvokers(newInvokers)
}

// convertUrl processes override:// and router://
func (dir *RegistryDirectory) convertUrl(res *registry.ServiceEvent) *common.URL {
	ret := res.Service
	if ret.Protocol == constant.OverrideProtocol || // 1.for override url in 2.6.x
		ret.GetParam(constant.CategoryKey, constant.DefaultCategory) == constant.ConfiguratorsCategory {
		dir.appendConfigurator(extension.GetDefaultConfigurator(ret))
		ret = nil
	} else if ret.Protocol == constant.RouterProtocol || // 2.for router
		ret.GetParam(constant.CategoryKey, constant.DefaultCategory) == constant.RouterCategory {
		ret = nil
	}
	return ret
}

func isConfiguratorURL(url *common.URL) bool {
	return url != nil && (url.Protocol == constant.OverrideProtocol ||
		url.GetParam(constant.CategoryKey, constant.DefaultCategory) == constant.ConfiguratorsCategory)
}

func (dir *RegistryDirectory) replaceConfigurators(urls []*common.URL) {
	dir.configuratorsLock.Lock()
	defer dir.configuratorsLock.Unlock()
	dir.configurators = registry.ToConfigurators(urls, extension.GetDefaultConfiguratorFunc())
}

func (dir *RegistryDirectory) cacheProviderEvents(events []*registry.ServiceEvent) {
	dir.registerLock.Lock()
	defer dir.registerLock.Unlock()
	if !dir.IsDestroyed() {
		dir.cachedProviderEvents = cloneServiceEvents(events)
	}
}

func (dir *RegistryDirectory) cachedProviderEventsSnapshot() []*registry.ServiceEvent {
	dir.registerLock.Lock()
	defer dir.registerLock.Unlock()
	return cloneServiceEvents(dir.cachedProviderEvents)
}

func cloneServiceEvents(events []*registry.ServiceEvent) []*registry.ServiceEvent {
	if len(events) == 0 {
		return nil
	}

	cloned := make([]*registry.ServiceEvent, 0, len(events))
	for _, event := range events {
		if event == nil {
			continue
		}
		clonedEvent := &registry.ServiceEvent{
			Action:  event.Action,
			KeyFunc: event.KeyFunc,
		}
		if event.Service != nil {
			clonedEvent.Service = event.Service.Clone()
		}
		cloned = append(cloned, clonedEvent)
	}
	return cloned
}

func (dir *RegistryDirectory) toGroupInvokers() []protocolbase.Invoker {
	groupInvokersMap := dir.groupInvokersFromCache()
	if len(groupInvokersMap) == 1 {
		for _, invokers := range groupInvokersMap {
			return invokers
		}
	}
	return dir.joinGroupInvokers(groupInvokersMap)
}

func (dir *RegistryDirectory) groupInvokersFromCache() map[string][]protocolbase.Invoker {
	groupInvokersMap := make(map[string][]protocolbase.Invoker)

	dir.cacheInvokersMap.Range(func(key, value any) bool {
		invoker, ok := cachedInvoker(key, value)
		if !ok {
			dir.cacheInvokersMap.Delete(key)
			return true
		}
		url := invoker.GetURL()
		if url == nil {
			return true
		}
		group := url.GetParam(constant.GroupKey, "")
		groupInvokersMap[group] = append(groupInvokersMap[group], invoker)
		return true
	})
	return groupInvokersMap
}

func (dir *RegistryDirectory) joinGroupInvokers(groupInvokersMap map[string][]protocolbase.Invoker) []protocolbase.Invoker {
	groupInvokersList := make([]protocolbase.Invoker, 0, len(groupInvokersMap))
	for _, invokers := range groupInvokersMap {
		staticDir := static.NewDirectory(invokers)
		clusterKey := dir.GetURL().SubURL.GetParam(constant.ClusterKey, constant.DefaultCluster)
		cluster, err := extension.GetCluster(clusterKey)
		if err != nil {
			logger.Errorf("[Registry][Directory] directory get cluster %s error, err=%w, will skip this group",
				clusterKey, err)
			continue
		}
		if cluster == nil {
			logger.Errorf("[Registry][Directory] directory cluster is nil for key %s, will skip this group", clusterKey)
			continue
		}
		if err = staticDir.BuildRouterChain(invokers, dir.GetURL()); err != nil {
			logger.Errorf("[Registry][Directory] buildRouterChain error, err=%v", err)
			continue
		}
		groupInvokersList = append(groupInvokersList, cluster.Join(staticDir))
	}
	return groupInvokersList
}

func (dir *RegistryDirectory) uncacheInvokerWithClusterID(clusterID string) []protocolbase.Invoker {
	logger.Debugf("[Registry][Directory] all service will be deleted in cache invokers with clusterID=%s", clusterID)
	invokerKeys := make([]string, 0)
	dir.cacheInvokersMap.Range(func(key, cacheInvoker any) bool {
		invoker, ok := cachedInvoker(key, cacheInvoker)
		if !ok {
			dir.cacheInvokersMap.Delete(key)
			return true
		}
		keyString, ok := key.(string)
		if !ok {
			logger.Errorf("[Registry][Directory] cached invoker has unexpected key type %T", key)
			dir.cacheInvokersMap.Delete(key)
			return true
		}
		if url := invoker.GetURL(); url != nil && url.GetParam(constant.MeshClusterIDKey, "") == clusterID {
			invokerKeys = append(invokerKeys, keyString)
		}
		return true
	})
	uncachedInvokers := make([]protocolbase.Invoker, 0)
	for _, v := range invokerKeys {
		uncachedInvokers = append(uncachedInvokers, dir.uncacheInvokerWithKey(v))
	}
	return uncachedInvokers
}

// uncacheInvoker will return abandoned Invoker, if no Invoker to be abandoned, return nil
func (dir *RegistryDirectory) uncacheInvoker(event *registry.ServiceEvent) []protocolbase.Invoker {
	defer metrics.Publish(metricsRegistry.NewDirectoryEvent(metricsRegistry.NumDisableTotal))
	dir.clearClosingTombstone(event.Key())
	if clusterID := event.Service.GetParam(constant.MeshClusterIDKey, ""); event.Service.Location == constant.MeshAnyAddrMatcher && clusterID != "" {
		return dir.uncacheInvokerWithClusterID(clusterID)
	}
	return []protocolbase.Invoker{dir.uncacheInvokerWithKey(event.Key())}
}

func (dir *RegistryDirectory) uncacheInvokerWithKey(key string) protocolbase.Invoker {
	logger.Debugf("[Registry][Directory] service will be deleted in cache invokers, key=%s", key)
	protocolbase.RemoveUrlKeyUnhealthyStatus(key)
	release := dir.statusReleases[key]
	delete(dir.statusReleases, key)
	cacheInvoker, ok := dir.cacheInvokersMap.LoadAndDelete(key)
	if release != nil {
		release()
	}
	if !ok {
		return nil
	}
	invoker, _ := cachedInvoker(key, cacheInvoker)
	return invoker
}

// RemoveClosingInstance removes a single service instance from the directory by instanceKey.
// It is intended to be called by graceful shutdown logic before registry updates converge.
func (dir *RegistryDirectory) RemoveClosingInstance(instanceKey string) bool {
	if instanceKey == "" {
		return false
	}

	var removed protocolbase.Invoker
	func() {
		dir.registerLock.Lock()
		defer dir.registerLock.Unlock()
		if dir.IsDestroyed() {
			return
		}

		if cacheInvoker, ok := dir.cacheInvokersMap.Load(instanceKey); ok {
			removed, _ = cachedInvoker(instanceKey, cacheInvoker)
		}
		// Several calls can report the same closing instance. The later ones find
		// no invoker, and must not replace the tombstone with one that has no
		// timestamps: a restarted instance couldn't be told from the old one.
		if _, marked := dir.activeClosingTombstone(instanceKey); removed != nil || !marked {
			dir.markClosingTombstone(instanceKey, removed, "closing-event")
		}
		removed = dir.uncacheInvokerWithKey(instanceKey)
		if removed != nil {
			dir.setNewInvokers()
		}
	}()

	if removed != nil {
		// Destroy can wait for the calls in flight, and the caller may be a call
		// that has just finished.
		go removed.Destroy()
		return true
	}
	return false
}

func (dir *RegistryDirectory) markClosingTombstone(instanceKey string, invoker protocolbase.Invoker, source string) {
	if instanceKey == "" {
		return
	}

	tombstone := closingTombstone{
		InstanceKey: instanceKey,
		Source:      source,
		ExpireAt:    time.Now().Add(dir.closingTombstoneTTL),
	}
	if invoker != nil && invoker.GetURL() != nil {
		tombstone.ServiceKey = invoker.GetURL().ServiceKey()
		tombstone.Address = invoker.GetURL().Location
		tombstone.Timestamp = invoker.GetURL().GetParam(constant.TimestampKey, "")
		tombstone.InstanceTimestamp = invoker.GetURL().GetParam(constant.InstanceTimestampKey, "")
	}
	dir.closingTombstones.Store(instanceKey, tombstone)
}

func (dir *RegistryDirectory) activeClosingTombstone(instanceKey string) (closingTombstone, bool) {
	if instanceKey == "" {
		return closingTombstone{}, false
	}
	tombstoneValue, ok := dir.closingTombstones.Load(instanceKey)
	if !ok {
		return closingTombstone{}, false
	}
	tombstone := tombstoneValue.(closingTombstone)
	if time.Now().After(tombstone.ExpireAt) {
		dir.closingTombstones.Delete(instanceKey)
		return closingTombstone{}, false
	}
	return tombstone, true
}

func (dir *RegistryDirectory) clearClosingTombstone(instanceKey string) {
	if instanceKey == "" {
		return
	}
	dir.closingTombstones.Delete(instanceKey)
}

func (dir *RegistryDirectory) cleanupExpiredClosingTombstones() {
	now := time.Now()
	dir.closingTombstones.Range(func(key, value any) bool {
		tombstone := value.(closingTombstone)
		if now.After(tombstone.ExpireAt) {
			dir.closingTombstones.Delete(key)
		}
		return true
	})
}

func (dir *RegistryDirectory) prepareInvoker(event *registry.ServiceEvent) protocolbase.Invoker {
	url := dir.convertUrl(event)
	if url == nil {
		url = dir.cacheOriginUrl
	} else {
		dir.cacheOriginUrl = url
	}
	if url == nil {
		return nil
	}
	dir.overrideUrl(dir.GetDirectoryUrl())
	referenceURL := dir.GetDirectoryUrl().SubURL
	if referenceURL.Protocol != "" && url.Protocol != referenceURL.Protocol {
		return nil
	}
	merged := url.MergeURL(referenceURL)
	dir.overrideUrl(merged)
	event.Update(merged)
	return dir.referInvoker(event)
}

func (dir *RegistryDirectory) skipClosingInstance(key string, url *common.URL) bool {
	dir.registerLock.Lock()
	defer dir.registerLock.Unlock()
	dir.cleanupExpiredClosingTombstones()
	tombstone, ok := dir.activeClosingTombstone(key)
	return dir.IsDestroyed() || (ok && !tombstone.restartedSince(url))
}

func (dir *RegistryDirectory) referInvoker(event *registry.ServiceEvent) protocolbase.Invoker {
	key := dir.invokerCacheKey(event)
	url := event.Service
	if dir.skipClosingInstance(key, url) {
		return nil
	}
	if cached, ok := dir.cacheInvokersMap.Load(key); ok {
		if existing, valid := cachedInvoker(key, cached); valid {
			metrics.Publish(metricsRegistry.NewDirectoryEvent(metricsRegistry.NumValidTotal))
			if oldURL := existing.GetURL(); oldURL != nil && common.GetCompareURLEqualFunc()(url, oldURL) {
				return nil
			}
		}
	}
	invoker := extension.GetProtocol(protocolwrapper.FILTER).Refer(url)
	if isNilInvoker(invoker) {
		logger.Warnf("[Registry][Directory] Refer returned a nil invoker for url=%s", url)
		return nil
	}
	return invoker
}

// storeCachedInvoker runs under registerLock and returns the displaced or
// rejected invoker for destruction after unlocking.
func (dir *RegistryDirectory) storeCachedInvoker(key string, invoker protocolbase.Invoker) protocolbase.Invoker {
	url := invoker.GetURL()
	if dir.IsDestroyed() || url == nil {
		return invoker
	}
	// A closing notification may have arrived while Refer was in progress.
	if dir.closingTombstones != nil {
		if tombstone, ok := dir.activeClosingTombstone(key); ok {
			if !tombstone.restartedSince(url) {
				return invoker
			}
			dir.clearClosingTombstone(key)
		}
	}
	release := dir.statusReleases[key]
	dir.statusReleases[key] = protocolbase.RetainURLStatus(url)
	previous, loaded := dir.cacheInvokersMap.Swap(key, invoker)
	if release != nil {
		release()
	}
	if !loaded {
		return nil
	}
	old, _ := cachedInvoker(key, previous)
	return old
}

func cachedInvoker(key, value any) (protocolbase.Invoker, bool) {
	invoker, ok := value.(protocolbase.Invoker)
	if !ok || isNilInvoker(invoker) {
		logger.Errorf("[Registry][Directory] cached invoker has unexpected type %T for key %v", value, key)
		return nil, false
	}
	return invoker, true
}

func isNilInvoker(invoker protocolbase.Invoker) bool {
	if invoker == nil {
		return true
	}
	value := reflect.ValueOf(invoker)
	switch value.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice, reflect.UnsafePointer:
		return value.IsNil()
	default:
		return false
	}
}

// List selected protocol invokers from the directory
func (dir *RegistryDirectory) List(invocation protocolbase.Invocation) []protocolbase.Invoker {
	if dir.IsDestroyed() {
		return nil
	}
	routerChain := dir.RouterChain()

	if routerChain == nil {
		return dir.snapshotCacheInvokers()
	}
	return routerChain.Route(dir.consumerURL, invocation)
}

// IsAvailable  whether the directory is available
func (dir *RegistryDirectory) IsAvailable() bool {
	if dir.IsDestroyed() {
		return false
	}

	for _, ivk := range dir.snapshotCacheInvokers() {
		if ivk.IsAvailable() {
			return true
		}
	}
	metrics.Publish(metricsRegistry.NewDirectoryEvent(metricsRegistry.NumToReconnectTotal))
	return false
}

// Destroy method
func (dir *RegistryDirectory) Destroy() {
	// TODO:unregister & unsubscribe
	dir.DoDestroy(func() {
		graceful_shutdown.DefaultClosingDirectoryRegistry().Unregister(dir.closingServiceKey(), dir)
		registeredURL, subscribedURL := dir.snapshotRegistryURLs()

		if registeredURL != nil {
			err := dir.registry.UnRegister(registeredURL)
			if err != nil {
				logger.Warnf("[Registry][Directory] unregister consumer url failed, url=%s err=%v", registeredURL.String(), err)
			}
		}

		if subscribedURL != nil {
			err := dir.registry.UnSubscribe(subscribedURL, dir)
			if err != nil {
				logger.Warnf("[Registry][Directory] unsubscribe consumer url failed, url=%s err=%v", subscribedURL.String(), err)
			}
		}

		dir.registerLock.Lock()
		invokers := dir.swapCacheInvokers()
		dir.RouterChain().SetInvokers(nil)
		dir.cacheInvokersMap.Clear()
		releases := dir.statusReleases
		dir.statusReleases = nil
		dir.cachedProviderEvents = nil
		dir.registerLock.Unlock()
		for _, release := range releases {
			release()
		}
		for _, ivk := range invokers {
			ivk.Destroy()
		}
	})
	metrics.Publish(metricsRegistry.NewDirectoryEvent(metricsRegistry.NumAllDec))
}

func (dir *RegistryDirectory) closingServiceKey() string {
	if dir.GetURL() == nil {
		return ""
	}
	serviceKey := dir.GetURL().ServiceKey()
	if serviceKey == "" && dir.GetURL().SubURL != nil {
		serviceKey = dir.GetURL().SubURL.ServiceKey()
	}
	return serviceKey
}

func (dir *RegistryDirectory) overrideUrl(targetUrl *common.URL) {
	// Use a read-only snapshot to avoid sharing mutable configurator slice during overrides.
	doOverrideUrl(dir.snapshotConfigurators(), targetUrl)
	doOverrideUrl(dir.consumerConfigurationListener.Configurators(), targetUrl)
	doOverrideUrl(dir.referenceConfigurationListener.Configurators(), targetUrl)
}

func (dir *RegistryDirectory) snapshotCacheInvokers() []protocolbase.Invoker {
	dir.invokersLock.RLock()
	defer dir.invokersLock.RUnlock()
	invokers := make([]protocolbase.Invoker, len(dir.cacheInvokers))
	copy(invokers, dir.cacheInvokers)
	return invokers
}

func (dir *RegistryDirectory) swapCacheInvokers() []protocolbase.Invoker {
	dir.invokersLock.Lock()
	defer dir.invokersLock.Unlock()
	invokers := make([]protocolbase.Invoker, len(dir.cacheInvokers))
	copy(invokers, dir.cacheInvokers)
	dir.cacheInvokers = []protocolbase.Invoker{}
	return invokers
}

func (dir *RegistryDirectory) appendConfigurator(configurator config_center.Configurator) {
	dir.configuratorsLock.Lock()
	defer dir.configuratorsLock.Unlock()
	dir.configurators = append(dir.configurators, configurator)
}

func (dir *RegistryDirectory) snapshotConfigurators() []config_center.Configurator {
	dir.configuratorsLock.RLock()
	defer dir.configuratorsLock.RUnlock()
	configurators := make([]config_center.Configurator, len(dir.configurators))
	copy(configurators, dir.configurators)
	return configurators
}

func (dir *RegistryDirectory) setSubscribedURL(url *common.URL) {
	dir.subscribedUrlLock.Lock()
	defer dir.subscribedUrlLock.Unlock()
	dir.SubscribedUrl = url
}

func (dir *RegistryDirectory) snapshotRegistryURLs() (registeredURL *common.URL, subscribedURL *common.URL) {
	dir.subscribedUrlLock.RLock()
	defer dir.subscribedUrlLock.RUnlock()
	return dir.RegisteredUrl, dir.SubscribedUrl
}

func (dir *RegistryDirectory) getConsumerUrl(c *common.URL) *common.URL {
	processID := fmt.Sprintf("%d", os.Getpid())
	localIP := common.GetLocalIp()

	params := url.Values{}
	c.RangeParams(func(key, value string) bool {
		params.Add(key, value)
		return true
	})

	params.Add("pid", processID)
	params.Add("ip", localIP)
	params.Add("protocol", c.Protocol)

	return common.NewURLWithOptions(common.WithProtocol("consumer"), common.WithIp(localIP), common.WithPath(c.Path),
		common.WithParams(params))
}

func doOverrideUrl(configurators []config_center.Configurator, targetUrl *common.URL) {
	for _, v := range configurators {
		v.Configure(targetUrl)
	}
}

type referenceConfigurationListener struct {
	registry.BaseConfigurationListener
	directory *RegistryDirectory
	url       *common.URL
}

func newReferenceConfigurationListener(dir *RegistryDirectory, url *common.URL) *referenceConfigurationListener {
	listener := &referenceConfigurationListener{directory: dir, url: url}
	listener.InitWith(
		url.ColonSeparatedKey()+constant.ConfiguratorSuffix,
		listener,
		extension.GetDefaultConfiguratorFunc(),
	)
	return listener
}

// Process handle events and update Invokers
func (l *referenceConfigurationListener) Process(event *config_center.ConfigChangeEvent) {
	l.BaseConfigurationListener.Process(event)
	// FIXME: this doesn't trigger dir.overrideUrl()
	l.directory.refreshInvokers(nil)
}

type consumerConfigurationListener struct {
	registry.BaseConfigurationListener
	listeners []registry.NotifyListener
	directory *RegistryDirectory
}

func newConsumerConfigurationListener(dir *RegistryDirectory, url *common.URL) *consumerConfigurationListener {
	listener := &consumerConfigurationListener{directory: dir}
	application := commonConfig.EnsureApplicationAttribute(url, url.SubURL)
	listener.InitWith(
		application.Name+constant.ConfiguratorSuffix,
		listener,
		extension.GetDefaultConfiguratorFunc(),
	)

	return listener
}

func (l *consumerConfigurationListener) addNotifyListener(listener registry.NotifyListener) {
	l.listeners = append(l.listeners, listener)
}

// Process handles events from Configuration Center and update Invokers
func (l *consumerConfigurationListener) Process(event *config_center.ConfigChangeEvent) {
	l.BaseConfigurationListener.Process(event)
	// FIXME: this doesn't trigger dir.overrideUrl()
	l.directory.refreshInvokers(nil)
}

// ServiceDiscoveryRegistryDirectory implementation of Directory:
// Invoker list returned from this Directory's list method have been filtered by Routers
type ServiceDiscoveryRegistryDirectory struct {
	*base.Directory
	*RegistryDirectory
}

// NewServiceDiscoveryRegistryDirectory will create a new ServiceDiscoveryRegistryDirectory
func NewServiceDiscoveryRegistryDirectory(url *common.URL, registry registry.Registry) (directory.Directory, error) {
	dic, err := NewRegistryDirectory(url, registry)
	registryDirectory, _ := dic.(*RegistryDirectory)
	return &ServiceDiscoveryRegistryDirectory{
		Directory:         registryDirectory.Directory,
		RegistryDirectory: registryDirectory,
	}, err
}

// Subscribe do subscribe from registry
func (dir *ServiceDiscoveryRegistryDirectory) Subscribe(url *common.URL) error {
	if err := dir.registry.Subscribe(url, dir); err != nil {
		logger.Errorf("[Registry][Directory] registry.Subscribe(url=%v dir=%v) = err=%v", url, dir, err)
		return err
	}

	urlToReg := getConsumerUrlToRegistry(url)
	err := dir.registry.Register(urlToReg)
	if err != nil {
		logger.Errorf("[Registry][Directory] consumer service %v register registry %v error, err=%v",
			url.String(), dir.registry.GetURL().String(), err)
		return err
	}
	return nil
}

// List selected protocol invokers from the directory
func (dir *ServiceDiscoveryRegistryDirectory) List(invocation protocolbase.Invocation) []protocolbase.Invoker {
	return dir.RegistryDirectory.List(invocation)
}

func getConsumerUrlToRegistry(url *common.URL) *common.URL {
	// if developer define registry port and ip, use it first.
	if ipToRegistry := os.Getenv(constant.DubboIpToRegistryKey); len(ipToRegistry) > 0 {
		url.Ip = ipToRegistry
	} else {
		url.Ip = common.GetLocalIp()
	}
	if portToRegistry := os.Getenv(constant.DubboPortToRegistryKey); len(portToRegistry) > 0 {
		url.Port = portToRegistry
	}
	return url
}
