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
	"github.com/knadh/koanf"
	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/rawbytes"

	"github.com/stretchr/testify/require"
)

func TestTripleHTTP2Config(t *testing.T) {
	t.Parallel()
	empty := DefaultTripleConfig().Clone()
	require.Nil(t, empty.InitialWindowSize)
	require.Nil(t, empty.ConnectionInitialWindowSize)
	require.Nil(t, empty.H2CReadBufferSize)
	require.Nil(t, empty.MaxFrameSize)

	const config = `
dubbo:
  protocols:
    defaults:
      triple:
        initial-window-size: 131072
    disabled:
      triple:
        initial-window-size: 131072
        connection-initial-window-size: 262144
        h2c-read-buffer-size: 0
        max-frame-size: 16384
`
	k := koanf.New(".")
	require.NoError(t, k.Load(rawbytes.Provider([]byte(config)), yaml.Parser()))
	var protocols map[string]*ProtocolConfig
	require.NoError(t, k.UnmarshalWithConf("dubbo.protocols", &protocols, koanf.UnmarshalConf{Tag: "yaml"}))

	require.NotNil(t, protocols["defaults"])
	require.NotNil(t, protocols["defaults"].TripleConfig)
	require.Nil(t, protocols["defaults"].TripleConfig.H2CReadBufferSize)

	require.NotNil(t, protocols["disabled"])
	cfg := protocols["disabled"].TripleConfig
	require.NotNil(t, cfg)
	require.NotNil(t, cfg.H2CReadBufferSize)
	require.Zero(t, *cfg.H2CReadBufferSize)

	data, err := json.Marshal(cfg)
	require.NoError(t, err)
	require.JSONEq(t, `{"initial-window-size":131072,"connection-initial-window-size":262144,"h2c-read-buffer-size":0,"max-frame-size":16384}`, string(data))

	clone := cfg.Clone()
	require.Equal(t, cfg, clone)
	*clone.InitialWindowSize++
	*clone.ConnectionInitialWindowSize++
	*clone.H2CReadBufferSize++
	*clone.MaxFrameSize++
	require.Equal(t, int64(131072), *cfg.InitialWindowSize)
	require.Equal(t, int64(262144), *cfg.ConnectionInitialWindowSize)
	require.Zero(t, *cfg.H2CReadBufferSize)
	require.Equal(t, int64(16384), *cfg.MaxFrameSize)
}
