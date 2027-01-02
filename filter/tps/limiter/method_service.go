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
	"strconv"
	"sync"
	"sync/atomic"
)

import (
	"github.com/dubbogo/gost/log/logger"

	"github.com/modern-go/concurrent"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/filter"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
)

const (
	name = "method-service"
)

func init() {
	extension.SetTpsLimiter(constant.DefaultKey, GetMethodServiceTpsLimiter)
	extension.SetTpsLimiter(name, GetMethodServiceTpsLimiter)
}

// MethodServiceTpsLimiter allows developer to config both method-level and service-level tps limiter.
/**
 * for example:
 * "UserProvider":
 *   registry: "hangzhouzk"
 *   protocol : "dubbo"
 *   interface : "com.ikurento.user.UserProvider"
 *   ... # other configuration
 *   tps.limiter: "method-service" or "default" # the name of MethodServiceTpsLimiter. It's the default limiter too.
 *   tps.limit.interval: 5000 # interval, the time unit is ms, 60000 by default
 *   tps.limit.rate: 300 # the max value in the interval. <=0 means that the service will not be limited.
 *   methods:
 *    - name: "GetUser"
 *      tps.limit.interval: 3000
 *      tps.limit.rate: 20, # in this case, this configuration in service-level will be ignored.
 *    - name: "UpdateUser"
 *      tps.limit.rate: -1, # If the rate<=0, the method will be ignored
 *
 *
 * More examples:
 * case1:
 * "UserProvider":
 *   registry: "hangzhouzk"
 *   protocol : "dubbo"
 *   interface : "com.ikurento.user.UserProvider"
 *   ... # other configuration
 *   tps.limiter: "method-service" or "default" # the name of MethodServiceTpsLimiter. It's the default limiter too.
 *   tps.limit.interval: 5000 # interval, the time unit is ms, 60000 by default
 *   tps.limit.rate: 300 # the max value in the interval. <=0 means that the service will not be limited.
 *   methods:
 *    - name: "GetUser"
 *    - name: "UpdateUser"
 *      tps.limit.rate: -1,
 * in this case, the method UpdateUser will be ignored,
 * which means that only GetUser will be limited by service-level configuration.
 *
 * case2:
 * "UserProvider":
 *   registry: "hangzhouzk"
 *   protocol : "dubbo"
 *   interface : "com.ikurento.user.UserProvider"
 *   ... # other configuration
 *   tps.limiter: "method-service" or "default" # the name of MethodServiceTpsLimiter. It's the default limiter too.
 *   tps.limit.interval: 5000 # interval, the time unit is ms, 60000 by default
 *   tps.limit.rate: 300 # the max value in the interval. <=0 means that the service will not be limited.
 *   methods:
 *    - name: "GetUser"
 *    - name: "UpdateUser"
 *      tps.limit.rate: 30,
 * In this case, the GetUser will be limited by service-level configuration(300 times in 5000ms),
 * but UpdateUser will be limited by its configuration (30 times in 5000ms, the service-level interval)
 *
 * case3:
 * "UserProvider":
 *   registry: "hangzhouzk"
 *   protocol : "dubbo"
 *   interface : "com.ikurento.user.UserProvider"
 *   ... # other configuration
 *   tps.limiter: "method-service" or "default" # the name of MethodServiceTpsLimiter. It's the default limiter too.
 *   methods:
 *    - name: "GetUser"
 *    - name: "UpdateUser"
 *      tps.limit.rate: 70,
 *      tps.limit.interval: 40000
 * In this case, only UpdateUser will be limited by its configuration (70 times in 40000ms)
 */
type MethodServiceTpsLimiter struct {
	tpsState *concurrent.Map
}

// tpsLimitConfig holds the settings a strategy was created from, as written in the URL.
type tpsLimitConfig struct {
	rate     string
	interval string
	strategy string
}

// tpsLimitState is a strategy together with the settings it was created from.
type tpsLimitState struct {
	config   tpsLimitConfig
	strategy filter.TpsLimitStrategy
}

// tpsLimitStates is an immutable snapshot of the states of one limit target.
// The previous state is kept because calls with the old URL can still arrive
// after a change. Without it, each of them would reset the new counter.
type tpsLimitStates struct {
	current  *tpsLimitState
	previous *tpsLimitState
}

// find returns the strategy created from config, or nil if there is none.
func (states *tpsLimitStates) find(config tpsLimitConfig) filter.TpsLimitStrategy {
	if states == nil {
		return nil
	}
	if states.current.config == config {
		return states.current.strategy
	}
	if states.previous != nil && states.previous.config == config {
		return states.previous.strategy
	}
	return nil
}

// tpsLimitTarget holds the states of a service or a method.
type tpsLimitTarget struct {
	states atomic.Pointer[tpsLimitStates]
}

// loadOrStore returns the strategy that is already stored for config. Otherwise
// it stores the given one and drops all but the most recent older state.
func (target *tpsLimitTarget) loadOrStore(config tpsLimitConfig, strategy filter.TpsLimitStrategy) filter.TpsLimitStrategy {
	next := &tpsLimitStates{current: &tpsLimitState{config: config, strategy: strategy}}
	for {
		states := target.states.Load()
		if stored := states.find(config); stored != nil {
			return stored
		}
		next.previous = nil
		if states != nil {
			next.previous = states.current
		}
		if target.states.CompareAndSwap(states, next) {
			return strategy
		}
	}
}

