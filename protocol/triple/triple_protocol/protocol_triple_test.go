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
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

import (
	"google.golang.org/protobuf/types/known/durationpb"
)

import (
	"dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol/internal/assert"
)

func TestTripleErrorDetailMarshaling(t *testing.T) {
	t.Parallel()
	detail, err := NewErrorDetail(durationpb.New(time.Second))
	assert.Nil(t, err)
	data, err := json.Marshal((*tripleWireDetail)(detail))
	assert.Nil(t, err)
	t.Logf("marshaled error detail: %s", string(data))

	var unmarshaled tripleWireDetail
	assert.Nil(t, json.Unmarshal(data, &unmarshaled))
	assert.Equal(t, unmarshaled.wireJSON, string(data))
	assert.Equal(t, unmarshaled.pb, detail.pb)
}

func TestTripleErrorDetailMarshalingNoDescriptor(t *testing.T) {
	t.Parallel()
	raw := `{"type":"acme.user.v1.User","value":"DEADBF",` +
		`"debug":{"@type":"acme.user.v1.User","email":"someone@triple.build"}}`
	var detail tripleWireDetail
	assert.Nil(t, json.Unmarshal([]byte(raw), &detail))
	assert.Equal(t, detail.pb.TypeUrl, defaultAnyResolverPrefix+"acme.user.v1.User")

	_, err := (*ErrorDetail)(&detail).Value()
	assert.NotNil(t, err)
	assert.True(t, strings.HasSuffix(err.Error(), "not found"))

	encoded, err := json.Marshal(&detail)
	assert.Nil(t, err)
	assert.Equal(t, string(encoded), raw)
}

// TestTripleUnaryReadErrorAfterContextEnds covers a Triple unary request body
// cut off because the call ended, such as a consumer canceling or dropping the
// connection: it is reported with the context's code, while the same failure
// on a live call keeps its code.
func TestTripleUnaryReadErrorAfterContextEnds(t *testing.T) {
	t.Parallel()
	disconnected := errors.New("client disconnected")

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	expired, cancelExpired := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelExpired()

	for _, test := range []struct {
		name    string
		ctx     context.Context
		readMax int
		want    Code
	}{
		{"live", context.Background(), 0, CodeUnknown},
		{"canceled", canceled, 0, CodeCanceled},
		{"deadline", expired, 0, CodeDeadlineExceeded},
		{"oversized, canceled", canceled, 1, CodeCanceled},
		// The client side leaves ctx unset and keeps its codes.
		{"client", nil, 0, CodeUnknown},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			unmarshaler := tripleUnaryUnmarshaler{
				ctx:          test.ctx,
				reader:       &failingReader{data: []byte("{}"), err: disconnected},
				bufferPool:   newBufferPool(),
				readMaxBytes: test.readMax,
			}
			var message map[string]any
			err := unmarshaler.UnmarshalFunc(&message, json.Unmarshal)
			assert.Equal(t, CodeOf(err), test.want)
			assert.ErrorIs(t, err, disconnected)
		})
	}
}
