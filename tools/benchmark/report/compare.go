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
	"encoding/json"
	"fmt"
	"os"
	"slices"
)

// summarySchemaVersion is bumped when a field of summary changes meaning; a
// previous summary of another version is not compared.
const summarySchemaVersion = 2

// summary is the machine-readable part of a report, written as summary.json
// next to report.md. Later runs compare against it.
type summary struct {
	SchemaVersion int    `json:"schema_version"`
	Commit        string `json:"commit"`
	Date          string `json:"date"`
	RunURL        string `json:"run_url,omitempty"`
	// Complete is set when at least two unary jobs measured every case and
	// every call of every case succeeded in a full window.
	Complete bool          `json:"complete"`
	Unary    []summaryCell `json:"unary"`
}

type summaryCell struct {
	Framework   string       `json:"framework"`
	PayloadSize int          `json:"payload_size"`
	Concurrency int          `json:"concurrency"`
	Config      cellConfig   `json:"config"`
	Runs        []summaryRun `json:"runs"`
}

// cellConfig is how a cell was measured; cells measured differently are
// not compared.
type cellConfig struct {
	Load                string `json:"load"`
	Serialization       string `json:"serialization"`
	Compression         string `json:"compression"`
	Warmup              string `json:"warmup"`
	Duration            string `json:"duration"`
	ResultSchemaVersion int    `json:"result_schema_version"`
	// Tuning holds the GC settings and PGO profiles; empty for the defaults
	// and mixedTuning when the runs of the cell disagree.
	Tuning string `json:"tuning,omitempty"`
}

// mixedTuning is the Tuning of a cell whose runs used different Go runtime
// settings; such a cell is compared with no other.
const mixedTuning = "mixed"

type summaryRun struct {
	Run      string  `json:"run"`
	CPUModel string  `json:"cpu_model"`
	QPS      float64 `json:"qps"`
	// P99Ms is 0 when no call succeeded.
	P99Ms       float64 `json:"p99_ms"`
	SuccessRate float64 `json:"success_rate"`
	Interrupted bool    `json:"interrupted,omitempty"`
}

// clean reports whether every call succeeded in a full window; only clean
// runs serve as a baseline.
func (r summaryRun) clean() bool {
	return r.SuccessRate >= 100 && !r.Interrupted
}

func (c summaryCell) key() unaryKey {
	return unaryKey{Framework: c.Framework, Size: c.PayloadSize, Concurrency: c.Concurrency}
}

// candidate is the summary of an earlier run, or why it cannot be compared.
type candidate struct {
	S *summary
	// Path, Commit and URL identify an unusable summary.
	Path   string
	Commit string
	URL    string
	Reason string
}

// readCandidate reads the summary of an earlier run. A missing file is an
// error; a summary that cannot be compared is a candidate with a Reason.
func readCandidate(path string) (candidate, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return candidate{}, err
	}
	c := candidate{Path: path}
	var head struct {
		SchemaVersion int    `json:"schema_version"`
		Commit        string `json:"commit"`
		RunURL        string `json:"run_url"`
	}
	if err = json.Unmarshal(data, &head); err != nil {
		c.Reason = fmt.Sprintf("unreadable summary.json (%v)", err)
		return c, nil
	}
	c.Commit, c.URL = head.Commit, head.RunURL
	if head.SchemaVersion != summarySchemaVersion {
		c.Reason = fmt.Sprintf("its summary.json has schema %d, this report reads %d", head.SchemaVersion, summarySchemaVersion)
		return c, nil
	}
	var s summary
	if err = json.Unmarshal(data, &s); err != nil {
		c.Reason = fmt.Sprintf("unreadable summary.json (%v)", err)
		return c, nil
	}
	c.S = &s
	return c, nil
}

// baseline holds the change of each unary cell on one CPU model against the
// newest earlier run that measured the model cleanly.
type baseline struct {
	CPUModel string
	// Commit, Date and URL identify the earlier run.
	Commit string
	Date   string
	URL    string
	// Incomplete is set when the earlier run was not complete.
	Incomplete bool
	// CurrentRuns and PreviousRuns count the runs on CPUModel on each side.
	CurrentRuns  int
	PreviousRuns int
	// QPS and P99 hold the relative change, (now - before) / before.
	QPS map[unaryKey]float64
	P99 map[unaryKey]float64
	// Missing lists the cells the earlier run measured on CPUModel that
	// this run has no result for on CPUModel.
	Missing []unaryKey
	// ConfigChanged counts the cells measured with another configuration.
	ConfigChanged int
}

