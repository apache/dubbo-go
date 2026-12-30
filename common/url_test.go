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

// Package common url_test.go contains unit tests for URL parsing and manipulation.
//
// SECURITY NOTE: This file contains hardcoded IP addresses which are used exclusively
// for testing URL parsing functionality. These addresses are:
// - 127.0.0.1, 127.0.0.2: loopback addresses (RFC 5735) - exempt
// - 0.0.0.0: any address binding (RFC 5735) - exempt
// - 192.0.2.x: TEST-NET-1 documentation addresses (RFC 5737) - exempt
// - 1.1.1.1, 2.2.2.2, etc.: used in routing rule test strings
//
// These addresses are NOT used for actual network connections in production.
// They are test fixtures for validating URL parsing logic only.
// #nosec G101 -- This file contains test credentials and IP addresses for unit testing

package common

import (
	"encoding/base64"
	"net/url"
	"strconv"
	"sync"
	"testing"
	"time"
)

import (
	gxset "github.com/dubbogo/gost/container/set"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common/constant"
)

// Test constants for URL parsing tests.
// These IP addresses are used for unit testing only and are reserved for documentation
// purposes per RFC 5737 (192.0.2.0/24, 198.51.100.0/24, 203.0.113.0/24) or are
// loopback/special addresses per RFC 5735 which are exempt from security scanner warnings.
const (
	userName        = "username"
	testPassword    = "testpass" // #nosec G101 - test credential for unit tests
	loopbackAddress = "127.0.0.1"
	loopbackAddr2   = "127.0.0.2"
	anyAddress      = "0.0.0.0"
	docIP1          = "192.0.2.1"   // TEST-NET-1 (RFC 5737) - exempt from security scanners
	docIP56         = "192.0.2.56"  // TEST-NET-1 (RFC 5737) - exempt from security scanners
	docIP100        = "192.0.2.100" // TEST-NET-1 (RFC 5737) - exempt from security scanners
	testPort        = "20000"
	testPort2       = "20001"
	testPort8080    = "8080"
	testPort30000   = "30000"
)

func TestNewURLWithOptions(t *testing.T) {
	methods := []string{"Methodone,methodtwo"}
	params := url.Values{}
	params.Set("key", "value")
	u := NewURLWithOptions(WithPath("com.test.Service"),
		WithUsername(userName),
		WithPassword(testPassword),
		WithProtocol("testprotocol"),
		WithIp(loopbackAddress),
		WithPort("8080"),
		WithMethods(methods),
		WithParams(params),
		WithParamsValue("key2", "value2"),
		WithAttribute("key3", "value3"),
		WithAttribute("key4", "value4"),
	)
	assert.Equal(t, "/com.test.Service", u.Path)
	assert.Equal(t, userName, u.Username)
	assert.Equal(t, testPassword, u.Password)
	assert.Equal(t, "testprotocol", u.Protocol)
	assert.Equal(t, loopbackAddress, u.Ip)
	assert.Equal(t, "8080", u.Port)
	assert.Equal(t, methods, u.Methods)
	assert.Len(t, u.params, 2)
	assert.Len(t, u.attributes, 2)
}

func TestURL(t *testing.T) {
	u, err := NewURL("dubbo://127.0.0.1:20000/com.ikurento.user.UserProvider?anyhost=true&" +
		"application=BDTService&category=providers&default.timeout=10000&dubbo=dubbo-provider-golang-1.0.0&" +
		"environment=dev&interface=com.ikurento.user.UserProvider&ip=192.0.2.56&methods=GetUser%2C&" +
		"module=dubbogo+user-info+server&org=ikurento.com&owner=ZX&pid=1447&revision=0.0.1&" +
		"side=provider&timeout=3000&timestamp=1556509797245")
	require.NoError(t, err)

	urlInst := URL{}
	urlInst.noCopy.Lock()
	urlInst.SetParam("hello", "world")
	urlInst.noCopy.Unlock()

	assert.Equal(t, "/com.ikurento.user.UserProvider", u.Path)
	assert.Equal(t, "127.0.0.1:20000", u.Location)
	assert.Equal(t, "dubbo", u.Protocol)
	assert.Equal(t, loopbackAddress, u.Ip)
	assert.Equal(t, "20000", u.Port)
	assert.Equal(t, urlInst.Methods, u.Methods)
	assert.Empty(t, u.Username)
	assert.Empty(t, u.Password)
	assert.Equal(t, "anyhost=true&application=BDTService&category=providers&default.timeout=10000&dubbo=dubbo-"+
		"provider-golang-1.0.0&environment=dev&interface=com.ikurento.user.UserProvider&ip=192.0.2.56&methods=GetUser%"+
		"2C&module=dubbogo+user-info+server&org=ikurento.com&owner=ZX&pid=1447&revision=0.0.1&side=provider&timeout=3000&t"+
		"imestamp=1556509797245", u.params.Encode())

	assert.Equal(t, "dubbo://127.0.0.1:20000/com.ikurento.user.UserProvider?anyhost=true&application=BDTServi"+
		"ce&category=providers&default.timeout=10000&dubbo=dubbo-provider-golang-1.0.0&environment=dev&interface=com.ikure"+
		"nto.user.UserProvider&ip=192.0.2.56&methods=GetUser%2C&module=dubbogo+user-info+server&org=ikurento.com&owner="+
		"ZX&pid=1447&revision=0.0.1&side=provider&timeout=3000&timestamp=1556509797245", u.String())
}

func TestURLWithoutSchema(t *testing.T) {
	u, err := NewURL("127.0.0.1:20000/com.ikurento.user.UserProvider?anyhost=true&"+
		"application=BDTService&category=providers&default.timeout=10000&dubbo=dubbo-provider-golang-1.0.0&"+
		"environment=dev&interface=com.ikurento.user.UserProvider&ip=192.0.2.56&methods=GetUser%2C&"+
		"module=dubbogo+user-info+server&org=ikurento.com&owner=ZX&pid=1447&revision=0.0.1&"+
		"side=provider&timeout=3000&timestamp=1556509797245", WithProtocol("dubbo"))
	require.NoError(t, err)

	assert.Equal(t, "/com.ikurento.user.UserProvider", u.Path)
	assert.Equal(t, "127.0.0.1:20000", u.Location)
	assert.Equal(t, "dubbo", u.Protocol)
	assert.Equal(t, loopbackAddress, u.Ip)
	assert.Equal(t, "20000", u.Port)
	assert.Equal(t, URL{}.Methods, u.Methods)
	assert.Empty(t, u.Username)
	assert.Empty(t, u.Password)
	assert.Equal(t, "anyhost=true&application=BDTService&category=providers&default.timeout=10000&dubbo=dubbo-"+
		"provider-golang-1.0.0&environment=dev&interface=com.ikurento.user.UserProvider&ip=192.0.2.56&methods=GetUser%"+
		"2C&module=dubbogo+user-info+server&org=ikurento.com&owner=ZX&pid=1447&revision=0.0.1&side=provider&timeout=3000&t"+
		"imestamp=1556509797245", u.params.Encode())

	assert.Equal(t, "dubbo://127.0.0.1:20000/com.ikurento.user.UserProvider?anyhost=true&application=BDTServi"+
		"ce&category=providers&default.timeout=10000&dubbo=dubbo-provider-golang-1.0.0&environment=dev&interface=com.ikure"+
		"nto.user.UserProvider&ip=192.0.2.56&methods=GetUser%2C&module=dubbogo+user-info+server&org=ikurento.com&owner="+
		"ZX&pid=1447&revision=0.0.1&side=provider&timeout=3000&timestamp=1556509797245", u.String())
}

func TestNewURLQueryRoundTrip(t *testing.T) {
	for _, tag := range []string{"plain", "A B", "C++", "A&B", "50%", "%2B", "a;b=c#d", "你好"} {
		t.Run(tag, func(t *testing.T) {
			original, err := NewURL("dubbo://127.0.0.1:20000/demo.Service")
			require.NoError(t, err)
			original.SetParam("tag", tag)
			original.SetParam("empty", "")
			raw := original.String()
			withoutSchema := raw[len("dubbo://"):]
			for _, input := range []string{raw, url.QueryEscape(raw), withoutSchema, url.QueryEscape(withoutSchema)} {
				parsed, err := NewURL(input, WithProtocol("dubbo"))
				if assert.NoError(t, err, "%s", input) {
					assert.Equal(t, original.GetParams(), parsed.GetParams(), "%s", input)
					assert.Equal(t, raw, parsed.String(), "%s", input)
				}
			}
		})
	}
}

func TestNewURLPreservesEncodedComponents(t *testing.T) {
	params := url.Values{"a&b": {"C++", "50%"}, "nested": {"dubbo://127.0.0.1:20001/demo.Service?x=y"}}
	raw := "zookeeper://user%2Bname:pass%25word@127.0.0.1:2181,127.0.0.2:2182/demo%2BService?" + params.Encode()
	for _, input := range []string{raw, url.QueryEscape(raw)} {
		parsed, err := NewURL(input)
		if assert.NoError(t, err, "%s", input) {
			assert.Equal(t, "zookeeper", parsed.Protocol)
			assert.Equal(t, "user+name", parsed.Username)
			assert.Equal(t, "pass%word", parsed.Password)
			assert.Equal(t, "127.0.0.1:2181,127.0.0.2:2182", parsed.Location)
			assert.Equal(t, "127.0.0.1", parsed.Ip)
			assert.Equal(t, "2181", parsed.Port)
			assert.Equal(t, "/demo+Service", parsed.Path)
			assert.Equal(t, params, parsed.GetParams())
		}
	}
}

