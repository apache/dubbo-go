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
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	// spreadLimit flags a value whose runs differ by more than this share
	// of the smaller one.
	spreadLimit = 0.15
	// regressionLimit warns when QPS drops or P99 grows by more than this
	// share against the earlier run on the same CPU model.
	regressionLimit = 0.20

	spreadMark = "⚠"
	missing    = "–"

	// The frameworks of the client and server cost table. grpcServer runs
	// the gRPC-Go server of grpc with the Dubbo-Go client of dubbo-go.
	dubboGo    = "dubbo-go"
	grpc       = "grpc"
	grpcServer = "grpc-server"

	failureTitle    = "Benchmark failure"
	regressionTitle = "Benchmark regression"
)

type unaryKey struct {
	Framework   string
	Size        int
	Concurrency int
}

func (k unaryKey) String() string {
	return fmt.Sprintf("%s %s c%d", k.Framework, sizeLabel(k.Size), k.Concurrency)
}

// value is one measurement across runs.
type value struct {
	vals []float64
}

func (v *value) add(x float64) {
	v.vals = append(v.vals, x)
}

func (v value) mean() float64 {
	var s float64
	for _, x := range v.vals {
		s += x
	}
	return s / float64(len(v.vals))
}

// spread reports whether the runs differ by more than spreadLimit.
func (v value) spread() bool {
	if len(v.vals) < 2 {
		return false
	}
	lo, hi := slices.Min(v.vals), slices.Max(v.vals)
	if lo <= 0 {
		return hi > 0
	}
	return (hi-lo)/lo > spreadLimit
}

// annotation is a warning for the workflow run.
type annotation struct {
	Title string
	Msg   string
}

// report renders the markdown report of a workflow run.
type report struct {
	Unary  []*run
	Stream []*run
	Commit string
	Date   string
	// Compare is nil when there is no earlier run.
	Compare *comparison

	b          *strings.Builder
	spreadSeen bool
	// Annotations lists the failures and regressions found while rendering.
	Annotations []annotation
}

func (r *report) printf(format string, args ...any) {
	fmt.Fprintf(r.b, format, args...)
}

func (r *report) annotate(title, format string, args ...any) {
	r.Annotations = append(r.Annotations, annotation{Title: title, Msg: fmt.Sprintf(format, args...)})
}

// capture returns what f writes, leaving it out of the report.
func (r *report) capture(f func()) string {
	outer := r.b
	r.b = &strings.Builder{}
	f()
	s := r.b.String()
	r.b = outer
	return s
}

// cell formats the mean of v and marks a spread between the runs.
func (r *report) cell(v value, format func(float64) string) string {
	if len(v.vals) == 0 {
		return missing
	}
	s := format(v.mean())
	if v.spread() {
		s += " " + spreadMark
		r.spreadSeen = true
	}
	return s
}

func (r *report) row(cells ...string) {
	r.printf("| %s |\n", strings.Join(cells, " | "))
}

func (r *report) header(cells ...string) {
	r.row(cells...)
	sep := make([]string, len(cells))
	for i := range sep {
		sep[i] = "---"
	}
	r.row(sep...)
}

// frameworkOrder sorts the frameworks of the report first, the rest by name.
func frameworkOrder(a, b string) int {
	rank := func(f string) int {
		switch f {
		case dubboGo:
			return 0
		case "dubbo-java":
			return 1
		case grpc:
			return 2
		case grpcServer:
			return 3
		}
		return 4
	}
	return cmp.Or(cmp.Compare(rank(a), rank(b)), cmp.Compare(a, b))
}

func sizeLabel(n int) string {
	switch {
	case n >= 1<<20 && n%(1<<20) == 0:
		return fmt.Sprintf("%dMiB", n>>20)
	case n >= 1<<10 && n%(1<<10) == 0:
		return fmt.Sprintf("%dKiB", n>>10)
	}
	return fmt.Sprintf("%dB", n)
}

