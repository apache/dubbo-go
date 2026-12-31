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

package common

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
)

import (
	"github.com/dubbogo/gost/log/logger"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common/constant"
)

var (
	localIp       string
	localHostname string
)

func GetLocalIp() string {
	if len(localIp) != 0 {
		return localIp
	}
	localIp, _ = getLocalIP()
	return localIp
}

func getLocalIP() (string, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return "", err
	}
	var fallback net.IP
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 || strings.Contains(strings.ToLower(iface.Name), "docker") {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			// an abnormal interface should not fail the whole lookup
			continue
		}
		for _, addr := range addrs {
			ip := ipFromAddr(addr)
			if ip == nil || ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() {
				continue
			}
			ipv4 := ip.To4()
			if ipv4 == nil {
				continue
			}
			if ipv4.IsPrivate() {
				return ipv4.String(), nil
			}
			if fallback == nil {
				fallback = ipv4
			}
		}
	}
	if fallback == nil {
		return "", fmt.Errorf("can not get local IP")
	}
	return fallback.String(), nil
}

// ipFromAddr extracts the IP from a network address, supporting both *net.IPNet
// and *net.IPAddr.
func ipFromAddr(addr net.Addr) net.IP {
	switch v := addr.(type) {
	case *net.IPNet:
		return v.IP
	case *net.IPAddr:
		return v.IP
	default:
		return nil
	}
}

func ListenOnTCPRandomPort(ip string) (*net.TCPListener, error) {
	addr := &net.TCPAddr{
		IP:   net.IPv4zero,
		Port: 0,
	}
	if ip != "" {
		parsed := net.ParseIP(ip)
		if parsed == nil || parsed.To4() == nil {
			return nil, fmt.Errorf("invalid IPv4 address %q", ip)
		}
		addr.IP = parsed.To4()
	}
	return net.ListenTCP("tcp4", addr)
}

func GetLocalHostName() string {
	if len(localHostname) != 0 {
		return localHostname
	}
	hostname, err := os.Hostname()
	if err != nil {
		logger.Errorf("can not get local hostname, err=%v", err)
	}
	localHostname = hostname
	return localHostname
}

func HandleRegisterIPAndPort(url *URL) {
	// if developer define registry port and ip, use it first.
	if ipToRegistry := os.Getenv(constant.DubboIpToRegistryKey); len(ipToRegistry) > 0 {
		url.Ip = ipToRegistry
	}
	if len(url.Ip) == 0 {
		url.Ip = GetLocalIp()
	}
	if portToRegistry := os.Getenv(constant.DubboPortToRegistryKey); isValidPort(portToRegistry) {
		url.Port = portToRegistry
	}
	if len(url.Port) == 0 || url.Port == "0" {
		url.Port = constant.DubboDefaultPortToRegistry
	}
}

func isValidPort(port string) bool {
	if len(port) == 0 {
		return false
	}

	portInt, err := strconv.Atoi(port)
	return err == nil && portInt > 0 && portInt < 65536
}

func IsMatchGlobPattern(pattern, value string) bool {
	if constant.AnyValue == pattern {
		return true
	}
	if pattern == "" && value == "" {
		return true
	}
	if pattern == "" || value == "" {
		return false
	}

	segments := strings.Split(pattern, constant.AnyValue)
	if len(segments) == 1 { // doesn't find "*"
		return value == pattern
	}

	// The first segment must be a prefix and the last segment a suffix, and
	// every segment in between must occur in order. Tracking how much of the
	// value has been consumed keeps the segments from overlapping: "a*a"
	// must not match "a" by reusing the same character as prefix and suffix.
	consumed := 0
	for i, segment := range segments {
		switch {
		case segment == "":
			// A leading, trailing or repeated "*" matches any text,
			// including none, so there is nothing to look for.
		case i == 0:
			if !strings.HasPrefix(value, segment) {
				return false
			}
			consumed = len(segment)
		case i == len(segments)-1:
			return strings.HasSuffix(value[consumed:], segment)
		default:
			j := strings.Index(value[consumed:], segment)
			if j == -1 {
				return false
			}
			consumed += j + len(segment)
		}
	}
	return true
}

func GetRandomPort(ip string) string {
	tcp, err := ListenOnTCPRandomPort(ip)
	if err != nil {
		panic(fmt.Errorf("get tcp port error, err is {%v}", err))
	}
	err = tcp.Close()
	if err != nil {
		panic(fmt.Errorf("close tcp port error, err is {%v}", err))
	}
	return strings.Split(tcp.Addr().String(), ":")[1]
}