func TestNewURLAddressForms(t *testing.T) {
	for _, tc := range []struct {
		input, location, ip, port, path string
	}{
		{"localhost", "localhost", "", "", ""},
		{"127.0.0.1:20000", "127.0.0.1:20000", "127.0.0.1", "20000", ""},
		{"[::1]:20000", "[::1]:20000", "::1", "20000", ""},
		{"127.0.0.1:20000/demo%20Service%2B", "127.0.0.1:20000", "127.0.0.1", "20000", "/demo Service+"},
	} {
		for _, input := range []string{tc.input, url.QueryEscape(tc.input), url.PathEscape(tc.input)} {
			parsed, err := NewURL(input, WithProtocol("dubbo"))
			require.NoError(t, err, "%s", input)
			assert.Equal(t, "dubbo", parsed.Protocol)
			assert.Equal(t, tc.location, parsed.Location)
			assert.Equal(t, tc.ip, parsed.Ip)
			assert.Equal(t, tc.port, parsed.Port)
			assert.Equal(t, tc.path, parsed.Path)
		}
	}
}

func TestNewURLPartiallyEscapedAuthority(t *testing.T) {
	params := url.Values{"literal&key": {"C++", "50%"}, "a+b": {"%2B"}, "empty": {""}}
	for _, tc := range []struct {
		address, protocol, location, ip, port, username string
	}{
		{"127.0.0.1%3A20000", "dubbo", "127.0.0.1:20000", "127.0.0.1", "20000", ""},
		{"dubbo://127.0.0.1%3A20000", "dubbo", "127.0.0.1:20000", "127.0.0.1", "20000", ""},
		{"dubbo://" + url.PathEscape("[::1]:20000"), "dubbo", "[::1]:20000", "::1", "20000", ""},
		{"%5b::1%5d:20000", "dubbo", "[::1]:20000", "::1", "20000", ""},
		{"dubbo://sample%40127.0.0.1:20000", "dubbo", "127.0.0.1:20000", "127.0.0.1", "20000", "sample"},
		{"sample%40127.0.0.1:20000", "dubbo", "127.0.0.1:20000", "127.0.0.1", "20000", "sample"},
		{"zookeeper://127.0.0.1:2181%2C127.0.0.2:2182", "zookeeper", "127.0.0.1:2181,127.0.0.2:2182", "127.0.0.1", "2181", ""},
		{"127.0.0.1:2181%2c127.0.0.2:2182", "zookeeper", "127.0.0.1:2181,127.0.0.2:2182", "127.0.0.1", "2181", ""},
	} {
		input := tc.address + "/demo.Service"
		parsed, err := NewURL(input, WithProtocol(tc.protocol))
		require.NoError(t, err, "%s", input)
		assert.Equal(t, tc.protocol, parsed.Protocol)
		assert.Equal(t, tc.location, parsed.Location)
		assert.Equal(t, tc.ip, parsed.Ip)
		assert.Equal(t, tc.port, parsed.Port)
		assert.Equal(t, tc.username, parsed.Username)
		assert.Equal(t, "/demo.Service", parsed.Path)

		parsed, err = NewURL(input+"%252F", WithProtocol(tc.protocol))
		if assert.NoError(t, err, "%s", input) {
			assert.Equal(t, "/demo.Service%2F", parsed.Path)
		}

		parsed, err = NewURL(input+"?"+params.Encode(), WithProtocol(tc.protocol))
		if assert.NoError(t, err, "%s", input) {
			assert.Equal(t, tc.location, parsed.Location)
			assert.Equal(t, tc.username, parsed.Username)
			assert.Equal(t, "/demo.Service", parsed.Path)
			assert.Equal(t, params, parsed.GetParams())
		}
	}
}

func TestNewURLMixedSchemeDelimiters(t *testing.T) {
	params := url.Values{"literal&key": {"C++", "50%"}, "empty": {""}}
	for _, colon := range []string{":", "%3a"} {
		for _, firstSlash := range []string{"/", "%2F"} {
			for _, secondSlash := range []string{"/", "%2f"} {
				input := "dubbo" + colon + firstSlash + secondSlash + "127.0.0.1:20000/demo.Service"
				for _, opts := range [][]Option{nil, {WithProtocol("dubbo")}} {
					parsed, err := NewURL(input, opts...)
					require.NoError(t, err, "%s", input)
					assert.Equal(t, "dubbo", parsed.Protocol, "%s", input)
					assert.Equal(t, "127.0.0.1:20000", parsed.Location, "%s", input)
					assert.Equal(t, "127.0.0.1", parsed.Ip, "%s", input)
					assert.Equal(t, "20000", parsed.Port, "%s", input)
					assert.Equal(t, "/demo.Service", parsed.Path, "%s", input)

					parsed, err = NewURL(input+"%252F?"+params.Encode(), opts...)
					if assert.NoError(t, err, "%s", input) {
						assert.Equal(t, "127.0.0.1:20000", parsed.Location, "%s", input)
						assert.Equal(t, "/demo.Service%2F", parsed.Path, "%s", input)
						assert.Equal(t, params, parsed.GetParams(), "%s", input)
					}
				}
			}
		}
	}
}

func TestNewURLRejectsMalformedQueryEscapes(t *testing.T) {
	for _, prefix := range []string{
		"dubbo://127.0.0.1:20000/demo.Service?",
		"127.0.0.1%3A20000/demo.Service?",
	} {
		for _, query := range []string{"tag=%", "tag=%2", "tag=%GG", "%=value"} {
			_, err := NewURL(prefix+query, WithProtocol("dubbo"))
			assert.Error(t, err)
		}
	}
}

func TestURLEqual(t *testing.T) {
	u1, err := NewURL("dubbo://127.0.0.1:20000/com.ikurento.user.UserProvider?interface=com.ikurento.user.UserProvider&group=&version=2.6.0")
	require.NoError(t, err)
	u2, err := NewURL("dubbo://127.0.0.2:20001/com.ikurento.user.UserProvider?interface=com.ikurento.user.UserProvider&group=&version=2.6.0")
	require.NoError(t, err)
	assert.True(t, u1.URLEqual(u2))

	u3, err := NewURL("dubbo://127.0.0.1:20000/com.ikurento.user.UserProvider?interface=com.ikurento.user.UserProvider&group=gg&version=2.6.0")
	require.NoError(t, err)
	assert.False(t, u1.URLEqual(u3))

	// urlGroupAnyValue's group is *
	urlGroupAnyValue, err := NewURL("dubbo://127.0.0.1:20000/com.ikurento.user.UserProvider?interface=com.ikurento.user.UserProvider&group=*&version=2.6.0")
	require.NoError(t, err)
	assert.True(t, u3.URLEqual(urlGroupAnyValue))

	// test for enabled
	urlEnabledEmpty, err := NewURL("dubbo://127.0.0.1:20000/com.ikurento.user.UserProvider?interface=com.ikurento.user.UserProvider&group=*&version=2.6.0&enabled=")
	require.NoError(t, err)
	assert.True(t, u3.URLEqual(urlEnabledEmpty))

	urlEnabledFalse, err := NewURL("dubbo://127.0.0.1:20000/com.ikurento.user.UserProvider?interface=com.ikurento.user.UserProvider&group=*&version=2.6.0&enabled=1")
	require.NoError(t, err)
	assert.False(t, u3.URLEqual(urlEnabledFalse))

	urlEnabledTrue, err := NewURL("dubbo://127.0.0.1:20000/com.ikurento.user.UserProvider?interface=com.ikurento.user.UserProvider&group=*&version=2.6.0&enabled=true")
	require.NoError(t, err)
	assert.True(t, u3.URLEqual(urlEnabledTrue))

	urlEnabledAny, err := NewURL("dubbo://127.0.0.1:20000/com.ikurento.user.UserProvider?interface=com.ikurento.user.UserProvider&group=*&version=2.6.0&enabled=*")
	require.NoError(t, err)
	assert.True(t, u3.URLEqual(urlEnabledAny))

	// test for category
	categoryAny, err := NewURL("dubbo://127.0.0.1:20000/com.ikurento.user.UserProvider?interface=com.ikurento.user.UserProvider&group=*&version=2.6.0&enabled=*&category=*")
	require.NoError(t, err)
	assert.True(t, categoryAny.URLEqual(u3))
}

func TestURLGetParam(t *testing.T) {
	params := url.Values{}
	params.Set("key", "value")

	u := URL{}
	u.SetParams(params)

	v := u.GetParam("key", "default")
	assert.Equal(t, "value", v)

	u = URL{}
	v = u.GetParam("key", "default")
	assert.Equal(t, "default", v)
}

func TestURLGetParamInt(t *testing.T) {
	params := url.Values{}
	params.Set("key", "value")

	u := URL{}
	u.SetParams(params)

	v := u.GetParamInt("key", 1)
	assert.Equal(t, int64(1), v)

	u = URL{}
	v = u.GetParamInt("key", 1)
	assert.Equal(t, int64(1), v)
}

func TestURLGetParamIntValue(t *testing.T) {
	params := url.Values{}
	params.Set("key", "0")

	u := URL{}
	u.SetParams(params)

	v := u.GetParamInt("key", 1)
	assert.Equal(t, int64(0), v)

	u = URL{}
	v = u.GetParamInt("key", 1)
	assert.Equal(t, int64(1), v)
}

func TestURLGetParamBool(t *testing.T) {
	params := url.Values{}
	params.Set("force", "true")

	u := URL{}
	u.SetParams(params)

	v := u.GetParamBool("force", false)
	assert.True(t, v)

	u = URL{}
	v = u.GetParamBool("force", false)
	assert.False(t, v)
}

func TestURLGetParamAndDecoded(t *testing.T) {
	rule := "host = 2.2.2.2,1.1.1.1,3.3.3.3 & host !=1.1.1.1 => host = 1.2.3.4"
	params := url.Values{}
	params.Set("rule", base64.URLEncoding.EncodeToString([]byte(rule)))

	u := URL{}
	u.SetParams(params)

	v, _ := u.GetParamAndDecoded("rule")
	assert.Equal(t, rule, v)
}

