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
	"io"
	"testing"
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
