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

package getty

import (
	"context"
	"sync"
	"testing"
	"time"
)

import (
	getty "github.com/apache/dubbo-getty"

	"github.com/opentracing/opentracing-go"
	"github.com/opentracing/opentracing-go/mocktracer"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
	"dubbo.apache.org/dubbo-go/v3/remoting"
)

// test rebuild the ctx
func TestRebuildCtx(t *testing.T) {
	opentracing.SetGlobalTracer(mocktracer.New())
	attach := make(map[string]any, 10)
	attach[constant.VersionKey] = "1.0"
	attach[constant.GroupKey] = "MyGroup"
	inv := invocation.NewRPCInvocation("MethodName", []any{"OK", "Hello"}, attach)

	// attachment doesn't contains any tracing key-value pair,
	ctx := rebuildCtx(inv)
	assert.NotNil(t, ctx)
	assert.Nil(t, ctx.Value(constant.TracingRemoteSpanCtx))

	span, ctx := opentracing.StartSpanFromContext(ctx, "Test-Client")
	assert.NotNil(t, ctx)
	err := injectTraceCtx(span, inv)
	require.NoError(t, err)

	// rebuild the context success
	inv = invocation.NewRPCInvocation("MethodName", []any{"OK", "Hello"}, attach)
	ctx = rebuildCtx(inv)
	span.Finish()
	assert.NotNil(t, ctx)
	assert.NotNil(t, ctx.Value(constant.TracingRemoteSpanCtx))
}

// rebuildCtx rebuild the context by attachment.
// Once we decided to transfer more context's key-value, we should change this.
// now we only support rebuild the tracing context
func rebuildCtx(inv *invocation.RPCInvocation) context.Context {
	ctx := context.WithValue(context.Background(), constant.DubboCtxKey("attachment"), inv.Attachments())

	// actually, if user do not use any opentracing framework, the err will not be nil.
	spanCtx, err := opentracing.GlobalTracer().Extract(opentracing.TextMap,
		opentracing.TextMapCarrier(filterContext(inv.Attachments())))
	if err == nil {
		ctx = context.WithValue(ctx, constant.TracingRemoteSpanCtx, spanCtx)
	}
	return ctx
}

// mockServerSession embeds getty.Session and overrides only the methods reached by
// OnMessage/OnCron/bindRequestContext. GetActive returns the zero time so OnCron always
// sees a timeout. The attribute store mirrors getty: per-session lock, discarded on Close.
type mockServerSession struct {
	getty.Session
	mu    sync.RWMutex
	attrs map[any]any
}

func (s *mockServerSession) Stat() string { return "mock-session" }

func (s *mockServerSession) GetActive() time.Time { return time.Time{} }

func (s *mockServerSession) WritePkg(any, time.Duration) (int, int, error) { return 0, 0, nil }

func (s *mockServerSession) SetAttribute(key, value any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.attrs == nil {
		s.attrs = make(map[any]any)
	}
	s.attrs[key] = value
}

func (s *mockServerSession) GetAttribute(key any) any {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.attrs[key]
}

func (s *mockServerSession) Close() {
	s.mu.Lock()
	s.attrs = nil
	s.mu.Unlock()
}

// TestRpcServerHandlerConcurrentReqNum guards reqNum against lost updates and data
// races: OnMessage increments it atomically outside the lock, OnCron reads it atomically.
func TestRpcServerHandlerConcurrentReqNum(t *testing.T) {
	// zero sessionTimeout sends OnCron down the timeout branch, the only reader of reqNum
	h := NewRpcServerHandler(1, 0, &Server{})
	session := &mockServerSession{}
	require.NoError(t, h.OnOpen(session))
	h.rwlock.RLock()
	rs := h.sessionMap[session]
	h.rwlock.RUnlock()
	require.NotNil(t, rs)

	pkg := &remoting.DecodeResult{IsRequest: true, Result: &remoting.Request{Event: true}}
	var wg sync.WaitGroup
	for range 100 {
		wg.Go(func() {
			h.OnMessage(session, pkg)
		})
	}
	wg.Wait()
	assert.Equal(t, int32(100), rs.GetReqNum())

	// OnCron releases the timed-out session mid-flight, so the count is only bounded;
	// the real check here is that -race reports nothing.
	for range 100 {
		wg.Go(func() {
			h.OnMessage(session, pkg)
		})
	}
	wg.Go(func() {
		h.OnCron(session)
	})
	wg.Wait()
	assert.LessOrEqual(t, rs.GetReqNum(), int32(200))
}

// TestRpcServerHandlerBindRequestContext covers the session states a request can
// observe: live (ctx usable), released (ctx canceled), closed (attribute gone).
func TestRpcServerHandlerBindRequestContext(t *testing.T) {
	h := NewRpcServerHandler(1, 0, &Server{})
	session := &mockServerSession{}
	require.NoError(t, h.OnOpen(session))
	invoc := invocation.NewRPCInvocation("method", nil, nil)

	cancel := h.bindRequestContext(session, invoc)
	require.NoError(t, invoc.Context().Err())
	cancel()

	h.releaseSession(session)
	cancel = h.bindRequestContext(session, invoc)
	require.ErrorIs(t, invoc.Context().Err(), context.Canceled)
	cancel()

	session.Close()
	cancel = h.bindRequestContext(session, invoc)
	require.ErrorIs(t, invoc.Context().Err(), context.Canceled)
	cancel()
}