// IsAllowable based on method-level and service-level.
// The method-level has high priority which means that if there is any rate limit configuration for the method,
// the service-level rate limit strategy will be ignored.
// The key point is how to keep thread-safe
// This implementation use concurrent map + loadOrStore to make implementation thread-safe
// You can image that even multiple threads create limiter, but only one could store the limiter into tpsState
// The settings are compared on every call, so a change in the URL takes effect with the next call.
func (limiter MethodServiceTpsLimiter) IsAllowable(url *common.URL, invocation base.Invocation) bool {
	methodConfigPrefix := "methods." + invocation.MethodName() + "."

	methodLimitRateConfig := url.GetParam(methodConfigPrefix+constant.TPSLimitRateKey, "")
	methodIntervalConfig := url.GetParam(methodConfigPrefix+constant.TPSLimitIntervalKey, "")

	// service-level tps limit
	limitTarget := url.ServiceKey()
	limitConfig := tpsLimitConfig{rate: methodLimitRateConfig, interval: methodIntervalConfig}

	// method-level tps limit
	if len(methodIntervalConfig) > 0 || len(methodLimitRateConfig) > 0 {
		// it means that if the method-level rate limit exist, we will use method-level rate limit strategy
		limitTarget = limitTarget + "#" + invocation.MethodName()
		// only a method with its own counter can choose its strategy, the service-level counter is shared
		limitConfig.strategy = url.GetParam(methodConfigPrefix+constant.TPSLimitStrategyKey, "")
	}

	if limitConfig.rate == "" {
		limitConfig.rate = url.GetParam(constant.TPSLimitRateKey, "")
	}
	if limitConfig.interval == "" {
		limitConfig.interval = url.GetParam(constant.TPSLimitIntervalKey, "")
	}
	if limitConfig.strategy == "" {
		limitConfig.strategy = url.GetParam(constant.TPSLimitStrategyKey, constant.DefaultKey)
	}

	// looking up the limiter from 'cache'
	target, found := limiter.tpsState.Load(limitTarget)
	if found {
		if limitStrategy := target.(*tpsLimitTarget).states.Load().find(limitConfig); limitStrategy != nil {
			// the limiter has been cached for these settings, we return its result
			return limitStrategy.IsAllowable()
		}
	}

	// we could not find a limiter for these settings, and try to create one.

	limitRate := getLimitConfig(methodLimitRateConfig, url, invocation,
		constant.TPSLimitRateKey,
		constant.DefaultTPSLimitRate)

	if limitRate <= 0 {
		// As in Dubbo Java, a rate of 0 or below, which is also the default,
		// leaves the target unlimited.
		return true
	}

	limitInterval := getLimitConfig(methodIntervalConfig, url, invocation,
		constant.TPSLimitIntervalKey,
		constant.DefaultTPSLimitInterval)
	if limitInterval <= 0 {
		logger.Errorf("[Filter][TPS] found error configuration value of tps.limit.interval for the invocation, ignores TPS Limiter, invocation=%s", url.ServiceKey()+"#"+invocation.MethodName())
		return true
	}

	// find the strategy config and then create one
	limitStateCreator, err := extension.GetTpsLimitStrategyCreator(limitConfig.strategy)
	if err != nil {
		logger.Warnf("[Filter][TPS] get TPS limit strategy creator failed, err=%v", err)
		return true
	}

	// we using loadOrStore to ensure thread-safe
	if !found {
		target, _ = limiter.tpsState.LoadOrStore(limitTarget, &tpsLimitTarget{})
	}
	limitStrategy := limitStateCreator.Create(int(limitRate), int(limitInterval))

	return target.(*tpsLimitTarget).loadOrStore(limitConfig, limitStrategy).IsAllowable()
}

// getLimitConfig will try to fetch the configuration from url.
// If we can convert the methodLevelConfig to int64, return;
// Or, we will try to look up server-level configuration and then convert it to int64
func getLimitConfig(methodLevelConfig string,
	url *common.URL,
	invocation base.Invocation,
	configKey string,
	defaultVal int64) int64 {

	if len(methodLevelConfig) > 0 {
		result, err := strconv.ParseInt(methodLevelConfig, 0, 0)
		if err != nil {
			logger.Errorf("[Filter][TPS] the %s for invocation must be positive, please check your configuration, configKey=%s serviceKey=%s methodName=%s",
				configKey, configKey, url.ServiceKey(), invocation.MethodName())
			return defaultVal
		}
		return result
	}

	// actually there is no method-level configuration, so we use the service-level configuration
	serviceLevelConfig := url.GetParam(configKey, "")
	if serviceLevelConfig == "" {
		return defaultVal
	}
	result, err := strconv.ParseInt(serviceLevelConfig, 0, 0)
	if err != nil {
		logger.Errorf("[Filter][TPS] can not parse the configuration, please check your configuration, configKey=%s", configKey)
		return defaultVal
	}
	return result
}

var (
	methodServiceTpsLimiterInstance *MethodServiceTpsLimiter
	methodServiceTpsLimiterOnce     sync.Once
)

// GetMethodServiceTpsLimiter will return an MethodServiceTpsLimiter instance.
func GetMethodServiceTpsLimiter() filter.TpsLimiter {
	methodServiceTpsLimiterOnce.Do(func() {
		methodServiceTpsLimiterInstance = &MethodServiceTpsLimiter{
			tpsState: concurrent.NewMap(),
		}
	})
	return methodServiceTpsLimiterInstance
}
