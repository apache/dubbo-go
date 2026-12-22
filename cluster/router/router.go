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

package router

import (
	"github.com/RoaringBitmap/roaring"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/global"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
)

// PriorityRouterFactory creates priority router with url
type PriorityRouterFactory interface {
	// NewPriorityRouter creates router instance with URL
	NewPriorityRouter(url *common.URL) (PriorityRouter, error)
}

// PriorityRouter routes with priority
type PriorityRouter interface {
	// Route Determine the target invokers list.
	Route([]base.Invoker, *common.URL, base.Invocation) []base.Invoker

	// URL Return URL in router
	URL() *common.URL

	// Priority Return Priority in router
	// 0 to ^int(0) is better
	//
	// Routers run in ascending priority. Among routers of the same priority,
	// routers that implement CacheAccessor run first, since only the first
	// router of the chain can route from the address cache; the rest run in
	// the order of the names their factories were registered with.
	Priority() int64

	// Notify the router the invoker list
	Notify(invokers []base.Invoker)
}

// StaticConfigSetter is implemented by routers that accept static router config injection.
//
// The chain passes every static config to every router that implements this interface, so that
// the chain does not need to know which config type (condition/tag/script/...) belongs to which
// router. Each router must approve only configs that apply to it: at the start of SetStaticConfig,
// if cfg is nil or does not match this router's type (e.g. no Conditions for condition router,
// no Tags for tag router), return immediately without modifying state. Only apply when the config
// is intended for this router.
//
// Static config injection happens once during RouterChain initialization and serves as bootstrap
// state for builtin routers. The chain does not merge static and dynamic rules. Later dynamic
// updates still go through each router's own Notify/Process path and override the router's
// current rule.
type StaticConfigSetter interface {
	// SetStaticConfig applies static configuration accepted by the router.
	SetStaticConfig(cfg *global.RouterConfig)
}

// Poolable caches address pool and address metadata for a router instance which will be used later in Router's Route.
type Poolable interface {
	// Pool created address pool and address metadata from the invokers.
	Pool([]base.Invoker) (AddrPool, AddrMetadata)

	// ShouldPool returns if it should pool. One typical scenario is a router rule changes, in this case, a pooling
	// is necessary, even if the addresses not changed at all.
	ShouldPool() bool

	// Name return the Poolable's name.
	Name() string
}

// AddrPool is an address pool, backed by a snapshot of address list, divided into categories.
type AddrPool map[string]*roaring.Bitmap

// AddrMetadata is address metadata, collected from a snapshot of address list by a router, if it implements Poolable.
type AddrMetadata interface {
	// Source indicates where the metadata comes from.
	Source() string
}

// Cache caches all addresses relevant info for a snapshot of received invokers. It keeps a snapshot of the received
// address list, and also keeps address pools and address metadata from routers based on the same address snapshot, if
// the router implements Poolable.
type Cache interface {
	// GetInvokers returns the snapshot of received invokers.
	GetInvokers() []base.Invoker

	// FindAddrPool returns the address pool, the invoker snapshot, and the generation of that
	// snapshot in a single locked read. The generation lets callers verify the pool/invokers
	// belong to the same generation the chain snapshotted for the current route, so the bitmap
	// indices stay aligned with the invoker slice and the route is not served from a snapshot
	// produced by a concurrent SetInvokers.
	FindAddrPool(Poolable) (AddrPool, []base.Invoker, uint64)

	// FindAddrMeta returns address metadata associated with the given Poolable instance.
	FindAddrMeta(Poolable) AddrMetadata
}

// CacheAccessor allow routers to receive the invoker-snapshot cache.
// Implemented by Poolable routers so that RouterChain can pass the cache
// reference after it is built in SetInvokers.
type CacheAccessor interface {
	// SetCache supplies the cache owned by the router chain.
	SetCache(Cache)
}
