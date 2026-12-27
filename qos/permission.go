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
	"math"
	"net"
	"net/netip"
	"strconv"
	"strings"
)

import (
	"github.com/dubbogo/gost/log/logger"
)

// PermissionLevel is the level a caller needs to run a command, as in Dubbo
// Java: PUBLIC < PROTECTED < PRIVATE, and NONE, which turns off anonymous
// access.
type PermissionLevel int

const (
	PermissionNone      PermissionLevel = math.MinInt32
	PermissionPublic    PermissionLevel = 1
	PermissionProtected PermissionLevel = 2
	PermissionPrivate   PermissionLevel = 3
)

func (l PermissionLevel) String() string {
	switch l {
	case PermissionNone:
		return "NONE"
	case PermissionPublic:
		return "PUBLIC"
	case PermissionProtected:
		return "PROTECTED"
	case PermissionPrivate:
		return "PRIVATE"
	}
	return strconv.Itoa(int(l))
}

var permissionLevels = []PermissionLevel{PermissionPublic, PermissionProtected, PermissionPrivate, PermissionNone}

// ParsePermissionLevel reads a level as Dubbo Java does: a string of digits
// by its numeric value, anything else by name, ignoring case and surrounding
// spaces. A string that matches no level is PUBLIC.
func ParsePermissionLevel(s string) PermissionLevel {
	if isDigits(s) {
		for _, level := range permissionLevels {
			if s == strconv.Itoa(int(level)) {
				return level
			}
		}
		return PermissionPublic
	}
	name := strings.TrimSpace(s)
	for _, level := range permissionLevels {
		if strings.EqualFold(name, level.String()) {
			return level
		}
	}
	return PermissionPublic
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// accessPolicy decides who may run which command, following Dubbo Java's
// foreign host gate and its anonymous access permission checker.
type accessPolicy struct {
	acceptForeignIP bool
	whitelist       []ipMatcher
	anonymousLevel  PermissionLevel
	allowCommands   map[string]bool
}

func newAccessPolicy(cfg *Config) *accessPolicy {
	p := &accessPolicy{
		acceptForeignIP: cfg.AcceptForeignIP,
		anonymousLevel:  cfg.AnonymousAccessPermissionLevel,
		allowCommands:   make(map[string]bool),
	}
	for _, pattern := range splitList(cfg.AcceptForeignIPWhitelist) {
		m := parseIPMatcher(pattern)
		if m == nil {
			logger.Warnf("[QoS] ignored unsupported qos-accept-foreign-ip-whitelist entry %q", pattern)
			continue
		}
		p.whitelist = append(p.whitelist, m)
	}
	for _, name := range splitList(cfg.AnonymousAllowCommands) {
		p.allowCommands[name] = true
	}
	return p
}

// admits reports whether a caller may connect at all. Only with anonymous
// access turned off does the gate refuse anyone: then just loopback and
// whitelisted callers get in, unless foreign IPs are accepted.
func (p *accessPolicy) admits(ip net.IP) bool {
	return p.acceptForeignIP || p.anonymousLevel != PermissionNone || isLoopback(ip) || p.whitelisted(ip)
}

// permits reports whether an admitted caller may run a command that needs
// the given level. With anonymous access turned off there is no check, as in
// Dubbo Java: every admitted caller runs everything.
func (p *accessPolicy) permits(ip net.IP, command string, required PermissionLevel) bool {
	if p.anonymousLevel == PermissionNone || p.allowCommands[command] {
		return true
	}
	level := p.anonymousLevel
	if isLoopback(ip) {
		level = PermissionPrivate
	} else if p.whitelisted(ip) {
		level = PermissionProtected
	}
	return level >= required
}

func (p *accessPolicy) whitelisted(ip net.IP) bool {
	if ip == nil {
		return false
	}
	for _, m := range p.whitelist {
		if m(ip) {
			return true
		}
	}
	return false
}

// isLoopback reports a loopback caller, which gets PRIVATE as in Dubbo Java.
// Behind a service mesh sidecar every caller is loopback; see
// WithAnonymousAccessPermissionLevel.
func isLoopback(ip net.IP) bool {
	return ip != nil && ip.IsLoopback()
}

// parseRemoteIP reads the IP of a "host:port" remote address. An IPv6 zone
// is dropped, so link-local callers still match the whitelist.
func parseRemoteIP(remoteAddr string) net.IP {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return nil
	}
	return net.IP(addr.WithZone("").AsSlice())
}

type ipMatcher func(net.IP) bool

// parseIPMatcher accepts these whitelist forms of Dubbo Java: an IP, a CIDR,
// "*", and IPv4 patterns whose segments are "*" or a range such as "1-100".
// It returns nil for anything else, including host names and IPv6 patterns.
func parseIPMatcher(pattern string) ipMatcher {
	if pattern == "*" || pattern == "*.*.*.*" {
		return func(net.IP) bool { return true }
	}
	if strings.Contains(pattern, "/") {
		_, network, err := net.ParseCIDR(pattern)
		if err != nil {
			return nil
		}
		return network.Contains
	}
	if ip := net.ParseIP(pattern); ip != nil {
		return ip.Equal
	}
	return parseIPv4Pattern(pattern)
}

// segmentBounds is the inclusive range one IPv4 segment pattern matches.
type segmentBounds struct{ min, max int }

// parseIPv4Pattern parses an IPv4 pattern whose segments are a number, "*" or
// a range such as "1-100", and returns nil for anything else.
func parseIPv4Pattern(pattern string) ipMatcher {
	segments := strings.Split(pattern, ".")
	if len(segments) != 4 {
		return nil
	}
	ranges := make([]segmentBounds, 4)
	for i, seg := range segments {
		r, ok := parseSegment(seg)
		if !ok {
			return nil
		}
		ranges[i] = r
	}
	return func(ip net.IP) bool {
		v4 := ip.To4()
		if v4 == nil {
			return false
		}
		for i, r := range ranges {
			if int(v4[i]) < r.min || int(v4[i]) > r.max {
				return false
			}
		}
		return true
	}
}

// parseSegment parses one IPv4 segment pattern: a number, "*" or a range.
func parseSegment(seg string) (segmentBounds, bool) {
	if seg == "*" {
		return segmentBounds{0, 255}, true
	}
	if lo, hi, ok := strings.Cut(seg, "-"); ok {
		minV, err1 := strconv.Atoi(lo)
		maxV, err2 := strconv.Atoi(hi)
		return segmentBounds{minV, maxV}, err1 == nil && err2 == nil
	}
	v, err := strconv.Atoi(seg)
	return segmentBounds{v, v}, err == nil
}

func splitList(s string) []string {
	var out []string
	for item := range strings.SplitSeq(s, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}
