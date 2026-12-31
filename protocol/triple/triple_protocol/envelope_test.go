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
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

import (
	"github.com/quic-go/quic-go/http3"
)

import (
	"dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol/internal/assert"
)

func TestEnvelopeRead(t *testing.T) {
	t.Parallel()

	prefixes := [5]byte{}
	payload := []byte(`{"number": 42}`)
	binary.BigEndian.PutUint32(prefixes[1:5], uint32(len(payload)))

	buf := &bytes.Buffer{}
	buf.Write(prefixes[:])
	buf.Write(payload)

	t.Run("full", func(t *testing.T) {
		t.Parallel()
		env := &envelope{Data: &bytes.Buffer{}}
		rdr := envelopeReader{
			reader: bytes.NewReader(buf.Bytes()),
		}
		assert.Nil(t, rdr.Read(env))
		assert.Equal(t, payload, env.Data.Bytes())
	})
	t.Run("byteByByte", func(t *testing.T) {
		t.Parallel()
		env := &envelope{Data: &bytes.Buffer{}}
		rdr := envelopeReader{
			reader: byteByByteReader{
				reader: bytes.NewReader(buf.Bytes()),
			},
		}
		assert.Nil(t, rdr.Read(env))
		assert.Equal(t, payload, env.Data.Bytes())
	})
	t.Run("chunkedAndZeroRead", func(t *testing.T) {
		t.Parallel()
		env := &envelope{Data: &bytes.Buffer{}}
		rdr := envelopeReader{
			reader: &scriptedReader{
				steps: []readStep{
					{data: buf.Bytes()[:5]},
					{n: 0, hasN: true, err: nil},
					{data: buf.Bytes()[5:10]},
					{data: buf.Bytes()[10:]},
				},
			},
		}
		assert.Nil(t, rdr.Read(env))
		assert.Equal(t, payload, env.Data.Bytes())
	})
}

// byteByByteReader is test reader that reads a single byte at a time.
type byteByByteReader struct {
	reader io.ByteReader
}

func (b byteByByteReader) Read(data []byte) (int, error) {
	if len(data) == 0 {
		return 0, nil
	}
	next, err := b.reader.ReadByte()
	if err != nil {
		return 0, err
	}
	data[0] = next
	return 1, nil
}

// midMessageErrorReader returns err once the data before it has been read.
type midMessageErrorReader struct{ err error }

func (r midMessageErrorReader) Read([]byte) (int, error) { return 0, r.err }

// midMessageErrorWriter accepts limit bytes, then fails every write with err.
type midMessageErrorWriter struct {
	limit int
	err   error
}

func (w *midMessageErrorWriter) Write(p []byte) (int, error) {
	if len(p) > w.limit {
		n := w.limit
		w.limit = 0
		return n, w.err
	}
	w.limit -= len(p)
	return len(p), nil
}

// TestEnvelopeKeepsCodedErrorMidMessage covers a call whose context ends while
// a message is half read or half written: its code must survive.
func TestEnvelopeKeepsCodedErrorMidMessage(t *testing.T) {
	t.Parallel()
	canceled := NewError(CodeCanceled, context.Canceled)

	prefix := [5]byte{}
	binary.BigEndian.PutUint32(prefix[1:5], 10)
	rdr := envelopeReader{reader: io.MultiReader(bytes.NewReader(append(prefix[:], 1, 2, 3)), midMessageErrorReader{err: canceled})}
	assert.Equal(t, CodeOf(rdr.Read(&envelope{Data: &bytes.Buffer{}})), CodeCanceled)

	w := envelopeWriter{writer: &midMessageErrorWriter{limit: 5, err: canceled}}
	assert.Equal(t, CodeOf(w.write(&envelope{Data: bytes.NewBufferString("payload")})), CodeCanceled)
}

// failingReader returns data, then err.
type failingReader struct {
	data []byte
	err  error
}

