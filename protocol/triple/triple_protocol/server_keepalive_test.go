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

package triple_protocol

import (
	"crypto/tls"
	"errors"
	"net"
	"testing"
	"time"
)

import (
	"github.com/stretchr/testify/require"

	"golang.org/x/net/http2"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/global"
)

func TestServerHTTP2Config(t *testing.T) {
	t.Parallel()
	conf, err := ServerHTTP2Config(nil)
	require.NoError(t, err)
	require.Equal(t, 10*time.Second, conf.SendPingTimeout)
	require.Equal(t, 20*time.Second, conf.PingTimeout)
	// The flow-control windows are larger than net/http's 1 MiB default.
	require.Equal(t, 4<<20, conf.MaxReceiveBufferPerConnection)
	require.Equal(t, 4<<20, conf.MaxReceiveBufferPerStream)

	conf, err = ServerHTTP2Config(&global.TripleConfig{KeepAliveInterval: "3s", KeepAliveTimeout: "4s"})
	require.NoError(t, err)
	require.Equal(t, 3*time.Second, conf.SendPingTimeout)
	require.Equal(t, 4*time.Second, conf.PingTimeout)

	// Values the client accepts are passed through with net/http's meaning:
	// an interval of 0 or less disables the pings, a timeout of 0 or less
	// uses net/http's default.
	conf, err = ServerHTTP2Config(&global.TripleConfig{KeepAliveInterval: "-1s", KeepAliveTimeout: "0s"})
	require.NoError(t, err)
	require.Equal(t, -time.Second, conf.SendPingTimeout)
	require.Equal(t, time.Duration(0), conf.PingTimeout)

	_, err = ServerHTTP2Config(&global.TripleConfig{KeepAliveInterval: "soon"})
	require.ErrorContains(t, err, "keep-alive-interval")
	_, err = ServerHTTP2Config(&global.TripleConfig{KeepAliveTimeout: "later"})
	require.ErrorContains(t, err, "keep-alive-timeout")
}

func TestServerHTTP2ReceiveWindows(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name               string
		protocol           string
		tls                bool
		stream, connection int64
	}{
		{"h2c minimum", constant.CallHTTP2, false, 1, 65535},
		{"tls", constant.CallHTTP2, true, 128 << 10, 1 << 20},
		{"tls with http3", constant.CallHTTP2AndHTTP3, true, 256 << 10, 2 << 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &global.TripleConfig{
				InitialWindowSize:           &tc.stream,
				ConnectionInitialWindowSize: &tc.connection,
			}
			conn, framer := connectHTTP2Peer(t, tc.protocol, cfg, tc.tls)
			require.NoError(t, conn.SetDeadline(time.Now().Add(3*time.Second)))
			// SETTINGS acknowledgments may overtake WINDOW_UPDATE. Wait for
			// the reply to a PING queued after the initial connection credit.
			require.NoError(t, framer.WritePing(false, [8]byte{}))
			var stream uint32
			connection := uint32(65535)
			for {
				frame, err := framer.ReadFrame()
				require.NoError(t, err)
				switch f := frame.(type) {
				case *http2.PingFrame:
					require.True(t, f.IsAck())
					require.Equal(t, uint32(tc.stream), stream)
					require.Equal(t, uint32(tc.connection), connection)
					return
				case *http2.SettingsFrame:
					if f.IsAck() {
						continue
					}
					var ok bool
					stream, ok = f.Value(http2.SettingInitialWindowSize)
					require.True(t, ok)
					require.NoError(t, framer.WriteSettingsAck())
				case *http2.WindowUpdateFrame:
					require.Zero(t, f.StreamID)
					connection += f.Increment
				}
			}
		})
	}
}

// TestServerClosesSilentHTTP2Connection connects a peer that answers the
// server's first ping and then goes silent: the server must keep the
// connection while the peer answers, and close it once a ping goes
// unanswered, over cleartext HTTP/2 and over TLS.
func TestServerClosesSilentHTTP2Connection(t *testing.T) {
	cfg := &global.TripleConfig{KeepAliveInterval: "100ms", KeepAliveTimeout: "100ms"}
	for _, test := range []struct {
		name     string
		protocol string
		tls      bool
	}{
		{"h2c", constant.CallHTTP2, false},
		{"tls", constant.CallHTTP2, true},
		{"tls with http3", constant.CallHTTP2AndHTTP3, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			conn, framer := connectHTTP2Peer(t, test.protocol, cfg, test.tls)

			// Answer SETTINGS and the first PING like a live peer: the
			// connection must survive and be pinged again. Then stop
			// answering: the server must close it.
			require.NoError(t, conn.SetReadDeadline(time.Now().Add(3*time.Second)))
			pings := 0
			for {
				frame, err := framer.ReadFrame()
				if err != nil {
					var netErr net.Error
					if errors.As(err, &netErr) && netErr.Timeout() {
						t.Fatal("the server kept a silent connection open")
					}
					break
				}
				switch f := frame.(type) {
				case *http2.SettingsFrame:
					if !f.IsAck() {
						require.NoError(t, framer.WriteSettingsAck())
					}
				case *http2.PingFrame:
					if f.IsAck() {
						continue
					}
					pings++
					if pings == 1 {
						require.NoError(t, framer.WritePing(true, f.Data))
					}
				}
			}
			pinged := pings >= 2
			require.True(t, pinged, "the server closed the connection without pinging it again after a reply")
		})
	}
}

func connectHTTP2Peer(t *testing.T, protocol string, cfg *global.TripleConfig, useTLS bool) (net.Conn, *http2.Framer) {
	t.Helper()
	var tlsConf *tls.Config
	if useTLS {
		tlsConf = newTestTLSConfig(t)
	}
	srv, errCh := startTestServer(t, protocol, cfg, tlsConf)
	t.Cleanup(func() {
		_ = srv.Stop()
		_ = waitForServerExit(t, errCh, 5*time.Second)
	})
	waitForTCPReady(t, srv.addr, 3*time.Second)

	var conn net.Conn
	var err error
	if useTLS {
		conn, err = tls.Dial("tcp", srv.addr, &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"h2"}}) //nolint:gosec
	} else {
		conn, err = net.Dial("tcp", srv.addr)
	}
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	_, err = conn.Write([]byte(http2.ClientPreface))
	require.NoError(t, err)
	framer := http2.NewFramer(conn, conn)
	require.NoError(t, framer.WriteSettings())
	return conn, framer
}