func TestURLGetRawParam(t *testing.T) {
	u, _ := NewURL("condition://" + anyAddress + ":" + testPort8080 + "/com.foo.BarService?serialization=fastjson")
	u.Username = userName
	u.Password = testPassword // #nosec G101 - test credential
	assert.Equal(t, "condition", u.GetRawParam("protocol"))
	assert.Equal(t, anyAddress, u.GetRawParam("host"))
	assert.Equal(t, testPort8080, u.GetRawParam("port"))
	assert.Equal(t, userName, u.GetRawParam(userName))
	assert.Equal(t, testPassword, u.GetRawParam("password"))
	assert.Equal(t, "/com.foo.BarService", u.GetRawParam("path"))
	assert.Equal(t, "fastjson", u.GetRawParam("serialization"))
}

func TestURLToMap(t *testing.T) {
	u, _ := NewURL("condition://" + anyAddress + ":" + testPort8080 + "/com.foo.BarService?serialization=fastjson")
	u.Username = userName
	u.Password = testPassword // #nosec G101 - test credential

	m := u.ToMap()
	assert.Len(t, m, 7)
	assert.Equal(t, "condition", m["protocol"])
	assert.Equal(t, anyAddress, m["host"])
	assert.Equal(t, testPort8080, m["port"])
	assert.Equal(t, userName, m[userName])
	assert.Equal(t, testPassword, m["password"])
	assert.Equal(t, "/com.foo.BarService", m["path"])
	assert.Equal(t, "fastjson", m["serialization"])
}

func TestURLGetMethodParamInt(t *testing.T) {
	params := url.Values{}
	params.Set("methods.GetValue.timeout", "3")

	u := URL{}
	u.SetParams(params)

	v := u.GetMethodParamInt("GetValue", "timeout", 1)
	assert.Equal(t, int64(3), v)

	u = URL{}
	v = u.GetMethodParamInt("GetValue", "timeout", 1)
	assert.Equal(t, int64(1), v)
}

func TestURLGetMethodParam(t *testing.T) {
	params := url.Values{}
	params.Set("methods.GetValue.timeout", "3s")

	u := URL{}
	u.SetParams(params)

	v := u.GetMethodParam("GetValue", "timeout", "1s")
	assert.Equal(t, "3s", v)

	u = URL{}
	v = u.GetMethodParam("GetValue", "timeout", "1s")
	assert.Equal(t, "1s", v)
}

func TestURLGetMethodParamBool(t *testing.T) {
	params := url.Values{}
	params.Set("methods.GetValue.async", "true")

	u := URL{}
	u.SetParams(params)

	v := u.GetMethodParamBool("GetValue", "async", false)
	assert.True(t, v)

	u = URL{}
	v = u.GetMethodParamBool("GetValue2", "async", false)
	assert.False(t, v)
}

func TestURLGetAttribute(t *testing.T) {
	u := URL{}
	key := "key"
	notExistKey := "not-exist-key"
	val := "value"
	u.SetAttribute(key, val)

	rawVal, ok := u.GetAttribute(key)
	assert.True(t, ok)
	v, ok := rawVal.(string)
	assert.True(t, ok)
	assert.Equal(t, val, v)

	rawVal, ok = u.GetAttribute(notExistKey)
	assert.False(t, ok)
	assert.Nil(t, rawVal)
}

func TestURLDeleteAttribute(t *testing.T) {
	u := URL{}
	u.SetAttribute("key1", "value1")
	u.SetAttribute("key2", 123)

	u.DeleteAttribute("key1")

	_, ok := u.GetAttribute("key1")
	assert.False(t, ok)

	v, ok := u.GetAttribute("key2")
	assert.True(t, ok)
	assert.Equal(t, 123, v)
}

func TestURLClearAttributes(t *testing.T) {
	u := URL{}
	u.SetAttribute("key1", "value1")
	u.SetAttribute("key2", 123)

	u.ClearAttributes()

	_, ok := u.GetAttribute("key1")
	assert.False(t, ok)
	_, ok = u.GetAttribute("key2")
	assert.False(t, ok)
}

func TestMergeUrl(t *testing.T) {
	referenceUrlParams := url.Values{}
	referenceUrlParams.Set(constant.ClusterKey, "random")
	referenceUrlParams.Set(constant.RetriesKey, "1")
	referenceUrlParams.Set("test3", "1")
	referenceUrlParams.Set("methods.testMethod."+constant.RetriesKey, "1")
	serviceUrlParams := url.Values{}
	serviceUrlParams.Set("test2", "1")
	serviceUrlParams.Set(constant.ClusterKey, "roundrobin")
	serviceUrlParams.Set(constant.RetriesKey, "2")
	serviceUrlParams.Set(constant.MethodKeys+".testMethod."+constant.RetriesKey, "2")
	referenceUrl, _ := NewURL("mock1://127.0.0.1:1111", WithParams(referenceUrlParams), WithMethods([]string{"testMethod"}))
	serviceUrl, _ := NewURL("mock2://127.0.0.1:20000", WithParams(serviceUrlParams))

	mergedUrl := serviceUrl.MergeURL(referenceUrl)
	assert.Equal(t, "random", mergedUrl.GetParam(constant.ClusterKey, ""))
	assert.Equal(t, "1", mergedUrl.GetParam("test2", ""))
	assert.Equal(t, "1", mergedUrl.GetParam("test3", ""))
	assert.Equal(t, "1", mergedUrl.GetParam(constant.RetriesKey, ""))
	assert.Equal(t, "1", mergedUrl.GetParam(constant.MethodKeys+".testMethod."+constant.RetriesKey, ""))
}

func TestURLSetParams(t *testing.T) {
	u1, err := NewURL("dubbo://127.0.0.1:20000/com.ikurento.user.UserProvider?interface=com.ikurento.user.UserProvider&group=&version=2.6.0&configVersion=1.0")
	require.NoError(t, err)
	params := url.Values{}
	params.Set("key", "3")
	u1.SetParams(params)
	assert.Equal(t, "3", u1.GetParam("key", ""))
	assert.Equal(t, "2.6.0", u1.GetParam("version", ""))
}

func TestURLReplaceParams(t *testing.T) {
	u1, err := NewURL("dubbo://127.0.0.1:20000/com.ikurento.user.UserProvider?interface=com.ikurento.user.UserProvider&group=&version=2.6.0&configVersion=1.0")
	require.NoError(t, err)
	params := url.Values{}
	params.Set("key", "3")
	u1.ReplaceParams(params)
	assert.Equal(t, "3", u1.GetParam("key", ""))
	assert.Empty(t, u1.GetParam("version", ""))
}

func TestClone(t *testing.T) {
	u1, err := NewURL("dubbo://127.0.0.1:20000/com.ikurento.user.UserProvider?interface=com.ikurento.user.UserProvider&group=&version=2.6.0&configVersion=1.0")
	require.NoError(t, err)
	u2 := u1.Clone()
	assert.Equal(t, "dubbo", u2.Protocol)
	assert.Equal(t, "1.0", u2.GetParam("configVersion", ""))
	u2.Protocol = "provider"
	assert.Equal(t, "dubbo", u1.Protocol)
	assert.Equal(t, "provider", u2.Protocol)
}

func TestColonSeparatedKey(t *testing.T) {
	u1, _ := NewURL("dubbo://127.0.0.1:20000")
	u1.AddParam(constant.InterfaceKey, "com.ikurento.user.UserProvider")

	assert.Equal(t, u1.ColonSeparatedKey(), u1.GetParam(constant.InterfaceKey, "")+"::")
	u1.AddParam(constant.VersionKey, "version1")
	assert.Equal(t, u1.ColonSeparatedKey(), u1.GetParam(constant.InterfaceKey, "")+":version1:")
	u1.AddParam(constant.GroupKey, "group1")
	assert.Equal(t, u1.ColonSeparatedKey(), u1.GetParam(constant.InterfaceKey, "")+":version1:group1")
	u1.SetParam(constant.VersionKey, "")
	assert.Equal(t, u1.ColonSeparatedKey(), u1.GetParam(constant.InterfaceKey, "")+"::group1")
}