func (r *failingReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, r.err
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

// TestEnvelopeReadErrorAfterContextEnds covers a read cut off because the call
// ended, such as a peer resetting the stream: it is reported with the
// context's code, while the same failure on a live call keeps its code.
func TestEnvelopeReadErrorAfterContextEnds(t *testing.T) {
	t.Parallel()
	reset := errors.New("stream error: stream ID 5; CANCEL")
	prefix := make([]byte, 5)
	binary.BigEndian.PutUint32(prefix[1:], 10)

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	expired, cancelExpired := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelExpired()

	body := append(append([]byte{}, prefix...), 1, 2)
	peerCanceledH3 := &http3.Error{Remote: true, ErrorCode: http3.ErrCodeRequestCanceled}
	localCanceledH3 := &http3.Error{ErrorCode: http3.ErrCodeRequestCanceled}

	for _, test := range []struct {
		name    string
		ctx     context.Context
		data    []byte
		readMax int
		err     error
		want    Code
	}{
		{"prefix, live", context.Background(), nil, 0, reset, CodeInvalidArgument},
		{"prefix, canceled", canceled, nil, 0, reset, CodeCanceled},
		{"prefix, deadline", expired, nil, 0, reset, CodeDeadlineExceeded},
		{"body, live", context.Background(), body, 0, reset, CodeUnknown},
		{"body, canceled", canceled, body, 0, reset, CodeCanceled},
		{"oversized body, canceled", canceled, body, 1, reset, CodeCanceled},
		{"http3 request canceled by peer", context.Background(), nil, 0, peerCanceledH3, CodeCanceled},
		{"http3 request canceled locally", context.Background(), nil, 0, localCanceledH3, CodeInvalidArgument},
		// The client side leaves ctx unset and keeps its codes.
		{"client, prefix", nil, nil, 0, reset, CodeInvalidArgument},
		{"client, body", nil, body, 0, reset, CodeUnknown},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			reader := envelopeReader{
				ctx:          test.ctx,
				reader:       &failingReader{data: test.data, err: test.err},
				bufferPool:   newBufferPool(),
				readMaxBytes: test.readMax,
			}
			err := reader.Read(&envelope{Data: &bytes.Buffer{}})
			assert.Equal(t, CodeOf(err), test.want)
			assert.ErrorIs(t, err, test.err)
		})
	}
}

func TestEnvelopeWriteCoalescesOnlySmallMessages(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		size   int
		writes []int
	}{
		{size: 16 << 10, writes: []int{envelopePrefixSize + 16<<10}},
		{size: maxCoalescedMessage, writes: []int{envelopePrefixSize + maxCoalescedMessage}},
		{size: maxCoalescedMessage + 1, writes: []int{envelopePrefixSize, maxCoalescedMessage + 1}},
	} {
		var out bytes.Buffer
		counter := &writeCounter{inner: &out}
		writer := &envelopeWriter{writer: counter, bufferPool: newBufferPool()}
		message := bytes.Repeat([]byte{'m'}, tc.size)
		assert.Nil(t, writer.Write(&envelope{Data: bytes.NewBuffer(message)}))
		assert.Equal(t, counter.sizes, tc.writes)
		assert.Equal(t, int(binary.BigEndian.Uint32(out.Bytes()[1:envelopePrefixSize])), tc.size)
		assert.Equal(t, out.Bytes()[envelopePrefixSize:], message)
	}
}

// appendFunc is a marshalAppender made of a function.
type appendFunc func(dst []byte, message any) ([]byte, error)

func (f appendFunc) MarshalAppend(dst []byte, message any) ([]byte, error) { return f(dst, message) }

func TestMarshalToPoolRejectsLostHeadroom(t *testing.T) {
	t.Parallel()
	pool := newBufferPool()
	keeps := appendFunc(func(dst []byte, _ any) ([]byte, error) { return append(dst, "msg"...), nil })
	buffer, err := marshalToPool(pool, keeps, nil, envelopePrefixSize)
	assert.Nil(t, err)
	assert.Equal(t, buffer.Bytes(), append(make([]byte, envelopePrefixSize), "msg"...))

	for name, appender := range map[string]appendFunc{
		"ignores dst": func([]byte, any) ([]byte, error) { return []byte("a whole message"), nil },
		"too short":   func([]byte, any) ([]byte, error) { return []byte{}, nil },
	} {
		_, err := marshalToPool(pool, appender, nil, envelopePrefixSize)
		assert.NotNil(t, err, assert.Sprintf("%s", name))
		assert.Equal(t, err.Code(), CodeInternal, assert.Sprintf("%s", name))
	}
}

