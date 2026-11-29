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
	"io"
	"sync"
)

// defaultStreamWriteBufSize is the capacity of a bufferedPipe. It matches the
// gRPC-Go default write buffer size: large enough to batch small, high-rate
// messages together, small enough to bound how much a sender can run ahead of
// the transport.
const defaultStreamWriteBufSize = 32 << 10 // 32 KiB

// bufferedPipe is the request body of a duplexHTTPCall when write buffering
// is on. It works like io.Pipe, except that a write copies into a bounded
// buffer and returns without waiting for the reader, and a read takes
// everything buffered so far.
//
// The HTTP transport reads the request body in its own goroutine. A message
// written while that goroutine is idle is handed to it at once, and messages
// written while it is still sending earlier data go out together on its next
// read. Senders therefore never wait for a batch to fill, and a burst of small
// messages still costs one transport write per batch instead of one per
// message. A write blocks only while the buffer is full, so flow control on
// the stream still holds senders back. A write at least as large as the
// buffer skips it: after the buffered bytes, the reader reads straight from
// the caller's slice, as with io.Pipe.
type bufferedPipe struct {
	// wrMu serializes writes, so a write split across several buffer fills
	// is never interleaved with another write, and a clean close waits for a
	// write in progress.
	wrMu sync.Mutex

	mu sync.Mutex
	// cond is broadcast on every change to the buffer or to the closed state.
	cond sync.Cond
	buf  []byte // allocated on the first non-empty write
	r, w int    // buffered bytes are buf[r:w]
	// direct is the unread rest of a large write handed to the reader.
	direct []byte
	// werr is set when the write side closes. Reads return io.EOF once the
	// buffer drains; any other error is returned at once.
	werr error
	// rerr is set when the read side closes; writes fail with it.
	rerr error
}

func newBufferedPipe() (*bufferedPipeReader, *bufferedPipeWriter) {
	p := &bufferedPipe{}
	p.cond.L = &p.mu
	return &bufferedPipeReader{p}, &bufferedPipeWriter{p}
}

func (p *bufferedPipe) write(b []byte) (int, error) {
	p.wrMu.Lock()
	defer p.wrMu.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()

	if len(b) >= defaultStreamWriteBufSize {
		return p.handOffLocked(b)
	}
	n := 0
	for {
		if p.werr != nil {
			return n, io.ErrClosedPipe
		}
		if p.rerr != nil {
			return n, p.rerr
		}
		if len(b) == 0 {
			return n, nil
		}
		if p.buf == nil {
			p.buf = make([]byte, defaultStreamWriteBufSize)
		}
		if p.w == len(p.buf) && p.r > 0 {
			p.w = copy(p.buf, p.buf[p.r:p.w])
			p.r = 0
		}
		if p.w == len(p.buf) {
			p.cond.Wait()
			continue
		}
		c := copy(p.buf[p.w:], b)
		p.w += c
		n += c
		b = b[c:]
		p.cond.Broadcast()
	}
}

// handOffLocked lets the reader read b directly after the buffered bytes,
// and waits until it has read all of b or the pipe closes.
func (p *bufferedPipe) handOffLocked(b []byte) (int, error) {
	rest := b
	if p.werr == nil && p.rerr == nil {
		p.direct = b
		p.cond.Broadcast()
		for len(p.direct) > 0 && p.werr == nil && p.rerr == nil {
			p.cond.Wait()
		}
		rest, p.direct = p.direct, nil
	}
	n := len(b) - len(rest)
	switch {
	case len(rest) == 0:
		return n, nil
	case p.werr != nil:
		return n, io.ErrClosedPipe
	default:
		return n, p.rerr
	}
}

func (p *bufferedPipe) read(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	for {
		if p.rerr != nil {
			return 0, io.ErrClosedPipe
		}
		if p.werr != nil && p.werr != io.EOF {
			return 0, p.werr
		}
		if p.r < p.w {
			n := copy(b, p.buf[p.r:p.w])
			p.r += n
			if p.r == p.w {
				p.r, p.w = 0, 0
			}
			p.cond.Broadcast()
			return n, nil
		}
		if len(p.direct) > 0 {
			n := copy(b, p.direct)
			p.direct = p.direct[n:]
			p.cond.Broadcast()
			return n, nil
		}
		if p.werr != nil {
			return 0, p.werr
		}
		p.cond.Wait()
	}
}

func (p *bufferedPipe) closeWrite(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.werr != nil {
		return
	}
	p.werr = err
	p.cond.Broadcast()
}

func (p *bufferedPipe) closeRead(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.rerr != nil {
		return
	}
	if err == nil {
		err = io.ErrClosedPipe
	}
	p.rerr = err
	p.r, p.w = 0, 0
	p.cond.Broadcast()
}

// bufferedPipeReader is the read half of a bufferedPipe, handed to net/http
// as the request body.
type bufferedPipeReader struct {
	p *bufferedPipe
}

// Read waits until data is buffered or the write side closes, then returns as
// much buffered data as fits in b.
func (r *bufferedPipeReader) Read(b []byte) (int, error) {
	return r.p.read(b)
}

// Close discards buffered data; later and blocked writes fail with
// io.ErrClosedPipe.
func (r *bufferedPipeReader) Close() error {
	r.p.closeRead(nil)
	return nil
}

// bufferedPipeWriter is the write half of a bufferedPipe.
type bufferedPipeWriter struct {
	p *bufferedPipe
}

// Write copies b into the buffer, blocking only while the buffer is full.
// After the write side closes it fails with io.ErrClosedPipe.
func (w *bufferedPipeWriter) Write(b []byte) (int, error) {
	return w.p.write(b)
}

// Close closes the write side once a write in progress has finished. The
// reader gets the buffered data and then io.EOF.
func (w *bufferedPipeWriter) Close() error {
	w.p.wrMu.Lock()
	defer w.p.wrMu.Unlock()
	w.p.closeWrite(io.EOF)
	return nil
}

// CloseWithError closes the write side without waiting for a write in
// progress, which then fails with io.ErrClosedPipe. The reader gets err at
// once, or the buffered data and then io.EOF if err is nil.
func (w *bufferedPipeWriter) CloseWithError(err error) error {
	if err == nil {
		err = io.EOF
	}
	w.p.closeWrite(err)
	return nil
}