// thousands formats x rounded to an integer with comma separators.
func thousands(x float64) string {
	s := strconv.FormatInt(int64(math.Round(x)), 10)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

func fixed(digits int) func(float64) string {
	return func(x float64) string { return strconv.FormatFloat(x, 'f', digits, 64) }
}

// ms formats milliseconds with one decimal below 100.
func ms(x float64) string {
	if x >= 100 {
		return strconv.FormatFloat(x, 'f', 0, 64)
	}
	return strconv.FormatFloat(x, 'f', 1, 64)
}

// percent formats a relative change with one decimal; a change that rounds
// to zero prints as +0.0%.
func percent(x float64) string {
	v := math.Round(x*1000) / 10
	if v == 0 {
		v = 0
	}
	return fmt.Sprintf("%+.1f%%", v)
}

var hexOnly = regexp.MustCompile(`^[0-9a-fA-F]+$`)

// shortSHA shortens a commit hash; anything else prints as unknown.
func shortSHA(s string) string {
	if !hexOnly.MatchString(s) {
		return "unknown"
	}
	if len(s) > 7 {
		return s[:7]
	}
	return s
}

var mdSpecial = strings.NewReplacer(
	`\`, `\\`, "|", `\|`, "`", "\\`", "*", `\*`, "_", `\_`,
	"[", `\[`, "]", `\]`, "<", "&lt;", ">", "&gt;", "\r", " ", "\n", " ",
)

// mdText escapes a string from the results or an earlier summary for a
// markdown table or sentence.
func mdText(s string) string {
	return mdSpecial.Replace(s)
}

// safeURL returns u when it is a plain https URL a markdown link can carry,
// and "" otherwise.
func safeURL(u string) string {
	parsed, err := url.Parse(u)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || strings.ContainsAny(u, "()[]<> `\"\\\r\n") {
		return ""
	}
	return u
}

// runRef names an earlier run: its short commit, linked to the run.
func runRef(commit, link string) string {
	if u := safeURL(link); u != "" {
		return fmt.Sprintf("[%s](%s)", shortSHA(commit), u)
	}
	return "`" + shortSHA(commit) + "`"
}

