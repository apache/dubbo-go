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

package condition

import "testing"

func TestRandDestIncludesLastDestinationAtBoundary(t *testing.T) {
	sets := newDestSets()
	first := &destination{weight: 1, matchRule: "first"}
	second := &destination{weight: 1, matchRule: "second"}
	sets.destinations = []*destination{first, second}
	sets.weightSum = 2

	counts := map[*destination]int{}
	for i := 0; i < 10000; i++ {
		got := sets.randDest()
		if got == nil {
			t.Fatal("randDest returned nil for positive weight sum")
		}
		counts[got]++
	}
	if counts[first] == 0 || counts[second] == 0 {
		t.Fatalf("randDest never selected both destinations: %v", counts)
	}
}
