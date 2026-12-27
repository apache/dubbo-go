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
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

import (
	triple "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol"
	"dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol/internal/assert"
	pingv1 "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol/internal/gen/proto/connect/ping/v1"
)

// cancelProbe is a bidi handler that reports when it has the first message
// and how its context ended.
type cancelProbe struct {
	received chan struct{}
	ended    chan error
}

func newCancelProbe() *cancelProbe {
	return &cancelProbe{received: make(chan struct{}), ended: make(chan error, 1)}
}

// handle receives one message and, if respond is set, answers it. It then
// stops reading, so the consumer's later request data waits for flow control.
func (p *cancelProbe) handle(respond bool) func(context.Context, *triple.BidiStream) error {
	return func(ctx context.Context, stream *triple.BidiStream) error {
		if err := stream.Receive(&pingv1.CumSumRequest{}); err != nil {
			p.ended <- err
			return err
		}
		if respond {
			if err := stream.Send(&pingv1.CumSumResponse{Sum: 1}); err != nil {
				p.ended <- err
				return err
			}
		}
		close(p.received)
		select {
		case <-ctx.Done():
			p.ended <- ctx.Err()
		case <-time.After(5 * time.Second):
			p.ended <- nil
		}
		return ctx.Err()
	}
}

// TestCancelEndsServerStream covers a consumer that ends a bidi stream only by
// canceling its context, without closing either side: the server handler must
// see the cancellation.
func TestCancelEndsServerStream(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		// respond makes the server send its response headers and a message
		// before the consumer cancels.
		respond bool
		// upload sends a message larger than the HTTP/2 flow-control window,
		// which the server never reads, before canceling.
		upload bool
	}{
		{name: "before the response"},
		{name: "after the first response", respond: true},
		{name: "while request data waits for flow control", respond: true, upload: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			probe := newCancelProbe()
			mux := http.NewServeMux()
			mux.Handle("/ping.v1.PingService/CumSum",
				triple.NewBidiStreamHandler("/ping.v1.PingService/CumSum", probe.handle(test.respond)))
			server := httptest.NewUnstartedServer(mux)
			server.EnableHTTP2 = true
			server.StartTLS()
			t.Cleanup(server.Close)
			client := triple.NewClient(server.Client(), server.URL+"/ping.v1.PingService", triple.WithoutWriteBuffering())

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			stream, err := client.CallBidiStream(ctx, "CumSum")
			assert.Nil(t, err)
			assert.Nil(t, stream.Send(&pingv1.CumSumRequest{Number: 1}))
			<-probe.received
			if test.respond {
				assert.Nil(t, stream.Receive(&pingv1.CumSumResponse{}))
			}
			uploadDone := make(chan error, 1)
			if test.upload {
				go func() {
					uploadDone <- stream.Send(&pingv1.PingRequest{Text: strings.Repeat("x", 16<<20)})
				}()
				time.Sleep(100 * time.Millisecond)
			}
			cancel()
			select {
			case err := <-probe.ended:
				assert.True(t, errors.Is(err, context.Canceled), assert.Sprintf("the handler ended with %v", err))
			case <-time.After(3 * time.Second):
				t.Fatal("the handler did not see the cancellation")
			}
			if test.upload {
				select {
				case err := <-uploadDone:
					assert.Equal(t, triple.CodeOf(err), triple.CodeCanceled)
				case <-time.After(3 * time.Second):
					t.Fatal("the blocked Send did not return after the cancellation")
				}
			}
		})
	}
}
