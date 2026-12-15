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

package metrics

import (
	"errors"
)

// ErrNotScrapable is returned by Scrape when Init has started no registry, or
// the started registry cannot render text.
var ErrNotScrapable = errors.New("no metrics registry renders the Prometheus text format")

// Scraper is an optional MetricRegistry extension that renders every metric in
// the Prometheus text exposition format, as a Prometheus server scrapes it.
type Scraper interface {
	Scrape() (string, error)
}

// Scrape renders the metrics of the registry started by Init in the Prometheus
// text exposition format. It returns ErrNotScrapable when there is no such
// registry.
func Scrape() (string, error) {
	registry := started.Load()
	if registry == nil {
		return "", ErrNotScrapable
	}
	scraper, ok := (*registry).(Scraper)
	if !ok {
		return "", ErrNotScrapable
	}
	return scraper.Scrape()
}
