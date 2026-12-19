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
	"cmp"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// streamName parses the result names of run_stream.sh.
var streamName = regexp.MustCompile(`^(.+)_generate_c(\d+)(?:_slow(\d+)_timeout(.+))?$`)

type streamCase struct {
	Framework   string
	Concurrency int
	// Slow is -1 for the sweep.
	Slow    int
	Timeout string
}

func (c streamCase) String() string {
	if c.Slow < 0 {
		return fmt.Sprintf("%s %d streams", c.Framework, c.Concurrency)
	}
	timeout := c.Timeout
	if timeout == "0" {
		timeout = "none"
	}
	return fmt.Sprintf("%s %d streams next to %d slow, send timeout %s", c.Framework, c.Concurrency, c.Slow, timeout)
}

func parseStreamCase(name string) (streamCase, bool) {
	m := streamName.FindStringSubmatch(name)
	if m == nil {
		return streamCase{}, false
	}
	c := streamCase{Framework: m[1], Slow: -1}
	c.Concurrency, _ = strconv.Atoi(m[2])
	if m[3] != "" {
		c.Slow, _ = strconv.Atoi(m[3])
		c.Timeout = m[4]
	}
	return c, true
}

// timeoutOrder sorts send timeouts by length, no timeout first.
func timeoutOrder(a, b string) int {
	d := func(s string) time.Duration {
		v, err := time.ParseDuration(s)
		if err != nil {
			return math.MaxInt64
		}
		return v
	}
	return cmp.Or(cmp.Compare(d(a), d(b)), cmp.Compare(a, b))
}

// windowPoints returns the server timeline inside the measurement window,
// or the whole timeline when the window is unknown.
func windowPoints(res *result) []timelinePoint {
	start, err1 := time.Parse(time.RFC3339Nano, res.TimelineStart)
	ws, err2 := time.Parse(time.RFC3339Nano, res.Result.WindowStart)
	if err1 != nil || err2 != nil || res.Result.WindowSeconds <= 0 {
		return res.ServerTimeline
	}
	off := ws.Sub(start).Seconds()
	var in []timelinePoint
	for _, p := range res.ServerTimeline {
		if p.T >= off && p.T <= off+res.Result.WindowSeconds {
			in = append(in, p)
		}
	}
	if len(in) == 0 {
		return res.ServerTimeline
	}
	return in
}

