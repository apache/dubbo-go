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

package probestart

import (
	"testing"
)

func TestDoRunsOnce(t *testing.T) {
	Reset()
	t.Cleanup(Reset)
	runs := 0
	if !Do(func() { runs++ }) {
		t.Fatal("the first start should run")
	}
	if Do(func() { runs++ }) {
		t.Fatal("a later start should not run")
	}
	if runs != 1 {
		t.Fatalf("expected 1 run, got %d", runs)
	}
	Reset()
	if !Do(func() { runs++ }) || runs != 2 {
		t.Fatalf("a start after Reset should run, runs=%d", runs)
	}
}
