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
	"context"
)

import (
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	tri "dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol"
)

// A successful streaming invocation returns an open stream. Selection ends
// the losing attempts, but only the caller or the stream can end the winner.
func startStreamForks(ctx context.Context, inv base.Invocation, providers []base.Invoker, results chan<- forkResult) func(*forkInvocation) {
	cancels := make(map[*forkInvocation]context.CancelFunc, len(providers))
	selected := make(chan struct{})
	var winner *forkInvocation
	for _, provider := range providers {
		fork := cloneForFork(inv)
		attempt, cancel := context.WithCancel(ctx)
		cancels[fork] = cancel
		attempt, _ = base.WatchStream(attempt, fork.invocation, func(error) { cancel() })
		go func() {
			res := provider.Invoke(attempt, fork.invocation)
			failed := res == nil || res.Error() != nil
			if failed {
				cancel()
			}
			results <- forkResult{res: res, fork: fork}

			// Only successful attempts need to wait for the winner.
			// Closing selected publishes it even to late arrivals.
			if !failed {
				<-selected
				if fork == winner {
					return
				}
			}
			if res != nil {
				closeUnusedStream(res.Result())
			}
		}()
	}
	return func(kept *forkInvocation) {
		winner = kept
		for fork, cancel := range cancels {
			if fork != winner {
				cancel()
			}
		}
		close(selected)
	}
}

// Cancellation stops transport work. Closing the response also releases
// the codec lease that the caller would normally release on receive or close.
func closeUnusedStream(value any) {
	stream, ok := value.(interface {
		Conn() (tri.StreamingClientConn, error)
	})
	if !ok {
		return
	}
	if conn, err := stream.Conn(); err == nil && conn != nil {
		_ = conn.CloseResponse()
	}
}
