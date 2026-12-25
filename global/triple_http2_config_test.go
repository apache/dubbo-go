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

package global

import (
	"encoding/json"
	"testing"
)

import (
	"github.com/stretchr/testify/require"

	"go.yaml.in/yaml/v4"
)

func TestTripleHTTP2Config(t *testing.T) {
	t.Parallel()
	empty := DefaultTripleConfig().Clone()
	require.Nil(t, empty.InitialWindowSize)
	require.Nil(t, empty.ConnectionInitialWindowSize)
	require.Nil(t, empty.H2CReadBufferSize)
	require.Nil(t, empty.MaxFrameSize)

	var cfg TripleConfig
	require.NoError(t, yaml.Unmarshal([]byte(`
initial-window-size: 131072
connection-initial-window-size: 262144
h2c-read-buffer-size: 0
max-frame-size: 16384
`), &cfg))
	data, err := json.Marshal(&cfg)
	require.NoError(t, err)
	require.JSONEq(t, `{"initial-window-size":131072,"connection-initial-window-size":262144,"h2c-read-buffer-size":0,"max-frame-size":16384}`, string(data))

	clone := cfg.Clone()
	require.Equal(t, &cfg, clone)
	*clone.InitialWindowSize++
	*clone.ConnectionInitialWindowSize++
	*clone.H2CReadBufferSize++
	*clone.MaxFrameSize++
	require.Equal(t, int64(131072), *cfg.InitialWindowSize)
	require.Equal(t, int64(262144), *cfg.ConnectionInitialWindowSize)
	require.Zero(t, *cfg.H2CReadBufferSize)
	require.Equal(t, int64(16384), *cfg.MaxFrameSize)
}
