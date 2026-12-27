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

package limiter

import (
	"net/url"
	"testing"
)

import (
	"github.com/modern-go/concurrent"

	"github.com/stretchr/testify/assert"

	"go.uber.org/mock/gomock"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/filter"
	"dubbo.apache.org/dubbo-go/v3/filter/tps/strategy"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
)

func TestMethodServiceTpsLimiterImplIsAllowableOnlyServiceLevel(t *testing.T) {
	methodName := "hello"
	invoc := invocation.NewRPCInvocation(methodName, []any{"OK"}, make(map[string]any))

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	invokeUrl := common.NewURLWithOptions(
		common.WithParams(url.Values{}),
		common.WithParamsValue(constant.InterfaceKey, methodName),
		common.WithParamsValue(constant.TPSLimitRateKey, "20"),
		common.WithParamsValue(constant.TPSLimitIntervalKey, "60000"))

	mockStrategyImpl := strategy.NewMockTpsLimitStrategy(ctrl)
	mockStrategyImpl.EXPECT().IsAllowable().Return(true).Times(1)

	setDefaultTestStrategy(t, &mockStrategyCreator{
		rate:     20,
		interval: 60000,
		t:        t,
		strategy: mockStrategyImpl,
	})

	limiter := newTestLimiter()
	result := limiter.IsAllowable(invokeUrl, invoc)
	assert.True(t, result)
}

func TestMethodServiceTpsLimiterImplIsAllowableNoConfig(t *testing.T) {
	methodName := "hello1"
	invoc := invocation.NewRPCInvocation(methodName, []any{"OK"}, make(map[string]any))
	// ctrl := gomock.NewController(t)
	// defer ctrl.Finish()

	invokeUrl := common.NewURLWithOptions(
		common.WithParams(url.Values{}),
		common.WithParamsValue(constant.InterfaceKey, methodName),
		common.WithParamsValue(constant.TPSLimitRateKey, ""))

	limiter := newTestLimiter()
	result := limiter.IsAllowable(invokeUrl, invoc)
	assert.True(t, result)
}

func TestMethodServiceTpsLimiterImplIsAllowableMethodLevelOverride(t *testing.T) {
	methodName := "hello2"
	methodConfigPrefix := "methods." + methodName + "."
	invoc := invocation.NewRPCInvocation(methodName, []any{"OK"}, make(map[string]any))
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	invokeUrl := common.NewURLWithOptions(
		common.WithParams(url.Values{}),
		common.WithParamsValue(constant.InterfaceKey, methodName),
		common.WithParamsValue(constant.TPSLimitRateKey, "20"),
		common.WithParamsValue(constant.TPSLimitIntervalKey, "3000"),
		common.WithParamsValue(constant.TPSLimitStrategyKey, "invalid"),
		common.WithParamsValue(methodConfigPrefix+constant.TPSLimitRateKey, "40"),
		common.WithParamsValue(methodConfigPrefix+constant.TPSLimitIntervalKey, "7000"),
		common.WithParamsValue(methodConfigPrefix+constant.TPSLimitStrategyKey, "default"),
	)

	mockStrategyImpl := strategy.NewMockTpsLimitStrategy(ctrl)
	mockStrategyImpl.EXPECT().IsAllowable().Return(true).Times(1)

	setDefaultTestStrategy(t, &mockStrategyCreator{
		rate:     40,
		interval: 7000,
		t:        t,
		strategy: mockStrategyImpl,
	})

	limiter := newTestLimiter()
	result := limiter.IsAllowable(invokeUrl, invoc)
	assert.True(t, result)
}

func TestMethodServiceTpsLimiterImplIsAllowableBothMethodAndService(t *testing.T) {
	methodName := "hello3"
	methodConfigPrefix := "methods." + methodName + "."
	invoc := invocation.NewRPCInvocation(methodName, []any{"OK"}, make(map[string]any))
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	invokeUrl := common.NewURLWithOptions(
		common.WithParams(url.Values{}),
		common.WithParamsValue(constant.InterfaceKey, methodName),
		common.WithParamsValue(constant.TPSLimitRateKey, "20"),
		common.WithParamsValue(constant.TPSLimitIntervalKey, "3000"),
		common.WithParamsValue(methodConfigPrefix+constant.TPSLimitRateKey, "40"),
	)

	mockStrategyImpl := strategy.NewMockTpsLimitStrategy(ctrl)
	mockStrategyImpl.EXPECT().IsAllowable().Return(true).Times(1)

	setDefaultTestStrategy(t, &mockStrategyCreator{
		rate:     40,
		interval: 3000,
		t:        t,
		strategy: mockStrategyImpl,
	})

	limiter := newTestLimiter()
	result := limiter.IsAllowable(invokeUrl, invoc)
	assert.True(t, result)
}

