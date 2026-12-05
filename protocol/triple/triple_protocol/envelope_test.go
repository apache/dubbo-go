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
	t.Run("emptyReadThenByteByByte", func(t *testing.T) {
		t.Parallel()
		source := byteByByteReader{reader: bytes.NewReader(payload)}
		emptyRead := true
		rdr := envelopeReader{reader: io.MultiReader(bytes.NewReader(prefixes[:]), envelopeReadFunc(func(p []byte) (int, error) {
			if emptyRead {
				emptyRead = false
				return 0, nil
			}
			return source.Read(p)
		}))}
		env := &envelope{Data: &bytes.Buffer{}}

		assert.Nil(t, rdr.Read(env))
		assert.Equal(t, env.Data.Bytes(), payload)
		assert.False(t, emptyRead)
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
