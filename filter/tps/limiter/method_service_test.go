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
	"strconv"
	"sync"
	"sync/atomic"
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

// TestMethodServiceTpsLimiterImplIsAllowableConfigChange covers settings that
// change at runtime, as they do after a dynamic override: each step sends 5
// calls with a new URL to the same limiter.
func TestMethodServiceTpsLimiterImplIsAllowableConfigChange(t *testing.T) {
	type step struct {
		params  map[string]string
		allowed int
	}
	const (
		rate           = constant.TPSLimitRateKey
		interval       = constant.TPSLimitIntervalKey
		strategyKey    = constant.TPSLimitStrategyKey
		methodRate     = "methods.hello." + constant.TPSLimitRateKey
		methodInterval = "methods.hello." + constant.TPSLimitIntervalKey
		methodStrategy = "methods.hello." + constant.TPSLimitStrategyKey
	)

	for _, test := range []struct {
		name  string
		steps []step
	}{
		{"same settings keep the counter", []step{
			{map[string]string{rate: "7"}, 5},
			{map[string]string{rate: "7"}, 2},
			{map[string]string{rate: "7"}, 0},
		}},
		{"service rate", []step{
			{map[string]string{rate: "1"}, 1},
			{map[string]string{rate: "3"}, 3},
			{map[string]string{rate: "2"}, 2},
			{map[string]string{rate: "2"}, 0},
		}},
		{"rate turned off and on", []step{
			{map[string]string{rate: "1"}, 1},
			{map[string]string{rate: "-1"}, 5},
			{map[string]string{rate: "0"}, 5},
			{map[string]string{}, 5},
			{map[string]string{rate: "2"}, 2},
		}},
		{"interval", []step{
			{map[string]string{rate: "1", interval: "60000"}, 1},
			{map[string]string{rate: "1", interval: "70000"}, 1},
			{map[string]string{rate: "1", interval: "70000"}, 0},
		}},
		{"strategy", []step{
			{map[string]string{rate: "1"}, 1},
			{map[string]string{rate: "1", strategyKey: "slidingWindow"}, 1},
			{map[string]string{rate: "1", strategyKey: "slidingWindow"}, 0},
		}},
		{"unknown strategy does not limit", []step{
			{map[string]string{rate: "1"}, 1},
			{map[string]string{rate: "1", strategyKey: "missing"}, 5},
			{map[string]string{rate: "1", strategyKey: "slidingWindow"}, 1},
		}},
		{"method settings", []step{
			{map[string]string{methodRate: "1"}, 1},
			{map[string]string{methodRate: "2"}, 2},
			{map[string]string{methodRate: "2", methodInterval: "70000"}, 2},
			{map[string]string{methodRate: "2", methodInterval: "70000", methodStrategy: "slidingWindow"}, 2},
			{map[string]string{methodRate: "-1"}, 5},
		}},
		{"service rate used by a method with its own interval", []step{
			{map[string]string{rate: "1", methodInterval: "70000"}, 1},
			{map[string]string{rate: "3", methodInterval: "70000"}, 3},
		}},
		{"calls with the previous settings do not reset the counters", []step{
			{map[string]string{rate: "1"}, 1},
			{map[string]string{rate: "2"}, 2},
			{map[string]string{rate: "1"}, 0},
			{map[string]string{rate: "2"}, 0},
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			limiter := newTestLimiter()
			invoc := invocation.NewRPCInvocation("hello", []any{"OK"}, make(map[string]any))
			for i, step := range test.steps {
				invokeURL := newConfigChangeURL(step.params)
				allowed := 0
				for range 5 {
					if limiter.IsAllowable(invokeURL, invoc) {
						allowed++
					}
				}
				assert.Equal(t, step.allowed, allowed, "step %d: %v", i, step.params)
			}
		})
	}
}

