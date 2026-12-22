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
	"sync/atomic"
)

// ErrNotScrapable is returned by Scrape when Init has started no registry
// that implements Scraper.
var ErrNotScrapable = errors.New("no started metrics registry renders the Prometheus text format")

// Scraper is an optional MetricRegistry extension that renders every metric in
// the Prometheus text exposition format, version 0.0.4, as a Prometheus server
// scrapes it.
type Scraper interface {
	Scrape() (string, error)
}

// scraperOf holds the Scraper of the started registry.
type scraperOf struct {
	Scraper
}

// started is the Scraper of the registry Init started, read by Scrape from
// other goroutines; nil when that registry is no Scraper.
var started atomic.Pointer[scraperOf]

func publishScraper(registry MetricRegistry) {
	if scraper, ok := registry.(Scraper); ok {
		started.Store(&scraperOf{scraper})
	}
}

// Scrape renders the metrics of the registry started by Init in the Prometheus
// text exposition format, version 0.0.4. It returns ErrNotScrapable when
// metrics are disabled or the registry is no Scraper.
func Scrape() (string, error) {
	scraper := started.Load()
	if scraper == nil {
		return "", ErrNotScrapable
	}
	return scraper.Scrape()
}
