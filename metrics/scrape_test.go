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
	"testing"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
)

type scrapingRegistry struct {
	*mockMetricRegistry
	text string
	err  error
}

func (r *scrapingRegistry) Scrape() (string, error) {
	return r.text, r.err
}

func useStarted(t *testing.T, registry MetricRegistry) {
	t.Helper()
	publishScraper(registry)
	t.Cleanup(func() { started.Store(nil) })
}

func TestScrape(t *testing.T) {
	t.Run("no registry", func(t *testing.T) {
		_, err := Scrape()
		require.ErrorIs(t, err, ErrNotScrapable)
	})
	t.Run("registry without text", func(t *testing.T) {
		useStarted(t, newMockMetricRegistry())
		_, err := Scrape()
		require.ErrorIs(t, err, ErrNotScrapable)
	})
	t.Run("registry with text", func(t *testing.T) {
		useStarted(t, &scrapingRegistry{mockMetricRegistry: newMockMetricRegistry(), text: "up 1\n"})
		text, err := Scrape()
		require.NoError(t, err)
		assert.Equal(t, "up 1\n", text)
	})
	t.Run("scrape error", func(t *testing.T) {
		failure := errors.New("gather failed")
		useStarted(t, &scrapingRegistry{mockMetricRegistry: newMockMetricRegistry(), err: failure})
		_, err := Scrape()
		require.ErrorIs(t, err, failure)
	})
}

// TestInitRegistryPublishesScraper runs the body of Init without its Once, so
// it repeats under -count and leaves Init to later tests.
func TestInitRegistryPublishesScraper(t *testing.T) {
	name, version := getAppInfo()
	t.Cleanup(func() {
		started.Store(nil)
		InitAppInfo(name, version)
	})
	registry := &scrapingRegistry{mockMetricRegistry: newMockMetricRegistry(), text: "up 1\n"}
	SetRegistry("scrape-test", func(*common.URL) MetricRegistry { return registry })
	t.Cleanup(func() { delete(registries, "scrape-test") })
	url, err := common.NewURL("localhost", common.WithProtocol("scrape-test"))
	require.NoError(t, err)
	initRegistry(url)
	text, err := Scrape()
	require.NoError(t, err)
	assert.Equal(t, "up 1\n", text)
}
