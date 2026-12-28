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

package rpcerror

import (
	"context"
	"sync"
)

// serviceErrorRecorder holds the service-error mark of one provider request.
//
// A provider can fail a call in two ways that Dubbo Java tells apart on the
// Dubbo protocol. A framework failure raised before the application result
// exists, such as an execute limit rejection (Java throws it out of the
// filter chain), is written as a SERVICE_ERROR response, which consumers
// retry as a network failure. A failure returned as the result, such as an
// application exception or a TPS rejection, is written as an OK response
// with an exception payload, which consumers do not retry. dubbo-go filters
// always return results, so a filter that fails a call the first way says so
// with RecordServiceError.
//
// The recorder is bound to the provider invocation. The context also reaches
// the application and every downstream call it makes, and a filter on such a
// call (execute can be configured on a reference) must not mark the enclosing
// request. The invoker URL cannot tell the two apart, because a consumer
// invoker built from a registry keeps the provider URL's parameters.
type serviceErrorRecorder struct {
	mu         sync.Mutex
	invocation any
	marked     bool
}

type serviceErrorKey struct{}

// WithServiceErrorRecorder prepares the context of the provider request that
// serves invocation for RecordServiceError. The returned function reports
// whether a filter marked the request's failure as a service error. Protocols
// that encode the difference call it after the filter chain returns.
// invocation must be a non-nil pointer; otherwise nothing can be recorded.
func WithServiceErrorRecorder(ctx context.Context, invocation any) (context.Context, func() bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	r := &serviceErrorRecorder{}
	if validInvocationIdentity(invocation) {
		r.invocation = invocation
	}
	return context.WithValue(ctx, serviceErrorKey{}, r), r.isMarked
}

func (r *serviceErrorRecorder) isMarked() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.marked
}

// RecordServiceError marks the failure a provider filter returns for
// invocation as a service error. It does nothing unless ctx carries a recorder
// bound to this exact invocation, and it does not change the returned result.
func RecordServiceError(ctx context.Context, invocation any) {
	r := serviceErrorRecorderFrom(ctx)
	if r == nil || !validInvocationIdentity(invocation) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.invocation != nil && r.invocation == invocation {
		r.marked = true
	}
}

// rebindServiceErrorRecorder moves the recorder to the invocation a generic
// filter builds from the one it was bound to.
func rebindServiceErrorRecorder(ctx context.Context, oldInvocation, newInvocation any) {
	r := serviceErrorRecorderFrom(ctx)
	if r == nil || !validInvocationIdentity(oldInvocation) || !validInvocationIdentity(newInvocation) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.invocation == oldInvocation {
		r.invocation = newInvocation
	}
}

func serviceErrorRecorderFrom(ctx context.Context) *serviceErrorRecorder {
	if ctx == nil {
		return nil
	}
	r, _ := ctx.Value(serviceErrorKey{}).(*serviceErrorRecorder)
	return r
}