// TestMethodServiceTpsLimiterImplIsAllowableRateWithoutInterval covers a rate
// configured without an interval: the limiter applies the rate per 60 seconds,
// the default interval of Dubbo Java, instead of switching itself off.
func TestMethodServiceTpsLimiterImplIsAllowableRateWithoutInterval(t *testing.T) {
	for _, test := range []struct {
		name   string
		params []common.Option
	}{
		{"service level", []common.Option{
			common.WithParamsValue(constant.InterfaceKey, "rateWithoutInterval"),
			common.WithParamsValue(constant.TPSLimitRateKey, "20"),
		}},
		{"method level", []common.Option{
			common.WithParamsValue(constant.InterfaceKey, "methodRateWithoutInterval"),
			common.WithParamsValue("methods.hello."+constant.TPSLimitRateKey, "20"),
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockStrategyImpl := strategy.NewMockTpsLimitStrategy(ctrl)
			mockStrategyImpl.EXPECT().IsAllowable().Return(false).Times(1)
			setDefaultTestStrategy(t, &mockStrategyCreator{
				rate:     20,
				interval: 60000,
				t:        t,
				strategy: mockStrategyImpl,
			})

			invokeURL := common.NewURLWithOptions(append([]common.Option{common.WithParams(url.Values{})}, test.params...)...)
			invoc := invocation.NewRPCInvocation("hello", []any{"OK"}, make(map[string]any))
			assert.False(t, newTestLimiter().IsAllowable(invokeURL, invoc))
		})
	}
}

// TestMethodServiceTpsLimiterImplIsAllowableRateNotPositive covers rates of 0
// and below: as in Dubbo Java, the target is unlimited, so no strategy is
// created or consulted.
func TestMethodServiceTpsLimiterImplIsAllowableRateNotPositive(t *testing.T) {
	for _, rate := range []string{"0", "-1"} {
		t.Run("rate="+rate, func(t *testing.T) {
			setDefaultTestStrategy(t, failingStrategyCreator{t})
			invokeURL := common.NewURLWithOptions(
				common.WithParams(url.Values{}),
				common.WithParamsValue(constant.InterfaceKey, "rateNotPositive"),
				common.WithParamsValue(constant.TPSLimitRateKey, rate))
			invoc := invocation.NewRPCInvocation("hello", []any{"OK"}, make(map[string]any))
			assert.True(t, newTestLimiter().IsAllowable(invokeURL, invoc))
		})
	}
}

// newTestLimiter returns a limiter with its own state, so a test does not see
// strategies cached by another test or by an earlier run with -count.
func newTestLimiter() filter.TpsLimiter {
	return &MethodServiceTpsLimiter{tpsState: concurrent.NewMap()}
}

// setDefaultTestStrategy registers creator as the default TPS strategy for the
// rest of the test and restores the previous one afterwards.
func setDefaultTestStrategy(t *testing.T, creator filter.TpsLimitStrategyCreator) {
	t.Helper()
	previous, err := extension.GetTpsLimitStrategyCreator(constant.DefaultKey)
	extension.SetTpsLimitStrategy(constant.DefaultKey, creator)
	t.Cleanup(func() {
		if err == nil {
			extension.SetTpsLimitStrategy(constant.DefaultKey, previous)
		}
	})
}

type failingStrategyCreator struct{ t *testing.T }

func (c failingStrategyCreator) Create(rate int, interval int) filter.TpsLimitStrategy {
	c.t.Fatalf("no strategy expected, got rate=%d interval=%d", rate, interval)
	return nil
}

type mockStrategyCreator struct {
	rate     int
	interval int
	t        *testing.T
	strategy filter.TpsLimitStrategy
}

func (creator *mockStrategyCreator) Create(rate int, interval int) filter.TpsLimitStrategy {
	assert.Equal(creator.t, creator.rate, rate)
	assert.Equal(creator.t, creator.interval, interval)
	return creator.strategy
}
