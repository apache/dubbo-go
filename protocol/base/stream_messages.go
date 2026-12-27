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

package base

import (
	"context"
	"reflect"
	"sync"
	"sync/atomic"
)

// Filters observe the messages of a stream through the protocol that carries
// them. On the consumer side a filter runs before the stream opens, so it
// registers an observer for its invocation, the same way it watches the end
// of the stream. On the provider side the protocol receives the stream before
// any filter runs, so it puts a relay in the context and the first filter that
// observes the call attaches to it.
type streamMessagesKey struct{}

type streamMessages struct {
	invocation Invocation
	observe    func(sent bool)
	parent     *streamMessages
}

// ObserveStreamMessages registers observe for each message that the stream
// opened by invocation with the returned context sends (sent is true) or
// receives.
func ObserveStreamMessages(ctx context.Context, invocation Invocation, observe func(sent bool)) context.Context {
	m := &streamMessages{invocation: invocation, observe: observe}
	m.parent, _ = ctx.Value(streamMessagesKey{}).(*streamMessages)
	return context.WithValue(ctx, streamMessagesKey{}, m)
}

// StreamMessageObserver returns the function that a protocol calls for each
// message of the stream that invocation opens, or nil if nothing observes
// them. Identity is compared only for pointers.
func StreamMessageObserver(ctx context.Context, invocation Invocation) func(sent bool) {
	if reflect.ValueOf(invocation).Kind() != reflect.Pointer {
		return nil
	}
	var observers []func(sent bool)
	for m, _ := ctx.Value(streamMessagesKey{}).(*streamMessages); m != nil; m = m.parent {
		if m.invocation == invocation {
			observers = append(observers, m.observe)
		}
	}
	switch len(observers) {
	case 0:
		return nil
	case 1:
		return observers[0]
	}
	return func(sent bool) {
		for _, observe := range observers {
			observe(sent)
		}
	}
}

type serverStreamMessagesKey struct{}

// ServerStreamMessages relays the messages of one stream that a provider
// serves to the observer attached by its filters. Messages before the observer
// is attached, such as the request of a server streaming call, are replayed
// when it is attached.
type ServerStreamMessages struct {
	mu       sync.Mutex
	observe  atomic.Pointer[func(sent bool)]
	sent     int
	received int
}

// WithServerStreamMessages returns a context that carries a new relay for the
// stream being served, and the relay.
func WithServerStreamMessages(ctx context.Context) (context.Context, *ServerStreamMessages) {
	m := &ServerStreamMessages{}
	return context.WithValue(ctx, serverStreamMessagesKey{}, m), m
}

// Record is called by the protocol for each message that the stream sends
// (sent is true) or receives.
func (m *ServerStreamMessages) Record(sent bool) {
	if observe := m.observe.Load(); observe != nil {
		(*observe)(sent)
		return
	}
	m.mu.Lock()
	if observe := m.observe.Load(); observe != nil {
		m.mu.Unlock()
		(*observe)(sent)
		return
	}
	if sent {
		m.sent++
	} else {
		m.received++
	}
	m.mu.Unlock()
}

// ServerStreamMessagesOf returns the relay of the stream served with ctx, or
// nil for a unary call.
func ServerStreamMessagesOf(ctx context.Context) *ServerStreamMessages {
	m, _ := ctx.Value(serverStreamMessagesKey{}).(*ServerStreamMessages)
	return m
}

// Observe attaches observe to m and reports whether it did. Only the first
// observer is attached.
func (m *ServerStreamMessages) Observe(observe func(sent bool)) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.observe.Load() != nil {
		return false
	}
	for ; m.received > 0; m.received-- {
		observe(false)
	}
	for ; m.sent > 0; m.sent-- {
		observe(true)
	}
	m.observe.Store(&observe)
	return true
}
