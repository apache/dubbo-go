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

package zookeeper

import (
	"testing"
)

import (
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/remoting/zookeeper"
)

func TestUnSubscribeURLMissingService(t *testing.T) {
	u, err := common.NewURL("dubbo://127.0.0.1:20000/com.example.Service?interface=com.example.Service")
	require.NoError(t, err)
	data := NewRegistryDataListener()
	data.mutex.Lock()
	defer data.mutex.Unlock()
	require.Nil(t, data.UnSubscribeURL(u))
}

func TestUnSubscribe(t *testing.T) {
	u, err := common.NewURL("dubbo://127.0.0.1:20000/com.example.Service?interface=com.example.Service")
	require.NoError(t, err)
	data := NewRegistryDataListener()
	r := &zkRegistry{dataListener: data, listener: &zookeeper.ZkEventListener{}}
	r.InitBaseRegistry(u, r)

	require.NoError(t, r.UnSubscribe(u, nil))

	// Register locally to avoid starting a ZooKeeper watch.
	for range 2 {
		listener := NewRegistryConfigurationListener(nil, r, u)
		defer close(listener.events.In())
		require.True(t, data.mutex.TryLock(), "unsubscribe left the data listener locked")
		data.SubscribeURL(u, listener)
		data.mutex.Unlock()

		require.NoError(t, r.UnSubscribe(u, nil))
		require.True(t, listener.isClosed)
		require.NotContains(t, data.subscribed, u.ServiceKey())
		require.NoError(t, r.UnSubscribe(u, nil))
	}
}

func TestUnSubscribeClosedDataListener(t *testing.T) {
	u, err := common.NewURL("dubbo://127.0.0.1:20000/com.example.Service?interface=com.example.Service")
	require.NoError(t, err)
	r := &zkRegistry{dataListener: NewRegistryDataListener(), listener: &zookeeper.ZkEventListener{}}
	r.InitBaseRegistry(u, r)
	r.dataListener.Close()

	listener, err := r.DoUnsubscribe(u)
	require.NoError(t, err)
	// require.Nil also accepts an interface holding a typed nil pointer.
	if listener != nil {
		t.Fatalf("expected a nil interface, got %T", listener)
	}
	require.NoError(t, r.UnSubscribe(u, nil))
}

func TestUnSubscribeListenerErrors(t *testing.T) {
	u, err := common.NewURL("dubbo://127.0.0.1:20000/com.example.Service?interface=com.example.Service")
	require.NoError(t, err)

	for _, tt := range []struct {
		name   string
		closed bool
		want   string
	}{
		{"closed subscription", true, "already been closed"},
		{"missing event listener", false, "zookeeper event listener is null"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			data := NewRegistryDataListener()
			r := &zkRegistry{dataListener: data}
			r.InitBaseRegistry(u, r)
			listener := NewRegistryConfigurationListener(nil, r, u)
			defer close(listener.events.In())
			data.SubscribeURL(u, listener)
			if tt.closed {
				r.listener = &zookeeper.ZkEventListener{}
				listener.Close()
			}

			require.ErrorContains(t, r.UnSubscribe(u, nil), tt.want)
			require.True(t, data.mutex.TryLock(), "unsubscribe left the data listener locked")
			data.mutex.Unlock()
		})
	}
}