// partialWriter writes at most limit bytes of each Write, then returns err.
type partialWriter struct {
	limit int
	err   error
}

func (w *partialWriter) Write(p []byte) (int, error) {
	if len(p) > w.limit {
		return w.limit, w.err
	}
	return len(p), nil
}

func TestEnvelopeWriteReportsPartialWrites(t *testing.T) {
	t.Parallel()
	message := bytes.Repeat([]byte{'m'}, 64)
	for _, tc := range []struct {
		name  string
		limit int
		err   error
		want  string
	}{
		{name: "short write without an error", limit: envelopePrefixSize + 63, want: "write message: short write"},
		{name: "message write fails", limit: envelopePrefixSize + 10, err: io.ErrClosedPipe, want: "write message: io: read/write on closed pipe"},
		{name: "prefix write fails", limit: 0, err: io.ErrClosedPipe, want: "write envelope: io: read/write on closed pipe"},
		{name: "prefix cut short", limit: 2, err: io.ErrClosedPipe, want: "write envelope: io: read/write on closed pipe"},
	} {
		writer := &envelopeWriter{writer: &partialWriter{limit: tc.limit, err: tc.err}, bufferPool: newBufferPool()}
		err := writer.Write(&envelope{Data: bytes.NewBuffer(message)})
		if assert.NotNil(t, err, assert.Sprintf("%s", tc.name)) {
			assert.Equal(t, err.Code(), CodeUnknown, assert.Sprintf("%s", tc.name))
			assert.Equal(t, err.Message(), tc.want, assert.Sprintf("%s", tc.name))
		}
	}
}

type readStep struct {
	data []byte
	n    int
	hasN bool
	err  error
}

type scriptedReader struct {
	steps []readStep
	idx   int
}

func (r *scriptedReader) Read(p []byte) (int, error) {
	if r.idx >= len(r.steps) {
		return 0, io.EOF
	}
	step := r.steps[r.idx]
	r.idx++
	if step.hasN {
		return step.n, step.err
	}
	n := copy(p, step.data)
	return n, step.err
}

func encodeTestFrame(payload []byte) []byte {
	frame := make([]byte, envelopePrefixSize+len(payload))
	binary.BigEndian.PutUint32(frame[1:envelopePrefixSize], uint32(len(payload)))
	copy(frame[envelopePrefixSize:], payload)
	return frame
}

func TestEnvelopeReadReusesSufficientCapacity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		size    int
		initCap int
	}{
		{name: "1KiB exact", size: 1024, initCap: 1024},
		{name: "1MiB exact", size: 1024 * 1024, initCap: 1024 * 1024},
		{name: "less than 512B headroom", size: 1024, initCap: 1024 + 128},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			payload := bytes.Repeat([]byte{42}, tc.size)
			frame := encodeTestFrame(payload)
			buf := bytes.NewBuffer(make([]byte, 0, tc.initCap))
			env := &envelope{Data: buf}
			rdr := envelopeReader{reader: bytes.NewReader(frame)}
			assert.Nil(t, rdr.Read(env))
			assert.Equal(t, buf.Bytes(), payload)
			assert.Equal(t, buf.Cap(), tc.initCap)
		})
	}
}

func TestEnvelopeReadGrowsWhenNeeded(t *testing.T) {
	t.Parallel()
	payload := bytes.Repeat([]byte{'a'}, 4096)
	frame := encodeTestFrame(payload)
	buf := bytes.NewBuffer(make([]byte, 0, 16))
	env := &envelope{Data: buf}
	rdr := envelopeReader{reader: bytes.NewReader(frame)}
	assert.Nil(t, rdr.Read(env))
	assert.Equal(t, buf.Bytes(), payload)
}

