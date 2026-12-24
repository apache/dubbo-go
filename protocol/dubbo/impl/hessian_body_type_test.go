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

package impl

import (
	"testing"
)

import (
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common/constant"
)

func TestBuildServerSidePackageBodyRejectsWrongTypes(t *testing.T) {
	cases := map[string][]any{
		"path":       {"2.0.2", int32(1), "", "m", "", []any{}, map[string]any{}},
		"args":       {"2.0.2", "p", "", "m", "", "x", map[string]any{}},
		"attachment": {"2.0.2", "p", "", "m", "", []any{}, map[string]any{constant.GroupKey: int32(1)}},
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			pkg := &DubboPackage{Body: body}
			require.Error(t, buildServerSidePackageBody(pkg))
		})
	}
}