// comparison holds one baseline per CPU model of the current run that an
// earlier run shares.
type comparison struct {
	// Looked counts the earlier runs searched.
	Looked    int
	Baselines []*baseline
	// Unmatched lists the current CPU models no usable earlier run has.
	Unmatched []string
	// Unusable lists the earlier runs whose summary could not be compared.
	Unusable []candidate
}

// Usable counts the earlier runs whose summary could be compared.
func (c *comparison) Usable() int {
	return c.Looked - len(c.Unusable)
}

// runModels returns the CPU models of a summary in the order of its runs,
// with the number of runs on each. With cleanOnly, it counts only runs
// whose calls all succeeded.
func runModels(s *summary, cleanOnly bool) ([]string, map[string]int) {
	var order []string
	seen := map[string]map[string]bool{}
	for _, c := range s.Unary {
		for _, r := range c.Runs {
			if cleanOnly && !r.clean() {
				continue
			}
			if seen[r.CPUModel] == nil {
				seen[r.CPUModel] = map[string]bool{}
				order = append(order, r.CPUModel)
			}
			seen[r.CPUModel][r.Run] = true
		}
	}
	counts := map[string]int{}
	for m, runs := range seen {
		counts[m] = len(runs)
	}
	return order, counts
}

// compare compares each CPU model of cur with the newest earlier run that
// measured it cleanly, taking complete runs before incomplete ones. cands
// come newest first. It returns nil when there is no earlier run.
func compare(cur *summary, cands []candidate) *comparison {
	if len(cands) == 0 {
		return nil
	}
	c := &comparison{Looked: len(cands)}
	var usable []*summary
	for _, cd := range cands {
		if cd.S == nil {
			c.Unusable = append(c.Unusable, cd)
			continue
		}
		usable = append(usable, cd.S)
	}
	slices.SortStableFunc(usable, func(a, b *summary) int {
		switch {
		case a.Complete == b.Complete:
			return 0
		case a.Complete:
			return -1
		}
		return 1
	})
	models, curRuns := runModels(cur, false)
	for _, m := range models {
		if m == unknownModel {
			continue
		}
		var b *baseline
		for _, prev := range usable {
			if _, prevRuns := runModels(prev, true); prevRuns[m] > 0 {
				b = diff(cur, prev, m)
				b.CurrentRuns, b.PreviousRuns = curRuns[m], prevRuns[m]
				break
			}
		}
		if b == nil {
			c.Unmatched = append(c.Unmatched, m)
			continue
		}
		c.Baselines = append(c.Baselines, b)
	}
	return c
}

// diff computes the change of every cell between the runs on one CPU model.
// The earlier side counts only clean runs; on this side, a run where no call
// succeeded still counts for QPS.
func diff(cur, prev *summary, model string) *baseline {
	b := &baseline{
		CPUModel: model, Commit: prev.Commit, Date: prev.Date, URL: prev.RunURL, Incomplete: !prev.Complete,
		QPS: map[unaryKey]float64{}, P99: map[unaryKey]float64{},
	}
	now := map[unaryKey]summaryCell{}
	for _, cell := range cur.Unary {
		if _, _, n := meanOn(cell, model, false); n > 0 {
			now[cell.key()] = cell
		}
	}
	for _, old := range prev.Unary {
		oldQPS, oldP99, m := meanOn(old, model, true)
		if m == 0 {
			continue
		}
		cell, ok := now[old.key()]
		if !ok {
			b.Missing = append(b.Missing, old.key())
			continue
		}
		if cell.Config != old.Config || cell.Config.Tuning == mixedTuning {
			b.ConfigChanged++
			continue
		}
		nowQPS, nowP99, _ := meanOn(cell, model, false)
		if oldQPS > 0 {
			b.QPS[old.key()] = nowQPS/oldQPS - 1
		}
		if oldP99 > 0 && nowP99 > 0 {
			b.P99[old.key()] = nowP99/oldP99 - 1
		}
	}
	return b
}

// meanOn returns the mean QPS and P99 of a cell's runs on one CPU model and
// how many runs it took; P99 averages the runs that have one. With
// cleanOnly, it takes only runs whose calls all succeeded.
func meanOn(c summaryCell, model string, cleanOnly bool) (qps, p99 float64, n int) {
	var p99s int
	for _, r := range c.Runs {
		if r.CPUModel != model || cleanOnly && !r.clean() {
			continue
		}
		qps += r.QPS
		n++
		if r.P99Ms > 0 {
			p99 += r.P99Ms
			p99s++
		}
	}
	if n == 0 {
		return 0, 0, 0
	}
	if p99s > 0 {
		p99 /= float64(p99s)
	}
	return qps / float64(n), p99, n
}
