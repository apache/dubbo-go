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
	"debug/buildinfo"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
)

import (
	"github.com/dubbogo/gost/log/logger"

	"github.com/shirou/gopsutil/v3/process"
)

// Tuning holds the GC settings a Go process started with and the PGO
// profile it was built with. Empty fields keep the Go defaults.
type Tuning struct {
	GOGC       string `json:"gogc,omitempty"`
	GOMEMLIMIT string `json:"gomemlimit,omitempty"`
	// PGO is the base name of the profile given to go build -pgo.
	PGO string `json:"pgo,omitempty"`
}

// tuningOf reads the settings from an environment and the build settings of
// a binary; it returns nil when all of them are the defaults.
func tuningOf(environ []string, settings []debug.BuildSetting) *Tuning {
	t := &Tuning{}
	for _, kv := range environ {
		k, v, _ := strings.Cut(kv, "=")
		switch k {
		case "GOGC":
			t.GOGC = v
		case "GOMEMLIMIT":
			t.GOMEMLIMIT = v
		}
	}
	for _, s := range settings {
		// go build records -pgo=off when PGO is off.
		if s.Key == "-pgo" && s.Value != "" && s.Value != "off" {
			t.PGO = filepath.Base(s.Value)
		}
	}
	if *t == (Tuning{}) {
		return nil
	}
	return t
}

// clientTuning describes this process.
func clientTuning() *Tuning {
	var settings []debug.BuildSetting
	if info, ok := debug.ReadBuildInfo(); ok {
		settings = info.Settings
	}
	return tuningOf(os.Environ(), settings)
}

// serverTuning describes the server process when it is a Go binary; it
// returns nil for other servers and for one that keeps the defaults. PGO comes
// from the build info on any OS, GOGC and GOMEMLIMIT from the environment of
// the process, which only Linux (/proc) exposes.
func serverTuning(pid int) *Tuning {
	if pid <= 0 {
		return nil
	}
	p, err := process.NewProcess(int32(pid))
	if err != nil {
		return nil
	}
	exe, err := p.Exe()
	if err != nil {
		return nil
	}
	info, err := buildinfo.ReadFile(exe)
	if err != nil {
		return nil
	}
	// Without the environment the PGO profile is still worth reporting.
	environ, err := p.Environ()
	if err != nil {
		logger.Warnf("[WARN] Cannot read the environment of server PID %d, so the result leaves out its GOGC and GOMEMLIMIT: %v", pid, err)
	}
	return tuningOf(environ, info.Settings)
}