func TestEnvelopeReadResumesAfterPartialEOF(t *testing.T) {
	t.Parallel()
	payload := []byte("hello-partial-eof")
	prefix := make([]byte, envelopePrefixSize)
	binary.BigEndian.PutUint32(prefix[1:], uint32(len(payload)))
	rdr := envelopeReader{
		reader: &scriptedReader{
			steps: []readStep{
				{data: prefix},
				{data: payload[:5], err: io.EOF},
				{data: payload[5:]},
			},
		},
	}
	env := &envelope{Data: &bytes.Buffer{}}
	assert.Nil(t, rdr.Read(env))
	assert.Equal(t, env.Data.Bytes(), payload)
}

func TestEnvelopeReadPreservesFollowingFrame(t *testing.T) {
	t.Parallel()
	first := []byte("first-frame")
	second := []byte("second-frame-payload")
	stream := append(encodeTestFrame(first), encodeTestFrame(second)...)
	rdr := envelopeReader{reader: bytes.NewReader(stream)}

	env1 := &envelope{Data: bytes.NewBuffer(make([]byte, 0, 1024))}
	assert.Nil(t, rdr.Read(env1))
	assert.Equal(t, env1.Data.Bytes(), first)

	env2 := &envelope{Data: &bytes.Buffer{}}
	assert.Nil(t, rdr.Read(env2))
	assert.Equal(t, env2.Data.Bytes(), second)
}

func TestEnvelopeReadRejectsTruncatedPayload(t *testing.T) {
	t.Parallel()
	prefix := make([]byte, envelopePrefixSize)
	binary.BigEndian.PutUint32(prefix[1:], 10)
	rdr := envelopeReader{
		reader: &scriptedReader{
			steps: []readStep{
				{data: prefix},
				{data: []byte{1, 2, 3, 4}},
				{n: 0, hasN: true, err: io.EOF},
			},
		},
	}
	err := rdr.Read(&envelope{Data: &bytes.Buffer{}})
	if assert.NotNil(t, err) {
		assert.Equal(t, err.Code(), CodeInvalidArgument)
		assert.True(t, strings.Contains(err.Message(), "promised 10 bytes in enveloped message, got 4 bytes"))
	}
}

func TestEnvelopeReadFinalBytesWithError(t *testing.T) {
	t.Parallel()
	payload := []byte("exact")
	prefix := make([]byte, envelopePrefixSize)
	binary.BigEndian.PutUint32(prefix[1:], uint32(len(payload)))
	for _, finalErr := range []error{io.EOF, errors.New("trailing error")} {
		env := &envelope{Data: bytes.NewBuffer(make([]byte, 0, len(payload)))}
		rdr := envelopeReader{
			reader: &scriptedReader{
				steps: []readStep{
					{data: prefix},
					{data: payload, err: finalErr},
				},
			},
		}
		assert.Nil(t, rdr.Read(env))
		assert.Equal(t, env.Data.Bytes(), payload)
		assert.Equal(t, env.Data.Cap(), len(payload))
	}

	partialErr := errors.New("mid stream failure")
	env := &envelope{Data: &bytes.Buffer{}}
	rdr := envelopeReader{
		reader: &scriptedReader{
			steps: []readStep{
				{data: prefix},
				{data: payload[:2], err: partialErr},
			},
		},
	}
	err := rdr.Read(env)
	if assert.NotNil(t, err) {
		assert.Equal(t, err.Code(), CodeUnknown)
		assert.ErrorIs(t, err, partialErr)
	}
	assert.Equal(t, env.Data.Bytes(), payload[:2])
}

func TestEnvelopeReadPreservesReadErrors(t *testing.T) {
	t.Parallel()
	prefix := make([]byte, envelopePrefixSize)
	binary.BigEndian.PutUint32(prefix[1:], 8)

	plainErr := errors.New("io failure")
	protoErr := NewError(CodeInternal, errors.New("coded failure"))
	maxErr := &http.MaxBytesError{Limit: 4}

	for _, tc := range []struct {
		name      string
		err       error
		code      Code
		wrapCheck bool
		wantMsg   string
	}{
		{name: "ordinary", err: plainErr, code: CodeUnknown, wrapCheck: true},
		{name: "protocol", err: protoErr, code: CodeInternal, wrapCheck: true},
		{name: "maxbytes", err: maxErr, code: CodeResourceExhausted, wantMsg: "read 8 byte message: exceeded 4 byte http.MaxBytesReader limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := &envelope{Data: &bytes.Buffer{}}
			rdr := envelopeReader{
				reader: &scriptedReader{
					steps: []readStep{
						{data: prefix},
						{data: []byte("ab"), err: tc.err},
					},
				},
			}
			err := rdr.Read(env)
			if assert.NotNil(t, err) {
				assert.Equal(t, err.Code(), tc.code)
				if tc.wrapCheck {
					assert.ErrorIs(t, err, tc.err)
				}
				if tc.wantMsg != "" {
					assert.True(t, strings.Contains(err.Message(), tc.wantMsg))
				}
			}
			assert.Equal(t, env.Data.Bytes(), []byte("ab"))
		})
	}
}

