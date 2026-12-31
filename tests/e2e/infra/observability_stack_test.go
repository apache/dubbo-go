//go:build e2e_o11y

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

package infra_test

import (
	"net/http"
	"testing"
	"time"
)

import (
	"dubbo.apache.org/dubbo-go/v3/tests/e2e/harness"
)

// TestObservabilityStackReady verifies that the OTel Collector, Prometheus, and Jaeger
// endpoints are reachable. Full end-to-end telemetry assertions belong here.
func TestObservabilityStackReady(t *testing.T) {
	otlpAddr := harness.InfraAddr("E2E_OTLP_HTTP_ADDR", "127.0.0.1:4318")
	promAddr := harness.InfraAddr("E2E_PROMETHEUS_ADDR", "127.0.0.1:9090")
	jaegerAddr := harness.InfraAddr("E2E_JAEGER_ADDR", "127.0.0.1:16686")

	harness.WaitTCP(t, otlpAddr, 60*time.Second)
	harness.WaitHTTPStatus(t, "http://"+promAddr+"/-/ready", http.StatusOK, 60*time.Second)
	harness.WaitHTTPStatus(t, "http://"+jaegerAddr+"/", http.StatusOK, 60*time.Second)
}
