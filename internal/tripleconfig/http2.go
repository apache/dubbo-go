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

// Package tripleconfig resolves HTTP/2 settings at Triple transport initialization.
package tripleconfig

import (
	"fmt"
	"math"
)

import (
	"dubbo.apache.org/dubbo-go/v3/global"
)

const (
	defaultReceiveWindow = 4 << 20
	defaultH2CReadBuffer = 32 << 10
	// A 16 KiB response and its envelope fit in one DATA frame.
	defaultMaxFrameSize = 64 << 10
)

// ServerSizes holds the effective settings shared by services on one listener.
type ServerSizes struct {
	StreamWindow     int64
	ConnectionWindow int64
	H2CReadBuffer    int64
}

// Sizes applies defaults independently. An explicit zero disables h2c buffering.
func Sizes(c *global.TripleConfig) ServerSizes {
	s := ServerSizes{
		StreamWindow:     defaultReceiveWindow,
		ConnectionWindow: defaultReceiveWindow,
		H2CReadBuffer:    defaultH2CReadBuffer,
	}
	if c == nil {
		return s
	}
	if c.InitialWindowSize != nil {
		s.StreamWindow = *c.InitialWindowSize
	}
	if c.ConnectionInitialWindowSize != nil {
		s.ConnectionWindow = *c.ConnectionInitialWindowSize
	}
	if c.H2CReadBufferSize != nil {
		s.H2CReadBuffer = *c.H2CReadBufferSize
	}
	return s
}

// Validate rejects sizes before narrowing to int. Go's HTTP/2 server silently
// substitutes its defaults for windows outside the supported ranges.
func (s ServerSizes) Validate() error {
	if s.StreamWindow < 1 || s.StreamWindow > math.MaxInt32 {
		return fmt.Errorf("invalid triple initial-window-size %d: expected 1 to %d bytes", s.StreamWindow, math.MaxInt32)
	}
	// RFC 9113 section 6.9.2 starts the connection with 65535 bytes of
	// credit. A WINDOW_UPDATE can only increase it.
	if s.ConnectionWindow < 65535 || s.ConnectionWindow > math.MaxInt32 {
		return fmt.Errorf("invalid triple connection-initial-window-size %d: expected 65535 to %d bytes", s.ConnectionWindow, math.MaxInt32)
	}
	if size := s.H2CReadBuffer; size != 0 && (size < 16 || size > 1<<20) {
		return fmt.Errorf("invalid triple h2c-read-buffer-size %d: expected 0 or 16 to 1048576 bytes", size)
	}
	return nil
}

// ClientMaxFrameSize validates SETTINGS_MAX_FRAME_SIZE (RFC 9113 section 6.5.2)
// before converting it to the type used by the HTTP/2 transport.
func ClientMaxFrameSize(c *global.TripleConfig) (uint32, error) {
	if c == nil || c.MaxFrameSize == nil {
		return defaultMaxFrameSize, nil
	}
	size := *c.MaxFrameSize
	if size < 1<<14 || size > 1<<24-1 {
		return 0, fmt.Errorf("invalid triple max-frame-size %d: expected 16384 to 16777215 bytes", size)
	}
	return uint32(size), nil
}
