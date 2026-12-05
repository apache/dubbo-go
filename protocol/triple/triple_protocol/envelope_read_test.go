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
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"
)

import (
	"github.com/quic-go/quic-go/http3"
)

import (
	"dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol/internal/assert"
)

func TestEnvelopeReadReusesSufficientCapacity(t *testing.T) {
	t.Parallel()
	for _, size := range []int{1024, 1024 * 1024} {
		for _, spare := range []int{0, 1, bytes.MinRead - 1, bytes.MinRead} {
			t.Run(fmt.Sprintf("size=%d/spare=%d", size, spare), func(t *testing.T) {
				t.Parallel()
				payload := bytes.Repeat([]byte{0, 1, 42, 255}, size/4)
				backing := make([]byte, size+spare)
				env := &envelope{Data: bytes.NewBuffer(backing[:0])}
				rdr := envelopeReader{reader: bytes.NewReader(envelopeReadFrame(payload))}

				assert.Nil(t, rdr.Read(env))
				assert.True(t, bytes.Equal(env.Data.Bytes(), payload), assert.Sprintf("payload must match the complete frame body"))
				assert.Equal(t, env.Data.Cap(), len(backing), assert.Sprintf("sufficient capacity must not grow"))
				assert.True(t, &env.Data.Bytes()[0] == &backing[0], assert.Sprintf("must reuse the supplied backing array"))
				assert.Equal(t, env.Flags, uint8(flagEnvelopeCompressed))
			})
		}
	}
}

func TestEnvelopeReadGrowsWhenNeeded(t *testing.T) {
	t.Parallel()
	for _, capacity := range []int{0, 17} {
		t.Run(fmt.Sprint(capacity), func(t *testing.T) {
			t.Parallel()
			payload := bytes.Repeat([]byte{42}, 1024)
			env := &envelope{Data: bytes.NewBuffer(make([]byte, 0, capacity))}
			rdr := envelopeReader{reader: bytes.NewReader(envelopeReadFrame(payload))}

			assert.Nil(t, rdr.Read(env))
			assert.Equal(t, env.Data.Bytes(), payload)
			assert.True(t, env.Data.Cap() >= len(payload))
		})
	}
}

func TestEnvelopeReadResumesAfterPartialEOF(t *testing.T) {
	t.Parallel()
	for _, together := range []bool{false, true} {
		t.Run(fmt.Sprintf("dataWithEOF=%t", together), func(t *testing.T) {
			t.Parallel()
			frame := envelopeReadFrame([]byte("fragmented payload"))
			steps := []envelopeReadStep{{data: frame[:5]}}
			if together {
				steps = append(steps, envelopeReadStep{data: frame[5:8], err: io.EOF})
			} else {
				// CopyN counts progress made before a separate EOF as part of the
				// same chunk, so that EOF must not prevent resuming the frame.
				steps = append(steps, envelopeReadStep{data: frame[5:8]}, envelopeReadStep{err: io.EOF})
			}
			steps = append(steps, envelopeReadStep{data: frame[8:], err: io.EOF})
			rdr := envelopeReader{reader: &envelopeStepReader{steps: steps}}
			env := &envelope{Data: &bytes.Buffer{}}

			assert.Nil(t, rdr.Read(env))
			assert.Equal(t, env.Data.Bytes(), frame[5:])
		})
	}
}

func TestEnvelopeReadPreservesFollowingFrame(t *testing.T) {
	t.Parallel()
	first, second := []byte("first"), []byte("second")
	source := bytes.NewReader(append(envelopeReadFrame(first), envelopeReadFrame(second)...))
	rdr := envelopeReader{reader: source}
	env := &envelope{Data: &bytes.Buffer{}}

	assert.Nil(t, rdr.Read(env))
	assert.Equal(t, env.Data.Bytes(), first)
	assert.Equal(t, source.Len(), 5+len(second), assert.Sprintf("the next frame must remain unread"))
	env.Data.Reset()
	assert.Nil(t, rdr.Read(env))
	assert.Equal(t, env.Data.Bytes(), second)
	assert.Equal(t, source.Len(), 0)
	assert.ErrorIs(t, rdr.Read(&envelope{Data: &bytes.Buffer{}}), io.EOF)
}