func median(v []float64) float64 {
	s := slices.Sorted(slices.Values(v))
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

// streams indexes the Generate results of the streaming jobs by case. A
// result without stream metrics (no call succeeded) is indexed too, so the
// notes can name it; the getters skip it.
type streams struct {
	runs  []*run
	idx   []map[streamCase]*result
	cases []streamCase
}

func newStreams(runs []*run) *streams {
	s := &streams{runs: runs, idx: make([]map[streamCase]*result, len(runs))}
	for i, run := range runs {
		s.idx[i] = map[streamCase]*result{}
		for _, res := range run.Results {
			if res.Params.CallMode != "generate" {
				continue
			}
			c, ok := parseStreamCase(res.Name)
			if !ok {
				continue
			}
			s.idx[i][c] = res
			if !slices.Contains(s.cases, c) {
				s.cases = append(s.cases, c)
			}
		}
	}
	slices.SortFunc(s.cases, func(a, b streamCase) int {
		return cmp.Or(frameworkOrder(a.Framework, b.Framework), cmp.Compare(a.Slow, b.Slow),
			timeoutOrder(a.Timeout, b.Timeout), cmp.Compare(a.Concurrency, b.Concurrency))
	})
	return s
}

// streamGetter reads one value of a result; run is the job that wrote it.
type streamGetter func(res *result, run *run) (float64, bool)

func (s *streams) measure(c streamCase, get streamGetter) value {
	var v value
	for i, run := range s.runs {
		if res := s.idx[i][c]; res != nil {
			if x, ok := get(res, run); ok {
				v.add(x)
			}
		}
	}
	return v
}

func streamsPerSec(res *result, _ *run) (float64, bool) {
	if st := res.Result.Stream; st != nil {
		return st.StreamsPerSec, true
	}
	return 0, true
}

func ttftP50(res *result, _ *run) (float64, bool) {
	if st := res.Result.Stream; st != nil && st.TTFTOverheadMs != nil {
		return st.TTFTOverheadMs.P50, true
	}
	return 0, false
}

func ttftP99(res *result, _ *run) (float64, bool) {
	if st := res.Result.Stream; st != nil && st.TTFTOverheadMs != nil {
		return st.TTFTOverheadMs.P99, true
	}
	return 0, false
}

func gapP99(res *result, _ *run) (float64, bool) {
	if st := res.Result.Stream; st != nil && st.ChunkGapMs != nil {
		return st.ChunkGapMs.P99, true
	}
	return 0, false
}

func serverCPU(res *result, _ *run) (float64, bool) {
	if s := res.Result.Server; s != nil {
		return s.CPUCores, true
	}
	return 0, false
}

// goroutinesMedian is the median of the server's goroutines in the window.
func goroutinesMedian(res *result, _ *run) (float64, bool) {
	pts := windowPoints(res)
	if len(pts) == 0 {
		return 0, false
	}
	v := make([]float64, len(pts))
	for i, p := range pts {
		v[i] = float64(p.Goroutines)
	}
	return median(v), true
}

// rssPeak is the server's highest RSS in the window.
func rssPeak(res *result, _ *run) (float64, bool) {
	var peak float64
	for _, p := range windowPoints(res) {
		peak = max(peak, p.RSSMB)
	}
	return peak, peak > 0
}

func slowStat(get func(*slowReport) int64) streamGetter {
	return func(res *result, run *run) (float64, bool) {
		if s := run.Slow[res.Name]; s != nil {
			return float64(get(s)), true
		}
		return 0, false
	}
}

func (r *report) stream() {
	s := newStreams(r.Stream)
	if len(s.cases) == 0 {
		if len(r.Stream) > 0 {
			r.printf("### AI Streaming\n\nNo streaming results.\n\n")
		}
		for _, run := range r.Stream {
			r.annotate(failureTitle, "%s produced no streaming results", run.Label)
		}
		return
	}
	var frameworks []string
	for _, c := range s.cases {
		if !slices.Contains(frameworks, c.Framework) {
			frameworks = append(frameworks, c.Framework)
		}
	}
	// The streaming tables get their own legend.
	unarySpread := r.spreadSeen
	r.spreadSeen = false
	body := r.capture(func() {
		r.sweepTable(s, frameworks)
		r.slowTable(s)
	})
	r.streamHead(frameworks)
	for _, n := range r.streamNotes(s) {
		r.printf("%s\n", n)
	}
	r.printf("\n")
	r.b.WriteString(body)
	r.spreadSeen = unarySpread || r.spreadSeen
}

func (r *report) streamHead(frameworks []string) {
	labels := make([]string, len(r.Stream))
	var shape string
	for i, run := range r.Stream {
		labels[i] = mdText(run.Label)
		for _, res := range run.Results {
			if g := res.Params.Generate; g != nil && shape == "" {
				shape = fmt.Sprintf(" Each stream sends %d chunks of %d B every %s after a %s prefill.",
					g.Chunks, g.ChunkSize, mdText(g.ChunkInterval), mdText(g.FirstChunkDelay))
			}
		}
	}
	r.printf("### AI Streaming\n\n")
	r.printf("`scripts/run_stream.sh` with %s in each job; %s (%s), the tables show their mean.%s\n\n",
		mdText(strings.Join(frameworks, " and ")), jobs(len(r.Stream)), strings.Join(labels, ", "), shape)
}

// streamNotes lists failed, cut short and missing cases, slow streams that
// failed to open, the spread legend and mixed CPU models.
func (r *report) streamNotes(s *streams) []string {
	var notes, failed []string
	var models []string
	for i, run := range s.runs {
		if len(run.Results) > 0 {
			models = append(models, run.CPUModel())
		}
		n, f := r.streamRunNotes(s, i)
		notes = append(notes, n...)
		failed = append(failed, f...)
	}
	if len(failed) == 0 {
		notes = append([]string{"- Every stream completed."}, notes...)
	} else {
		notes = append(notes, "- Streams failed or windows were cut short in "+mdText(strings.Join(failed, "; "))+".")
	}
	if r.spreadSeen {
		notes = append(notes, fmt.Sprintf("- %s marks a value whose jobs differ by more than %.0f%%.", spreadMark, spreadLimit*100))
	}
	if mixed := distinct(models); len(mixed) > 1 {
		notes = append(notes, fmt.Sprintf("- The jobs ran on different CPU models (%s); the means mix them.", mdText(strings.Join(mixed, ", "))))
	}
	return notes
}

// streamRunNotes checks the cases of run i: it returns the notes on slow
// streams and missing cases, and the failed or cut short cases.
func (r *report) streamRunNotes(s *streams, i int) (notes, failed []string) {
	run := s.runs[i]
	var absent []string
	for _, c := range s.cases {
		res := s.idx[i][c]
		if res == nil {
			absent = append(absent, c.String())
			continue
		}
		if res.Result.degraded() {
			failed = append(failed, fmt.Sprintf("%s in %s (%s)", c, run.Label, res.Result.outcome()))
			r.annotate(failureTitle, "%s in %s: %s", c, run.Label, res.Result.outcome())
		}
		if c.Slow > 0 {
			if n := r.slowNote(run, c, res); n != "" {
				notes = append(notes, n)
			}
		}
	}
	switch {
	case len(absent) == len(s.cases):
		notes = append(notes, fmt.Sprintf("- %s produced no streaming results.", mdText(run.Label)))
		r.annotate(failureTitle, "%s produced no streaming results", run.Label)
	case len(absent) > 0:
		notes = append(notes, fmt.Sprintf("- %s has no result for %s.", mdText(run.Label), mdText(strings.Join(absent, "; "))))
		for _, a := range absent {
			r.annotate(failureTitle, "%s has no result for %s", run.Label, a)
		}
	}
	return notes, failed
}

// slowNote returns the note on a slow-stream case whose slow client report
// is missing or shows streams that failed to open, and "" otherwise.
func (r *report) slowNote(run *run, c streamCase, res *result) string {
	sr := run.Slow[res.Name]
	switch {
	case sr == nil:
		r.annotate(failureTitle, "%s has no slow client report for %s", run.Label, c)
		return fmt.Sprintf("- %s has no slow client report for %s.", mdText(run.Label), mdText(c.String()))
	case sr.OpenFailures > 0:
		r.annotate(failureTitle, "%s in %s: %d slow streams failed to open", c, run.Label, sr.OpenFailures)
		return fmt.Sprintf("- In %s, %d slow streams of %s failed to open (%d opened).",
			mdText(run.Label), sr.OpenFailures, mdText(c.String()), sr.Opened)
	}
	return ""
}

func (r *report) sweepTable(s *streams, frameworks []string) {
	var sweep []int
	for _, c := range s.cases {
		if c.Slow < 0 && !slices.Contains(sweep, c.Concurrency) {
			sweep = append(sweep, c.Concurrency)
		}
	}
	if len(sweep) == 0 {
		return
	}
	slices.Sort(sweep)
	fw := mdText(strings.Join(frameworks, " / "))
	r.header("Concurrent streams", "Streams/s ("+fw+")", "Server CPU cores ("+fw+")",
		"First chunk minus prefill P50 / P99 ms ("+mdText(strings.Join(frameworks, " · "))+")", "Chunk gap P99 ms ("+fw+")")
	for _, n := range sweep {
		var sps, cpu, ovh, gap []string
		for _, f := range frameworks {
			c := streamCase{Framework: f, Concurrency: n, Slow: -1}
			sps = append(sps, r.cell(s.measure(c, streamsPerSec), fixed(0)))
			cpu = append(cpu, r.cell(s.measure(c, serverCPU), fixed(2)))
			ovh = append(ovh, r.cell(s.measure(c, ttftP50), ms)+" / "+r.cell(s.measure(c, ttftP99), ms))
			gap = append(gap, r.cell(s.measure(c, gapP99), ms))
		}
		r.row(strconv.Itoa(n), strings.Join(sps, " / "), strings.Join(cpu, " / "), strings.Join(ovh, " · "), strings.Join(gap, " / "))
	}
	r.printf("\n")
}

func (r *report) slowTable(s *streams) {
	cases, lead := slowCases(s)
	if len(cases) == 0 {
		return
	}
	r.printf("%s:\n\n", lead)
	r.header("Server", "Slow streams", "Send timeout", "First chunk minus prefill P99 ms", "Chunk gap P99 ms",
		"Server goroutines (median)", "Server RSS peak (MB)", "Slow streams reset by the server (of the holds that ended)")
	for _, c := range cases {
		timeout := c.Timeout
		if timeout == "0" {
			timeout = "none"
		}
		r.row(mdText(c.Framework), strconv.Itoa(c.Slow), mdText(timeout),
			r.cell(s.measure(c, ttftP99), ms), r.cell(s.measure(c, gapP99), ms),
			r.cell(s.measure(c, goroutinesMedian), fixed(0)), r.cell(s.measure(c, rssPeak), fixed(0)), r.resetCell(s, c))
	}
	r.printf("\n")
}

// slowCases returns the cases with slow streams beside them and the line
// that leads their table.
func slowCases(s *streams) ([]streamCase, string) {
	var cases []streamCase
	var normal []int
	var holds []string
	for _, c := range s.cases {
		if c.Slow < 0 {
			continue
		}
		cases = append(cases, c)
		if !slices.Contains(normal, c.Concurrency) {
			normal = append(normal, c.Concurrency)
		}
		holds = append(holds, s.holds(c)...)
	}
	lead := "Normal streams next to slow streams"
	if len(normal) == 1 {
		lead = fmt.Sprintf("%d normal streams next to slow streams", normal[0])
	}
	if h := distinct(holds); len(h) == 1 {
		lead += " held for " + mdText(h[0])
	}
	return cases, lead
}

// holds returns how long the slow client of each run held its streams in
// case c.
func (s *streams) holds(c streamCase) []string {
	var holds []string
	for i, run := range s.runs {
		if res := s.idx[i][c]; res != nil {
			if sr := run.Slow[res.Name]; sr != nil {
				holds = append(holds, sr.Hold)
			}
		}
	}
	return holds
}

// resetCell formats the slow streams the server reset out of the holds that
// ended; it is empty for a case without slow streams.
func (r *report) resetCell(s *streams, c streamCase) string {
	if c.Slow <= 0 {
		return ""
	}
	ended := s.measure(c, slowStat((*slowReport).holdsEnded))
	if len(ended.vals) == 0 {
		return missing
	}
	resets := s.measure(c, slowStat(func(sr *slowReport) int64 { return sr.ResetByServer }))
	return r.cell(resets, fixed(0)) + " of " + r.cell(ended, fixed(0))
}
