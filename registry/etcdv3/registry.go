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
	Name                 = "etcdv3"
	providerPathTemplate = "/dubbo/%s/" + constant.DefaultCategory
)

func init() {
	extension.SetRegistry(Name, newETCDV3Registry)
}

type etcdV3Registry struct {
	registry.BaseRegistry
	cltLock      sync.Mutex
	client       *gxetcd.Client
	listenerLock sync.RWMutex
	listener     *etcdv3.EventListener
	dataListener *dataListener
}

// Client gets the etcdv3 client
func (r *etcdV3Registry) Client() *gxetcd.Client {
	return r.client
}

// SetClient sets the etcdv3 client
func (r *etcdV3Registry) SetClient(client *gxetcd.Client) {
	r.client = client
}

// ClientLock returns lock for client
func (r *etcdV3Registry) ClientLock() *sync.Mutex {
	return &r.cltLock
}

func newETCDV3Registry(url *common.URL) (registry.Registry, error) {
	timeout := url.GetParamDuration(constant.RegistryTimeoutKey, constant.DefaultRegTimeout)

	logger.Infof("[Registry][Etcdv3] etcd address=%v timeout=%s", url.Location, timeout.String())

	r := &etcdV3Registry{}

	r.InitBaseRegistry(url, r)

	if err := etcdv3.ValidateClient(
		r,
		gxetcd.WithName(gxetcd.RegistryETCDV3Client),
		gxetcd.WithTimeout(timeout),
		gxetcd.WithEndpoints(strings.Split(url.Location, ",")...),
	); err != nil {
		return nil, err
	}

	r.handleClientRestart()
	r.InitListeners()

	return r, nil
}

// InitListeners init listeners of etcd registry center and recover active subscriptions on reconnect
func (r *etcdV3Registry) InitListeners() {
	r.cltLock.Lock()
	client := r.client
	r.cltLock.Unlock()

	newEventListener := etcdv3.NewEventListener(client)
	newDataListener := NewRegistryDataListener()

	r.listenerLock.Lock()
	oldEventListener := r.listener
	oldDataListener := r.dataListener
	r.listener = newEventListener
	r.dataListener = newDataListener
	r.listenerLock.Unlock()

	if oldDataListener == nil {
		return
	}

	recovered := closeOldDataListener(oldDataListener)
	if len(recovered) == 0 {
		return
	}

	newDataListener.mutex.Lock()
	defer newDataListener.mutex.Unlock()
	for _, subURL := range recovered {
		servicePath := fmt.Sprintf(providerPathTemplate, subURL.Service())
		if oldEventListener != nil {
			oldEventListener.StopListenServiceEvent(servicePath)
		}
		newDataListener.SubscribeURL(subURL, NewConfigurationListener(r, subURL))
		go newEventListener.ListenServiceEvent(servicePath, newDataListener)
	}
}

func closeOldDataListener(oldDataListener *dataListener) []*common.URL {
	oldDataListener.mutex.Lock()
	defer oldDataListener.mutex.Unlock()
	oldDataListener.closed = true
	recovered := make([]*common.URL, 0, len(oldDataListener.subscribed))
	for _, oldListener := range oldDataListener.subscribed {
		cl, ok := oldListener.(*configurationListener)
		if !ok {
			continue
		}
		cl.Close()
		if cl.subscribeURL != nil {
			recovered = append(recovered, cl.subscribeURL)
		}
	}
	return recovered
}

// DoRegister actually do the register job in the registry center of etcd
// for lease
func (r *etcdV3Registry) DoRegister(root string, node string) error {
	return r.client.RegisterTemp(path.Join(root, node), "")
}

// DoUnregister actually unregister the node from the registry center of etcd.
func (r *etcdV3Registry) DoUnregister(root string, node string) error {
	r.cltLock.Lock()
	defer r.cltLock.Unlock()
	if r.client == nil || !r.client.Valid() {
		return errors.New("etcd client is not valid")
	}
	return r.client.Delete(path.Join(root, node))
}

