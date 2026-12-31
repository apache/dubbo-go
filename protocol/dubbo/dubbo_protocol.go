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

package dubbo

import (
	"context"
	"fmt"
	"reflect"
	"sort"
	"sync"
	"time"
)

import (
	"github.com/dubbogo/gost/log/logger"

	"github.com/opentracing/opentracing-go"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/common/rpcerror"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
	"dubbo.apache.org/dubbo-go/v3/remoting"
	"dubbo.apache.org/dubbo-go/v3/remoting/getty"
)

const (
	// DUBBO is dubbo protocol name
	DUBBO = "dubbo"
)

var (
	// Make the connection can be shared.
	// It will create one connection for one address (ip+port)
	exchangeClientMap = new(sync.Map)
	exchangeLock      = new(sync.Map)
)

func init() {
	extension.SetProtocol(DUBBO, GetProtocol)
}

var dubboProtocol *DubboProtocol

// DubboProtocol supports dubbo protocol. It implements Protocol interface for dubbo protocol.
type DubboProtocol struct {
	base.BaseProtocol
	// It is store relationship about serviceKey(group/interface:version) and ExchangeServer
	// The ExchangeServer is introduced to replace of Server. Because Server is depend on getty directly.
	serverMap  map[string]*remoting.ExchangeServer
	serverLock sync.Mutex
}

// NewDubboProtocol create a dubbo protocol.
func NewDubboProtocol() *DubboProtocol {
	return &DubboProtocol{
		BaseProtocol: base.NewBaseProtocol(),
		serverMap:    make(map[string]*remoting.ExchangeServer),
	}
}

// Export export dubbo service.
func (dp *DubboProtocol) Export(invoker base.Invoker) base.Exporter {
	url := invoker.GetURL()
	serviceKey := url.ServiceKey()
	exporter := NewDubboExporter(serviceKey, invoker, dp.ExporterMap())
	dp.SetExporterMap(serviceKey, exporter)
	logger.Infof("[Dubbo] export service, url=%s", url.String())
	// start server
	dp.openServer(url)
	return exporter
}

// Refer create dubbo service reference.
func (dp *DubboProtocol) Refer(url *common.URL) base.Invoker {
	exchangeClient := getExchangeClient(url)
	if exchangeClient == nil {
		logger.Warnf("[Dubbo] can't dial the server, location=%v", url.Location)
		return nil
	}
	invoker := NewDubboInvoker(url, exchangeClient)
	dp.SetInvokers(invoker)
	logger.Infof("[Dubbo] refer service, url=%s", url.String())
	return invoker
}

// Destroy destroy dubbo service.
func (dp *DubboProtocol) Destroy() {
	logger.Info("[Dubbo] dubbo protocol destroy")

	dp.BaseProtocol.Destroy()

	// stop server
	for key, server := range dp.serverMap {
		delete(dp.serverMap, key)
		server.Stop()
	}
}

func (dp *DubboProtocol) openServer(url *common.URL) {
	dp.serverLock.Lock()
	defer dp.serverLock.Unlock()
	if server, ok := dp.serverMap[url.Location]; ok {
		if err := compatibleEndpointCodec(server.URL, url); err != nil {
			_ = remoting.ReleaseCodec(url)
			panic(err)
		}
		if err := remoting.ReuseCodec(url, server.URL); err != nil {
			panic(err)
		}
		return
	}
	if _, ok := dp.ExporterMap().Load(url.ServiceKey()); !ok {
		panic("[DubboProtocol]" + url.Key() + "is not existing")
	}
	handler := func(call *invocation.RPCInvocation) result.RPCResult { return doHandleRequest(call) }
	// Legacy Export callers may not have run PrepareCodec. Capture the listener
	// binding only after Getty has prepared it.
	transport := getty.NewServer(url, handler)
	srv := remoting.NewExchangeServer(url.Clone(), transport)
	dp.serverMap[url.Location] = srv
	srv.Start()
}

// GetProtocol get a single dubbo protocol.
func GetProtocol() base.Protocol {
	if dubboProtocol == nil {
		dubboProtocol = NewDubboProtocol()
	}
	return dubboProtocol
}

func doHandleRequest(rpcInvocation *invocation.RPCInvocation) result.RPCResult {
	exporter, _ := dubboProtocol.ExporterMap().Load(rpcInvocation.ServiceKey())
	result := result.RPCResult{}
	if exporter == nil {
		err := fmt.Errorf("don't have this exporter, key: %s", rpcInvocation.ServiceKey())
		logger.Errorf("[Dubbo] decode failed, err=%v", err)
		result.Err = &serviceError{cause: err}
		// reply(session, p, hessian.PackageResponse)
		return result
	}
	invoker := exporter.(base.Exporter).GetInvoker()
	if invoker != nil {
		// FIXME
		ctx, isServiceError := rpcerror.WithServiceErrorRecorder(rebuildCtx(rpcInvocation), rpcInvocation)

		invokeResult := invoker.Invoke(ctx, rpcInvocation)
		if err := invokeResult.Error(); err != nil {
			// A failure that Java throws out of the filter chain is written as
			// SERVICE_ERROR with the error text instead of an exception result.
			// SERVICE_ERROR carries no attachments, as in Java.
			if isServiceError() {
				err = &serviceError{cause: err}
			}
			result.Err = err
			// p.Header.ResponseStatus = hessian.Response_OK
			// p.Body = hessian.NewResponse(nil, err, result.Attachments())
		} else {
			result.Rest = invokeResult.Result()
			// p.Header.ResponseStatus = hessian.Response_OK
			// p.Body = hessian.NewResponse(res, nil, result.Attachments())
		}
		result.Attrs = invokeResult.Attachments()
	} else {
		result.Err = &serviceError{cause: fmt.Errorf("don't have the invoker, key: %s", rpcInvocation.ServiceKey())}
	}
	return result
}

