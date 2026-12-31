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

package harness

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"testing"
	"time"
)

// WaitTCP polls a TCP endpoint until it accepts connections or timeout expires.
func WaitTCP(t testing.TB, addr string, timeout time.Duration) {
	t.Helper()
	WaitEventually(t, timeout, 100*time.Millisecond, func() error {
		conn, err := net.DialTimeout("tcp", addr, 500*time.Millisecond)
		if err != nil {
			return err
		}
		_ = conn.Close()
		return nil
	})
}

// WaitHTTPStatus polls an HTTP GET endpoint until it returns expectedStatus or timeout expires.
func WaitHTTPStatus(t testing.TB, url string, expectedStatus int, timeout time.Duration) string {
	t.Helper()
	httpClient := &http.Client{Timeout: 2 * time.Second}
	var lastBody string
	WaitEventually(t, timeout, 200*time.Millisecond, func() error {
		resp, err := httpClient.Get(url)
		if err != nil {
			return err
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		lastBody = string(body)
		if resp.StatusCode != expectedStatus {
			return fmt.Errorf("GET %s returned status %d (want %d): %s", url, resp.StatusCode, expectedStatus, lastBody)
		}
		return nil
	})
	return lastBody
}

// WaitEventually polls condition until it returns nil or timeout expires.
func WaitEventually(t testing.TB, timeout, interval time.Duration, condition func() error) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var lastErr error
	for {
		if err := condition(); err == nil {
			return
		} else {
			lastErr = err
		}
		if time.Now().After(deadline) {
			t.Fatalf("condition did not succeed within %s: %v", timeout, lastErr)
		}
		time.Sleep(interval)
	}
}
