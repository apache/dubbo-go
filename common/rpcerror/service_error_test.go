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

package rpcerror

import (
	"context"
	"sync"
	"testing"
)

type serviceErrorTestKey struct{}

type testInvocation struct{ name string }

func TestServiceErrorRecorder(t *testing.T) {
	inv := &testInvocation{"provider"}
	ctx, marked := WithServiceErrorRecorder(context.Background(), inv)
	if marked() {
		t.Fatal("a fresh recorder must report no service error")
	}
	// Filters derive contexts; the mark must reach the recorder through them.
	RecordServiceError(context.WithValue(ctx, serviceErrorTestKey{}, "filter"), inv)
	if !marked() {
		t.Fatal("RecordServiceError on a derived context must reach the recorder")
	}
}

// A downstream call made with the provider request's context carries its own
// invocation and must not mark the enclosing request.
func TestRecordServiceErrorIgnoresOtherInvocations(t *testing.T) {
	provider := &testInvocation{"provider"}
	ctx, marked := WithServiceErrorRecorder(context.Background(), provider)
	RecordServiceError(ctx, &testInvocation{"provider"}) // equal value, other identity
	RecordServiceError(ctx, testInvocation{"provider"})  // not a pointer
	RecordServiceError(ctx, nil)
	if marked() {
		t.Fatal("only the bound invocation may mark the request")
	}

	unbound, unboundMarked := WithServiceErrorRecorder(context.Background(), testInvocation{"value"})
	RecordServiceError(unbound, &testInvocation{"value"})
	if unboundMarked() {
		t.Fatal("a recorder without a valid invocation must stay unmarked")
	}
}

// generic_service rebuilds the invocation and rebinds the observation; the
// recorder must follow, also when no observation is present.
func TestRebindObservationMovesServiceErrorRecorder(t *testing.T) {
	generic, rebuilt := &testInvocation{"$invoke"}, &testInvocation{"Greet"}
	ctx, marked := WithServiceErrorRecorder(context.Background(), generic)
	RebindObservation(ctx, generic, rebuilt)
	RecordServiceError(ctx, generic)
	if marked() {
		t.Fatal("the old invocation must not mark after a rebind")
	}
	RecordServiceError(ctx, rebuilt)
	if !marked() {
		t.Fatal("the rebuilt invocation must mark the request")
	}

	other, otherMarked := WithServiceErrorRecorder(context.Background(), rebuilt)
	RebindObservation(other, generic, &testInvocation{"unrelated"})
	RecordServiceError(other, rebuilt)
	if !otherMarked() {
		t.Fatal("an unrelated rebind must not move the recorder")
	}
}

// Concurrent provider requests each get their own recorder.
func TestServiceErrorRecorderIsPerRequest(t *testing.T) {
	const requests = 16
	marks := make([]func() bool, requests)
	var wg sync.WaitGroup
	for i := range requests {
		inv := &testInvocation{"provider"}
		ctx, marked := WithServiceErrorRecorder(context.Background(), inv)
		marks[i] = marked
		wg.Go(func() {
			if i%2 == 0 {
				RecordServiceError(ctx, inv)
			}
		})
	}
	wg.Wait()
	for i, marked := range marks {
		if marked() != (i%2 == 0) {
			t.Fatalf("request %d: marked=%v", i, marked())
		}
	}
}

func TestRecordServiceErrorWithoutRecorder(t *testing.T) {
	inv := &testInvocation{"provider"}
	RecordServiceError(context.Background(), inv)
	RecordServiceError(nil, inv)                      //nolint:staticcheck // a nil context must not panic
	RebindObservation(nil, inv, &testInvocation{"x"}) //nolint:staticcheck // a nil context must not panic
	ctx, marked := WithServiceErrorRecorder(nil, inv) //nolint:staticcheck // nil falls back to Background
	if ctx == nil || marked() {
		t.Fatal("a nil parent must yield a usable, unmarked context")
	}
}