func getExchangeClient(url *common.URL) *remoting.ExchangeClient {
	cacheKey := exchangeCacheKey(url)
	clientTmp, ok := exchangeClientMap.Load(cacheKey)
	if !ok {
		var exchangeClientTmp *remoting.ExchangeClient
		func() {
			// lock for NewExchangeClient and store into map.
			_, loaded := exchangeLock.LoadOrStore(cacheKey, 0x00)
			// unlock
			defer exchangeLock.Delete(cacheKey)
			if loaded {
				// retry for 5 times.
				for i := range 5 {
					if clientTmp, ok = exchangeClientMap.Load(cacheKey); ok {
						break
					} else {
						// if cannot get, sleep a while.
						time.Sleep(time.Duration(i*100) * time.Millisecond)
					}
				}
				return
			}

			// todo set by config
			exchangeClientTmp = remoting.NewExchangeClient(url, getty.NewClient(getty.Options{
				ConnectTimeout: 3 * time.Second,
				RequestTimeout: 3 * time.Second,
			}), 3*time.Second, false)
			// input store
			if exchangeClientTmp != nil {
				exchangeClientMap.Store(cacheKey, exchangeClientTmp)
			}
		}()
		if exchangeClientTmp != nil {
			return exchangeClientTmp
		}
	}
	// cannot dial the server
	if clientTmp == nil {
		return nil
	}
	exchangeClient := clientTmp.(*remoting.ExchangeClient)
	exchangeClient.IncreaseActiveNumber()
	return exchangeClient
}

// rebuildCtx rebuild the context by attachment.
// Once we decided to transfer more context's key-value, we should change this.
// now we only support rebuild the tracing context
func rebuildCtx(inv *invocation.RPCInvocation) context.Context {
	// Prefer the request context derived from the transport session so
	// cancellation and deadlines propagate into filters and business code.
	// Context() already falls back to context.Background() when unset.
	ctx := context.WithValue(inv.Context(), constant.DubboCtxKey("attachment"), inv.Attachments())

	// actually, if user do not use any opentracing framework, the err will not be nil.
	spanCtx, err := opentracing.GlobalTracer().Extract(opentracing.TextMap,
		opentracing.TextMapCarrier(filterContext(inv.Attachments())))
	if err == nil {
		ctx = context.WithValue(ctx, constant.DubboCtxKey(constant.TracingRemoteSpanCtx), spanCtx)
	}
	return ctx
}

func (dp *DubboProtocol) PrepareCodec(url *common.URL, side string) error {
	if side == "provider" {
		dp.serverLock.Lock()
		defer dp.serverLock.Unlock()
		if server, ok := dp.serverMap[url.Location]; ok {
			if err := compatibleEndpointCodec(server.URL, url); err != nil {
				return err
			}
			return remoting.ReuseCodec(url, server.URL)
		}
	}
	return remoting.PrepareCodec(url)
}

func exchangeCacheKey(url *common.URL) string {
	if binding, ok := url.GetAttribute(remoting.CodecAttribute); ok {
		return fmt.Sprintf("%s/%p", url.Location, binding)
	}
	return url.Location
}

func (dp *DubboProtocol) ReleaseCodec(url *common.URL, _ string) error {
	return remoting.ReleaseCodec(url)
}

// Recheck under the listener lock when concurrently prepared services export.
func compatibleEndpointCodec(listener, url *common.URL) error {
	oldConfig, _ := listener.GetAttribute(extension.SerializationConfigAttribute)
	newConfig, _ := url.GetAttribute(extension.SerializationConfigAttribute)
	// Legacy exports omit the snapshot; high-level exports create an empty map
	// when no codec configuration is active. Both use the default codec scope.
	if configs, ok := oldConfig.(map[string]any); ok && len(configs) == 0 {
		oldConfig = nil
	}
	if configs, ok := newConfig.(map[string]any); ok && len(configs) == 0 {
		newConfig = nil
	}
	if fmt.Sprintf("%p", oldConfig) != fmt.Sprintf("%p", newConfig) {
		return fmt.Errorf("dubbo endpoint %s has a different codec configuration scope; use a separate endpoint", url.Location)
	}
	if listener.GetParam(constant.SerializationKey, constant.Hessian2Serialization) != url.GetParam(constant.SerializationKey, constant.Hessian2Serialization) {
		return fmt.Errorf("dubbo endpoint %s has a different serialization; use a separate endpoint", url.Location)
	}
	if !reflect.DeepEqual(effectiveReceiveSet(listener), effectiveReceiveSet(url)) {
		return fmt.Errorf("dubbo endpoint %s has a different serialization receive set; use a separate endpoint", url.Location)
	}
	if listener.GetParam("codec", "dubbo") != url.GetParam("codec", "dubbo") {
		return fmt.Errorf("dubbo endpoint %s has a different codec", url.Location)
	}
	return nil
}

// effectiveReceiveSet resolves the serialization IDs an endpoint actually
// accepts. An omitted list falls back to the default provider policy, so an
// absent list and an explicit one naming the same formats stay compatible.
func effectiveReceiveSet(url *common.URL) []string {
	names, explicit := extension.AcceptedSerializations(url)
	if !explicit {
		names = []string{constant.Hessian2Serialization, url.GetParam(constant.SerializationKey, constant.Hessian2Serialization)}
	}
	seen := make(map[string]struct{}, len(names))
	set := make([]string, 0, len(names))
	for _, name := range names {
		if name == "" {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		set = append(set, name)
	}
	sort.Strings(set)
	return set
}