func TestEnvelopeReadRejectsTruncatedPayload(t *testing.T) {
	t.Parallel()
	payload := []byte("payload")
	frame := envelopeReadFrame(payload)
	for _, got := range []int{0, 3, len(payload) - 1} {
		t.Run(fmt.Sprint(got), func(t *testing.T) {
			t.Parallel()
			env := &envelope{Data: &bytes.Buffer{}}
			rdr := envelopeReader{reader: bytes.NewReader(frame[:5+got])}
			err := rdr.Read(env)

			assert.Equal(t, CodeOf(err), CodeInvalidArgument)
			assert.Equal(t, err.Message(), fmt.Sprintf("protocol error: promised 7 bytes in enveloped message, got %d bytes", got))
			assert.Equal(t, env.Data.Bytes(), frame[5:5+got])
		})
	}
}

func TestEnvelopeReadFinalBytesWithError(t *testing.T) {
	t.Parallel()
	readErr := errors.New("read failed")
	for _, test := range []struct {
		name string
		err  error
	}{
		{"EOF", io.EOF},
		{"other", readErr},
	} {
		for _, complete := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/complete=%t", test.name, complete), func(t *testing.T) {
				t.Parallel()
				frame := envelopeReadFrame([]byte("payload"))
				data := frame[5:]
				if !complete {
					data = data[:3]
				}
				rdr := envelopeReader{reader: &envelopeStepReader{steps: []envelopeReadStep{
					{data: frame[:5]},
					{data: data, err: test.err},
				}}}
				env := &envelope{Data: &bytes.Buffer{}}
				err := rdr.Read(env)

				assert.Equal(t, env.Data.Bytes(), data)
				if complete {
					assert.Nil(t, err)
					assert.Equal(t, env.Flags, uint8(flagEnvelopeCompressed))
				} else if errors.Is(test.err, io.EOF) {
					assert.Equal(t, CodeOf(err), CodeInvalidArgument)
					assert.Equal(t, err.Message(), "protocol error: promised 7 bytes in enveloped message, got 3 bytes")
				} else {
					assert.Equal(t, CodeOf(err), CodeUnknown)
					assert.ErrorIs(t, err, readErr)
				}
			})
		}
	}
}

func TestEnvelopeReadPreservesReadErrors(t *testing.T) {
	t.Parallel()
	readErr := errors.New("read failed")
	codedErr := NewError(CodeUnavailable, readErr)
	for _, test := range []struct {
		name    string
		err     error
		code    Code
		message string
	}{
		{"ordinary", readErr, CodeUnknown, "read enveloped message: read failed"},
		{"coded", codedErr, CodeUnavailable, "read failed"},
		{"http limit", &http.MaxBytesError{Limit: 8}, CodeResourceExhausted, "read 7 byte message: exceeded 8 byte http.MaxBytesReader limit"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			frame := envelopeReadFrame([]byte("payload"))
			rdr := envelopeReader{reader: &envelopeStepReader{steps: []envelopeReadStep{
				{data: frame[:5]},
				{data: frame[5:8], err: test.err},
			}}}
			env := &envelope{Data: &bytes.Buffer{}}
			err := rdr.Read(env)

			assert.Equal(t, CodeOf(err), test.code)
			assert.Equal(t, err.Message(), test.message)
			assert.Equal(t, env.Data.Bytes(), frame[5:8])
			switch test.err {
			case codedErr:
				assert.True(t, err == codedErr, assert.Sprintf("preserve the original coded error"))
			case readErr:
				assert.ErrorIs(t, err, readErr)
			}
		})
	}
}

func TestEnvelopeReadPreservesPeerEndedError(t *testing.T) {
	t.Parallel()
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	expired, cancelExpired := context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer cancelExpired()
	readErr := errors.New("stream reset")
	for _, test := range []struct {
		name string
		ctx  context.Context
		err  error
		code Code
	}{
		{"canceled", canceled, readErr, CodeCanceled},
		{"deadline", expired, readErr, CodeDeadlineExceeded},
		{"http3 remote", context.Background(), &http3.Error{Remote: true, ErrorCode: http3.ErrCodeRequestCanceled}, CodeCanceled},
		{"http3 local", context.Background(), &http3.Error{ErrorCode: http3.ErrCodeRequestCanceled}, CodeUnknown},
		{"client", nil, readErr, CodeUnknown},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			frame := envelopeReadFrame([]byte("payload"))
			rdr := envelopeReader{ctx: test.ctx, reader: &envelopeStepReader{steps: []envelopeReadStep{
				{data: frame[:5]},
				{data: frame[5:8], err: test.err},
			}}}
			env := &envelope{Data: &bytes.Buffer{}}
			err := rdr.Read(env)

			assert.Equal(t, CodeOf(err), test.code)
			assert.ErrorIs(t, err, test.err)
			assert.Equal(t, env.Data.Bytes(), frame[5:8])
		})
	}
}

