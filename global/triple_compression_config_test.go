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

func TestTripleCompressionConfigRoundTrip(t *testing.T) {
	for _, format := range []struct {
		name      string
		marshal   func(any) ([]byte, error)
		unmarshal func([]byte, any) error
	}{
		{"json", json.Marshal, json.Unmarshal},
		{"yaml", yaml.Marshal, func(b []byte, v any) error { return yaml.Unmarshal(b, v) }},
	} {
		for _, value := range []string{"absent", "null", "0", "512"} {
			t.Run(format.name+"/"+value, func(t *testing.T) {
				input := "{}"
				if value != "absent" {
					input = `{"server-compress-min-bytes":` + value + `}`
					if format.name == "yaml" {
						input = "server-compress-min-bytes: " + value + "\n"
					}
				}
				var config TripleConfig
				require.NoError(t, format.unmarshal([]byte(input), &config))
				if value == "absent" || value == "null" {
					require.Nil(t, config.ServerCompressMinBytes)
				} else {
					require.NotNil(t, config.ServerCompressMinBytes)
					want := 0
					if value == "512" {
						want = 512
					}
					require.Equal(t, want, *config.ServerCompressMinBytes)
				}
				clone := config.Clone()
				require.Equal(t, config.ServerCompressMinBytes, clone.ServerCompressMinBytes)
				encoded, err := format.marshal(&config)
				require.NoError(t, err)
				var roundTrip TripleConfig
				require.NoError(t, format.unmarshal(encoded, &roundTrip))
				require.Equal(t, config.ServerCompressMinBytes, roundTrip.ServerCompressMinBytes)
				if clone.ServerCompressMinBytes != nil {
					*clone.ServerCompressMinBytes = 123
					require.NotEqual(t, *clone.ServerCompressMinBytes, *config.ServerCompressMinBytes)
				}
			})
		}
	}
	require.Nil(t, DefaultTripleConfig().ServerCompressMinBytes)
	require.Nil(t, DefaultTripleConfig().Clone().ServerCompressMinBytes)
}

func TestTripleCompressionSwitchesRoundTrip(t *testing.T) {
	on, off := true, false
	for _, tc := range []struct {
		name, json, yaml string
		onAccept         *bool
		request          string
	}{
		{"absent", `{}`, "{}\n", nil, ""},
		{"on accept", `{"server-compress-on-accept":true}`, "server-compress-on-accept: true\n", &on, ""},
		{"off", `{"server-compress-on-accept":false}`, "server-compress-on-accept: false\n", &off, ""},
		{"request gzip", `{"request-compression":"gzip"}`, "request-compression: gzip\n", nil, "gzip"},
	} {
		for _, format := range []struct {
			name      string
			input     string
			marshal   func(any) ([]byte, error)
			unmarshal func([]byte, any) error
		}{
			{"json", tc.json, json.Marshal, json.Unmarshal},
			{"yaml", tc.yaml, yaml.Marshal, func(b []byte, v any) error { return yaml.Unmarshal(b, v) }},
		} {
			t.Run(tc.name+"/"+format.name, func(t *testing.T) {
				var config TripleConfig
				require.NoError(t, format.unmarshal([]byte(format.input), &config))
				require.Equal(t, tc.onAccept, config.ServerCompressOnAccept)
				require.Equal(t, tc.request, config.RequestCompression)
				encoded, err := format.marshal(&config)
				require.NoError(t, err)
				var roundTrip TripleConfig
				require.NoError(t, format.unmarshal(encoded, &roundTrip))
				require.Equal(t, config.ServerCompressOnAccept, roundTrip.ServerCompressOnAccept)
				require.Equal(t, config.RequestCompression, roundTrip.RequestCompression)
				clone := config.Clone()
				require.Equal(t, config.ServerCompressOnAccept, clone.ServerCompressOnAccept)
				require.Equal(t, config.RequestCompression, clone.RequestCompression)
				if clone.ServerCompressOnAccept != nil {
					require.NotSame(t, config.ServerCompressOnAccept, clone.ServerCompressOnAccept)
				}
			})
		}
	}
	require.Nil(t, DefaultTripleConfig().ServerCompressOnAccept)
	require.Empty(t, DefaultTripleConfig().RequestCompression)
}