// CloseAndNilClient closes listeners and clear client
func (r *etcdV3Registry) CloseAndNilClient() {
	r.client.Close()
	r.client = nil
}

// CloseListener closes listeners
func (r *etcdV3Registry) CloseListener() {
	r.listenerLock.RLock()
	dataListener := r.dataListener
	r.listenerLock.RUnlock()
	if dataListener != nil {
		dataListener.Close()
	}
}

// CreatePath create the path in the registry center of etcd
func (r *etcdV3Registry) CreatePath(k string) error {
	var tmpPath string
	for _, str := range strings.Split(k, "/")[1:] {
		tmpPath = path.Join(tmpPath, "/", str)
		if err := r.client.Put(tmpPath, ""); err != nil {
			return fmt.Errorf("create path %s in etcd: %w", tmpPath, err)
		}
	}

	return nil
}

// DoSubscribe actually subscribe the provider URL
func (r *etcdV3Registry) DoSubscribe(conf *common.URL) (registry.Listener, error) {
	return r.getListener(conf)
}

func (r *etcdV3Registry) DoUnsubscribe(conf *common.URL) (registry.Listener, error) {
	return r.getCloseListener(conf)
}

func (r *etcdV3Registry) getListener(conf *common.URL) (*configurationListener, error) {
	r.listenerLock.RLock()
	dataListener := r.dataListener
	eventListener := r.listener
	r.listenerLock.RUnlock()

	if dataListener == nil {
		return nil, errors.New("etcd data listener is null")
	}

	dataListener.mutex.Lock()
	defer dataListener.mutex.Unlock()

	if dataListener.closed {
		return nil, errors.New("dataListener already been closed")
	}

	if existing := dataListener.subscribed[conf.ServiceKey()]; existing != nil {
		if etcdListener, ok := existing.(*configurationListener); ok && etcdListener != nil {
			if etcdListener.isClosed.Load() {
				return nil, errors.New("configListener already been closed")
			}
			return etcdListener, nil
		}
	}

	if eventListener == nil {
		r.cltLock.Lock()
		client := r.client
		r.cltLock.Unlock()
		if client == nil {
			return nil, errors.New("etcd client broken")
		}
		r.listenerLock.Lock()
		if r.listener == nil {
			r.listener = etcdv3.NewEventListener(client)
		}
		eventListener = r.listener
		r.listenerLock.Unlock()
	}

	etcdListener := NewConfigurationListener(r, conf)
	dataListener.SubscribeURL(conf, etcdListener)
	go eventListener.ListenServiceEvent(
		fmt.Sprintf(providerPathTemplate, conf.Service()),
		dataListener,
	)

	return etcdListener, nil
}

func (r *etcdV3Registry) getCloseListener(conf *common.URL) (*configurationListener, error) {
	r.listenerLock.RLock()
	dataListener := r.dataListener
	eventListener := r.listener
	r.listenerLock.RUnlock()

	if eventListener == nil {
		return nil, errors.New("etcd event listener is null, can not close")
	}
	if dataListener == nil {
		return nil, errors.New("etcd data listener is null, can not close")
	}

	var etcdListener *configurationListener
	dataListener.mutex.Lock()
	configListener := dataListener.subscribed[conf.ServiceKey()]
	if configListener != nil {
		etcdListener, _ = configListener.(*configurationListener)
		if etcdListener != nil && etcdListener.isClosed.Load() {
			dataListener.mutex.Unlock()
			return nil, fmt.Errorf("configListener for service %s has already been closed", conf.ServiceKey())
		}
	}

	if configListener = dataListener.UnSubscribeURL(conf); configListener != nil {
		if v, ok := configListener.(*configurationListener); ok && v != nil {
			etcdListener = v
		}
	}
	shouldStopWatch := !dataListener.hasService(conf.Service())
	dataListener.mutex.Unlock()

	if shouldStopWatch {
		eventListener.StopListenServiceEvent(
			fmt.Sprintf(providerPathTemplate, conf.Service()),
		)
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
