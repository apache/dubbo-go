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

// Command report turns the results of the Benchmark workflow into a markdown
// report in the shape of the README's Benchmark Report, and compares it with
// the summaries of earlier runs.
//
//	go run ./tools/benchmark/report \
//	  -unary results/bench-unary-1 -unary results/bench-unary-2 \
//	  -stream results/bench-streaming-1 -stream results/bench-streaming-2 \
//	  -previous previous/2/summary.json -previous previous/1/summary.json \
//	  -out report
//
// Each directory holds one job's output: machine.json and data/*.json. The
// -previous summaries come newest first; each CPU model of this run is
// compared with the first of them that has the model, complete runs first.
// The command writes report.md and summary.json to -out and prints a warning
// for each failed case, missing case, input problem and regression.
package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type dirs []string

func (d *dirs) String() string { return strings.Join(*d, ",") }

func (d *dirs) Set(v string) error {
	*d = append(*d, v)
	return nil
}

type options struct {
	unary, stream dirs
	previous      dirs
	runURL        string
	commit        string
	out           string
	// actions prints the warnings as GitHub Actions annotations.
	actions bool
}

func main() {
	var o options
	flag.Var(&o.unary, "unary", "directory of one unary job (repeatable)")
	flag.Var(&o.stream, "stream", "directory of one streaming job (repeatable)")
	flag.Var(&o.previous, "previous", "summary.json of an earlier run, newest first (repeatable); a missing file is skipped")
	flag.StringVar(&o.runURL, "run-url", "", "URL of this run, recorded in summary.json")
	flag.StringVar(&o.commit, "commit", "", "commit measured (default: from the results)")
	flag.StringVar(&o.out, "out", ".", "directory for report.md and summary.json")
	flag.Parse()
	o.actions = os.Getenv("GITHUB_ACTIONS") == "true"
	if err := generate(o, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "report:", err)
		os.Exit(1)
	}
}

func generate(o options, stdout, stderr io.Writer) error {
	// Input problems become annotations next to the failures and regressions.
	var inputs []annotation
	warn := func(msg string) {
		fmt.Fprintln(stderr, "warning:", msg)
		inputs = append(inputs, annotation{Title: inputTitle, Msg: msg})
	}
	load := func(paths []string, kind string) ([]*run, error) {
		var runs []*run
		for _, p := range paths {
			r, err := loadRun(p, kind, warn)
			if err != nil {
				return nil, err
			}
			runs = append(runs, r)
		}
		return runs, nil
	}
	unary, err := load(o.unary, "unary")
	if err != nil {
		return err
	}
	stream, err := load(o.stream, "streaming")
	if err != nil {
		return err
	}
	commit, date := o.commit, ""
	results := 0
	for _, r := range append(unary, stream...) {
		commit = cmp.Or(commit, r.Machine.Commit)
		for _, res := range r.Results {
			results++
			commit = cmp.Or(commit, res.Env.GitSHA)
			if t, perr := time.Parse(time.RFC3339, res.Timestamp); perr == nil {
				if d := t.UTC().Format(time.DateOnly); date == "" || d < date {
					date = d
				}
			}
		}
	}
	if results == 0 {
		return errors.New("no results found")
	}
	date = cmp.Or(date, time.Now().UTC().Format(time.DateOnly))

	// A summary that is gone (an expired artifact) is skipped; one that
	// cannot be compared is named in the report.
	var cands []candidate
	for _, path := range o.previous {
		c, perr := readCandidate(path)
		if perr != nil {
			fmt.Fprintf(stderr, "previous summary %s skipped: %v\n", path, perr)
			continue
		}
		cands = append(cands, c)
	}
	cur := buildSummary(unary, commit, date, o.runURL)
	rep := &report{Unary: unary, Stream: stream, Commit: commit, Date: date, Compare: compare(cur, cands)}
	md := rep.Render()

	if err = os.MkdirAll(o.out, 0o755); err != nil {
		return err
	}
	if err = os.WriteFile(filepath.Join(o.out, "report.md"), []byte(md), 0o644); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cur, "", "  ")
	if err != nil {
		return err
	}
	if err = os.WriteFile(filepath.Join(o.out, "summary.json"), append(data, '\n'), 0o644); err != nil {
		return err
	}
	printAnnotations(stdout, append(inputs, rep.Annotations...), o.actions)
	return nil
}

// inputTitle is the title of a warning about the files the report read.
const inputTitle = "Benchmark input"

// maxAnnotations is the number of warning annotations GitHub shows for one
// step.
const maxAnnotations = 10

var annotationEscape = strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A")

// printAnnotations prints failures first, then input problems, then
// regressions. In GitHub Actions they become warning annotations, at most
// maxAnnotations of them; the last one then counts the rest.
func printAnnotations(w io.Writer, list []annotation, actions bool) {
	rank := map[string]int{failureTitle: 0, inputTitle: 1, regressionTitle: 2}
	list = slices.Clone(list)
	slices.SortStableFunc(list, func(a, b annotation) int { return cmp.Compare(rank[a.Title], rank[b.Title]) })
	if !actions {
		for _, a := range list {
			fmt.Fprintf(w, "%s: %s\n", a.Title, a.Msg)
		}
		return
	}
	for i, a := range list {
		if i == maxAnnotations-1 && len(list) > maxAnnotations {
			fmt.Fprintf(w, "::warning title=Benchmark report::%d more warnings, see the report and the log\n", len(list)-i)
			return
		}
		fmt.Fprintf(w, "::warning title=%s::%s\n", a.Title, annotationEscape.Replace(a.Msg))
	}
}
