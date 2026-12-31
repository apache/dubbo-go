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
)

import (
	gxetcd "github.com/dubbogo/gost/database/kv/etcd/v3"
	"github.com/dubbogo/gost/log/logger"
)

func clientNeedsRebuild(client *gxetcd.Client) bool {
	if client == nil || !client.Valid() || client.GetRawClient() == nil {
		return true
	}
	if ctx := client.GetCtx(); ctx != nil && ctx.Err() != nil {
		return true
	}
	return false
}

// ValidateClient validates client and sets options
func ValidateClient(container clientFacade, opts ...gxetcd.Option) error {
	options := &gxetcd.Options{}
	for _, opt := range opts {
		opt(options)
	}
	lock := container.ClientLock()
	lock.Lock()
	if !clientNeedsRebuild(container.Client()) {
		lock.Unlock()
		return nil
	}
	lock.Unlock()

	newClient, err := gxetcd.NewClient(options.Name, options.Endpoints, options.Timeout, options.Heartbeat)
	if err != nil {
		logger.Warnf("[Remoting][Etcdv3] new etcd client, name=%s addresses=%v timeout=%s err=%v",
			options.Name, options.Endpoints, options.Timeout.String(), err)
		return fmt.Errorf("new client (address:%+v): %w", options.Endpoints, err)
	}

	lock.Lock()
	if !container.IsAvailable() {
		lock.Unlock()
		newClient.Close()
		return errors.New("etcd client container is unavailable")
	}
	if !clientNeedsRebuild(container.Client()) {
		lock.Unlock()
		newClient.Close()
		return nil
	}
	oldClient := container.Client()
	container.SetClient(newClient)
	lock.Unlock()

	if oldClient != nil {
		oldClient.Close()
	}

	return nil
}

// NewServiceDiscoveryClient creates a new etcd client for service discovery with sensible defaults.
func NewServiceDiscoveryClient(opts ...gxetcd.Option) *gxetcd.Client {
	options := &gxetcd.Options{
		Heartbeat: 1, // default heartbeat
	}
	for _, opt := range opts {
		opt(options)
	}

	newClient, err := gxetcd.NewClient(options.Name, options.Endpoints, options.Timeout, options.Heartbeat)
	if err != nil {
		logger.Errorf("[Remoting][Etcdv3] new etcd client, name=%s addresses=%v timeout=%s err=%v",
			options.Name, options.Endpoints, options.Timeout.String(), err)
	}
	return newClient
}
