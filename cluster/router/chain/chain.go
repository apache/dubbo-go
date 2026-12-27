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

package chain

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"sync"
)

import (
	"github.com/dubbogo/gost/log/logger"
)

import (
	"dubbo.apache.org/dubbo-go/v3/cluster/router"
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/global"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
)

// RouterChain first selects invokers for the requested service, then applies
// priority routers in ascending priority order. Each router receives the
// invokers returned by the previous router.
type RouterChain struct {
	// Full list of addresses from registry, classified by method name.
	invokers []base.Invoker
	// Containing all routers, reconstruct every time 'route://' urls change.
	routers []router.PriorityRouter
	// Fixed router instances: ConfigConditionRouter, TagRouter, e.g., the rule for each instance may change but the
	// instance will never delete or recreate.
	builtinRouters []router.PriorityRouter

	cache *routerCache
	// generation is bumped under mutex on every SetInvokers and identifies the current
	// invoker snapshot. It is handed to Route callers (via invocation attribute) and stored
	// in the cache so a router can prove the cached pool belongs to the snapshot it is routing
	// for. 0 means SetInvokers has never run, so no cache exists yet.
	generation uint64
	mutex      sync.RWMutex
}

// Route Loop routers in RouterChain and call Route method to determine the target invokers list.
func (c *RouterChain) Route(url *common.URL, invocation base.Invocation) []base.Invoker {
	invokers, generation := c.snapshotInvokers()
	// Publish the snapshot generation so Poolable routers can verify their cache was built
	// from this same snapshot before taking the bitmap fast path. generation == 0 means no
	// SetInvokers has run yet, hence no cache exists, so there is nothing to publish.
	if generation > 0 {
		invocation.SetAttribute(constant.RouterChainCacheGeneration, generation)
	}
	finalInvokers := make([]base.Invoker, 0, len(invokers))
	// multiple invoker may include different methods, find correct invoker otherwise
	// will return the invoker without methods
	for _, invoker := range invokers {
		if invoker.GetURL().ServiceKey() == url.ServiceKey() {
			finalInvokers = append(finalInvokers, invoker)
		}
	}

	if len(finalInvokers) == 0 {
		finalInvokers = invokers
	} else if len(finalInvokers) != len(invokers) {
		invocation.SetAttribute(constant.RouterCacheDisable, true)
	}

	for _, r := range c.copyRouters() {
		finalInvokers = r.Route(finalInvokers, url, invocation)
		invocation.SetAttribute(constant.RouterCacheDisable, true)
	}
	return finalInvokers
}

// AddRouters Add routers to router chain
// New a array add builtinRouters which is not sorted in RouterChain and routers
// Sort the array
// Replace router array in RouterChain
func (c *RouterChain) AddRouters(routers []router.PriorityRouter) {
	newRouters := make([]router.PriorityRouter, 0, len(c.builtinRouters)+len(routers))
	newRouters = append(newRouters, c.builtinRouters...)
	newRouters = append(newRouters, routers...)
	sortRouter(newRouters)
	c.mutex.Lock()
	defer c.mutex.Unlock()
	c.routers = newRouters
}

// SetInvokers receives updated invokers from registry center. If the times of notification exceeds countThreshold and
// time interval exceeds timeThreshold since last cache update, then notify to update the cache.
func (c *RouterChain) SetInvokers(invokers []base.Invoker) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	c.generation++
	c.invokers = invokers
	c.rebuildCache(invokers)
	for _, v := range c.routers {
		v.Notify(c.invokers)
	}
}

func (c *RouterChain) rebuildCache(invokers []base.Invoker) {
	if c.cache == nil {
		c.cache = newRouterCache()
	}
	// Re-inject cache so routers added via AddRouters can receive it.
	for _, r := range c.routers {
		if accessor, ok := r.(router.CacheAccessor); ok {
			accessor.SetCache(c.cache)
		}
	}
	c.cache.rebuild(c.generation, invokers, c.routers)
}

// copyRouters make a snapshot copy from RouterChain's router list.
func (c *RouterChain) copyRouters() []router.PriorityRouter {
	c.mutex.RLock()
	defer c.mutex.RUnlock()
	ret := make([]router.PriorityRouter, 0, len(c.routers))
	ret = append(ret, c.routers...)
	return ret
}

