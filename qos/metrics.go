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

package qos

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
)

import (
	"dubbo.apache.org/dubbo-go/v3/metrics"
)

const (
	// allApplications is the argument that asks the metrics command for every
	// application.
	allApplications = "application_all"

	noApplicationWithData = "There is no application with data"
	reporterNotInit       = "MetricsReporter not init"
	noSuchApplication     = "Not exist application: "
)

func init() {
	// The name, summary and level are those of Dubbo Java's command, which
	// Dubbo Admin reads as GET /metrics on the QoS port.
	mustRegister(Command{
		Name:    "metrics",
		Summary: "reuse qos report",
		Run:     runMetrics,
	})
}

// runMetrics answers the metrics of the application in the Prometheus text
// exposition format, version 0.0.4, as Dubbo Java's metrics command does:
//   - without arguments it answers the metrics when they hold at least two
//     line terminators, or "There is no application with data";
//   - with the application name it answers the metrics as they are;
//   - with "application_all" it answers a JSON object from the application
//     name to its metrics;
//   - with any other name, the empty one included, it answers
//     "Not exist application: <name>".
//
// One process serves one application: the metrics are the registry
// metrics.Init started, shared by every server and client in the process, and
// the application name is that of the server or client that started QoS. The
// registry is the one the Prometheus exporter serves. Metrics are off by
// default, unlike in Dubbo Java, so without metrics.enable the metrics read
// "MetricsReporter not init".
//
// The command is PROTECTED. Dubbo Admin and Prometheus scrape from other
// hosts, so they need a qos-accept-foreign-ip-whitelist entry,
// qos-anonymous-access-permission-level PROTECTED, or metrics in
// qos-anonymous-allow-commands; otherwise they get 403 with an empty body.
//
// The line rule follows Java, and as in Java it answers the sentinel only
// without a started registry: a started registry holds dubbo metrics from
// startup, such as dubbo_application_info_total, as Java's reporter holds its
// application info, thread pool and initial request metrics before any call.
// The default registry also holds the go and process collectors, which Java
// adds only with enable-jvm.
//
// Gathering takes no context, so ctx is unused.
func runMetrics(_ context.Context, req *Request) (Result, error) {
	if len(req.Args) == 0 {
		text, err := applicationMetrics()
		if err != nil {
			return Result{}, err
		}
		// Java counts line terminators, so one unterminated line is zero.
		if strings.Count(text, "\n") > 1 {
			return Result{Body: text}, nil
		}
		return Result{Body: noApplicationWithData}, nil
	}
	switch name := req.Args[0]; name {
	case allApplications:
		text, err := applicationMetrics()
		if err != nil {
			return Result{}, err
		}
		var body bytes.Buffer
		encoder := json.NewEncoder(&body)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(map[string]string{req.Application: text}); err != nil {
			return Result{}, err
		}
		return Result{Body: strings.TrimSuffix(body.String(), "\n")}, nil
	case "":
		return Result{Body: noSuchApplication}, nil
	case req.Application:
		text, err := applicationMetrics()
		if err != nil {
			return Result{}, err
		}
		return Result{Body: text}, nil
	default:
		return Result{Body: noSuchApplication + name}, nil
	}
}

// scrapeMetrics renders the metrics registry of the process; tests replace it.
var scrapeMetrics = metrics.Scrape

// applicationMetrics renders the metrics registry of the process.
func applicationMetrics() (string, error) {
	text, err := scrapeMetrics()
	if errors.Is(err, metrics.ErrNotScrapable) {
		return reporterNotInit, nil
	}
	return text, err
}
