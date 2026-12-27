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

package rpc

import (
	"slices"
	"strconv"
	"strings"
)

import (
	"github.com/dubbogo/gost/log/logger"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/global"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
)

// buildLabels builds the labels of the RPC metrics. The label set is a stable
// contract (see README.md#label-contract-3337): every RPC series carries exactly
// these keys, all of which are bounded by the deployment rather than by
// request data. The provider/consumer side is encoded in the metric name and
// the failure category in dedicated failure metrics, so neither is a label.
func buildLabels(url *common.URL, invocation base.Invocation) map[string]string {
	applicationName, applicationVersion := metricApplication(url)
	return map[string]string{
		constant.TagApplicationName:    applicationName,
		constant.TagApplicationVersion: applicationVersion,
		constant.TagHostname:           common.GetLocalHostName(),
		constant.TagIp:                 common.GetLocalIp(),
		constant.TagInterface:          url.Service(),
		constant.TagMethod:             methodLabel(url, invocation),
		constant.TagGroup:              url.Group(),
		constant.TagVersion:            url.GetParam(constant.VersionKey, ""),
		constant.TagProtocol:           metricProtocol(url),
	}
}

// unknownMethodLabel is the method label of a provider call whose method the
// service does not export. The method name in a Dubbo request is not bounded by
// code, so it must not become a label value: every distinct name would create
// new series for the life of the process (issue #3947).
const unknownMethodLabel = "unknown"

// methodLabel returns the method label of invocation. On the consumer, the
// method name comes from the application's own code, so it is used as is.
//
// On the provider, the method name comes from the request. For a generic call,
// the label is the method it invokes when the service exports that method, and
// $invoke otherwise. For any other call, the label is the method name when the
// service exports it or the call is $echo, and a fixed value otherwise (issue
// #3947).
func methodLabel(url *common.URL, invocation base.Invocation) string {
	method := invocation.ActualMethodName()
	original := invocation.MethodName()
	if isConsumer(url) {
		return method
	}
	providerURL := url
	if (url.Protocol == constant.RegistryProtocol || url.Protocol == constant.ServiceRegistryProtocol) && url.SubURL != nil {
		providerURL = url.SubURL
	}
	if method != original || original == constant.Generic || original == constant.GenericAsync {
		// Generic call: the invoked method name is request data on the
		// provider. A malformed or unexported name keeps the generic method
		// name ($invoke / $invokeAsync), which is fixed.
		if slices.Contains(providerURL.Methods, method) {
			return method
		}
		return original
	}
	if !isProvider(providerURL) {
		// Neither side: the caller is not a framework-managed RPC invocation
		// (the RPC recorder ignores it), so keep the legacy label.
		return method
	}
	if len(providerURL.Methods) == 0 {
		// The framework's server export always publishes its method list, so
		// this is a custom invoker. Keep its label instead of collapsing every
		// method to one value.
		return method
	}
	if method == constant.Echo || slices.Contains(providerURL.Methods, method) {
		return method
	}
	return unknownMethodLabel
}

// metricProtocol returns the RPC protocol (e.g. "dubbo", "tri") of url. A
// registry URL wrapping the real service URL reports the wrapped protocol.
func metricProtocol(url *common.URL) string {
	if (url.Protocol == constant.RegistryProtocol || url.Protocol == constant.ServiceRegistryProtocol) && url.SubURL != nil {
		return url.SubURL.Protocol
	}
	return url.Protocol
}

// metricApplication keeps consumer metrics on the local application. A
// discovered provider URL retains the remote application in its params, while
// the reference URL carries the local application config in its attributes.
func metricApplication(url *common.URL) (string, string) {
	if isConsumer(url) {
		raw, _ := url.GetAttribute(constant.ApplicationKey)
		switch application := raw.(type) {
		case *global.ApplicationConfig:
			if application != nil && application.Name != "" {
				return application.Name, application.Version
			}
		case global.ApplicationConfig:
			if application.Name != "" {
				return application.Name, application.Version
			}
		}
	}
	return url.GetParam(constant.ApplicationKey, ""), url.GetParam(constant.AppVersionKey, "")
}

// getRole will get the application role from the url
func getRole(url *common.URL) (role string) {
	if isProvider(url) {
		role = constant.SideProvider
	} else if isConsumer(url) {
		role = constant.SideConsumer
	} else {
		logger.Warnf("[Metrics][RPC] the url belongs neither the consumer nor the provider, "+
			"so the invocation will be ignored. url=%s", url.String())
	}
	return
}

// isProvider shows whether this url represents the application received the request as server
func isProvider(url *common.URL) bool {
	role := url.GetParam(constant.RegistryRoleKey, "")
	return strings.EqualFold(role, strconv.Itoa(common.PROVIDER))
}

// isConsumer shows whether this url represents the application sent then request as client
func isConsumer(url *common.URL) bool {
	role := url.GetParam(constant.RegistryRoleKey, "")
	return strings.EqualFold(role, strconv.Itoa(common.CONSUMER))
}
