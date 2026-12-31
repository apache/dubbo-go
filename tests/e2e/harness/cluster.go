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
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"
)

const (
	defaultStopTimeout = 10 * time.Second
)

// BinaryCache compiles E2E fixture binaries once per test run and cleans them up on Close.
type BinaryCache struct {
	mu      sync.Mutex
	tempDir string
	e2eRoot string
	bins    map[string]string
}

// NewBinaryCache creates a build cache rooted at tests/e2e.
func NewBinaryCache() (*BinaryCache, error) {
	e2eRoot, err := findE2ERoot()
	if err != nil {
		return nil, err
	}
	tempDir, err := os.MkdirTemp("", "dubbogo-e2e-bins-*")
	if err != nil {
		return nil, fmt.Errorf("create temp bin dir: %w", err)
	}
	return &BinaryCache{
		tempDir: tempDir,
		e2eRoot: e2eRoot,
		bins:    make(map[string]string),
	}, nil
}

// Build compiles a Go package under tests/e2e (for example "./fixture/triple-node")
// once and returns the resulting binary path.
func (c *BinaryCache) Build(name, pkg string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if binPath, ok := c.bins[name]; ok {
		return binPath, nil
	}

	fileName := name
	if runtime.GOOS == "windows" {
		fileName += ".exe"
	}
	outPath := filepath.Join(c.tempDir, fileName)

	// Test harness intentionally invokes the Go toolchain from PATH.
	cmd := exec.Command("go", "build", "-buildvcs=false", "-o", outPath, pkg) //NOSONAR
	cmd.Dir = c.e2eRoot
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("build fixture %s (%s): %w\n%s", name, pkg, err, string(out))
	}

	c.bins[name] = outPath
	return outPath, nil
}

// Close removes all compiled temporary fixture binaries.
func (c *BinaryCache) Close() error {
	if c == nil || c.tempDir == "" {
		return nil
	}
	return os.RemoveAll(c.tempDir)
}

func findE2ERoot() (string, error) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return "", errors.New("resolve caller path for harness")
	}
	// harness/cluster.go -> tests/e2e
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..")), nil
}

// AllocPort reserves an ephemeral loopback TCP port and releases it for immediate use.
func AllocPort(t testing.TB) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("allocate ephemeral port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if err := ln.Close(); err != nil {
		t.Fatalf("close ephemeral listener: %v", err)
	}
	return port
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// Node represents a managed fixture subprocess with captured logs and clean teardown.
type Node struct {
	Name   string
	cmd    *exec.Cmd
	logs   *syncBuffer
	doneCh chan error

	stopOnce sync.Once
}

// NodeSpec configures a subprocess launched by StartNode.
type NodeSpec struct {
	Name    string
	BinPath string
	Args    []string
	Env     []string
	WorkDir string
}

// StartNode starts a fixture subprocess, registers automatic cleanup, and dumps
// captured stdout/stderr automatically if the owning test fails.
func StartNode(t testing.TB, spec NodeSpec) *Node {
	t.Helper()

	logs := &syncBuffer{}
	cmd := exec.Command(spec.BinPath, spec.Args...)
	if spec.WorkDir != "" {
		cmd.Dir = spec.WorkDir
	}
	cmd.Env = append(os.Environ(), spec.Env...)
	cmd.Stdout = logs
	cmd.Stderr = logs

	if err := cmd.Start(); err != nil {
		t.Fatalf("start node %s: %v", spec.Name, err)
	}

	node := &Node{
		Name:   spec.Name,
		cmd:    cmd,
		logs:   logs,
		doneCh: make(chan error, 1),
	}
	go func() {
		node.doneCh <- cmd.Wait()
	}()

	t.Cleanup(func() {
		_ = node.Stop(defaultStopTimeout)
		if t.Failed() {
			t.Logf("===== node %s logs =====\n%s\n========================", node.Name, node.Logs())
		}
	})

	return node
}

// PID returns the OS process ID of the running node.
func (n *Node) PID() int {
	if n == nil || n.cmd == nil || n.cmd.Process == nil {
		return 0
	}
	return n.cmd.Process.Pid
}

// Signal sends an OS signal to the subprocess.
func (n *Node) Signal(sig os.Signal) error {
	if n == nil || n.cmd == nil || n.cmd.Process == nil {
		return nil
	}
	return n.cmd.Process.Signal(sig)
}

// Wait blocks until the subprocess exits or the context expires.
func (n *Node) Wait(ctx context.Context) error {
	select {
	case err := <-n.doneCh:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Stop attempts graceful shutdown first and falls back to Kill after timeout.
func (n *Node) Stop(timeout time.Duration) error {
	var stopErr error
	n.stopOnce.Do(func() {
		if n.cmd == nil || n.cmd.Process == nil {
			return
		}
		// Check if already exited.
		select {
		case err := <-n.doneCh:
			stopErr = err
			return
		default:
		}

		if runtime.GOOS == "windows" {
			_ = n.cmd.Process.Kill()
		} else {
			_ = n.cmd.Process.Signal(os.Interrupt)
		}

		timer := time.NewTimer(timeout)
		defer timer.Stop()
		select {
		case err := <-n.doneCh:
			stopErr = err
		case <-timer.C:
			_ = n.cmd.Process.Kill()
			stopErr = <-n.doneCh
		}
	})
	return stopErr
}

// Logs returns the combined stdout and stderr captured so far.
func (n *Node) Logs() string {
	if n == nil || n.logs == nil {
		return ""
	}
	return n.logs.String()
}

// WaitTCPReady polls addr until it accepts TCP connections, failing fast if the node exits early.
func (n *Node) WaitTCPReady(t testing.TB, addr string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var lastErr error
	for {
		select {
		case err := <-n.doneCh:
			// Put result back so Stop/Wait observers don't block.
			n.doneCh <- err
			t.Fatalf("node %s exited before %s became ready (err=%v)", n.Name, addr, err)
		default:
		}
		conn, err := net.DialTimeout("tcp", addr, 500*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return
		}
		lastErr = err
		if time.Now().After(deadline) {
			t.Fatalf("node %s did not accept TCP on %s within %s: %v", n.Name, addr, timeout, lastErr)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