func TestEnvelopeReadHandlesEmptyAndOversizedFrames(t *testing.T) {
	t.Parallel()
	t.Run("empty", func(t *testing.T) {
		t.Parallel()
		source := &envelopeStepReader{steps: []envelopeReadStep{{data: envelopeReadFrame(nil)}}}
		env := &envelope{Data: &bytes.Buffer{}}
		rdr := envelopeReader{reader: source}

		assert.Nil(t, rdr.Read(env))
		assert.Equal(t, env.Data.Len(), 0)
		assert.Equal(t, env.Flags, uint8(flagEnvelopeCompressed))
		assert.Equal(t, source.reads, 1, assert.Sprintf("empty frames must not read a body"))
	})
	for _, limit := range []int{3, 4} {
		t.Run(fmt.Sprintf("limit=%d", limit), func(t *testing.T) {
			t.Parallel()
			payload := []byte("four")
			source := bytes.NewReader(append(envelopeReadFrame(payload), envelopeReadFrame([]byte("ok"))...))
			rdr := envelopeReader{reader: source, readMaxBytes: limit}
			env := &envelope{Data: &bytes.Buffer{}}
			err := rdr.Read(env)

			if limit < len(payload) {
				assert.Equal(t, CodeOf(err), CodeResourceExhausted)
				assert.Equal(t, err.Message(), "message size 4 is larger than configured max 3")
				assert.Equal(t, env.Data.Len(), 0)
				assert.Equal(t, env.Data.Cap(), 0, assert.Sprintf("rejected frames must not allocate a payload buffer"))
			} else {
				assert.Nil(t, err)
				assert.Equal(t, env.Data.Bytes(), payload)
			}
			assert.Equal(t, source.Len(), 7)
			env.Data.Reset()
			assert.Nil(t, rdr.Read(env))
			assert.Equal(t, env.Data.Bytes(), []byte("ok"))
			assert.Equal(t, source.Len(), 0)
		})
	}
}

func TestEnvelopeReadRejectsInvalidReadCount(t *testing.T) {
	t.Parallel()
	for _, count := range []int{-1, 1 << 20} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			t.Parallel()
			prefix := bytes.NewReader(envelopeReadFrame([]byte("payload"))[:5])
			rdr := envelopeReader{reader: envelopeReadFunc(func(p []byte) (int, error) {
				if prefix.Len() > 0 {
					return prefix.Read(p)
				}
				return count, nil
			})}
			env := &envelope{Data: &bytes.Buffer{}}

			assert.Panics(t, func() { rdr.Read(env) })
			assert.Equal(t, env.Data.Len(), 0, assert.Sprintf("invalid counts must not commit payload bytes"))
		})
	}
}

func envelopeReadFrame(payload []byte) []byte {
	frame := make([]byte, 5+len(payload))
	frame[0] = flagEnvelopeCompressed
	binary.BigEndian.PutUint32(frame[1:5], uint32(len(payload)))
	copy(frame[5:], payload)
	return frame
}

type envelopeReadStep struct {
	data []byte
	err  error
}

// envelopeStepReader returns each step's error with its final bytes, including
// zero-length steps. It implements only io.Reader to exercise the read loop.
type envelopeStepReader struct {
	steps []envelopeReadStep
	reads int
}

func (r *envelopeStepReader) Read(p []byte) (int, error) {
	r.reads++
	if len(r.steps) == 0 {
		return 0, io.EOF
	}
	step := &r.steps[0]
	n := copy(p, step.data)
	step.data = step.data[n:]
	if len(step.data) > 0 {
		return n, nil
	}
	err := step.err
	r.steps = r.steps[1:]
	return n, err
}

type envelopeReadFunc func([]byte) (int, error)

func (f envelopeReadFunc) Read(p []byte) (int, error) { return f(p) }
