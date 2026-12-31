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

package harness

import (
	"context"
	"strconv"
	"time"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common/constant"
)

const (
	// HeaderDelayMs instructs the E2E provider fixture to sleep before responding.
	HeaderDelayMs = "x-e2e-delay-ms"
	// HeaderStatusCode instructs the E2E provider fixture to return a Triple error code
	// (for example "invalid_argument", "unavailable", "internal").
	HeaderStatusCode = "x-e2e-status-code"
	// HeaderErrorMsg specifies the error message returned alongside HeaderStatusCode.
	HeaderErrorMsg = "x-e2e-error-msg"
	// HeaderPrefix marks custom headers that the provider fixture echoes back in EchoResponse.Headers.
	HeaderPrefix = "x-e2e-"
)

// WithAttachments merges string attachments into context for dubbo-go RPC invocations.
func WithAttachments(ctx context.Context, kvs map[string]string) context.Context {
	attachments := make(map[string]any, len(kvs))
	if existing, ok := ctx.Value(constant.AttachmentKey).(map[string]any); ok {
		for k, v := range existing {
			attachments[k] = v
		}
	}
	for k, v := range kvs {
		attachments[k] = v
	}
	return context.WithValue(ctx, constant.AttachmentKey, attachments)
}

// WithInjectedDelay attaches a provider-side processing delay to the outgoing RPC context.
func WithInjectedDelay(ctx context.Context, d time.Duration) context.Context {
	return WithAttachments(ctx, map[string]string{
		HeaderDelayMs: strconv.FormatInt(d.Milliseconds(), 10),
	})
}

// WithInjectedError attaches a provider-side Triple status error to the outgoing RPC context.
func WithInjectedError(ctx context.Context, code, msg string) context.Context {
	return WithAttachments(ctx, map[string]string{
		HeaderStatusCode: code,
		HeaderErrorMsg:   msg,
	})
}
