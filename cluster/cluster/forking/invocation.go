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

package forking

import (
	"net/http"
	"reflect"
)

import (
	"google.golang.org/protobuf/proto"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	protocolbase "dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
)

type forkInvocation struct {
	invocation  protocolbase.Invocation
	origReply   any
	forkReply   any
	origHeader  *http.Header
	forkHeader  *http.Header
	origTrailer *http.Header
	forkTrailer *http.Header
}

type forkResult struct {
	res  result.Result
	fork *forkInvocation
}

// cloneForFork builds an isolated invocation copy for a single forked call so
// concurrent providers never share mutable attachments, attributes, reply
// buffers, or response metadata targets. It must be called on the caller's
// goroutine before spawning the fork.
func cloneForFork(orig protocolbase.Invocation) *forkInvocation {
	rpcInv, ok := orig.(*invocation.RPCInvocation)
	if !ok || rpcInv == nil {
		return &forkInvocation{invocation: orig}
	}

	cloned := rpcInv.Clone()
	fork := &forkInvocation{invocation: cloned}
	fork.isolateReply(cloned)
	fork.isolateHeaders(cloned)
	return fork
}

func (f *forkInvocation) isolateReply(inv *invocation.RPCInvocation) {
	raw := inv.ParameterRawValues()
	if origReply := inv.Reply(); origReply != nil {
		forkReply := newReplyClone(origReply)
		if forkReply == nil {
			return
		}
		f.origReply, f.forkReply = origReply, forkReply
		inv.SetReply(forkReply)
		if len(raw) > 0 && samePointerTarget(raw[len(raw)-1], origReply) {
			raw[len(raw)-1] = forkReply
		}
		return
	}
	if len(raw) < 2 {
		return
	}
	if callType, ok := inv.GetAttribute(constant.CallTypeKey); !ok || callType != constant.CallUnary {
		return
	}
	if forkReply := newReplyClone(raw[len(raw)-1]); forkReply != nil {
		f.origReply, f.forkReply = raw[len(raw)-1], forkReply
		raw[len(raw)-1] = forkReply
	}
}

func (f *forkInvocation) isolateHeaders(inv *invocation.RPCInvocation) {
	if h, ok := nonNilHeaderPtr(inv, constant.ResponseHeaderKey); ok {
		f.origHeader = h
		f.forkHeader = new(http.Header)
		inv.SetAttribute(constant.ResponseHeaderKey, f.forkHeader)
	}
	if t, ok := nonNilHeaderPtr(inv, constant.ResponseTrailerKey); ok {
		f.origTrailer = t
		f.forkTrailer = new(http.Header)
		inv.SetAttribute(constant.ResponseTrailerKey, f.forkTrailer)
	}
}

func nonNilHeaderPtr(inv *invocation.RPCInvocation, key string) (*http.Header, bool) {
	v, ok := inv.GetAttribute(key)
	if !ok {
		return nil, false
	}
	h, ok := v.(*http.Header)
	return h, ok && h != nil
}

// commit copies the winning fork's response metadata and reply back to the
// caller's targets. Losing or failed forks never call commit, so their writes
// stay confined to their own copies.
func (f *forkInvocation) commit(res result.Result) {
	if f.origHeader != nil && f.forkHeader != nil && *f.forkHeader != nil {
		*f.origHeader = *f.forkHeader
	}
	if f.origTrailer != nil && f.forkTrailer != nil && *f.forkTrailer != nil {
		*f.origTrailer = *f.forkTrailer
	}
	if f.origReply != nil && f.forkReply != nil {
		copyReply(f.origReply, f.forkReply)
		if res != nil && samePointerTarget(res.Result(), f.forkReply) {
			res.SetResult(f.origReply)
		}
	}
}

func newReplyClone(orig any) any {
	if orig == nil {
		return nil
	}
	rv := reflect.ValueOf(orig)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return nil
	}
	if msg, ok := orig.(proto.Message); ok {
		return msg.ProtoReflect().New().Interface()
	}
	return reflect.New(rv.Elem().Type()).Interface()
}

func copyReply(dst, src any) {
	if dstMsg, ok := dst.(proto.Message); ok {
		if srcMsg, ok := src.(proto.Message); ok {
			proto.Reset(dstMsg)
			proto.Merge(dstMsg, srcMsg)
			return
		}
	}
	reflect.ValueOf(dst).Elem().Set(reflect.ValueOf(src).Elem())
}

func samePointerTarget(a, b any) bool {
	if a == nil || b == nil {
		return false
	}
	va := reflect.ValueOf(a)
	vb := reflect.ValueOf(b)
	return va.Kind() == reflect.Pointer && vb.Kind() == reflect.Pointer &&
		va.Type() == vb.Type() && va.Pointer() == vb.Pointer()
}