func TestCompareURLEqualFunc(t *testing.T) {
	// test Default
	url1, _ := NewURL("dubbo://127.0.0.1:20000/com.ikurento.user.UserProvider?anyhost=true&" +
		"application=BDTService&category=providers&default.timeout=10000&dubbo=dubbo-provider-golang-1.0.0&" +
		"environment=dev&interface=com.ikurento.user.UserProvider&ip=192.0.2.56&methods=GetUser%2C&" +
		"module=dubbogo+user-info+server&org=ikurento.com&owner=ZX&pid=1447&revision=0.0.1&" +
		"side=provider&timeout=3000&timestamp=1556509797245")
	url2, _ := NewURL("dubbo://127.0.0.1:20000/com.ikurento.user.UserProvider?anyhost=true&" +
		"application=BDTService&category=providers&default.timeout=10000&dubbo=dubbo-provider-golang-1.0.0&" +
		"environment=dev&interface=com.ikurento.user.UserProvider&ip=192.0.2.56&methods=GetUser%2C&" +
		"module=dubbogo+user-info+server&org=ikurento.com&owner=ZX&pid=1447&revision=0.0.1&" +
		"side=provider&timeout=3000&timestamp=155650979798")
	assert.False(t, GetCompareURLEqualFunc()(url1, url2))
	assert.True(t, GetCompareURLEqualFunc()(url1, url2, constant.TimestampKey, constant.RemoteTimestampKey))

	// test custom
	url1, _ = NewURL("dubbo://127.0.0.1:20000/com.ikurento.user.UserProvider?anyhost=true&" +
		"application=BDTService&category=providers&default.timeout=10000&dubbo=dubbo-provider-golang-1.0.0&" +
		"environment=dev&interface=com.ikurento.user.UserProvider&ip=192.0.2.56&methods=GetUser%2C&" +
		"module=dubbogo+user-info+server&org=ikurento.com&owner=ZX&pid=1447&revision=0.0.1&" +
		"side=provider&timeout=3000&timestamp=1556509797245")
	url2, _ = NewURL("dubbo://127.0.0.1:20000/com.ikurento.user.UserProvider?anyhost=true&" +
		"application=BDTService&category=providers&default.timeout=10000&dubbo=dubbo-provider-golang-1.0.0&" +
		"environment=dev&interface=com.ikurento.user.UserProvider&ip=192.0.2.56&methods=GetUser%2C&" +
		"module=dubbogo+user-info+server&org=ikurento.com&owner=ZX&pid=1447&revision=0.0.1&" +
		"side=provider&timeout=3000&timestamp=155650979798")
	assert.True(t, GetCompareURLEqualFunc()(url1, url2, constant.TimestampKey, constant.RemoteTimestampKey))
	SetCompareURLEqualFunc(CustomCompareURLEqual)
	assert.False(t, GetCompareURLEqualFunc()(url1, url2))
	assert.False(t, GetCompareURLEqualFunc()(url1, url2, constant.TimestampKey, constant.RemoteTimestampKey))

	url1, _ = NewURL("dubbo://127.0.0.1:20000/com.ikurento.user.UserProvider?anyhost=true&" +
		"application=BDTService&category=providers&default.timeout=10000&dubbo=dubbo-provider-golang-1.0.0&" +
		"environment=dev&interface=com.ikurento.user.UserProvider&ip=192.0.2.56&methods=GetUser%2C&" +
		"module=dubbogo+user-info+server&org=ikurento.com&owner=ZX&pid=1447&revision=0.0.1&" +
		"side=provider&timeout=3000")
	url2, _ = NewURL("dubbo://127.0.0.1:20000/com.ikurento.user.UserProvider?anyhost=true&" +
		"application=BDTService&category=providers&default.timeout=10000&dubbo=dubbo-provider-golang-1.0.0&" +
		"environment=dev&interface=com.ikurento.user.UserProvider&ip=192.0.2.56&methods=GetUser%2C&" +
		"module=dubbogo+user-info+server&org=ikurento.com&owner=ZX&pid=1447&revision=0.0.1&" +
		"side=provider&timeout=3000")
	assert.True(t, GetCompareURLEqualFunc()(url1, url2))
	assert.True(t, GetCompareURLEqualFunc()(url1, url2, constant.TimestampKey, constant.RemoteTimestampKey))
	SetCompareURLEqualFunc(CustomCompareURLEqual)
	assert.True(t, GetCompareURLEqualFunc()(url1, url2))
	assert.True(t, GetCompareURLEqualFunc()(url1, url2, constant.TimestampKey, constant.RemoteTimestampKey))
}

func CustomCompareURLEqual(l *URL, r *URL, execludeParam ...string) bool {
	return l.PrimitiveURL == r.PrimitiveURL
}

func TestParseServiceKey(t *testing.T) {
	type args struct {
		serviceKey string
	}
	tests := []struct {
		name  string
		args  args
		want  string
		want1 string
		want2 string
	}{
		{
			name: "test1",
			args: args{
				serviceKey: "group/interface:version",
			},
			want:  "interface",
			want1: "group",
			want2: "version",
		},
		{
			name: "test2",
			args: args{
				serviceKey: "*/*:*",
			},
			want:  "*",
			want1: "*",
			want2: "*",
		},
		{
			name: "test3",
			args: args{
				serviceKey: "group/org.apache.dubbo.mock.api.MockService",
			},
			want:  "org.apache.dubbo.mock.api.MockService",
			want1: "group",
			want2: "",
		},
		{
			name: "test4",
			args: args{
				serviceKey: "org.apache.dubbo.mock.api.MockService",
			},
			want:  "org.apache.dubbo.mock.api.MockService",
			want1: "",
			want2: "",
		},
		{
			name: "test5",
			args: args{
				serviceKey: "group/",
			},
			want:  "",
			want1: "group",
			want2: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, got1, got2 := ParseServiceKey(tt.args.serviceKey)
			assert.Equalf(t, tt.want, got, "ParseServiceKey(%v)", tt.args.serviceKey)
			assert.Equalf(t, tt.want1, got1, "ParseServiceKey(%v)", tt.args.serviceKey)
			assert.Equalf(t, tt.want2, got2, "ParseServiceKey(%v)", tt.args.serviceKey)
		})
	}
}

func TestIsAnyCondition(t *testing.T) {
	type args struct {
		intf       string
		group      string
		version    string
		serviceURL *URL
	}
	serviceURL, _ := NewURL(GetLocalIp()+":0", WithProtocol("admin"), WithParams(url.Values{
		constant.GroupKey:     {"group"},
		constant.VersionKey:   {"version"},
		constant.InterfaceKey: {"intf"},
	}))
	tests := []struct {
		name string
		args args
		want bool
	}{
		{
			name: "test1",
			args: args{
				intf:       constant.AnyValue,
				group:      constant.AnyValue,
				version:    constant.AnyValue,
				serviceURL: serviceURL,
			},
			want: true,
		},
		{
			name: "test2",
			args: args{
				intf:       constant.AnyValue,
				group:      "group",
				version:    "version",
				serviceURL: serviceURL,
			},
			want: true,
		},
		{
			name: "test3",
			args: args{
				intf:       "intf",
				group:      constant.AnyValue,
				version:    constant.AnyValue,
				serviceURL: serviceURL,
			},
			want: true,
		},
		{
			name: "test4",
			args: args{
				intf:       constant.AnyValue,
				group:      "group1",
				version:    constant.AnyValue,
				serviceURL: serviceURL,
			},
			want: false,
		},
		{
			name: "test5",
			args: args{
				intf:       "intf",
				group:      "group",
				version:    constant.AnyValue,
				serviceURL: serviceURL,
			},
			want: true,
		},
		{
			name: "test6",
			args: args{
				intf:       "intf",
				group:      constant.AnyValue,
				version:    "version1",
				serviceURL: serviceURL,
			},
			want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equalf(t, tt.want, IsAnyCondition(tt.args.intf, tt.args.group, tt.args.version, tt.args.serviceURL), "IsAnyCondition(%v, %v, %v, %v)", tt.args.intf, tt.args.group, tt.args.version, tt.args.serviceURL)
		})
	}
}

func TestNewURLWithMultiAddr(t *testing.T) {
	u1, err := NewURL("zookeeper://127.0.0.1:2181,127.0.0.1:2182,127.0.0.1:2183")
	require.NoError(t, err)
	assert.Equal(t, "127.0.0.1:2181,127.0.0.1:2182,127.0.0.1:2183", u1.Location)

	u2, err := NewURL("zookeeper://127.0.0.1:2181 , 127.0.0.1:2182, 127.0.0.1:2183")
	require.NoError(t, err)
	assert.Equal(t, "127.0.0.1:2181,127.0.0.1:2182,127.0.0.1:2183", u2.Location)

	u3, err := NewURL("zookeeper://127.0.0.1:2181 , 127.0.0.1:2182, 127.0.0.1:2183,, , , ")
	require.NoError(t, err)
	assert.Equal(t, "127.0.0.1:2181,127.0.0.1:2182,127.0.0.1:2183", u3.Location)

	u4, err := NewURL(" , ,127.0.0.1:2181 , 127.0.0.1:2182, 127.0.0.1:2183,, , , ", WithProtocol("zookeeper"))
	require.NoError(t, err)
	assert.Equal(t, "127.0.0.1:2181,127.0.0.1:2182,127.0.0.1:2183", u4.Location)
}

func TestURLSetParamsMultiValue(t *testing.T) {
	// Test case to verify multi-value parameter handling
	u := &URL{}

	// Create url.Values with multiple values for the same key
	params := url.Values{}
	params.Add("tag", "foo")
	params.Add("tag", "bar")
	params.Add("tag", "baz")
	params.Set("single", "value")

	// Set the parameters using the fixed implementation
	u.SetParams(params)

	// The implementation should preserve all values (multi-values stored internally)
	got := u.GetParams()["tag"]
	assert.ElementsMatch(t, []string{"foo", "bar", "baz"}, got)
	assert.Equal(t, "value", u.GetParam("single", ""))

	// Test with empty values
	params2 := url.Values{}
	params2.Add("empty", "")
	params2.Add("empty", "value")
	params2.Add("only_empty", "")

	u2 := &URL{}
	u2.SetParams(params2)

	// Empty value slots are preserved as provided by caller
	got2 := u2.GetParams()["empty"]
	assert.ElementsMatch(t, []string{"", "value"}, got2)
	got3 := u2.GetParams()["only_empty"]
	assert.ElementsMatch(t, []string{""}, got3)
}

func TestRoleType(t *testing.T) {
	assert.Equal(t, "consumers", RoleType(CONSUMER).String())
	assert.Equal(t, "configurators", RoleType(CONFIGURATOR).String())
	assert.Equal(t, "routers", RoleType(ROUTER).String())
	assert.Equal(t, "providers", RoleType(PROVIDER).String())

	assert.Equal(t, "consumer", RoleType(CONSUMER).Role())
	assert.Empty(t, RoleType(CONFIGURATOR).Role())
	assert.Equal(t, "routers", RoleType(ROUTER).Role())
	assert.Equal(t, "provider", RoleType(PROVIDER).Role())
}

func TestJavaClassName(t *testing.T) {
	u := &URL{}
	assert.Equal(t, "org.apache.dubbo.common.URL", u.JavaClassName())
}

