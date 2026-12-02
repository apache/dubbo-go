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

package constant

const (
	// TraceScopeName is unique name of trace used for the filter.
	// Reference: https://github.com/open-telemetry/opentelemetry-specification/
	TraceScopeName = "dubbo.apache.org/dubbo-go/v3/filter/otel/trace"

	// DubboGroupKey identifies the Dubbo service group selected for an RPC.
	DubboGroupKey = "dubbo.group"
	// DubboVersionKey identifies the Dubbo service version selected for an RPC.
	DubboVersionKey = "dubbo.version"

	// DubboStreamRequestMessagesKey counts the messages that the consumer sent
	// on a streaming call, as seen by the side that records the span.
	DubboStreamRequestMessagesKey = "dubbo.stream.request_messages"
	// DubboStreamResponseMessagesKey counts the messages that the provider sent
	// on a streaming call, as seen by the side that records the span.
	DubboStreamResponseMessagesKey = "dubbo.stream.response_messages"
	// DubboStreamTimeToFirstResponseKey is the time in seconds from the start of
	// a streaming call's span to its first response message.
	DubboStreamTimeToFirstResponseKey = "dubbo.stream.time_to_first_response"
)