func TestEnvelopeReadPreservesPeerEndedError(t *testing.T) {
	t.Parallel()
	prefix := make([]byte, envelopePrefixSize)
	binary.BigEndian.PutUint32(prefix[1:], 8)
	streamErr := errors.New("stream reset")

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	expiredCtx, expireCancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer expireCancel()
	h3Canceled := &http3.Error{Remote: true, ErrorCode: http3.ErrCodeRequestCanceled}

	for _, tc := range []struct {
		name string
		ctx  context.Context
		err  error
		want Code
	}{
		{name: "canceled context", ctx: canceledCtx, err: streamErr, want: CodeCanceled},
		{name: "expired deadline", ctx: expiredCtx, err: streamErr, want: CodeDeadlineExceeded},
		{name: "http3 remote cancel", ctx: context.Background(), err: h3Canceled, want: CodeCanceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := &envelope{Data: &bytes.Buffer{}}
			rdr := envelopeReader{
				ctx: tc.ctx,
				reader: &scriptedReader{
					steps: []readStep{
						{data: prefix},
						{data: []byte("ab"), err: tc.err},
					},
				},
			}
			err := rdr.Read(env)
			if assert.NotNil(t, err) {
				assert.Equal(t, err.Code(), tc.want)
				assert.ErrorIs(t, err, tc.err)
			}
		})
	}
}

func TestEnvelopeReadHandlesEmptyAndOversizedFrames(t *testing.T) {
	t.Parallel()
	empty := encodeTestFrame(nil)
	sr := &scriptedReader{
		steps: []readStep{
			{data: empty},
			{err: errors.New("unexpected body read")},
		},
	}
	rdr := envelopeReader{
		reader:       sr,
		readMaxBytes: 10,
	}
	env1 := &envelope{Data: &bytes.Buffer{}}
	assert.Nil(t, rdr.Read(env1))
	assert.Equal(t, env1.Data.Len(), 0)
	assert.Equal(t, sr.idx, 1)

	oversized := encodeTestFrame(bytes.Repeat([]byte{'x'}, 12))
	next := encodeTestFrame([]byte("ok"))
	rdr2 := envelopeReader{
		reader:       bytes.NewReader(append(oversized, next...)),
		readMaxBytes: 10,
	}
	err := rdr2.Read(&envelope{Data: &bytes.Buffer{}})
	if assert.NotNil(t, err) {
		assert.Equal(t, err.Code(), CodeResourceExhausted)
	}
	env2 := &envelope{Data: &bytes.Buffer{}}
	assert.Nil(t, rdr2.Read(env2))
	assert.Equal(t, env2.Data.Bytes(), []byte("ok"))
}

func TestEnvelopeReadRejectsInvalidReadCount(t *testing.T) {
	t.Parallel()
	prefix := make([]byte, envelopePrefixSize)
	binary.BigEndian.PutUint32(prefix[1:], 4)
	for _, invalidN := range []int{-1, 5} {
		env := &envelope{Data: &bytes.Buffer{}}
		rdr := envelopeReader{
			reader: &scriptedReader{
				steps: []readStep{
					{data: prefix},
					{n: invalidN, hasN: true},
				},
			},
		}
		didPanic := false
		func() {
			defer func() {
				if recover() != nil {
					didPanic = true
				}
			}()
			_ = rdr.Read(env)
		}()
		assert.True(t, didPanic)
		assert.Equal(t, env.Data.Len(), 0)
	}
}