// TestMethodServiceTpsLimiterImplIsAllowableSharedServiceRate covers methods
// that only set a strategy: they still share the counter of the service.
func TestMethodServiceTpsLimiterImplIsAllowableSharedServiceRate(t *testing.T) {
	limiter := newTestLimiter()
	invokeURL := newConfigChangeURL(map[string]string{
		constant.TPSLimitRateKey:                    "4",
		"methods.a." + constant.TPSLimitStrategyKey: "slidingWindow",
		"methods.b." + constant.TPSLimitStrategyKey: "threadSafeFixedWindow",
	})

	allowed := 0
	for range 5 {
		for _, method := range []string{"a", "b", "c"} {
			invoc := invocation.NewRPCInvocation(method, []any{"OK"}, make(map[string]any))
			if limiter.IsAllowable(invokeURL, invoc) {
				allowed++
			}
		}
	}
	assert.Equal(t, 4, allowed)
}

// TestMethodServiceTpsLimiterImplIsAllowableConcurrentConfigChange lets calls
// with the old and the new rate race: each rate must get exactly one counter.
func TestMethodServiceTpsLimiterImplIsAllowableConcurrentConfigChange(t *testing.T) {
	limiter := newTestLimiter()
	invoc := invocation.NewRPCInvocation("hello", []any{"OK"}, make(map[string]any))
	rates := []int{50, 80}
	urls := make([]*common.URL, len(rates))
	for i, rate := range rates {
		urls[i] = newConfigChangeURL(map[string]string{
			constant.TPSLimitRateKey:     strconv.Itoa(rate),
			constant.TPSLimitStrategyKey: "threadSafeFixedWindow",
		})
	}

	allowed := make([]atomic.Int32, len(rates))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 16 {
		for i := range urls {
			wg.Go(func() {
				<-start
				for range 20 {
					if limiter.IsAllowable(urls[i], invoc) {
						allowed[i].Add(1)
					}
				}
			})
		}
	}
	close(start)
	wg.Wait()

	for i, rate := range rates {
		assert.Equal(t, int32(rate), allowed[i].Load(), "rate %d", rate)
	}
}

// TestMethodServiceTpsLimiterImplOldStatesAreDropped checks that a service whose
// settings change often does not collect a state for every old value.
func TestMethodServiceTpsLimiterImplOldStatesAreDropped(t *testing.T) {
	limiter := newTestLimiter().(*MethodServiceTpsLimiter)
	invoc := invocation.NewRPCInvocation("hello", []any{"OK"}, make(map[string]any))
	var invokeURL *common.URL
	for rate := 1; rate <= 10; rate++ {
		invokeURL = newConfigChangeURL(map[string]string{constant.TPSLimitRateKey: strconv.Itoa(rate)})
		assert.True(t, limiter.IsAllowable(invokeURL, invoc))
	}

	target, found := limiter.tpsState.Load(invokeURL.ServiceKey())
	assert.True(t, found)
	states := target.(*tpsLimitTarget).states.Load()
	assert.Equal(t, "10", states.current.config.rate)
	assert.Equal(t, "9", states.previous.config.rate)
}

func BenchmarkMethodServiceTpsLimiterIsAllowable(b *testing.B) {
	for _, bench := range []struct {
		name   string
		prefix string
	}{
		{"service level", ""},
		{"method level", "methods.hello."},
	} {
		b.Run(bench.name, func(b *testing.B) {
			limiter := newTestLimiter()
			invoc := invocation.NewRPCInvocation("hello", []any{"OK"}, make(map[string]any))
			invokeURL := newConfigChangeURL(map[string]string{
				bench.prefix + constant.TPSLimitRateKey:     "100",
				bench.prefix + constant.TPSLimitIntervalKey: "60000",
			})
			b.ReportAllocs()
			for b.Loop() {
				limiter.IsAllowable(invokeURL, invoc)
			}
		})
	}
}

// newConfigChangeURL returns the URL of one fixed service with the given params.
func newConfigChangeURL(params map[string]string) *common.URL {
	options := []common.Option{
		common.WithParams(url.Values{}),
		common.WithParamsValue(constant.InterfaceKey, "configChange"),
	}
	for key, value := range params {
		options = append(options, common.WithParamsValue(key, value))
	}
	return common.NewURLWithOptions(options...)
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