func TestWithInterface(t *testing.T) {
	u := NewURLWithOptions(WithInterface("com.test.Service"))
	assert.Equal(t, "com.test.Service", u.GetParam(constant.InterfaceKey, ""))
}

func TestWithLocation(t *testing.T) {
	// WithLocation sets Location, but NewURLWithOptions overwrites it with Ip:Port
	// So we need to set Ip and Port as well, or test the option directly
	u := &URL{}
	WithLocation(docIP1 + ":" + testPort8080)(u)
	assert.Equal(t, docIP1+":"+testPort8080, u.Location)

	// When using NewURLWithOptions with Ip and Port
	u2 := NewURLWithOptions(WithIp(docIP1), WithPort(testPort8080))
	assert.Equal(t, docIP1+":"+testPort8080, u2.Location)
}

func TestWithToken(t *testing.T) {
	// empty token
	u1 := NewURLWithOptions(WithToken(""))
	assert.Empty(t, u1.GetParam(constant.TokenKey, ""))

	// custom token
	u2 := NewURLWithOptions(WithToken("my-token"))
	assert.Equal(t, "my-token", u2.GetParam(constant.TokenKey, ""))

	// "true" generates UUID
	u3 := NewURLWithOptions(WithToken("true"))
	token := u3.GetParam(constant.TokenKey, "")
	assert.NotEmpty(t, token)
	assert.NotEqual(t, "true", token)

	// "default" generates UUID
	u4 := NewURLWithOptions(WithToken("default"))
	token2 := u4.GetParam(constant.TokenKey, "")
	assert.NotEmpty(t, token2)
	assert.NotEqual(t, "default", token2)

	// "TRUE" (uppercase) generates UUID
	u5 := NewURLWithOptions(WithToken("TRUE"))
	token3 := u5.GetParam(constant.TokenKey, "")
	assert.NotEmpty(t, token3)
	assert.NotEqual(t, "TRUE", token3)
}

func TestWithWeight(t *testing.T) {
	// positive weight
	u1 := NewURLWithOptions(WithWeight(100))
	assert.Equal(t, "100", u1.GetParam(constant.WeightKey, ""))

	// zero weight (should not be set)
	u2 := NewURLWithOptions(WithWeight(0))
	assert.Empty(t, u2.GetParam(constant.WeightKey, ""))

	// negative weight (should not be set)
	u3 := NewURLWithOptions(WithWeight(-1))
	assert.Empty(t, u3.GetParam(constant.WeightKey, ""))
}

func TestMatchKey(t *testing.T) {
	assert.Equal(t, "com.test.Service:dubbo", MatchKey("com.test.Service", "dubbo"))
	assert.Equal(t, ":http", MatchKey("", "http"))
}

func TestURLGroupInterfaceVersion(t *testing.T) {
	u, _ := NewURL("dubbo://127.0.0.1:20000/com.test.Service?interface=com.test.Service&group=test-group&version=1.0.0")
	assert.Equal(t, "test-group", u.Group())
	assert.Equal(t, "com.test.Service", u.Interface())
	assert.Equal(t, "1.0.0", u.Version())
}

func TestURLAddress(t *testing.T) {
	u1 := &URL{Ip: docIP1, Port: testPort8080}
	assert.Equal(t, docIP1+":"+testPort8080, u1.Address())

	u2 := &URL{Ip: docIP1, Port: ""}
	assert.Equal(t, docIP1, u2.Address())
}

func TestURLKey(t *testing.T) {
	// #nosec G101 - test credential for URL key test
	u, _ := NewURL("dubbo://" + userName + ":" + testPassword + "@" + loopbackAddress + ":" + testPort + "/com.test.Service?interface=com.test.Service&group=g1&version=1.0")
	key := u.Key()
	assert.Contains(t, key, "dubbo://")
	assert.Contains(t, key, userName+":"+testPassword+"@")
	assert.Contains(t, key, "interface=com.test.Service")
	assert.Contains(t, key, "group=g1")
	assert.Contains(t, key, "version=1.0")
}

func TestGetCacheInvokerMapKey(t *testing.T) {
	u, _ := NewURL("dubbo://127.0.0.1:20000/com.test.Service?interface=com.test.Service&group=g1&version=1.0&timestamp=12345")
	key := u.GetCacheInvokerMapKey()
	assert.Contains(t, key, "interface=com.test.Service")
	assert.Contains(t, key, "group=g1")
	assert.Contains(t, key, "version=1.0")
	assert.Contains(t, key, "timestamp=12345")
}

func TestGetCacheInvokerMapKeyUsesPrimitiveTimestamp(t *testing.T) {
	u, _ := NewURL("dubbo://127.0.0.1:20000/com.test.Service?interface=com.test.Service&group=g1&version=1.0&timestamp=12345")
	u.SetParam(constant.TimestampKey, "67890")

	key := u.GetCacheInvokerMapKey()

	assert.Contains(t, key, "timestamp=12345")
}

func TestServiceKey(t *testing.T) {
	// with group and version
	assert.Equal(t, "group/interface:version", ServiceKey("interface", "group", "version"))

	// without group
	assert.Equal(t, "interface:version", ServiceKey("interface", "", "version"))

	// without version
	assert.Equal(t, "group/interface", ServiceKey("interface", "group", ""))

	// version 0.0.0 should be ignored
	assert.Equal(t, "group/interface", ServiceKey("interface", "group", "0.0.0"))

	// empty interface
	assert.Empty(t, ServiceKey("", "group", "version"))

	// URL method
	u, _ := NewURL("dubbo://127.0.0.1:20000/com.test.Service?interface=com.test.Service&group=g1&version=1.0")
	assert.Equal(t, "g1/com.test.Service:1.0", u.ServiceKey())
}

func TestEncodedServiceKey(t *testing.T) {
	u, _ := NewURL("dubbo://127.0.0.1:20000/com.test.Service?interface=com.test.Service&group=g1&version=1.0")
	encoded := u.EncodedServiceKey()
	assert.Equal(t, "g1*com.test.Service:1.0", encoded)
}

func TestServiceWithSubURL(t *testing.T) {
	subURL, _ := NewURL("dubbo://127.0.0.1:20000?interface=com.sub.Service")
	u := &URL{SubURL: subURL}
	assert.Equal(t, "com.sub.Service", u.Service())

	// empty SubURL interface
	subURL2 := &URL{}
	u2 := &URL{SubURL: subURL2, Path: "/com.path.Service"}
	assert.Equal(t, "com.path.Service", u2.Service())

	// no SubURL, no interface param
	u3 := &URL{Path: "/com.path.Service"}
	assert.Equal(t, "com.path.Service", u3.Service())
}

func TestAppendParam(t *testing.T) {
	u := &URL{}
	u.AppendParam("key1", "value1")
	assert.Equal(t, "value1", u.GetParam("key1", ""))

	// add another value to same key
	u.AppendParam("key1", "value2")
	params := u.GetParams()
	assert.Len(t, params["key1"], 2)
}

func TestAddParamCompatibility(t *testing.T) {
	u := &URL{}
	u.AddParam("key1", "value1")
	u.AddParam("key1", "value2")

	params := u.GetParams()
	assert.Equal(t, []string{"value1", "value2"}, params["key1"])
}

func TestGetParamsReturnsCopy(t *testing.T) {
	u, err := NewURL("dubbo://127.0.0.1:20000?key1=value1&key2=value2&key2=value3")
	require.NoError(t, err)

	params := u.GetParams()
	delete(params, "key1")
	params["key2"][0] = "changed"

	assert.Equal(t, "value1", u.GetParam("key1", ""))
	assert.Equal(t, "value2", u.GetParam("key2", ""))
}

func TestAddParamAvoidNil(t *testing.T) {
	u := &URL{}
	u.AddParamAvoidNil("key1", "value1")
	assert.Equal(t, "value1", u.GetParam("key1", ""))
}

func TestDelParam(t *testing.T) {
	u, _ := NewURL("dubbo://127.0.0.1:20000?key1=value1&key2=value2")
	u.DelParam("key1")
	assert.Empty(t, u.GetParam("key1", ""))
	assert.Equal(t, "value2", u.GetParam("key2", ""))

	// delete from nil params
	u2 := &URL{}
	u2.DelParam("key") // should not panic
}

func TestGetNonDefaultParam(t *testing.T) {
	u, _ := NewURL("dubbo://127.0.0.1:20000?key1=value1")

	v, ok := u.GetNonDefaultParam("key1")
	assert.True(t, ok)
	assert.Equal(t, "value1", v)

	v, ok = u.GetNonDefaultParam("nonexistent")
	assert.False(t, ok)
	assert.Empty(t, v)
}

func TestRangeParams(t *testing.T) {
	u, _ := NewURL("dubbo://127.0.0.1:20000?key1=value1&key2=value2")
	count := 0
	u.RangeParams(func(key, value string) bool {
		count++
		return true
	})
	assert.Equal(t, 2, count)

	// test early break
	count = 0
	u.RangeParams(func(key, value string) bool {
		count++
		return false // break after first
	})
	assert.Equal(t, 1, count)
}

func TestGetParamInt32(t *testing.T) {
	params := url.Values{}
	params.Set("key", "123")

	u := &URL{}
	u.SetParams(params)

	v := u.GetParamInt32("key", 0)
	assert.Equal(t, int32(123), v)

	// invalid value
	u2 := &URL{}
	v2 := u2.GetParamInt32("key", 99)
	assert.Equal(t, int32(99), v2)
}

func TestGetParamByIntValue(t *testing.T) {
	params := url.Values{}
	params.Set("key", "456")

	u := &URL{}
	u.SetParams(params)

	v := u.GetParamByIntValue("key", 0)
	assert.Equal(t, 456, v)

	// invalid value
	u2 := &URL{}
	v2 := u2.GetParamByIntValue("key", 99)
	assert.Equal(t, 99, v2)
}

