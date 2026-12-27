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

package base_test

import (
	"context"
	"testing"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
)

func TestStreamMessageObserver(t *testing.T) {
	inv := invocation.NewRPCInvocation("Call", nil, nil)
	assert.Nil(t, base.StreamMessageObserver(context.Background(), inv))

	var got []string
	ctx := base.ObserveStreamMessages(context.Background(), inv, func(sent bool) {
		got = append(got, direction("outer", sent))
	})
	assert.Nil(t, base.StreamMessageObserver(ctx, invocation.NewRPCInvocation("Other", nil, nil)),
		"another invocation must not observe the messages")

	base.StreamMessageObserver(ctx, inv)(true)
	assert.Equal(t, []string{"outer sent"}, got)

	got = nil
	ctx = base.ObserveStreamMessages(ctx, inv, func(sent bool) {
		got = append(got, direction("inner", sent))
	})
	base.StreamMessageObserver(ctx, inv)(false)
	assert.Equal(t, []string{"inner received", "outer received"}, got)
}

func TestStreamMessageObserverIgnoresValueInvocation(t *testing.T) {
	inv := messageValueInvocation{Invocation: invocation.NewRPCInvocation("Call", nil, nil)}
	ctx := base.ObserveStreamMessages(context.Background(), inv, func(bool) {})
	assert.Nil(t, base.StreamMessageObserver(ctx, inv))
}

func TestServerStreamMessages(t *testing.T) {
	assert.Nil(t, base.ServerStreamMessagesOf(context.Background()), "a unary call has no relay")

	ctx, messages := base.WithServerStreamMessages(context.Background())
	require.Same(t, messages, base.ServerStreamMessagesOf(ctx))

	// The request of a server streaming call arrives before any filter runs.
	messages.Record(false)
	var got []string
	require.True(t, messages.Observe(func(sent bool) { got = append(got, direction("first", sent)) }))
	assert.Equal(t, []string{"first received"}, got, "earlier messages are replayed on attach")

	assert.False(t, messages.Observe(func(sent bool) { got = append(got, direction("second", sent)) }),
		"only the first observer is attached")
	messages.Record(true)
	messages.Record(false)
	assert.Equal(t, []string{"first received", "first sent", "first received"}, got)
}

// messageValueInvocation has no identity of its own.
type messageValueInvocation struct{ base.Invocation }

func direction(name string, sent bool) string {
	if sent {
		return name + " sent"
	}
	return name + " received"
}
