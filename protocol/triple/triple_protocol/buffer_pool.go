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

package triple_protocol

import (
	"bytes"
	"fmt"
	"sync"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common/rpcerror"
)

const (
	initialBufferSize    = 512
	maxRecycleBufferSize = 8 * 1024 * 1024 // Don't recycle buffers larger than this.
)

type bufferPool struct {
	sync.Pool
}

func newBufferPool() *bufferPool {
	return &bufferPool{
		Pool: sync.Pool{
			New: func() any {
				return bytes.NewBuffer(make([]byte, 0, initialBufferSize))
			},
		},
	}
}

func (b *bufferPool) Get() *bytes.Buffer {
	if buf, ok := b.Pool.Get().(*bytes.Buffer); ok {
		return buf
	}
	return bytes.NewBuffer(make([]byte, 0, initialBufferSize))
}

func (b *bufferPool) Put(buffer *bytes.Buffer) {
	if buffer.Cap() > maxRecycleBufferSize {
		return
	}
	buffer.Reset()
	b.Pool.Put(buffer)
}

// marshalToPool serializes message with appender into a *bytes.Buffer drawn
// from pool and returns it. The message starts after headroom bytes, which
// the caller fills in later, such as with an envelope prefix. If the pooled
// array is too small and the appender grows the slice, the larger array is
// swapped in so it can be recycled once the caller returns the buffer. On
// failure the buffer is put back and a CodeInternal error is returned. An
// appender that visibly drops the headroom it was given also fails; see
// keptHeadroom for the limits of that check.
func marshalToPool(pool *bufferPool, appender marshalAppender, message any, headroom int) (*bytes.Buffer, *Error) {
	buffer := pool.Get()
	buffer.Grow(headroom)
	dst := buffer.AvailableBuffer()[:headroom]
	clear(dst)
	raw, err := appender.MarshalAppend(dst, message)
	if err == nil && !keptHeadroom(raw, headroom) {
		err = fmt.Errorf("%T.MarshalAppend did not keep the %d bytes already in the destination", appender, headroom)
	}
	if err != nil {
		pool.Put(buffer)
		return nil, errorf(CodeInternal, "marshal message: %w", rpcerror.Mark(err, rpcerror.Codec))
	}
	// Adopt the bytes the appender wrote, in the pooled array or in the larger
	// one it grew into.
	*buffer = *bytes.NewBuffer(raw)
	return buffer, nil
}

// keptHeadroom reports whether raw still starts with the headroom zero bytes
// that marshalToPool passed to the appender. It is a best-effort check of the
// MarshalAppend contract: an appender that ignores dst and returns bytes that
// happen to start with as many zeros passes it.
func keptHeadroom(raw []byte, headroom int) bool {
	if len(raw) < headroom {
		return false
	}
	for _, b := range raw[:headroom] {
		if b != 0 {
			return false
		}
	}
	return true
}