// distinct returns the distinct values in order of appearance.
func distinct(vals []string) []string {
	var out []string
	for _, v := range vals {
		if v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

// Render returns the markdown report.
func (r *report) Render() string {
	r.b = &strings.Builder{}
	r.Annotations = nil
	r.printf("## Benchmark Report\n\n")
	r.printf("Commit `%s`, measured on %s.\n\n", shortSHA(r.Commit), mdText(r.Date))
	r.environment()
	r.unary()
	r.stream()
	return r.b.String()
}

func (r *report) environment() {
	r.printf("### Test Environment\n\n")
	r.header("Job", "CPU model", "vCPUs", "Go", "Java", "Dubbo-Java")
	runs := append(slices.Clone(r.Unary), r.Stream...)
	pinned := len(runs) > 0
	for _, run := range runs {
		goVersion := run.Machine.GoVersion
		vcpus := missing
		if run.Machine.NProc > 0 {
			vcpus = strconv.Itoa(run.Machine.NProc)
		}
		for _, res := range run.Results {
			goVersion = cmp.Or(goVersion, res.Env.GoVersion)
			if vcpus == missing && res.Env.HostCPUs > 0 {
				vcpus = strconv.Itoa(res.Env.HostCPUs)
			}
		}
		r.row(mdText(run.Label), mdText(run.CPUModel()), vcpus, mdText(cmp.Or(goVersion, missing)),
			mdText(cmp.Or(run.Machine.JavaVersion, missing)), mdText(cmp.Or(run.Machine.DubboJavaVersion, missing)))
		pinned = pinned && run.Machine.Pinned != nil && *run.Machine.Pinned
	}
	r.printf("\n")
	r.tunings(runs)
	if pinned {
		r.printf("In every job `scripts/common.sh` pinned the server and the client to separate halves of the physical cores; the servers ran one after another.\n\n")
	}
}

// tunings names the GC settings and PGO profiles the jobs ran with, when
// some job left the Go defaults. When a tuning applies to only some frameworks
// in a job, those frameworks are named alongside the jobs.
func (r *report) tunings(runs []*run) {
	type groupKey struct {
		tuning     string
		frameworks string
	}
	var order []groupKey
	jobs := map[groupKey][]string{}
	for _, run := range runs {
		allFws := map[string]bool{}
		byTuning := map[string][]string{}
		var runTunings []string
		for _, res := range run.Results {
			if res.Params.Framework != "" {
				allFws[res.Params.Framework] = true
			}
			t := res.tuning()
			if t == "" {
				continue
			}
			if !slices.Contains(runTunings, t) {
				runTunings = append(runTunings, t)
			}
			if res.Params.Framework != "" && !slices.Contains(byTuning[t], res.Params.Framework) {
				byTuning[t] = append(byTuning[t], res.Params.Framework)
			}
		}
		for _, t := range runTunings {
			fws := byTuning[t]
			fwLabel := ""
			if len(allFws) > 1 && len(fws) > 0 && len(fws) < len(allFws) {
				slices.SortFunc(fws, frameworkOrder)
				fwLabel = strings.Join(fws, ", ")
			}
			k := groupKey{tuning: t, frameworks: fwLabel}
			if !slices.Contains(order, k) {
				order = append(order, k)
			}
			if !slices.Contains(jobs[k], run.Label) {
				jobs[k] = append(jobs[k], run.Label)
			}
		}
	}
	for _, k := range order {
		scope := strings.Join(jobs[k], ", ")
		if k.frameworks != "" {
			scope += " (" + k.frameworks + ")"
		}
		r.printf("Go runtime settings of %s: %s.\n\n", mdText(scope), mdText(k.tuning))
	}
}

// unaryIndex maps each run's closed-loop unary results by case. A second
// result for a case in one run replaces the first; dups names them.
func unaryIndex(runs []*run) (idx []map[unaryKey]*result, keys []unaryKey, dups []string) {
	idx = make([]map[unaryKey]*result, len(runs))
	for i, run := range runs {
		idx[i] = map[unaryKey]*result{}
		for _, res := range run.Results {
			if res.Params.CallMode != "unary" || res.Params.Load != "" && res.Params.Load != "closed" {
				continue
			}
			k := unaryKey{Framework: res.Params.Framework, Size: res.Params.PayloadSize, Concurrency: res.Params.Concurrency}
			if old := idx[i][k]; old != nil {
				dups = append(dups, fmt.Sprintf("%s has two results for %s, %s and %s; the report uses %s",
					run.Label, k, old.Name, res.Name, res.Name))
			}
			idx[i][k] = res
			if !slices.Contains(keys, k) {
				keys = append(keys, k)
			}
		}
	}
	slices.SortFunc(keys, func(a, b unaryKey) int {
		return cmp.Or(cmp.Compare(a.Size, b.Size), cmp.Compare(a.Concurrency, b.Concurrency), frameworkOrder(a.Framework, b.Framework))
	})
	return idx, keys, dups
}

// buildSummary collects the unary results of every run for later runs to
// compare with.
func buildSummary(runs []*run, commit, date, runURL string) *summary {
	s := &summary{SchemaVersion: summarySchemaVersion, Commit: commit, Date: date, RunURL: runURL}
	idx, keys, _ := unaryIndex(runs)
	s.Complete = len(runs) >= 2 && len(keys) > 0
	for _, k := range keys {
		cell := summaryCell{Framework: k.Framework, PayloadSize: k.Size, Concurrency: k.Concurrency}
		for i, run := range runs {
			res := idx[i][k]
			if res == nil {
				s.Complete = false
				continue
			}
			if len(cell.Runs) == 0 {
				p := res.Params
				cell.Config = cellConfig{
					Load: p.Load, Serialization: p.Serialization, Compression: p.Compression,
					Warmup: p.Warmup, Duration: p.Duration, ResultSchemaVersion: res.SchemaVersion,
					Tuning: res.tuning(),
				}
			}
			sr := summaryRun{
				Run: run.Label, CPUModel: run.CPUModel(), QPS: res.Result.QPS,
				SuccessRate: res.Result.SuccessRate, Interrupted: res.Result.Interrupted,
			}
			if res.Result.LatencyMs != nil {
				sr.P99Ms = res.Result.LatencyMs.P99
			}
			s.Complete = s.Complete && sr.clean()
			cell.Runs = append(cell.Runs, sr)
		}
		if tuningMixed(idx, k) {
			cell.Config.Tuning = mixedTuning
			s.Complete = false
		}
		s.Unary = append(s.Unary, cell)
	}
	return s
}

// tuningMixed reports whether the runs of a cell used different Go runtime
// settings.
func tuningMixed(idx []map[unaryKey]*result, k unaryKey) bool {
	var first *result
	for _, m := range idx {
		res := m[k]
		if res == nil {
			continue
		}
		if first == nil {
			first = res
		} else if res.tuning() != first.tuning() {
			return true
		}
	}
	return false
}

func (r *report) unary() {
	idx, keys, dups := unaryIndex(r.Unary)
	if len(keys) == 0 {
		r.printf("No unary results.\n\n")
		for _, run := range r.Unary {
			r.annotate(failureTitle, "%s produced no unary results", run.Label)
		}
		return
	}
	var sizes, concs []int
	var ser, comp, load, timing []string
	for i := range r.Unary {
		for _, k := range keys {
			res := idx[i][k]
			if res == nil {
				continue
			}
			ser = append(ser, res.Params.Serialization)
			comp = append(comp, res.Params.Compression)
			load = append(load, res.Params.Load)
			timing = append(timing, res.Params.Warmup+" / "+res.Params.Duration)
		}
	}
	for _, k := range keys {
		if !slices.Contains(sizes, k.Size) {
			sizes = append(sizes, k.Size)
		}
		if !slices.Contains(concs, k.Concurrency) {
			concs = append(concs, k.Concurrency)
		}
	}
	slices.Sort(concs)
	sizeLabels := make([]string, len(sizes))
	for i, s := range sizes {
		sizeLabels[i] = sizeLabel(s)
	}
	concLabels := make([]string, len(concs))
	for i, c := range concs {
		concLabels[i] = strconv.Itoa(c)
	}
	runLabels := make([]string, len(r.Unary))
	for i, run := range r.Unary {
		runLabels[i] = mdText(run.Label)
	}

	r.printf("### Test Configuration\n\n")
	r.header("Parameter", "Value")
	r.row("Call Mode", "unary")
	r.row("Serialization", mdText(strings.Join(distinct(ser), " / ")))
	r.row("Compression", mdText(strings.Join(distinct(comp), " / ")))
	r.row("Load", mdText(strings.Join(distinct(load), " / ")))
	r.row("Payload Size", strings.Join(sizeLabels, " / "))
	r.row("Concurrency", strings.Join(concLabels, " / "))
	r.row("Warmup / Duration", mdText(strings.Join(distinct(timing), ", "))+" per case")
	r.row("Runs", fmt.Sprintf("%d (%s), the tables show their mean", len(r.Unary), strings.Join(runLabels, ", ")))
	r.printf("\n")

	// Render the tables first: the notes above them depend on the marks used.
	tables := r.capture(func() { r.unaryTables(idx, keys, sizes, concs) })
	for _, n := range r.unaryNotes(idx, keys, dups) {
		r.printf("%s\n", n)
	}
	r.printf("\n%s", tables)
}

func (r *report) unaryNotes(idx []map[unaryKey]*result, keys []unaryKey, dups []string) []string {
	var notes, failed []string
	for i, run := range r.Unary {
		var absent []string
		for _, k := range keys {
			res := idx[i][k]
			if res == nil {
				absent = append(absent, k.String())
				continue
			}
			if res.Result.degraded() {
				failed = append(failed, fmt.Sprintf("%s in %s (%s)", k, run.Label, res.Result.outcome()))
				r.annotate(failureTitle, "%s in %s: %s", k, run.Label, res.Result.outcome())
			}
		}
		switch {
		case len(absent) == len(keys):
			notes = append(notes, fmt.Sprintf("- %s produced no unary results.", mdText(run.Label)))
			r.annotate(failureTitle, "%s produced no unary results", run.Label)
		case len(absent) > 0:
			notes = append(notes, fmt.Sprintf("- %s has no result for %s.", mdText(run.Label), mdText(strings.Join(absent, ", "))))
			for _, a := range absent {
				r.annotate(failureTitle, "%s has no result for %s", run.Label, a)
			}
		}
	}
	if len(failed) == 0 {
		notes = append([]string{"- Every call succeeded."}, notes...)
	} else {
		notes = append(notes, "- Calls failed or windows were cut short in "+mdText(strings.Join(failed, ", "))+".")
	}
	for _, d := range dups {
		notes = append(notes, "- "+mdText(d)+".")
	}
	var mixed []string
	for _, k := range keys {
		if tuningMixed(idx, k) {
			mixed = append(mixed, k.String())
		}
	}
	if len(mixed) > 0 {
		notes = append(notes, "- The runs of "+mdText(strings.Join(mixed, ", "))+
			" used different Go runtime settings; their means mix them, and later runs do not compare with them.")
	}
	if r.spreadSeen {
		notes = append(notes, fmt.Sprintf("- %s marks a value whose runs differ by more than %.0f%%.", spreadMark, spreadLimit*100))
	}
	// Each job runs on one machine, so a table mixes CPU models in every
	// value or in none: one note says it for all of them.
	if models := r.unaryModels(); len(models) > 1 {
		notes = append(notes, fmt.Sprintf("- The runs ran on different CPU models (%s); the means mix them.", mdText(strings.Join(models, ", "))))
	}
	return append(notes, r.compareNotes()...)
}

func (r *report) compareNotes() []string {
	c := r.Compare
	if c == nil {
		return []string{"- No earlier run to compare with."}
	}
	var notes []string
	for _, b := range c.Baselines {
		run := "run"
		if b.Incomplete {
			run = "run (an incomplete one)"
		}
		notes = append(notes, fmt.Sprintf("- %s: the newest earlier %s with a clean job on %s, from %s (%s here, %s there).",
			changeHeadLink(b), run, mdText(b.CPUModel), mdText(cmp.Or(b.Date, "an unknown date")), jobs(b.CurrentRuns), jobs(b.PreviousRuns)))
		if b.ConfigChanged > 0 {
			notes = append(notes, fmt.Sprintf("- %d cells were measured with another configuration in %s and have no change on %s.",
				b.ConfigChanged, runRef(b.Commit, b.URL), mdText(shortModel(b.CPUModel))))
		}
		if len(b.Missing) > 0 {
			var names []string
			for _, k := range b.Missing {
				names = append(names, k.String())
				r.annotate(failureTitle, "%s: measured on %s in %s, missing from this run", k, b.CPUModel, shortSHA(b.Commit))
			}
			notes = append(notes, fmt.Sprintf("- %s measured %s on %s; this run has no result for them on that model.",
				runRef(b.Commit, b.URL), mdText(strings.Join(names, ", ")), mdText(shortModel(b.CPUModel))))
		}
	}
	for _, m := range c.Unmatched {
		if c.Usable() == 0 {
			break
		}
		notes = append(notes, fmt.Sprintf("- None of the %d usable earlier runs had a clean job on %s, so it has no change column.", c.Usable(), mdText(m)))
	}
	if len(c.Unusable) > 0 {
		var refs []string
		for _, cd := range c.Unusable {
			ref := runRef(cd.Commit, cd.URL)
			if cd.Commit == "" && safeURL(cd.URL) == "" {
				ref = "`" + mdText(cd.Path) + "`"
			}
			refs = append(refs, ref+": "+mdText(cd.Reason))
		}
		notes = append(notes, "- Could not compare with "+strings.Join(refs, "; ")+".")
	}
	if len(c.Baselines) > 0 {
		notes = append(notes, fmt.Sprintf("- A bold change is a regression of more than %.0f%%.", regressionLimit*100))
	}
	return notes
}

func jobs(n int) string {
	if n == 1 {
		return "1 job"
	}
	return fmt.Sprintf("%d jobs", n)
}

// unaryModels lists the CPU models of the unary jobs that wrote results.
func (r *report) unaryModels() []string {
	var models []string
	for _, run := range r.Unary {
		if len(run.Results) > 0 {
			models = append(models, run.CPUModel())
		}
	}
	return distinct(models)
}

// modelNoise matches the parts of a CPU model name a column header can drop.
var modelNoise = regexp.MustCompile(`(?i)\((R|TM)\)|\b\d+-Core\b|\bProcessor\b|\bCPU\b|^\s*(Intel|AMD)\b`)

// shortModel shortens a CPU model name for a column header, e.g.
// "AMD EPYC 9V74 80-Core Processor" to "EPYC 9V74".
func shortModel(m string) string {
	return cmp.Or(strings.Join(strings.Fields(modelNoise.ReplaceAllString(m, "")), " "), m)
}

// changeHead names the change column of a baseline in its header.
func changeHead(b *baseline) string {
	return fmt.Sprintf("Change vs %s on %s", shortSHA(b.Commit), mdText(shortModel(b.CPUModel)))
}

// changeHeadLink is changeHead with the commit linked to its run.
func changeHeadLink(b *baseline) string {
	return fmt.Sprintf("Change vs %s on %s", runRef(b.Commit, b.URL), mdText(shortModel(b.CPUModel)))
}

// changeCell formats a change and records a warning for a regression.
func (r *report) changeCell(b *baseline, changes map[unaryKey]float64, k unaryKey, metric string, worse func(float64) bool) string {
	ch, ok := changes[k]
	if !ok {
		return missing
	}
	s := percent(ch)
	if worse(ch) {
		r.annotate(regressionTitle, "%s %s %s vs %s on %s", k, metric, s, shortSHA(b.Commit), b.CPUModel)
		return "**" + s + "**"
	}
	return s
}

// unaryCases holds the unary results of every run by case.
type unaryCases []map[unaryKey]*result

// measure collects one value of case k from every run that has it.
func (u unaryCases) measure(k unaryKey, get func(*step) (float64, bool)) value {
	var v value
	for _, runs := range u {
		if res := runs[k]; res != nil {
			if x, ok := get(res.Result); ok {
				v.add(x)
			}
		}
	}
	return v
}

// bottleneck joins the distinct bottleneck verdicts of case k across runs.
func (u unaryCases) bottleneck(k unaryKey) string {
	var verdicts []string
	for _, runs := range u {
		if res := runs[k]; res != nil && res.Result.Bottleneck != nil {
			verdicts = append(verdicts, res.Result.Bottleneck.Bottleneck)
		}
	}
	return cmp.Or(strings.Join(distinct(verdicts), " / "), missing)
}

// QPS counts successful calls, so a case where every call failed shows 0.
func stepQPS(s *step) (float64, bool) { return s.QPS, true }

func stepP99(s *step) (float64, bool) {
	if s.LatencyMs == nil {
		return 0, false
	}
	return s.LatencyMs.P99, true
}

func stepServerCPU(s *step) (float64, bool) {
	if s.Server == nil {
		return 0, false
	}
	return s.Server.CPUCores, true
}

func stepServerRSS(s *step) (float64, bool) {
	if s.Server == nil || s.Server.RSSMB == 0 {
		return 0, false
	}
	return s.Server.RSSMB, true
}

func qpsWorse(x float64) bool { return x < -regressionLimit }

func p99Worse(x float64) bool { return x > regressionLimit }

func (r *report) unaryTables(idx []map[unaryKey]*result, keys []unaryKey, sizes, concs []int) {
	for _, size := range sizes {
		r.payloadTable(idx, keys, size, concs)
	}
	r.costTable(idx, keys, sizes, concs)
	// Resource usage of the smallest payload at the highest concurrency, as
	// in the snapshot of the README.
	r.resourceTable(idx, keys, sizes[0], concs[len(concs)-1])
}

// payloadTable writes the QPS and P99 of one payload size, with a change
// column per baseline next to each.
func (r *report) payloadTable(idx unaryCases, keys []unaryKey, size int, concs []int) {
	var baselines []*baseline
	if r.Compare != nil {
		baselines = r.Compare.Baselines
	}
	var heads []string
	for _, b := range baselines {
		heads = append(heads, changeHead(b))
	}
	r.printf("### %d bytes Payload\n\n", size)
	head := append([]string{"Concurrency", "Framework", "QPS"}, heads...)
	head = append(append(head, "P99 ms"), heads...)
	r.header(head...)
	for _, c := range concs {
		for _, k := range keys {
			if k.Size != size || k.Concurrency != c {
				continue
			}
			row := []string{strconv.Itoa(c), k.Framework, r.cell(idx.measure(k, stepQPS), thousands)}
			for _, b := range baselines {
				row = append(row, r.changeCell(b, b.QPS, k, "QPS", qpsWorse))
			}
			row = append(row, r.cell(idx.measure(k, stepP99), fixed(2)))
			for _, b := range baselines {
				row = append(row, r.changeCell(b, b.P99, k, "P99", p99Worse))
			}
			r.row(row...)
		}
	}
	r.printf("\n")
}

// costTable splits the gap between dubbo-go and grpc into the client and
// the server with the grpc-server case. A run without it has no table.
func (r *report) costTable(idx unaryCases, keys []unaryKey, sizes, concs []int) {
	if !slices.ContainsFunc(keys, func(k unaryKey) bool { return k.Framework == grpcServer }) {
		return
	}
	var rows [][]string
	var starred bool
	for _, size := range sizes {
		for _, c := range concs {
			key := func(fw string) unaryKey { return unaryKey{Framework: fw, Size: size, Concurrency: c} }
			dg, g, gs := key(dubboGo), key(grpc), key(grpcServer)
			// Each ratio comes from one run at a time, so a ratio never
			// divides results of two machines.
			var client, server, both value
			var clientBound bool
			for _, runs := range idx {
				dgQPS, okDG := runQPS(runs, dg)
				gQPS, okG := runQPS(runs, g)
				gsQPS, okGS := runQPS(runs, gs)
				if !okDG || !okG || !okGS || dgQPS <= 0 || gQPS <= 0 || gsQPS <= 0 {
					continue
				}
				client.add(gsQPS / gQPS)
				server.add(dgQPS / gsQPS)
				both.add(dgQPS / gQPS)
				// "both" includes the client, so Server is an upper bound too.
				if b := runs[gs].Result.Bottleneck; b != nil && (b.Bottleneck == "client" || b.Bottleneck == "both") {
					clientBound = true
				}
			}
			cells := []string{
				r.ratioCell(client, idx.failedAgainst(gs, g)),
				r.ratioCell(server, idx.failedAgainst(dg, gs)),
				r.ratioCell(both, idx.failedAgainst(dg, g)),
			}
			if cells[0] == missing && cells[1] == missing && cells[2] == missing {
				continue
			}
			if clientBound && cells[1] != missing {
				cells[1] += " *"
				starred = true
			}
			rows = append(rows, append(append([]string{sizeLabel(size), strconv.Itoa(c)}, cells...), idx.bottleneck(gs)))
		}
	}
	if len(rows) == 0 {
		return
	}
	r.printf("### Client and Server Cost\n\n")
	r.printf("`grpc-server` drives the gRPC-Go server of `grpc` with the Dubbo-Go client that drives `dubbo-go` and `dubbo-java`. ")
	r.printf("Client is Dubbo-Go / gRPC-Go on the client side (grpc-server / grpc), Server is Dubbo-Go / gRPC-Go on the server side (dubbo-go / grpc-server) ")
	r.printf("and Both is Dubbo-Go / gRPC-Go on both sides (dubbo-go / grpc). ")
	r.printf("Each is a QPS ratio taken per run, from the runs with successful calls in all three cases, and averaged with the geometric mean, so Client × Server = Both; ")
	r.printf("below 1 the Dubbo-Go side is slower. ")
	r.printf("When the Dubbo-Go client is the bottleneck of `grpc-server`, the Server column still includes client cost and is an upper bound.\n\n")
	r.header("Payload", "Concurrency", "Client", "Server", "Both", "grpc-server bottleneck")
	for _, row := range rows {
		r.row(row...)
	}
	if starred {
		r.printf("\n`*`: the Dubbo-Go client was a bottleneck of `grpc-server`, alone or with the server, in a run behind the Server value.\n")
	}
	r.printf("\n")
}

// runQPS returns the QPS of case k in one run and whether the run has it.
func runQPS(runs map[unaryKey]*result, k unaryKey) (float64, bool) {
	res := runs[k]
	if res == nil {
		return 0, false
	}
	return res.Result.QPS, true
}

// failedAgainst reports whether some run has case num with no successful
// call next to case den with some.
func (u unaryCases) failedAgainst(num, den unaryKey) bool {
	for _, runs := range u {
		n, okN := runQPS(runs, num)
		d, okD := runQPS(runs, den)
		if okN && okD && n <= 0 && d > 0 {
			return true
		}
	}
	return false
}

// ratioCell formats the geometric mean of per-run ratios and marks a spread
// between the runs. Without a ratio, it shows 0 when the numerator case ran
// and every call failed, and missing otherwise.
func (r *report) ratioCell(v value, failed bool) string {
	if len(v.vals) == 0 {
		if failed {
			return fixed(2)(0)
		}
		return missing
	}
	var logSum float64
	for _, x := range v.vals {
		logSum += math.Log(x)
	}
	s := fixed(2)(math.Exp(logSum / float64(len(v.vals))))
	if v.spread() {
		s += " " + spreadMark
		r.spreadSeen = true
	}
	return s
}

// resourceTable writes the server resources and the bottleneck of one
// payload size at one concurrency.
func (r *report) resourceTable(idx unaryCases, keys []unaryKey, size, conc int) {
	r.printf("### Resource Usage (%s Payload, %d Concurrency)\n\n", sizeLabel(size), conc)
	r.header("Framework", "Server CPU (cores)", "Server RSS (MB)", "Bottleneck")
	for _, k := range keys {
		if k.Size != size || k.Concurrency != conc {
			continue
		}
		r.row(k.Framework, r.cell(idx.measure(k, stepServerCPU), fixed(2)), r.cell(idx.measure(k, stepServerRSS), fixed(0)),
			idx.bottleneck(k))
	}
	r.printf("\n")
}
