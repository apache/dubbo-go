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
	"net"
	"testing"
)

import (
	"github.com/stretchr/testify/assert"
)

func TestParsePermissionLevel(t *testing.T) {
	for input, want := range map[string]PermissionLevel{
		"PUBLIC":      PermissionPublic,
		"protected":   PermissionProtected,
		" Private ":   PermissionPrivate,
		"none":        PermissionNone,
		"1":           PermissionPublic,
		"2":           PermissionProtected,
		"3":           PermissionPrivate,
		"-2147483648": PermissionPublic, // Java reads only unsigned digits as a number
		" 2 ":         PermissionPublic, // and does not trim them
		"":            PermissionPublic,
		"admin":       PermissionPublic,
		"7":           PermissionPublic,
	} {
		assert.Equal(t, want, ParsePermissionLevel(input), "input %q", input)
	}
}

func TestIPMatcher(t *testing.T) {
	for _, test := range []struct {
		pattern string
		ip      string
		want    bool
	}{
		{"10.0.0.5", "10.0.0.5", true},
		{"10.0.0.5", "10.0.0.6", false},
		{"10.0.0.0/24", "10.0.0.200", true},
		{"10.0.0.0/24", "10.0.1.1", false},
		{"fd00::/8", "fd12::1", true},
		{"10.0.0.*", "10.0.0.77", true},
		{"10.0.*.*", "10.1.0.1", false},
		{"10.0.0.1-10", "10.0.0.10", true},
		{"10.0.0.1-10", "10.0.0.11", false},
		{"*", "192.168.1.1", true},
		{"*.*.*.*", "192.168.1.1", true},
		{"::1", "::1", true},
		{"10.0.0.*", "fd12::1", false},
	} {
		m := parseIPMatcher(test.pattern)
		if assert.NotNil(t, m, "pattern %q", test.pattern) {
			assert.Equal(t, test.want, m(net.ParseIP(test.ip)), "pattern %q ip %s", test.pattern, test.ip)
		}
	}
	for _, invalid := range []string{"10.0.0.0/33", "10.0.0", "a.b.c.d", "10.0.0.1-x", "host.example"} {
		assert.Nil(t, parseIPMatcher(invalid), "pattern %q", invalid)
	}
}

// TestAccessPolicy checks the decisions of Dubbo Java's foreign host gate and
// anonymous access permission checker.
func TestAccessPolicy(t *testing.T) {
	loopback, loopback6 := net.ParseIP("127.0.0.1"), net.ParseIP("::1")
	whitelisted, foreign := net.ParseIP("10.0.0.5"), net.ParseIP("192.168.1.9")

	type decision struct{ public, protected, private bool }
	for _, test := range []struct {
		name          string
		cfg           Config
		ip            net.IP
		admitted      bool
		allowed       decision
		allowCommands string
	}{
		{"default loopback", Config{AnonymousAccessPermissionLevel: PermissionPublic}, loopback, true, decision{true, true, true}, ""},
		{"default IPv6 loopback", Config{AnonymousAccessPermissionLevel: PermissionPublic}, loopback6, true, decision{true, true, true}, ""},
		{"default foreign", Config{AnonymousAccessPermissionLevel: PermissionPublic}, foreign, true, decision{true, false, false}, ""},
		{"whitelisted", Config{AnonymousAccessPermissionLevel: PermissionPublic, AcceptForeignIPWhitelist: "10.0.0.0/24"}, whitelisted, true, decision{true, true, false}, ""},
		{"anonymous protected", Config{AnonymousAccessPermissionLevel: PermissionProtected}, foreign, true, decision{true, true, false}, ""},
		{"anonymous private", Config{AnonymousAccessPermissionLevel: PermissionPrivate}, foreign, true, decision{true, true, true}, ""},
		{"whitelist below anonymous level", Config{AnonymousAccessPermissionLevel: PermissionPrivate, AcceptForeignIPWhitelist: "10.0.0.5"}, whitelisted, true, decision{true, true, false}, ""},
		{"accept foreign keeps anonymous level", Config{AnonymousAccessPermissionLevel: PermissionPublic, AcceptForeignIP: true}, foreign, true, decision{true, false, false}, ""},
		{"none refuses foreign", Config{AnonymousAccessPermissionLevel: PermissionNone}, foreign, false, decision{}, ""},
		{"none admits loopback to everything", Config{AnonymousAccessPermissionLevel: PermissionNone}, loopback, true, decision{true, true, true}, ""},
		{"none admits whitelisted to everything", Config{AnonymousAccessPermissionLevel: PermissionNone, AcceptForeignIPWhitelist: "10.0.0.*"}, whitelisted, true, decision{true, true, true}, ""},
		{"none with accept foreign", Config{AnonymousAccessPermissionLevel: PermissionNone, AcceptForeignIP: true}, foreign, true, decision{true, true, true}, ""},
		{"allow commands", Config{AnonymousAccessPermissionLevel: PermissionPublic, AnonymousAllowCommands: " other , cmd "}, foreign, true, decision{true, true, true}, "cmd"},
		{"allow commands are case-sensitive", Config{AnonymousAccessPermissionLevel: PermissionPublic, AnonymousAllowCommands: "CMD"}, foreign, true, decision{true, false, false}, "cmd"},
		{"IPv4-mapped loopback", Config{AnonymousAccessPermissionLevel: PermissionNone}, net.ParseIP("::ffff:127.0.0.1"), true, decision{true, true, true}, ""},
		{"invalid whitelist entry next to a valid one", Config{AnonymousAccessPermissionLevel: PermissionPublic, AcceptForeignIPWhitelist: "host.example, 10.0.0.5"}, whitelisted, true, decision{true, true, false}, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			p := newAccessPolicy(&test.cfg)
			assert.Equal(t, test.admitted, p.admits(test.ip))
			if !test.admitted {
				return
			}
			cmd := "cmd"
			if test.allowCommands == "" {
				cmd = "other-cmd"
			}
			assert.Equal(t, test.allowed.public, p.permits(test.ip, cmd, PermissionPublic), "PUBLIC")
			assert.Equal(t, test.allowed.protected, p.permits(test.ip, cmd, PermissionProtected), "PROTECTED")
			assert.Equal(t, test.allowed.private, p.permits(test.ip, cmd, PermissionPrivate), "PRIVATE")
		})
	}
}

func TestParseRemoteIP(t *testing.T) {
	assert.Equal(t, "10.0.0.5", parseRemoteIP("10.0.0.5:40000").String())
	assert.Equal(t, "::1", parseRemoteIP("[::1]:40000").String())
	linkLocal := parseRemoteIP("[fe80::1%eth0]:40000")
	assert.Equal(t, "fe80::1", linkLocal.String(), "the zone is dropped")
	p := newAccessPolicy(&Config{AnonymousAccessPermissionLevel: PermissionNone, AcceptForeignIPWhitelist: "fe80::/10"})
	assert.True(t, p.admits(linkLocal))
	assert.Nil(t, parseRemoteIP("not-an-ip:1"))
}
