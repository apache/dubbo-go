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

package qos

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/metrics/probe"
)

func init() {
	mustRegister(Command{
		Name:    "help",
		Summary: "help command",
		Example: []string{"help", "help online"},
		Run:     runHelp,
	})
	mustRegister(Command{
		Name:    "version",
		Summary: "version command(show dubbo version)",
		Example: []string{"version"},
		Run: func(context.Context, *Request) (Result, error) {
			return Result{Body: fmt.Sprintf("dubbo version %q", constant.Version)}, nil
		},
	})
	// The summaries keep the trailing spaces of Dubbo Java, so help prints the
	// same table.
	registerProbe("live", "Judge if service is alive? ", probe.CheckLiveness)
	registerProbe("ready", "Judge if service is ready to work? ", probe.CheckReadiness)
	registerProbe("startup", "Judge if service has started? ", probe.CheckStartup)
}

// registerProbe adds a probe command. Like Dubbo Java's, it is PUBLIC so the
// kubelet can call it, and answers "true" with 200 or "false" with 503.
func registerProbe(name, summary string, check func(context.Context) error) {
	mustRegister(Command{
		Name:    name,
		Summary: summary,
		Level:   PermissionPublic,
		Run: func(ctx context.Context, _ *Request) (Result, error) {
			if err := check(ctx); err != nil {
				return Result{Status: http.StatusServiceUnavailable, Body: "false"}, nil
			}
			return Result{Status: http.StatusOK, Body: "true"}, nil
		},
	})
}

func mustRegister(cmd Command) {
	if err := RegisterCommand(cmd); err != nil {
		panic(err)
	}
}

func runHelp(_ context.Context, req *Request) (Result, error) {
	if args := req.Args; len(args) > 0 {
		cmd, ok := lookupCommand(args[0])
		if !ok {
			return Result{Body: "no such command:" + args[0]}, nil
		}
		var example strings.Builder
		for _, line := range cmd.Example {
			example.WriteString(line + "\n")
		}
		return Result{Body: renderTable([][2]string{
			{"COMMAND NAME", cmd.Name},
			{"EXAMPLE", example.String()},
		})}, nil
	}
	var rows [][2]string
	for _, cmd := range listCommands() {
		rows = append(rows, [2]string{cmd.Name, cmd.Summary})
	}
	return Result{Body: renderTable(rows)}, nil
}

// helpColumnWidth is the fixed width of the description column in Dubbo
// Java's help table.
const helpColumnWidth = 80

// renderTable draws a two-column table in the layout of Dubbo Java's help
// output: the first column right-aligned and as wide as its longest line, the
// second column 80 characters wide, every cell padded by one space, and a
// border around and between all rows.
func renderTable(rows [][2]string) string {
	cells := make([][2][]string, len(rows))
	first := 0
	for i, row := range rows {
		cells[i][0] = cellLines(row[0], 0)
		cells[i][1] = cellLines(row[1], helpColumnWidth)
		for _, line := range cells[i][0] {
			first = max(first, utf8.RuneCountInString(line))
		}
	}
	separator := "+" + strings.Repeat("-", first+2) + "+" + strings.Repeat("-", helpColumnWidth+2) + "+\n"
	var b strings.Builder
	for i, row := range cells {
		b.WriteString(separator)
		for j := range max(len(row[0]), len(row[1])) {
			left, right := lineAt(row[0], j), lineAt(row[1], j)
			b.WriteString("| " + strings.Repeat(" ", first-utf8.RuneCountInString(left)) + left + " | ")
			b.WriteString(right + strings.Repeat(" ", max(0, helpColumnWidth-utf8.RuneCountInString(right))) + " |\n")
		}
		if i == len(cells)-1 {
			b.WriteString(separator)
		}
	}
	return b.String()
}

// cellLines splits a cell into its lines, wrapping lines longer than width
// when width is positive.
func cellLines(text string, width int) []string {
	text = strings.ReplaceAll(text, "\t", "    ")
	var lines []string
	for line := range strings.SplitSeq(strings.TrimSuffix(text, "\n"), "\n") {
		runes := []rune(line)
		for width > 0 && len(runes) > width {
			lines = append(lines, string(runes[:width]))
			runes = runes[width:]
		}
		lines = append(lines, string(runes))
	}
	return lines
}

func lineAt(lines []string, i int) string {
	if i < len(lines) {
		return lines[i]
	}
	return ""
}
