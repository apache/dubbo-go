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

// Package probestart holds the start guard and the deprecation warning that
// probe.Init and the QoS server share for metrics.probe, so the first of them
// alone decides the port, the paths and use-internal-state, as when the
// server called probe.Init itself.
package probestart

import (
	"sync"
)

import (
	"github.com/dubbogo/gost/log/logger"
)

var (
	mu       sync.Mutex
	started  bool
	warnOnce sync.Once
)

// Do runs start if no probe start ran in this process yet, and reports
// whether it ran. A later call does nothing.
func Do(start func()) bool {
	mu.Lock()
	defer mu.Unlock()
	if started {
		return false
	}
	started = true
	start()
	return true
}

// WarnDeprecated logs the deprecation of metrics.probe once per process.
func WarnDeprecated() {
	warnOnce.Do(func() {
		logger.Warnf("[Metrics][Probe] metrics.probe is deprecated and its listener will be removed in the next " +
			"major version; enable QoS with dubbo.application.qos-enable or dubbo.WithQos(qos.WithEnabled()) and " +
			"point the Kubernetes probes at /live, /ready and /startup on the QoS port, 22222 by default. The QoS " +
			"commands answer \"true\" or \"false\" instead of \"ok\" and take no custom paths, so update exec " +
			"probes that check the body and probes that use custom paths")
	})
}

// Reset forgets the start and the warning, so a test can start again.
func Reset() {
	mu.Lock()
	defer mu.Unlock()
	started = false
	warnOnce = sync.Once{}
}