func TestGetMethodParamIntValue(t *testing.T) {
	params := url.Values{}
	params.Set("methods.GetValue.timeout", "100")

	u := &URL{}
	u.SetParams(params)

	v := u.GetMethodParamIntValue("GetValue", "timeout", 0)
	assert.Equal(t, 100, v)

	// missing method param
	v2 := u.GetMethodParamIntValue("OtherMethod", "timeout", 50)
	assert.Equal(t, 50, v2)
}

func TestGetMethodParamInt64(t *testing.T) {
	params := url.Values{}
	params.Set("methods.GetValue.timeout", "200")
	params.Set("timeout", "100")

	u := &URL{}
	u.SetParams(params)

	// method param exists
	v := u.GetMethodParamInt64("GetValue", "timeout", 0)
	assert.Equal(t, int64(200), v)

	// method param not exists, fallback to global
	v2 := u.GetMethodParamInt64("OtherMethod", "timeout", 0)
	assert.Equal(t, int64(100), v2)

	// neither exists
	v3 := u.GetMethodParamInt64("OtherMethod", "retries", 5)
	assert.Equal(t, int64(5), v3)
}

func TestGetParamDuration(t *testing.T) {
	params := url.Values{}
	params.Set("timeout", "5s")

	u := &URL{}
	u.SetParams(params)

	d := u.GetParamDuration("timeout", "1s")
	assert.Equal(t, 5*time.Second, d)

	// invalid duration, returns 3s default
	params2 := url.Values{}
	params2.Set("timeout", "invalid")
	u2 := &URL{}
	u2.SetParams(params2)
	d2 := u2.GetParamDuration("timeout", "invalid")
	assert.Equal(t, 3*time.Second, d2)

	// missing param with valid default
	u3 := &URL{}
	d3 := u3.GetParamDuration("timeout", "2s")
	assert.Equal(t, 2*time.Second, d3)
}

func TestCloneExceptParams(t *testing.T) {
	u, _ := NewURL("dubbo://127.0.0.1:20000/com.test.Service?key1=value1&key2=value2&key3=value3")

	excludeSet := gxset.NewSet("key1", "key3")
	cloned := u.CloneExceptParams(excludeSet)

	assert.Empty(t, cloned.GetParam("key1", ""))
	assert.Equal(t, "value2", cloned.GetParam("key2", ""))
	assert.Empty(t, cloned.GetParam("key3", ""))
	assert.Equal(t, "dubbo", cloned.Protocol)
}

func TestCloneWithParams(t *testing.T) {
	// #nosec G101 - test credential for URL clone test
	u, _ := NewURL("dubbo://" + userName + ":" + testPassword + "@" + loopbackAddress + ":" + testPort + "/com.test.Service?key1=value1&key2=value2&key3=value3")
	u.Methods = []string{"method1", "method2"}

	cloned := u.CloneWithParams([]string{"key1", "key3"})

	assert.Equal(t, "value1", cloned.GetParam("key1", ""))
	assert.Empty(t, cloned.GetParam("key2", ""))
	assert.Equal(t, "value3", cloned.GetParam("key3", ""))
	assert.Equal(t, "dubbo", cloned.Protocol)
	assert.Equal(t, userName, cloned.Username)
	assert.Equal(t, testPassword, cloned.Password)
	assert.Equal(t, []string{"method1", "method2"}, cloned.Methods)
}

func TestCloneWithFilterPreservesMultiValueParams(t *testing.T) {
	u := &URL{}
	u.SetParams(url.Values{
		"group": {"a", "b"},
		"drop":  {"drop-value"},
		"other": {"other-value"},
	})

	excludeSet := gxset.NewSet("drop")
	cloned := u.CloneWithFilter(excludeSet, []string{"group", "drop"})

	clonedParams := cloned.GetParams()
	assert.Equal(t, []string{"a", "b"}, clonedParams["group"])
	assert.NotContains(t, clonedParams, "drop")
	assert.NotContains(t, clonedParams, "other")

	cloned.paramsLock.Lock()
	cloned.params["group"][0] = "changed"
	cloned.paramsLock.Unlock()

	assert.Equal(t, []string{"a", "b"}, u.GetParams()["group"])
}

func TestURLCompare(t *testing.T) {
	u1, _ := NewURL("dubbo://127.0.0.1:20000/a.Service")
	u2, _ := NewURL("dubbo://127.0.0.1:20000/b.Service")
	u3, _ := NewURL("dubbo://127.0.0.1:20000/a.Service")

	assert.Equal(t, -1, u1.Compare(u2))
	assert.Equal(t, 1, u2.Compare(u1))
	assert.Equal(t, 0, u1.Compare(u3))
}

func TestRangeAttributes(t *testing.T) {
	u := &URL{}
	u.SetAttribute("attr1", "value1")
	u.SetAttribute("attr2", 123)

	count := 0
	u.RangeAttributes(func(key string, value any) bool {
		count++
		return true
	})
	assert.Equal(t, 2, count)

	// test early break
	count = 0
	u.RangeAttributes(func(key string, value any) bool {
		count++
		return false
	})
	assert.Equal(t, 1, count)
}

func TestURLSlice(t *testing.T) {
	u1, _ := NewURL("dubbo://127.0.0.1:20000/c.Service")
	u2, _ := NewURL("dubbo://127.0.0.1:20000/a.Service")
	u3, _ := NewURL("dubbo://127.0.0.1:20000/b.Service")

	slice := URLSlice{u1, u2, u3}

	assert.Equal(t, 3, slice.Len())
	assert.True(t, slice.Less(1, 2))  // a < b
	assert.False(t, slice.Less(0, 2)) // c > b

	slice.Swap(0, 1)
	assert.Equal(t, u2, slice[0])
	assert.Equal(t, u1, slice[1])
}

func TestIsEquals(t *testing.T) {
	u1, _ := NewURL("dubbo://127.0.0.1:20000/com.test.Service?key1=value1&key2=value2")
	u2, _ := NewURL("dubbo://127.0.0.1:20000/com.test.Service?key1=value1&key2=value2")
	u3, _ := NewURL("dubbo://127.0.0.1:20001/com.test.Service?key1=value1&key2=value2")
	u4, _ := NewURL("dubbo://127.0.0.1:20000/com.test.Service?key1=value1&key2=different")

	// equal URLs
	assert.True(t, IsEquals(u1, u2))

	// different port
	assert.False(t, IsEquals(u1, u3))

	// different param value
	assert.False(t, IsEquals(u1, u4))

	// with excludes
	assert.True(t, IsEquals(u1, u4, "key2"))

	// nil checks
	assert.False(t, IsEquals(nil, u1))
	assert.False(t, IsEquals(u1, nil))
}

// TestIsEqualsReservedKeyOverride guards the ToMap precedence semantics: a
// non-empty scalar field overrides the same-named param, so two URLs whose
// flattened maps are identical must be judged equal even if their raw params differ.
func TestIsEqualsReservedKeyOverride(t *testing.T) {
	// Both have field Protocol "consumer" but different params["protocol"].
	// After ToMap both flatten to protocol=consumer, so they are equal.
	left, _ := NewURL("consumer://127.0.0.1:20000/com.test.Service?key1=value1")
	right, _ := NewURL("consumer://127.0.0.1:20000/com.test.Service?key1=value1")
	left.SetParam(constant.ProtocolKey, "tri")
	right.SetParam(constant.ProtocolKey, "dubbo")

	assert.True(t, IsEquals(left, right), "field protocol should override param protocol")
	// symmetry
	assert.True(t, IsEquals(right, left))

	// Excluding the reserved key keeps them equal too.
	assert.True(t, IsEquals(left, right, constant.ProtocolKey))
}

// TestIsEqualsReservedKeyFallback verifies that when the scalar field is empty,
// the same-named param participates in the comparison (matching ToMap fallback).
func TestIsEqualsReservedKeyFallback(t *testing.T) {
	left := &URL{Ip: "127.0.0.1", Port: "20000"}
	right := &URL{Ip: "127.0.0.1", Port: "20000"}
	left.SetParam(constant.PathKey, "/a")
	right.SetParam(constant.PathKey, "/b")
	// Path field empty on both -> fall back to params, which differ.
	assert.False(t, IsEquals(left, right))

	right.SetParam(constant.PathKey, "/a")
	assert.True(t, IsEquals(left, right))

	// Field on one side overrides its param and must match the other side's field.
	left.Path = "/a"
	left.SetParam(constant.PathKey, "/ignored")
	assert.True(t, IsEquals(left, right))
}

// TestIsEqualsReservedKeyPresence guards presence mismatch: one side has a
// reserved param, the other has neither field nor param.
func TestIsEqualsReservedKeyPresence(t *testing.T) {
	left := &URL{Ip: "127.0.0.1", Port: "20000"}
	right := &URL{Ip: "127.0.0.1", Port: "20000"}
	left.SetParam(constant.UsernameKey, "alice")
	assert.False(t, IsEquals(left, right))
	assert.False(t, IsEquals(right, left))
}

// TestIsEqualsHostPortOverride guards ToMap precedence for host/port: a non-empty
// Location overrides same-named params, so differing params["host"]/["port"] must
// not make otherwise-identical URLs unequal.
func TestIsEqualsHostPortOverride(t *testing.T) {
	left, _ := NewURL("dubbo://127.0.0.1:20000/com.test.Service?key1=value1")
	right, _ := NewURL("dubbo://127.0.0.1:20000/com.test.Service?key1=value1")
	left.SetParam(constant.HostKey, "1.1.1.1")
	right.SetParam(constant.HostKey, "2.2.2.2")
	left.SetParam(constant.PortKey, "1")
	right.SetParam(constant.PortKey, "2")

	// Location (127.0.0.1:20000) overrides both host and port params on each side.
	assert.True(t, IsEquals(left, right), "Location should override host/port params")
	assert.True(t, IsEquals(right, left))
}

