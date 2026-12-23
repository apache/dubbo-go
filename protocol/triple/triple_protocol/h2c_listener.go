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
	"bufio"
	"errors"
	"net"
)

// http2ClientPreface starts every HTTP/2 connection.
const http2ClientPreface = "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"

func bufferH2CReads(ln net.Listener, size int) net.Listener {
	if size == 0 {
		return ln
	}
	return &h2cBufferedListener{Listener: ln, size: size}
}

// h2cBufferedListener buffers the reads of the cleartext HTTP/2 connections
// it accepts. net/http's HTTP/2 server reads the connection directly, with one
// read for every frame header and one for every frame payload; a buffer turns
// these into a read for many frames. Connections that do not start with the
// HTTP/2 client preface, such as HTTP/1.1 ones, are read as before.
type h2cBufferedListener struct {
	net.Listener
	size int
}

func (l *h2cBufferedListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &h2cBufferedConn{Conn: conn, size: l.size}, nil
}

// h2cBufferedConn reads through a buffer once the bytes read so far are the
// HTTP/2 client preface. net/http reads the preface itself, without reading
// past it, before the HTTP/2 server takes over the connection. A connection is
// read by one goroutine at a time.
type h2cBufferedConn struct {
	net.Conn
	size int
	// matched counts the preface bytes read so far; it is -1 once the
	// connection turned out not to be HTTP/2.
	matched int
	reader  *bufio.Reader
}

func (c *h2cBufferedConn) Read(p []byte) (int, error) {
	if c.reader != nil {
		return c.reader.Read(p)
	}
	n, err := c.Conn.Read(p)
	if c.matched >= 0 && n > 0 {
		c.matchPreface(p[:n])
	}
	return n, err
}

func (c *h2cBufferedConn) matchPreface(read []byte) {
	rest := http2ClientPreface[c.matched:]
	if len(read) > len(rest) || string(read) != rest[:len(read)] {
		// Read past the preface, or not HTTP/2.
		c.matched = -1
		return
	}
	c.matched += len(read)
	if c.matched == len(http2ClientPreface) {
		c.reader = bufio.NewReaderSize(c.Conn, c.size)
	}
}

// CloseWrite half-closes the connection when the underlying one supports it,
// as net/http does for TCP connections.
func (c *h2cBufferedConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return errors.ErrUnsupported
}
