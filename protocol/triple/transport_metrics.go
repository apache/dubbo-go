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

package triple

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/metrics"
	"dubbo.apache.org/dubbo-go/v3/protocol/triple/internal/transportstat"
)

// Triple TCP transport gauges: HTTP/2 connections and streams, and HTTP/1.1
// connections and requests served on the same port. Active stream gauges
// exclude background grpc.health.v1.Health/Watch streams kept open by
// consumers for graceful shutdown.
var (
	consumerConnections = metrics.NewMetricKey("dubbo_consumer_triple_connections_active", "Open Triple Consumer Connections")
	consumerStreams     = metrics.NewMetricKey("dubbo_consumer_triple_streams_active", "Active Triple Consumer Streams")
	providerConnections = metrics.NewMetricKey("dubbo_provider_triple_connections_active", "Open Triple Provider Connections")
	providerStreams     = metrics.NewMetricKey("dubbo_provider_triple_streams_active", "Active Triple Provider Streams")
)

func init() {
	metrics.AddCollector("triple_transport", registerTransportGauges)
}

func registerTransportGauges(registry metrics.MetricRegistry, _ *common.URL) {
	r, ok := registry.(metrics.GaugeFuncRegistry)
	if !ok {
		return
	}
	labels := metrics.GetApplicationLevel().Tags()
	for key, gauge := range map[*metrics.MetricKey]*transportstat.Gauge{
		consumerConnections: &transportstat.ConsumerConnections,
		consumerStreams:     &transportstat.ConsumerStreams,
		providerConnections: &transportstat.ProviderConnections,
		providerStreams:     &transportstat.ProviderStreams,
	} {
		r.GaugeFunc(metrics.NewMetricIdByLabels(key, labels), func() float64 { return float64(gauge.Value()) })
	}
}