// snapshotInvokers returns a copy of current invokers and their generation under lock.
func (c *RouterChain) snapshotInvokers() ([]base.Invoker, uint64) {
	c.mutex.RLock()
	defer c.mutex.RUnlock()
	ret := make([]base.Invoker, len(c.invokers))
	copy(ret, c.invokers)
	return ret, c.generation
}

// injectStaticRouters injects static router configurations into the router chain.
// Called after all routers are created to ensure they exist.
// The injected static configs act as bootstrap state only during initialization. For the shared
// static and dynamic lifecycle semantics, see router.StaticConfigSetter.
func (c *RouterChain) injectStaticRouters(url *common.URL) {
	staticRoutersAttrAny, ok := url.GetAttribute(constant.RoutersConfigKey)
	if !ok && url.SubURL != nil {
		staticRoutersAttrAny, ok = url.SubURL.GetAttribute(constant.RoutersConfigKey)
	}
	if !ok {
		return
	}
	staticRoutersAttr, ok := staticRoutersAttrAny.([]*global.RouterConfig)
	if !ok {
		logger.Errorf("[Router][Chain] failed to type assert routers config: expected type=%T", staticRoutersAttrAny)
		return
	}
	if len(staticRoutersAttr) == 0 {
		return
	}

	for _, routerCfg := range staticRoutersAttr {
		if routerCfg == nil {
			continue
		}
		if routerCfg.Enabled != nil && !*routerCfg.Enabled {
			continue
		}
		if routerCfg.Valid != nil && !*routerCfg.Valid {
			continue
		}
		c.injectRouterConfig(routerCfg)
	}
}

// injectRouterConfig injects router configuration into routers that implement StaticConfigSetter.
// Each router decides whether the config applies to it and no-ops if not.
func (c *RouterChain) injectRouterConfig(routerCfg *global.RouterConfig) {
	c.mutex.RLock()
	defer c.mutex.RUnlock()
	for _, r := range c.routers {
		if setter, ok := r.(router.StaticConfigSetter); ok {
			setter.SetStaticConfig(routerCfg.Clone())
		}
	}
}

// NewRouterChain init router chain
// Loop routerFactories and call NewRouter method
func NewRouterChain(url *common.URL) (*RouterChain, error) {
	if url.SubURL != nil {
		if appName := url.SubURL.GetParam(constant.ApplicationKey, ""); appName != "" {
			url.CompareAndSwapParam(constant.ApplicationKey, "", appName)
		}
	}

	routerFactories := extension.GetRouterFactories()
	if len(routerFactories) == 0 {
		return nil, fmt.Errorf("no routerFactory exists, create one please")
	}

	routers := make([]router.PriorityRouter, 0, len(routerFactories))

	// sortRouter keeps this order among routers of the same priority after
	// the routers that use the address cache; build them in the order of
	// their factory names, not the random order of the map.
	for _, key := range slices.Sorted(maps.Keys(routerFactories)) {
		r, err := routerFactories[key]().NewPriorityRouter(url)
		if err != nil {
			logger.Errorf("[Router][Chain] build router chain failed: key=%s, error=%v", key, err)
			continue
		} else if r == nil {
			continue
		}
		routers = append(routers, r)
	}

	newRouters := make([]router.PriorityRouter, len(routers))
	copy(newRouters, routers)

	sortRouter(newRouters)

	chain := &RouterChain{
		routers:        newRouters,
		builtinRouters: routers,
	}

	// Inject static router configurations after all routers are created.
	// This happens before the first registry notification triggers dynamic Notify/Process
	// updates on builtin routers.
	chain.injectStaticRouters(url)

	return chain, nil
}

// sortRouter sorts routers by priority with a stable algorithm. Among routers
// of the same priority, those that use the address cache (router.CacheAccessor)
// come first: the chain disables the cache after the first router, so only a
// router that runs first can route from its address pool.
func sortRouter(routers []router.PriorityRouter) {
	sort.Stable(byPriority(routers))
}

// byPriority sorts by priority, then puts routers that use the address cache first.
type byPriority []router.PriorityRouter

func (a byPriority) Len() int      { return len(a) }
func (a byPriority) Swap(i, j int) { a[i], a[j] = a[j], a[i] }
func (a byPriority) Less(i, j int) bool {
	if pi, pj := a[i].Priority(), a[j].Priority(); pi != pj {
		return pi < pj
	}
	_, ci := a[i].(router.CacheAccessor)
	_, cj := a[j].(router.CacheAccessor)
	return ci && !cj
}