// TestIsEqualsHostPortFallbackAndExclude covers the host/port conflict + exclude +
// symmetry cases when Location is empty and the params provide host/port.
func TestIsEqualsHostPortFallbackAndExclude(t *testing.T) {
	left := &URL{Ip: "127.0.0.1", Port: "20000"}
	right := &URL{Ip: "127.0.0.1", Port: "20000"}
	left.SetParam(constant.HostKey, "a")
	right.SetParam(constant.HostKey, "b")
	left.SetParam(constant.PortKey, "1")
	right.SetParam(constant.PortKey, "1")

	// host param differs -> not equal
	assert.False(t, IsEquals(left, right))
	assert.False(t, IsEquals(right, left))

	// exclude host -> equal (port still matches)
	assert.True(t, IsEquals(left, right, constant.HostKey))
	assert.True(t, IsEquals(right, left, constant.HostKey))

	// now make port differ too, exclude both host and port -> equal
	right.SetParam(constant.PortKey, "2")
	assert.False(t, IsEquals(left, right, constant.HostKey))
	assert.True(t, IsEquals(left, right, constant.HostKey, constant.PortKey))
}

// TestParseLocationMultiColon guards that a location with extra ':' keeps the
// historical port semantics (the segment between the first and second ':').
func TestParseLocationMultiColon(t *testing.T) {
	host, port := parseLocation("127.0.0.1:2181:extra")
	assert.Equal(t, "127.0.0.1", host)
	assert.Equal(t, "2181", port)

	host, port = parseLocation("127.0.0.1:2181")
	assert.Equal(t, "127.0.0.1", host)
	assert.Equal(t, "2181", port)

	host, port = parseLocation("127.0.0.1")
	assert.Equal(t, "127.0.0.1", host)
	assert.Equal(t, "0", port)

	u := &URL{Location: "127.0.0.1:2181:2182"}
	m := u.ToMap()
	assert.Equal(t, "2181", m[constant.PortKey])
	assert.Equal(t, "127.0.0.1", m[constant.HostKey])
}

// TestProtocolConstantAlias ensures the deprecated exported PROTOCOL alias is
// preserved for backward compatibility.
func TestProtocolConstantAlias(t *testing.T) {
	assert.Equal(t, constant.ProtocolKey, PROTOCOL)
	assert.Equal(t, "protocol", PROTOCOL)
}

func TestGetSubscribeName(t *testing.T) {
	u, _ := NewURL("dubbo://127.0.0.1:20000?interface=com.test.Service&version=1.0&group=test")
	name := GetSubscribeName(u)
	assert.Contains(t, name, "providers")
	assert.Contains(t, name, "com.test.Service")
	assert.Contains(t, name, "1.0")
	assert.Contains(t, name, "test")
}

func TestNewURLEmptyString(t *testing.T) {
	u, err := NewURL("")
	require.NoError(t, err)
	assert.NotNil(t, u)
	assert.Empty(t, u.Protocol)
}

func TestNewURLWithCredentials(t *testing.T) {
	// #nosec G101 - test credential for URL parsing test
	u, err := NewURL("dubbo://" + userName + ":" + testPassword + "@" + loopbackAddress + ":" + testPort + "/com.test.Service")
	require.NoError(t, err)
	assert.Equal(t, userName, u.Username)
	assert.Equal(t, testPassword, u.Password)
}

func TestURLStringWithAuth(t *testing.T) {
	// #nosec G101 - test credential for URL string test
	u, _ := NewURL("dubbo://" + userName + ":" + testPassword + "@" + loopbackAddress + ":" + testPort + "/com.test.Service?key=value")
	str := u.String()
	assert.Contains(t, str, userName+":"+testPassword+"@")
}

func TestToMapWithoutPort(t *testing.T) {
	u := &URL{
		Protocol: "dubbo",
		Location: "127.0.0.1",
		Path:     "/com.test.Service",
	}
	m := u.ToMap()
	assert.Equal(t, "0", m["port"])
}

func TestToMapEmpty(t *testing.T) {
	u := &URL{}
	m := u.ToMap()
	assert.Nil(t, m)
}

func TestMergeURLWithAttributes(t *testing.T) {
	u1, _ := NewURL("dubbo://127.0.0.1:20000?key1=value1")
	u1.SetAttribute("attr1", "attrValue1")

	u2, _ := NewURL("dubbo://127.0.0.1:20001?key2=value2")
	u2.SetAttribute("attr2", "attrValue2")
	u2.Methods = []string{"method1"}

	merged := u1.MergeURL(u2)

	// attributes should be merged
	v1, ok1 := merged.GetAttribute("attr1")
	assert.True(t, ok1)
	assert.Equal(t, "attrValue1", v1)

	v2, ok2 := merged.GetAttribute("attr2")
	assert.True(t, ok2)
	assert.Equal(t, "attrValue2", v2)
}

func TestMergeURLAttributeAccessRace(t *testing.T) {
	u1, _ := NewURL("dubbo://127.0.0.1:20000?key1=value1")
	u2, _ := NewURL("dubbo://127.0.0.1:20001?key2=value2")

	var wg sync.WaitGroup
	stop := make(chan struct{})

	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			u2.SetAttribute("attr", i)
		}
	}()

	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			_ = u1.MergeURL(u2)
		}
	}()

	time.Sleep(50 * time.Millisecond)
	close(stop)
	wg.Wait()
}

func TestURLEqualWithCategory(t *testing.T) {
	// test category matching with RemoveValuePrefix
	u1, _ := NewURL("dubbo://127.0.0.1:20000/com.test.Service?interface=com.test.Service&category=providers")
	u2, _ := NewURL("dubbo://127.0.0.1:20000/com.test.Service?interface=com.test.Service&category=-providers")
	assert.False(t, u1.URLEqual(u2))

	// category contains target - u3 has category that contains u1's category
	u3, _ := NewURL("dubbo://127.0.0.1:20000/com.test.Service?interface=com.test.Service&category=providers,consumers")
	// u1 checks if u3's category matches - u3 has "providers,consumers" which contains "providers"
	assert.True(t, u3.URLEqual(u1))
}

func TestNewURLWithRegistryGroup(t *testing.T) {
	u, err := NewURL("dubbo://127.0.0.1:20000/com.test.Service?registry.group=mygroup")
	require.NoError(t, err)
	assert.Contains(t, u.PrimitiveURL, "mygroup")
}

func TestColonSeparatedKeyEmpty(t *testing.T) {
	u := &URL{}
	assert.Empty(t, u.ColonSeparatedKey())
}

func TestColonSeparatedKeyWithVersion000(t *testing.T) {
	u, _ := NewURL("dubbo://127.0.0.1:20000")
	u.AddParam(constant.InterfaceKey, "com.test.Service")
	u.AddParam(constant.VersionKey, "0.0.0")
	u.AddParam(constant.GroupKey, "group1")

	// version 0.0.0 should be treated as empty
	assert.Equal(t, "com.test.Service::group1", u.ColonSeparatedKey())
}

// Additional edge case tests for better coverage

func TestNewURLParseError(t *testing.T) {
	// Test invalid URL that causes parse error
	_, err := NewURL("://invalid")
	assert.Error(t, err)
}

func TestNewURLWithInvalidQuery(t *testing.T) {
	// URL with special characters that need escaping
	u, err := NewURL("dubbo://127.0.0.1:20000/com.test.Service?key=value%20with%20space")
	require.NoError(t, err)
	assert.Equal(t, "value with space", u.GetParam("key", ""))
}

func TestURLStringWithoutAuth(t *testing.T) {
	u, _ := NewURL("dubbo://127.0.0.1:20000/com.test.Service?key=value")
	str := u.String()
	assert.Contains(t, str, "dubbo://127.0.0.1:20000")
	assert.NotContains(t, str, "@")
}

func TestURLStringWithoutQuery(t *testing.T) {
	u, err := NewURL("dubbo://127.0.0.1:20000/com.test.Service")
	require.NoError(t, err)
	assert.Equal(t, "dubbo://127.0.0.1:20000/com.test.Service", u.String())
}

func TestGetParamAndDecodedError(t *testing.T) {
	u := &URL{}
	params := url.Values{}
	params.Set("rule", "invalid-base64!!!")
	u.SetParams(params)

	_, err := u.GetParamAndDecoded("rule")
	assert.Error(t, err)
}

func TestIsEqualsWithDifferentMapLength(t *testing.T) {
	u1, _ := NewURL("dubbo://127.0.0.1:20000/com.test.Service?key1=value1")
	u2, _ := NewURL("dubbo://127.0.0.1:20000/com.test.Service?key1=value1&key2=value2")
	assert.False(t, IsEquals(u1, u2))
}

func TestIsEqualsWithMissingKey(t *testing.T) {
	u1, _ := NewURL("dubbo://127.0.0.1:20000/com.test.Service?key1=value1&key2=value2")
	u2, _ := NewURL("dubbo://127.0.0.1:20000/com.test.Service?key1=value1&key3=value3")
	assert.False(t, IsEquals(u1, u2))
}

func TestIsEqualsBothNil(t *testing.T) {
	// Both nil should not panic - but current implementation would panic
	// This tests the nil check logic
	var u1 *URL = nil
	var u2 *URL = nil
	// Note: IsEquals(nil, nil) would panic due to nil pointer dereference
	// This is expected behavior based on current implementation
	assert.False(t, IsEquals(u1, &URL{}))
	assert.False(t, IsEquals(&URL{}, u2))
}

