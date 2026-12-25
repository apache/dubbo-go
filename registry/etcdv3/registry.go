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
	"path"
	"strings"
	"sync"
	"time"
)

import (
	gxetcd "github.com/dubbogo/gost/database/kv/etcd/v3"
	"github.com/dubbogo/gost/log/logger"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/registry"
	"dubbo.apache.org/dubbo-go/v3/remoting/etcdv3"
)

const (
	Name                   = "etcdv3"
	providerPathTemplate   = "/dubbo/%s/" + constant.DefaultCategory
	recoveryInitialBackoff = 50 * time.Millisecond
	recoveryMaxBackoff     = time.Second
)

func init() {
	extension.SetRegistry(Name, newETCDV3Registry)
}

type etcdV3Registry struct {
	registry.BaseRegistry
	cltLock         sync.Mutex
	client          *gxetcd.Client
	registeredClt   *gxetcd.Client
	registeredNodes map[string]struct{}
	listenerLock    sync.Mutex
	listener        *etcdv3.EventListener
	dataListener    *dataListener
}

// Client gets the etcdv3 client. Caller must hold ClientLock().
func (r *etcdV3Registry) Client() *gxetcd.Client {
	return r.client
}

// SetClient sets the etcdv3 client. Caller must hold ClientLock().
func (r *etcdV3Registry) SetClient(client *gxetcd.Client) {
	r.client = client
	if r.registeredClt != client {
		r.registeredClt = client
		r.registeredNodes = make(map[string]struct{})
	}
}

// ClientLock returns lock for client
func (r *etcdV3Registry) ClientLock() *sync.Mutex {
	return &r.cltLock
}

func (r *etcdV3Registry) clientSnapshot() *gxetcd.Client {
	r.cltLock.Lock()
	defer r.cltLock.Unlock()
	return r.client
}

func (r *etcdV3Registry) validateClient() error {
	url := r.GetURL()
	if url == nil {
		return errors.New("etcd registry url is nil")
	}
	timeout := url.GetParamDuration(constant.RegistryTimeoutKey, constant.DefaultRegTimeout)
	return etcdv3.ValidateClient(
		r,
		gxetcd.WithName(gxetcd.RegistryETCDV3Client),
		gxetcd.WithTimeout(timeout),
		gxetcd.WithEndpoints(strings.Split(url.Location, ",")...),
	)
}

func newETCDV3Registry(url *common.URL) (registry.Registry, error) {
	timeout := url.GetParamDuration(constant.RegistryTimeoutKey, constant.DefaultRegTimeout)

	logger.Infof("[Registry][Etcdv3] etcd address=%v timeout=%s", url.Location, timeout.String())

	r := &etcdV3Registry{}

	r.InitBaseRegistry(url, r)

	if err := r.validateClient(); err != nil {
		return nil, err
	}

	r.InitListeners()
	r.handleClientRestart()

	return r, nil
}

