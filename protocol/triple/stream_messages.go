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

package triple

import (
	"context"
)

import (
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	tri "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol"
)

// streamMessageInterceptor relays the messages of each stream that the server
// serves to the provider's filters. Unary calls pass through unchanged.
type streamMessageInterceptor struct{}

func (streamMessageInterceptor) WrapUnary(next tri.UnaryFunc) tri.UnaryFunc { return next }

func (streamMessageInterceptor) WrapUnaryHandler(next tri.UnaryHandlerFunc) tri.UnaryHandlerFunc {
	return next
}

func (streamMessageInterceptor) WrapStreamingClient(next tri.StreamingClientFunc) tri.StreamingClientFunc {
	return next
}

func (streamMessageInterceptor) WrapStreamingHandler(next tri.StreamingHandlerFunc) tri.StreamingHandlerFunc {
	return func(ctx context.Context, conn tri.StreamingHandlerConn) error {
		ctx, messages := base.WithServerStreamMessages(ctx)
		return next(ctx, &messageObservedHandlerConn{StreamingHandlerConn: conn, messages: messages})
	}
}

type messageObservedHandlerConn struct {
	tri.StreamingHandlerConn
	messages *base.ServerStreamMessages
}

func (c *messageObservedHandlerConn) Send(msg any) error {
	err := c.StreamingHandlerConn.Send(msg)
	// Sending nil only flushes the response headers.
	if err == nil && msg != nil {
		c.messages.Record(true)
	}
	return err
}

func (c *messageObservedHandlerConn) Receive(msg any) error {
	err := c.StreamingHandlerConn.Receive(msg)
	if err == nil {
		c.messages.Record(false)
	}
	return err
}
