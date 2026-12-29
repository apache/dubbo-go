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

package tripleconfig

import (
	"math"
	"testing"
)

import (
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/global"
)

func TestIndependentHTTP2Defaults(t *testing.T) {
	t.Parallel()
	defaults := ServerSizes{StreamWindow: 4 << 20, ConnectionWindow: 4 << 20, H2CReadBuffer: 32 << 10}
	require.Equal(t, defaults, Sizes(nil))
	require.Equal(t, defaults, Sizes(global.DefaultTripleConfig()))
	frame, err := ClientMaxFrameSize(nil)
	require.NoError(t, err)
	require.Equal(t, uint32(64<<10), frame)

	// A server-only override leaves the other sizes and the client alone.
	stream := int64(1)
	cfg := &global.TripleConfig{InitialWindowSize: &stream}
	want := defaults
	want.StreamWindow = stream
	require.Equal(t, want, Sizes(cfg))
	got, err := ClientMaxFrameSize(cfg)
	require.NoError(t, err)
	require.Equal(t, frame, got)
}

func TestValidateBeforeNarrowing(t *testing.T) {
	t.Parallel()
	// Check the original value even if its low 32 bits would be valid.
	large := int64(1<<32 + 65536)
	cfg := &global.TripleConfig{ConnectionInitialWindowSize: &large}
	require.ErrorContains(t, Sizes(cfg).Validate(), "connection-initial-window-size 4295032832")
	cfg.ConnectionInitialWindowSize = nil
	cfg.H2CReadBufferSize = &large
	require.ErrorContains(t, Sizes(cfg).Validate(), "h2c-read-buffer-size 4295032832")
	cfg.H2CReadBufferSize = nil
	cfg.MaxFrameSize = &large
	require.NoError(t, Sizes(cfg).Validate())
	_, err := ClientMaxFrameSize(cfg)
	require.ErrorContains(t, err, "max-frame-size 4295032832")
	large = math.MaxInt64
	cfg.InitialWindowSize = &large
	require.ErrorContains(t, Sizes(cfg).Validate(), "initial-window-size 9223372036854775807")
}