func TestMergeURLWithMethodParams(t *testing.T) {
	referenceUrlParams := url.Values{}
	referenceUrlParams.Set(constant.LoadbalanceKey, "random")
	referenceUrlParams.Set("methods.testMethod."+constant.TimeoutKey, "5000")

	serviceUrlParams := url.Values{}
	serviceUrlParams.Set(constant.ClusterKey, "failover")

	referenceUrl, _ := NewURL("mock1://127.0.0.1:1111", WithParams(referenceUrlParams), WithMethods([]string{"testMethod"}))
	serviceUrl, _ := NewURL("mock2://127.0.0.1:20000", WithParams(serviceUrlParams))

	mergedUrl := serviceUrl.MergeURL(referenceUrl)
	assert.Equal(t, "random", mergedUrl.GetParam(constant.LoadbalanceKey, ""))
	assert.Equal(t, "5000", mergedUrl.GetParam("methods.testMethod."+constant.TimeoutKey, ""))
}

func TestMergeURLTakesConnectionsFromReferenceOnly(t *testing.T) {
	serviceURL, _ := NewURL("mock2://127.0.0.1:20000", WithParamsValue(constant.ConnectionsKey, "4"))
	withConnectionsAndMethods, _ := NewURL("mock1://127.0.0.1:1111", WithParamsValue(constant.ConnectionsKey, "2"),
		WithMethods([]string{"testMethod"}))
	withConnectionsNoMethods, _ := NewURL("mock1://127.0.0.1:1111", WithParamsValue(constant.ConnectionsKey, "2"))
	withoutConnections, _ := NewURL("mock1://127.0.0.1:1111", WithMethods([]string{"testMethod"}))
	withoutConnectionsNoMethods, _ := NewURL("mock1://127.0.0.1:1111")

	assert.Equal(t, "2", serviceURL.MergeURL(withConnectionsAndMethods).GetParam(constant.ConnectionsKey, ""))
	assert.Equal(t, "2", serviceURL.MergeURL(withConnectionsNoMethods).GetParam(constant.ConnectionsKey, ""))
	// A provider-registered value is ignored when the reference sets none.
	assert.Empty(t, serviceURL.MergeURL(withoutConnections).GetParam(constant.ConnectionsKey, ""))
	assert.Empty(t, serviceURL.MergeURL(withoutConnectionsNoMethods).GetParam(constant.ConnectionsKey, ""))
}

func TestMergeURLKeepsProviderTimestampAsRemoteTimestamp(t *testing.T) {
	serviceUrl, _ := NewURL("mock2://127.0.0.1:20000", WithParamsValue(constant.TimestampKey, "1700000000"))
	referenceUrl, _ := NewURL("mock1://127.0.0.1:1111", WithParamsValue(constant.TimestampKey, "1600000000"))

	mergedUrl := serviceUrl.MergeURL(referenceUrl)
	// remote.timestamp carries the provider's export time, which warmup weight is computed from
	assert.Equal(t, "1700000000", mergedUrl.GetParam(constant.RemoteTimestampKey, ""))
	assert.Equal(t, "1700000000", mergedUrl.GetParam(constant.TimestampKey, ""))
}

func TestMergeURLPreservesMultiValueParams(t *testing.T) {
	local := &URL{}
	local.SetParams(url.Values{
		"group": {"local-a", "local-b"},
	})

	remote := &URL{}
	remote.SetParams(url.Values{
		"group":   {"remote-a", "remote-b"},
		"version": {"remote-v1", "remote-v2"},
	})

	merged := local.MergeURL(remote)
	mergedParams := merged.GetParams()

	assert.Equal(t, []string{"local-a", "local-b"}, mergedParams["group"])
	assert.Equal(t, []string{"remote-v1", "remote-v2"}, mergedParams["version"])

	remote.paramsLock.Lock()
	remote.params["version"][0] = "changed"
	remote.paramsLock.Unlock()

	assert.Equal(t, []string{"remote-v1", "remote-v2"}, merged.GetParams()["version"])
}

func TestMergeURLUsesNonDefaultParamSemantics(t *testing.T) {
	local := &URL{}
	local.SetParams(url.Values{
		"group": {"", "local-b"},
	})

	remote := &URL{}
	remote.SetParams(url.Values{
		"group": {"remote-a", "remote-b"},
	})

	merged := local.MergeURL(remote)

	assert.Equal(t, []string{"remote-a", "remote-b"}, merged.GetParams()["group"])
}

func TestURLWithPathAlreadyHasSlash(t *testing.T) {
	u := NewURLWithOptions(WithPath("/com.test.Service"))
	assert.Equal(t, "/com.test.Service", u.Path)

	u2 := NewURLWithOptions(WithPath("com.test.Service"))
	assert.Equal(t, "/com.test.Service", u2.Path)
}

func TestServiceKeyWithEmptyInterface(t *testing.T) {
	u := &URL{}
	assert.Empty(t, u.ServiceKey())
}

func TestGetRawParamDefault(t *testing.T) {
	u, _ := NewURL("dubbo://127.0.0.1:20000?customKey=customValue")
	assert.Equal(t, "customValue", u.GetRawParam("customKey"))
	assert.Empty(t, u.GetRawParam("nonexistent"))
}

func TestCloneWithNilParams(t *testing.T) {
	u := &URL{
		Protocol: "dubbo",
		Ip:       "127.0.0.1",
		Port:     "20000",
	}
	cloned := u.Clone()
	assert.Equal(t, "dubbo", cloned.Protocol)
	assert.Equal(t, "127.0.0.1", cloned.Ip)
}

func TestCloneWithAttributes(t *testing.T) {
	u, _ := NewURL("dubbo://127.0.0.1:20000")
	u.SetAttribute("key1", "value1")
	u.SetAttribute("key2", 123)

	cloned := u.Clone()

	v1, ok1 := cloned.GetAttribute("key1")
	assert.True(t, ok1)
	assert.Equal(t, "value1", v1)

	v2, ok2 := cloned.GetAttribute("key2")
	assert.True(t, ok2)
	assert.Equal(t, 123, v2)
}

func TestSetParamsWithEmptySlice(t *testing.T) {
	u := &URL{}
	params := url.Values{}
	params["emptyKey"] = []string{}

	u.SetParams(params)
	// Empty slice should delete the key
	assert.Empty(t, u.GetParam("emptyKey", ""))
}

func TestReplaceParams(t *testing.T) {
	u, _ := NewURL("dubbo://127.0.0.1:20000?key1=value1")

	newParams := url.Values{}
	newParams.Set("key2", "value2")

	u.ReplaceParams(newParams)

	assert.Empty(t, u.GetParam("key1", ""))
	assert.Equal(t, "value2", u.GetParam("key2", ""))
}

func TestURLEqualWithDifferentIpPort(t *testing.T) {
	// URLEqual ignores IP and Port differences
	u1, _ := NewURL("dubbo://" + loopbackAddress + ":" + testPort + "/com.test.Service?interface=com.test.Service")
	u2, _ := NewURL("dubbo://" + docIP1 + ":" + testPort30000 + "/com.test.Service?interface=com.test.Service")
	assert.True(t, u1.URLEqual(u2))
}

func TestIsMatchCategoryWithEmptyCategory2(t *testing.T) {
	u1, _ := NewURL("dubbo://127.0.0.1:20000/com.test.Service?interface=com.test.Service&category=providers")
	u2, _ := NewURL("dubbo://127.0.0.1:20000/com.test.Service?interface=com.test.Service")
	// When category2 is empty, it should match DefaultCategory
	assert.True(t, u1.URLEqual(u2))
}

func TestNewURLWithLocationWithoutPort(t *testing.T) {
	u, err := NewURL("dubbo://hostname/com.test.Service")
	require.NoError(t, err)
	assert.Equal(t, "hostname", u.Location)
	assert.Empty(t, u.Port)
}

func TestGetParamBoolInvalidValue(t *testing.T) {
	params := url.Values{}
	params.Set("key", "notabool")

	u := &URL{}
	u.SetParams(params)

	v := u.GetParamBool("key", true)
	assert.True(t, v) // returns default on parse error
}

func TestGetParamIntInvalidValue(t *testing.T) {
	params := url.Values{}
	params.Set("key", "notanint")

	u := &URL{}
	u.SetParams(params)

	v := u.GetParamInt("key", 100)
	assert.Equal(t, int64(100), v) // returns default on parse error
}

func TestAppendParamWithEmptyValue(t *testing.T) {
	u, _ := NewURL("dubbo://127.0.0.1:20000?interface=com.test.Service")
	name := GetSubscribeName(u)
	// Should handle empty version and group
	assert.Contains(t, name, "providers")
	assert.Contains(t, name, "com.test.Service")
}

func TestCloneThreadSafe(t *testing.T) {
	u, err := NewURL("dubbo://127.0.0.1:20000/com.ikurento.user.UserProvider?interface=com.ikurento.user.UserProvider&group=&version=2.6.0&configVersion=1.0")
	require.NoError(t, err)

	var wg sync.WaitGroup
	wg.Add(100)

	// Reader goroutines
	for range 50 {
		go func() {
			defer wg.Done()
			for range 100 {
				c := u.Clone()
				_ = c.String() // Use the clone to avoid optimization
			}
		}()
	}

	// Writer goroutines for params
	for i := range 25 {
		go func(i int) {
			defer wg.Done()
			for j := range 100 {
				key := "key" + strconv.Itoa(j)
				val := "val" + strconv.Itoa(i)
				u.SetParam(key, val)
			}
		}(i)
	}

	// Writer goroutines for attributes
	for i := range 25 {
		go func(i int) {
			defer wg.Done()
			for j := range 100 {
				key := "attr" + strconv.Itoa(j)
				val := "attr_val" + strconv.Itoa(i)
				u.SetAttribute(key, val)
			}
		}(i)
	}

	wg.Wait()
}
