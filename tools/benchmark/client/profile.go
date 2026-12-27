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

package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime/pprof"
	"sync"
	"time"
)

import (
	"github.com/dubbogo/gost/log/logger"
)

import (
	"dubbo.apache.org/dubbo-go/v3/tools/benchmark/internal/rtstats"
)

// serverProfileKinds lists the pprof profiles to take from the server: CPU,
// plus mutex and block when the server was started with them on. It asks the
// server once, before any measurement is armed, so a slow answer cannot shift
// one profile against another.
func serverProfileKinds(ctx context.Context, serverPprof string) []string {
	if serverPprof == "" {
		return nil
	}
	kinds := []string{"profile"}
	fetchCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	snap, err := rtstats.Fetch(fetchCtx, serverPprof)
	if err != nil {
		return kinds
	}
	if snap.MutexProfileFraction > 0 {
		kinds = append(kinds, "mutex")
	}
	if snap.BlockProfileRate > 0 {
		kinds = append(kinds, "block")
	}
	return kinds
}

// captureProfiles records a CPU profile of the client (in process) and the
// serverKinds profiles of the server (through its pprof endpoint) for
// seconds, starting after warmup; the mutex and block ones are deltas over
// the same window. The returned function waits for all of them and lists the
// files written.
func captureProfiles(ctx context.Context, dir, label string, warmup, seconds time.Duration, serverPprof string, serverKinds []string, rate float64) func() []Profile {
	var (
		mu       sync.Mutex
		profiles []Profile
		wg       sync.WaitGroup
	)
	add := func(kind, path string) {
		mu.Lock()
		defer mu.Unlock()
		profiles = append(profiles, Profile{Kind: kind, Rate: rate, Path: filepath.Base(path)})
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		logger.Warnf("[WARN] Cannot create profile directory: %v", err)
		return func() []Profile { return nil }
	}

	wg.Go(func() {
		if !sleepCtx(ctx, warmup) {
			return
		}
		path := filepath.Join(dir, label+"_client.cpu.pprof")
		if err := clientCPUProfile(ctx, path, seconds); err != nil {
			logger.Warnf("[WARN] Client CPU profile: %v", err)
			return
		}
		add("client-cpu", path)
	})

	if serverPprof != "" {
		for _, kind := range serverKinds {
			wg.Go(func() {
				if !sleepCtx(ctx, warmup) {
					return
				}
				suffix := map[string]string{"profile": "cpu", "mutex": "mutex", "block": "block"}[kind]
				path := filepath.Join(dir, label+"_server."+suffix+".pprof")
				if err := serverProfile(ctx, serverPprof, kind, path, seconds); err != nil {
					logger.Warnf("[WARN] Server %s profile: %v", suffix, err)
					return
				}
				add("server-"+suffix, path)
			})
		}
	}

	return func() []Profile {
		wg.Wait()
		return profiles
	}
}

func clientCPUProfile(ctx context.Context, path string, seconds time.Duration) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := pprof.StartCPUProfile(f); err != nil {
		return err
	}
	sleepCtx(ctx, seconds)
	pprof.StopCPUProfile()
	return nil
}

// serverProfile saves the server's pprof profile of the given kind
// (profile, mutex or block) over the next seconds.
func serverProfile(ctx context.Context, base, kind, path string, seconds time.Duration) error {
	secs := max(int(seconds.Seconds()), 1)
	url := fmt.Sprintf("%s?seconds=%d", rtstats.URL(base, "/debug/pprof/"+kind), secs)
	reqCtx, cancel := context.WithTimeout(ctx, seconds+30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: status %d", url, resp.StatusCode)
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(f, resp.Body)
	return err
}

// sleepCtx sleeps for d and reports whether ctx is still alive.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}
