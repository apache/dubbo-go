/*
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements.  See the NOTICE file distributed with
 * this work for additional information regarding copyright ownership.
 * The ASF licenses this file to You under the Apache License, Version 2.0
 * (the "License"); you may not use this file except in compliance with
 * the License.  You may obtain a copy of the License at
 *
 *       http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package payload

import (
	"testing"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPresetHitsThePublishedQuantiles(t *testing.T) {
	req, err := ParseDist(PresetGoogleRPC2023, Request)
	require.NoError(t, err)
	assert.Equal(t, 64, req.Size(0))
	assert.Equal(t, 1530, req.Size(0.5))
	assert.Equal(t, 11800, req.Size(0.9))
	assert.Equal(t, 196000, req.Size(0.99))
	assert.Equal(t, 1048576, req.Size(1))
	assert.Equal(t, 1048576, req.Max())
	assert.Equal(t, PresetGoogleRPC2023, req.String())

	resp, err := ParseDist(PresetGoogleRPC2023, Response)
	require.NoError(t, err)
	assert.Equal(t, 315, resp.Size(0.5))
	assert.Equal(t, 10000, resp.Size(0.9))
	assert.Equal(t, 563000, resp.Size(0.99))
}

func TestDistInterpolatesOnALogScale(t *testing.T) {
	d, err := ParseDist("0:100,1:10000", Request)
	require.NoError(t, err)
	// Halfway between 100 and 10000 on a log scale is 1000.
	assert.Equal(t, 1000, d.Size(0.5))

	prev := 0
	for i := 0; i <= 100; i++ {
		size := d.Size(float64(i) / 100)
		assert.GreaterOrEqual(t, size, prev)
		prev = size
	}
	assert.Equal(t, 100, d.Size(-1))
	assert.Equal(t, 10000, d.Size(2))
}

func TestDistAllowsAStep(t *testing.T) {
	d, err := ParseDist("0:128,0.5:128,0.5:4096,1:4096", Request)
	require.NoError(t, err)
	assert.Equal(t, 128, d.Size(0.25))
	assert.Equal(t, 4096, d.Size(0.75))
}

func TestParseDistRejectsInvalidSpecs(t *testing.T) {
	for _, bad := range []string{
		"",
		"unknown-preset",
		"0:64",              // single anchor
		"0.1:64,1:128",      // does not start at 0
		"0:64,0.9:128",      // does not end at 1
		"0:64,0.5:32,1:128", // size decreases
		"0:64,0.6:100,0.5:200,1:300",
		"0:0,1:100",
		"0:x,1:100",
		"0:64,1:100.5", // fractional bytes
		"0:64,NaN:80,1:100",
		"0:64,1.5:100",
	} {
		_, err := ParseDist(bad, Request)
		assert.Error(t, err, bad)
	}
}
