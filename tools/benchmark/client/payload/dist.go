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

package payload

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Side selects which half of a preset a distribution describes.
type Side int

const (
	Request Side = iota
	Response
)

// PresetGoogleRPC2023 follows the RPC size study of Google's fleet in
// "A Cloud-Scale Characterization of Remote Procedure Calls" (Seemakhupt et
// al., SOSP 2023), section 2.5: the smallest RPC is 64 B; half of the methods
// have median requests under 1530 B and responses under 315 B; P90 requests
// and responses are 11.8 KB and 10 KB; P99 are 196 KB and 563 KB. The top
// percentile is truncated at 1 MiB. Request and response sizes are drawn
// independently.
const PresetGoogleRPC2023 = "google-rpc-2023"

var presets = map[string][2]string{
	PresetGoogleRPC2023: {
		"0:64,0.5:1530,0.9:11800,0.99:196000,1:1048576",
		"0:64,0.5:315,0.9:10000,0.99:563000,1:1048576",
	},
}

type point struct {
	q    float64
	size float64
}

// Dist is a size distribution given by quantile anchors. Sizes between two
// anchors are interpolated on a log scale, which suits the heavy tails of RPC
// sizes.
type Dist struct {
	spec   string
	points []point
}

// ParseDist parses a preset name or a list of quantile:size anchors such as
// "0:64,0.5:1024,1:65536". The first anchor must be at quantile 0 and the
// last at 1; quantiles and sizes must not decrease.
func ParseDist(spec string, side Side) (*Dist, error) {
	spec = strings.TrimSpace(spec)
	if p, ok := presets[spec]; ok {
		d, err := parseAnchors(p[side])
		if err != nil {
			return nil, err
		}
		d.spec = spec
		return d, nil
	}
	return parseAnchors(spec)
}

func parseAnchors(spec string) (*Dist, error) {
	d := &Dist{spec: spec}
	for anchor := range strings.SplitSeq(spec, ",") {
		qs, ss, ok := strings.Cut(strings.TrimSpace(anchor), ":")
		if !ok {
			return nil, fmt.Errorf("invalid anchor %q in %q: want quantile:size, or a preset (%s)", anchor, spec, PresetGoogleRPC2023)
		}
		q, err := strconv.ParseFloat(strings.TrimSpace(qs), 64)
		if err != nil {
			return nil, fmt.Errorf("invalid quantile in %q: %w", anchor, err)
		}
		if math.IsNaN(q) || q < 0 || q > 1 {
			return nil, fmt.Errorf("quantile must be within 0..1 in %q", anchor)
		}
		size, err := strconv.Atoi(strings.TrimSpace(ss))
		if err != nil {
			return nil, fmt.Errorf("invalid size in %q: want whole bytes: %w", anchor, err)
		}
		if size < 1 {
			return nil, fmt.Errorf("size must be at least 1 byte in %q", anchor)
		}
		if n := len(d.points); n > 0 && (q < d.points[n-1].q || float64(size) < d.points[n-1].size) {
			return nil, fmt.Errorf("quantiles and sizes must not decrease in %q", spec)
		}
		d.points = append(d.points, point{q: q, size: float64(size)})
	}
	if len(d.points) < 2 || d.points[0].q != 0 || d.points[len(d.points)-1].q != 1 {
		return nil, fmt.Errorf("distribution %q must start at quantile 0 and end at 1", spec)
	}
	return d, nil
}

// Size returns the size at quantile u in [0, 1].
func (d *Dist) Size(u float64) int {
	u = min(max(u, 0), 1)
	for i := 1; i < len(d.points); i++ {
		lo, hi := d.points[i-1], d.points[i]
		if u > hi.q && i < len(d.points)-1 {
			continue
		}
		if hi.q == lo.q {
			return int(math.Round(hi.size))
		}
		t := (u - lo.q) / (hi.q - lo.q)
		return int(math.Round(math.Exp(math.Log(lo.size) + t*(math.Log(hi.size)-math.Log(lo.size)))))
	}
	return int(d.points[len(d.points)-1].size)
}

// Max returns the largest size the distribution produces.
func (d *Dist) Max() int {
	return int(d.points[len(d.points)-1].size)
}

func (d *Dist) String() string {
	return d.spec
}
