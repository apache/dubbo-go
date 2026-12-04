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

package triple_protocol_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

import (
	triple "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol"
	"dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol/internal/assert"
	pingv1 "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol/internal/gen/proto/connect/ping/v1"
)

// TestHandlerReceiveAfterPeerResetIsCanceled covers a consumer that resets a
// bidi stream while the provider waits in Receive: the provider must see
// Canceled, not a protocol error.
func TestHandlerReceiveAfterPeerResetIsCanceled(t *testing.T) {
	t.Parallel()
	received := make(chan error, 1)
	mux := http.NewServeMux()
	mux.Handle("/ping.v1.PingService/CumSum", triple.NewBidiStreamHandler("/ping.v1.PingService/CumSum",
		func(_ context.Context, stream *triple.BidiStream) error {
			if err := stream.Receive(&pingv1.CumSumRequest{}); err != nil {
				return err
			}
			if err := stream.Send(&pingv1.CumSumResponse{Sum: 1}); err != nil {
				return err
			}
			err := stream.Receive(&pingv1.CumSumRequest{})
			received <- err
			return err
		}))
	server := httptest.NewUnstartedServer(mux)
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)
	client := triple.NewClient(server.Client(), server.URL+"/ping.v1.PingService")

	stream, err := client.CallBidiStream(t.Context(), "CumSum")
	assert.Nil(t, err)
	assert.Nil(t, stream.Send(&pingv1.CumSumRequest{Number: 1}))
	assert.Nil(t, stream.Receive(&pingv1.CumSumResponse{}))
	// Closing the response side of an open stream resets it.
	assert.Nil(t, stream.CloseResponse())

	select {
	case err := <-received:
		assert.Equal(t, triple.CodeOf(err), triple.CodeCanceled, assert.Sprintf("provider Receive error: %v", err))
	case <-time.After(3 * time.Second):
		t.Fatal("the provider never saw the reset")
	}
}