// RestartCallBack rebuilds an expired etcd client and retries re-registration
// and listener recovery until recovery succeeds or the registry is destroyed.
func (r *etcdV3Registry) RestartCallBack() bool {
	backoff := recoveryInitialBackoff
	for {
		if !r.IsAvailable() {
			return false
		}
		if err := r.validateClient(); err != nil {
			logger.Warnf("[Registry][Etcdv3] failed to rebuild etcd client during reconnect: %v", err)
		} else if r.BaseRegistry.RestartCallBack() {
			return true
		}

		timer := time.NewTimer(backoff)
		select {
		case <-r.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
		backoff = min(backoff*2, recoveryMaxBackoff)
	}
}

// InitListeners initializes the event listener and data listener, and on reconnect
// preserves existing configurationListeners while rebuilding underlying etcd watches.
func (r *etcdV3Registry) InitListeners() {
	client := r.clientSnapshot()

	newEventListener := etcdv3.NewEventListener(client)

	r.listenerLock.Lock()
	defer r.listenerLock.Unlock()

	if r.dataListener == nil {
		r.dataListener = NewRegistryDataListener()
	}
	oldEventListener := r.listener
	r.listener = newEventListener

	r.dataListener.mutex.Lock()
	defer r.dataListener.mutex.Unlock()
	if r.dataListener.closed {
		return
	}

	for _, servicePath := range r.dataListener.activeServicePaths() {
		if oldEventListener != nil {
			oldEventListener.StopListenServiceEvent(servicePath)
		}
		scoped := r.dataListener.activateWatch(servicePath)
		newEventListener.StartListenServiceEvent(servicePath, scoped)
	}
}

// DoRegister actually do the register job in the registry center of etcd
// for lease
func (r *etcdV3Registry) DoRegister(root string, node string) error {
	fullPath := path.Join(root, node)
	r.cltLock.Lock()
	client := r.client
	if client == nil || !client.Valid() {
		r.cltLock.Unlock()
		return errors.New("etcd client is not valid")
	}
	if r.registeredClt == client {
		if _, ok := r.registeredNodes[fullPath]; ok {
			r.cltLock.Unlock()
			return nil
		}
	}
	r.cltLock.Unlock()

	if err := client.RegisterTemp(fullPath, ""); err != nil {
		return err
	}

	r.cltLock.Lock()
	if r.client == client {
		if r.registeredClt != client {
			r.registeredClt = client
			r.registeredNodes = make(map[string]struct{})
		}
		r.registeredNodes[fullPath] = struct{}{}
	}
	r.cltLock.Unlock()
	return nil
}

// DoUnregister actually unregister the node from the registry center of etcd.
func (r *etcdV3Registry) DoUnregister(root string, node string) error {
	fullPath := path.Join(root, node)
	r.cltLock.Lock()
	client := r.client
	if client == nil || !client.Valid() {
		r.cltLock.Unlock()
		return errors.New("etcd client is not valid")
	}
	delete(r.registeredNodes, fullPath)
	r.cltLock.Unlock()
	return client.Delete(fullPath)
}

// CloseAndNilClient closes listeners and clear client
func (r *etcdV3Registry) CloseAndNilClient() {
	r.cltLock.Lock()
	client := r.client
	r.client = nil
	r.registeredClt = nil
	r.registeredNodes = nil
	r.cltLock.Unlock()
	if client != nil {
		client.Close()
	}
}

// CloseListener closes listeners
func (r *etcdV3Registry) CloseListener() {
	r.listenerLock.Lock()
	defer r.listenerLock.Unlock()
	if r.dataListener == nil {
		return
	}
	if r.listener != nil {
		r.dataListener.mutex.Lock()
		paths := r.dataListener.activeServicePaths()
		r.dataListener.mutex.Unlock()
		for _, servicePath := range paths {
			r.listener.StopListenServiceEvent(servicePath)
		}
	}
	r.dataListener.Close()
}

// CreatePath create the path in the registry center of etcd
func (r *etcdV3Registry) CreatePath(k string) error {
	client := r.clientSnapshot()
	if client == nil || !client.Valid() {
		return errors.New("etcd client is not valid")
	}
	var tmpPath string
	for _, str := range strings.Split(k, "/")[1:] {
		tmpPath = path.Join(tmpPath, "/", str)
		if err := client.Put(tmpPath, ""); err != nil {
			return fmt.Errorf("create path %s in etcd: %w", tmpPath, err)
		}
	}

	return nil
}

// DoSubscribe actually subscribe the provider URL
func (r *etcdV3Registry) DoSubscribe(conf *common.URL) (registry.Listener, error) {
	r.listenerLock.Lock()
	defer r.listenerLock.Unlock()

	if r.dataListener == nil {
		return nil, errors.New("etcd data listener is null")
	}

	r.dataListener.mutex.Lock()
	defer r.dataListener.mutex.Unlock()

	if r.dataListener.closed {
		return nil, errors.New("dataListener already been closed")
	}

	if existing := r.dataListener.subscribed[conf.ServiceKey()]; existing != nil {
		if etcdListener, ok := existing.(*configurationListener); ok && etcdListener != nil {
			if etcdListener.isClosed.Load() {
				return nil, errors.New("configListener already been closed")
			}
			return etcdListener, nil
		}
	}

	if r.listener == nil {
		client := r.clientSnapshot()
		if client == nil {
			return nil, errors.New("etcd client broken")
		}
		r.listener = etcdv3.NewEventListener(client)
	}

	etcdListener := NewConfigurationListener(r, conf)
	r.dataListener.SubscribeURL(conf, etcdListener)

	servicePath := fmt.Sprintf(providerPathTemplate, conf.Service())
	if r.dataListener.hasWatch(servicePath) {
		r.dataListener.replayProviders(servicePath, conf, etcdListener)
	} else {
		scoped := r.dataListener.activateWatch(servicePath)
		r.listener.StartListenServiceEvent(servicePath, scoped)
	}

	return etcdListener, nil
}

func (r *etcdV3Registry) DoUnsubscribe(conf *common.URL) (registry.Listener, error) {
	r.listenerLock.Lock()
	defer r.listenerLock.Unlock()

	if r.listener == nil {
		return nil, errors.New("etcd event listener is null, can not close")
	}
	if r.dataListener == nil {
		return nil, errors.New("etcd data listener is null, can not close")
	}

	var etcdListener *configurationListener
	r.dataListener.mutex.Lock()
	defer r.dataListener.mutex.Unlock()

	configListener := r.dataListener.subscribed[conf.ServiceKey()]
	if configListener != nil {
		etcdListener, _ = configListener.(*configurationListener)
		if etcdListener != nil && etcdListener.isClosed.Load() {
			return nil, fmt.Errorf("configListener for service %s has already been closed", conf.ServiceKey())
		}
	}

	if configListener = r.dataListener.UnSubscribeURL(conf); configListener != nil {
		if v, ok := configListener.(*configurationListener); ok && v != nil {
			etcdListener = v
		}
	}
	if !r.dataListener.hasService(conf.Service()) {
		servicePath := fmt.Sprintf(providerPathTemplate, conf.Service())
		r.dataListener.deactivateWatch(servicePath)
		r.listener.StopListenServiceEvent(servicePath)
	}

	// A typed nil would cause BaseRegistry.UnSubscribe to call Close on nil.
	if etcdListener == nil {
		return nil, nil
	}
	return etcdListener, nil
}

// LoadSubscribeInstances load subscribe instance
func (r *etcdV3Registry) LoadSubscribeInstances(_ *common.URL, _ registry.NotifyListener) error {
	return nil
}

func (r *etcdV3Registry) handleClientRestart() {
	r.WaitGroup().Add(1)
	go etcdv3.HandleClientRestart(r)
}
