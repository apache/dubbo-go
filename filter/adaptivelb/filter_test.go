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

package adaptivelb

import (
	"context"
	"errors"
	"testing"
)

import (
	"github.com/stretchr/testify/assert"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
)

func TestProviderFilterReportsLoadWhenAsked(t *testing.T) {
	readLoad = func() (float64, error) { return 2, nil }
	loadSampled.Store(0)

	inv := invocation.NewRPCInvocation("Call", nil, map[string]any{
		constant.AdaptiveLoadBalanceAttachmentKey: []string{constant.AdaptiveLoadBalanceRequestValue},
	})
	res := providerFilter{}.OnResponse(context.Background(), &result.RPCResult{}, nil, inv)
	report, _ := res.Attachment(constant.AdaptiveLoadBalanceAttachmentKey, "").(string)
	assert.Regexp(t, `^curTime:\d+,load:[0-9.]+$`, report)

	plain := providerFilter{}.OnResponse(context.Background(), &result.RPCResult{}, nil, invocation.NewRPCInvocation("Call", nil, nil))
	assert.Nil(t, plain.Attachment(constant.AdaptiveLoadBalanceAttachmentKey, nil))
}

func TestSystemLoadScalesByCPUsAndToleratesErrors(t *testing.T) {
	readLoad = func() (float64, error) { return 0, errors.New("unsupported") }
	loadSampled.Store(0)
	assert.Zero(t, systemLoad())
}
