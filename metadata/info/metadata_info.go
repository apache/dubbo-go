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

package info

import (
	"crypto/md5"
	"fmt"
	"maps"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
)

import (
	hessian "github.com/apache/dubbo-go-hessian2"

	gxset "github.com/dubbogo/gost/container/set"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
)

func init() {
	hessian.RegisterPOJO(&MetadataInfo{})
	hessian.RegisterPOJO(&ServiceInfo{})
}

// IncludeKeys is a whitelist of provider URL parameter keys
// that are copied into ServiceInfo.Params and exposed to consumers.
var IncludeKeys = gxset.NewSet(
	constant.ApplicationKey,
	constant.GroupKey,
	constant.SerializationKey,
	constant.ClusterKey,
	constant.LoadbalanceKey,
	constant.PathKey,
	constant.TimeoutKey,
	constant.TokenKey,
	constant.VersionKey,
	constant.WarmupKey,
	constant.WeightKey,
	constant.ReleaseKey)

// MetadataInfo the metadata information of instance
type MetadataInfo struct {
	// App is the application name.
	App string `json:"app,omitempty" hessian:"app"`
	// Revision is a content hash of app name and its services.
	Revision string `json:"revision,omitempty" hessian:"revision"`
	// Tag is the application tag.
	Tag string `json:"tag,omitempty" hessian:"tag"`
	// Services is the exported services.
	Services map[string]*ServiceInfo `json:"services,omitempty" hessian:"services"`
	// exportedServiceURLs is the server exported service urls.
	exportedServiceURLs map[string][]*common.URL `hessian:"-"`
	// subscribedServiceURLs is the client subscribed service urls.
	subscribedServiceURLs map[string][]*common.URL `hessian:"-"`
	// mu is the read-write lock for the metadata.
	mu sync.RWMutex `json:"-" hessian:"-"`
	// LastUpdatedTime is the last updated time of the metadata.
	LastUpdatedTime int64 `json:"lastUpdatedTime,omitempty" hessian:"-"`
}

// NewAppMetadataInfo creates an empty MetadataInfo for the given application.
func NewAppMetadataInfo(app string) *MetadataInfo {
	return NewMetadataInfo(app, "")
}

// NewMetadataInfo creates an empty MetadataInfo with the given application name and tag.
func NewMetadataInfo(app, tag string) *MetadataInfo {
	return &MetadataInfo{
		App:                   app,
		Tag:                   tag,
		Services:              make(map[string]*ServiceInfo),
		exportedServiceURLs:   make(map[string][]*common.URL),
		subscribedServiceURLs: make(map[string][]*common.URL),
	}
}

// NewMetadataInfoWithParams creates a MetadataInfo with the given application name, revision, and services.
func NewMetadataInfoWithParams(app string, revision string, services map[string]*ServiceInfo) *MetadataInfo {
	return &MetadataInfo{
		App:                   app,
		Revision:              revision,
		Services:              services,
		exportedServiceURLs:   make(map[string][]*common.URL),
		subscribedServiceURLs: make(map[string][]*common.URL),
	}
}

// JavaClassName aligns the class name with the Java implementation.
func (info *MetadataInfo) JavaClassName() string {
	return "org.apache.dubbo.metadata.MetadataInfo"
}

// GetRevision returns the revision. Use it instead of reading the Revision
// field when the metadata may change concurrently.
func (info *MetadataInfo) GetRevision() string {
	info.mu.RLock()
	defer info.mu.RUnlock()
	return info.Revision
}

// SetRevision sets the revision. Use it instead of writing the Revision
// field when the metadata may be read concurrently.
func (info *MetadataInfo) SetRevision(revision string) {
	info.mu.Lock()
	defer info.mu.Unlock()
	info.Revision = revision
}

// AddService add provider service info to MetadataInfo
func (info *MetadataInfo) AddService(url *common.URL) {
	info.mu.Lock()
	defer info.mu.Unlock()

	info.addServiceWithoutLock(url)
}

// addServiceWithoutLock adds a service URL without acquiring the lock.
// The caller must hold info.mu.Lock() before calling this method.
func (info *MetadataInfo) addServiceWithoutLock(url *common.URL) {
	service := NewServiceInfoWithURL(url)
	info.Services[service.GetMatchKey()] = service
	putExportedUrl(info.exportedServiceURLs, url)
	if info.App == "" {
		info.App = url.GetParam(constant.ApplicationKey, "")
	}
	if info.Tag == "" {
		info.Tag = url.GetParam(constant.ApplicationTagKey, "")
	}
}

// putExportedUrl adds an exported service URL to the map depending on the
// ServiceKey. A URL with the same Key, that is the same protocol, address,
// service, group and version, is replaced: exporting a service again, as an
// override does with new parameters, leaves one URL that one removal clears.
func putExportedUrl(m map[string][]*common.URL, url *common.URL) {
	key := url.Key()
	urls := m[url.ServiceKey()]
	for i, u := range urls {
		if u.Key() == key {
			urls[i] = url
			return
		}
	}
	m[url.ServiceKey()] = append(urls, url)
}

// addUrl adds a service URL to the map depending on the ServiceKey. A URL
// identical to one already present is not added again.
func addUrl(m map[string][]*common.URL, url *common.URL) {
	urlString := url.String()
	for _, u := range m[url.ServiceKey()] {
		if u.String() == urlString {
			return
		}
	}
	m[url.ServiceKey()] = append(m[url.ServiceKey()], url)
}

// removeUrl removes a service URL from the map depending on the ServiceKey.
// A URL with the same Key, and so the same address, is preferred; otherwise
// the first URL equal regardless of address is removed.
func removeUrl(m map[string][]*common.URL, url *common.URL) {
	if urls, ok := m[url.ServiceKey()]; ok {
		index := -1
		key := url.Key()
		for i, u := range urls {
			if u.Key() == key {
				index = i
				break
			}
		}
		if index < 0 {
			for i, u := range urls {
				if u.URLEqual(url) {
					index = i
					break
				}
			}
		}
		if index >= 0 {
			m[url.ServiceKey()] = deleteItem(urls, index)
		}
		if len(m[url.ServiceKey()]) == 0 {
			delete(m, url.ServiceKey())
		}
	}
}

func deleteItem(slice []*common.URL, index int) []*common.URL {
	copy(slice[index:], slice[index+1:])
	slice = slice[:len(slice)-1]
	return slice
}

// AddServiceAndResetRevision adds a service and clears the revision in the
// same step, so a reader never sees the new services under the old revision.
// The caller sets the new revision once it is computed.
func (info *MetadataInfo) AddServiceAndResetRevision(url *common.URL) {
	info.mu.Lock()
	defer info.mu.Unlock()

	info.addServiceWithoutLock(url)
	info.Revision = ""
}

// RemoveServiceAndResetRevision removes a service and clears the revision in
// the same step, so a reader never sees the remaining services under the old
// revision. The caller sets the new revision once it is computed.
func (info *MetadataInfo) RemoveServiceAndResetRevision(url *common.URL) {
	info.mu.Lock()
	defer info.mu.Unlock()

	info.removeServiceWithoutLock(url)
	info.Revision = ""
}

func (info *MetadataInfo) RemoveService(url *common.URL) {
	info.mu.Lock()
	defer info.mu.Unlock()

	info.removeServiceWithoutLock(url)
}

// removeServiceWithoutLock removes a service URL without acquiring the lock.
// The caller must hold info.mu.Lock() before calling this method.
func (info *MetadataInfo) removeServiceWithoutLock(url *common.URL) {
	service := NewServiceInfoWithURL(url)
	removeUrl(info.exportedServiceURLs, url)
	if replacement := info.findExportedServiceURL(service.GetMatchKey()); replacement != nil {
		info.Services[service.GetMatchKey()] = NewServiceInfoWithURL(replacement)
		return
	}
	delete(info.Services, service.GetMatchKey())
}

// AddSubscribeURL client subscribe a service url
func (info *MetadataInfo) AddSubscribeURL(url *common.URL) {
	info.mu.Lock()
	defer info.mu.Unlock()

	addUrl(info.subscribedServiceURLs, url)
}

// RemoveSubscribeURL client unsubscribe a service url
func (info *MetadataInfo) RemoveSubscribeURL(url *common.URL) {
	info.mu.Lock()
	defer info.mu.Unlock()

	removeUrl(info.subscribedServiceURLs, url)
}

// GetExportedServiceURLs returns all the exported service urls.
func (info *MetadataInfo) GetExportedServiceURLs() []*common.URL {
	info.mu.RLock()
	defer info.mu.RUnlock()

	res := make([]*common.URL, 0)
	for _, urls := range info.exportedServiceURLs {
		res = append(res, urls...)
	}
	return res
}

// GetSubscribedURLs returns all the subscribed service urls.
func (info *MetadataInfo) GetSubscribedURLs() []*common.URL {
	info.mu.RLock()
	defer info.mu.RUnlock()

	res := make([]*common.URL, 0)
	for _, urls := range info.subscribedServiceURLs {
		res = append(res, urls...)
	}
	return res
}

// GetServices returns a deep copy of the Services map for safe iteration by external callers.
// Each ServiceInfo is fully copied with lazy fields eagerly populated to prevent write-on-read races.
func (info *MetadataInfo) GetServices() map[string]*ServiceInfo {
	info.mu.Lock()
	defer info.mu.Unlock()

	cp := make(map[string]*ServiceInfo, len(info.Services))
	for k, v := range info.Services {
		cp[k] = v.DeepCopy()
	}
	return cp
}

// ReplaceExportedServices replaces the exported services with the given URLs.
func (info *MetadataInfo) ReplaceExportedServices(urls []*common.URL) {
	info.mu.Lock()
	defer info.mu.Unlock()

	info.Services = make(map[string]*ServiceInfo)
	info.exportedServiceURLs = make(map[string][]*common.URL)
	for _, serviceURL := range urls {
		info.addServiceWithoutLock(serviceURL)
	}
}

// Snapshot creates a deep copy of the MetadataInfo for safe concurrent access.
// The caller can modify the snapshot without affecting the original.
func (info *MetadataInfo) Snapshot() MetadataInfo {
	info.mu.RLock()
	defer info.mu.RUnlock()

	services := make(map[string]*ServiceInfo, len(info.Services))
	for k, v := range info.Services {
		si := *v
		services[k] = &si
	}
	return MetadataInfo{
		App:      info.App,
		Revision: info.Revision,
		Tag:      info.Tag,
		Services: services,
	}
}

// findExportedServiceURL finds the service URL for a given match key.
func (info *MetadataInfo) findExportedServiceURL(matchKey string) *common.URL {
	for _, urls := range info.exportedServiceURLs {
		for _, serviceURL := range urls {
			if NewServiceInfoWithURL(serviceURL).GetMatchKey() == matchKey {
				return serviceURL
			}
		}
	}
	return nil
}

// ServiceInfo is the metadata information of a service instance from a provider URL.
type ServiceInfo struct {
	// Name is the service interface name.
	Name string `json:"name,omitempty" hessian:"name"`
	// Group is the service group name.
	Group string `json:"group,omitempty" hessian:"group"`
	// Version is the service version, 0.0.0 means no version.
	Version string `json:"version,omitempty" hessian:"version"`
	// Protocol is the service protocol.
	Protocol string `json:"protocol,omitempty" hessian:"protocol"`
	// Port is the service port.
	Port int `json:"port,omitempty" hessian:"port"`
	// Path is the service path.
	Path string `json:"path,omitempty" hessian:"path"`
	// Params holds the provider URL parameters exposed to consumers.
	// It is derived from the provider URL. It contains whitelist-filtered
	// service-level parameters, method-level parameters and the method name list.
	Params map[string]string `json:"params,omitempty" hessian:"params"`

	// ServiceKey is the service key, computed from Name, Group, and Version.
	ServiceKey string `json:"-" hessian:"-"`
	// MatchKey is the match key, computed from ServiceKey and Protocol.
	MatchKey string `json:"-" hessian:"-"`
	// URL points to the source provider URL.
	URL *common.URL `json:"-" hessian:"-"`
}

// NewServiceInfoWithURL builds a service-level metadata view from provider URL.
// It copies the service identity and endpoint fields, retains only whitelisted service and
// method parameters, and stores method parameters in the compact "<method>.<key>" form.
func NewServiceInfoWithURL(url *common.URL) *ServiceInfo {
	service := NewServiceInfo(url.Service(), url.Group(), url.Version(), url.Protocol, url.Path, nil)
	service.Port, _ = strconv.Atoi(url.Port)
	service.URL = url
	// TODO includeKeys load dynamic
	p := make(map[string]string, 8)
	for _, keyInter := range IncludeKeys.Values() {
		key := keyInter.(string)
		value := url.GetParam(key, "")
		if len(value) != 0 {
			p[key] = value
		}
		for _, method := range url.Methods {
			value = url.GetMethodParam(method, key, "")
			if len(value) != 0 {
				p[method+"."+key] = value
			}
		}
	}
	p[constant.MethodsKey] = strings.Join(url.Methods, ",")
	service.Params = p
	return service
}

// NewServiceInfo creates a ServiceInfo with the given identity fields and params, computing ServiceKey and MatchKey.
func NewServiceInfo(name, group, version, protocol, path string, params map[string]string) *ServiceInfo {
	serviceKey := common.ServiceKey(name, group, version)
	matchKey := common.MatchKey(serviceKey, protocol)
	return &ServiceInfo{
		Name:       name,
		Group:      group,
		Version:    version,
		Protocol:   protocol,
		Path:       strings.TrimPrefix(path, "/"),
		Params:     params,
		ServiceKey: serviceKey,
		MatchKey:   matchKey,
	}
}

// JavaClassName aligns the class name with the Java implementation.
func (si *ServiceInfo) JavaClassName() string {
	return "org.apache.dubbo.metadata.MetadataInfo$ServiceInfo"
}

// GetMethods returns the service method name corresponding to MethodsKey.
// The comma-separated representation preserves the order found in the provider URL.
// If the parameter is null, the current implementation returns a list of method names containing a single empty string.
func (si *ServiceInfo) GetMethods() []string {
	s := si.Params[constant.MethodsKey]
	return strings.Split(s, ",")
}

// GetParams reconstructs URL query parameters from the serialized service metadata.
// Method parameters are stored compactly as "<method>.<key>" in ServiceInfo and are expanded
// to "methods.<method>.<key>" when the method is listed in MethodsKey. All other parameters
// keep their original keys. The returned url.Values is newly allocated and can be used to
// rebuild a consumer URL without modifying ServiceInfo.Params.
func (si *ServiceInfo) GetParams() url.Values {
	v := url.Values{}
	methods := gxset.NewSet()
	if methodNames, ok := si.Params[constant.MethodsKey]; ok {
		for method := range strings.SplitSeq(methodNames, ",") {
			methods.Add(method)
		}
	}
	for k, p := range si.Params {
		ms := strings.Index(k, ".")
		if ms > 0 && methods.Contains(k[0:ms]) {
			v.Set("methods."+k, p)
		} else {
			v.Set(k, p)
		}
	}
	return v
}

func (si *ServiceInfo) GetMatchKey() string {
	if si.MatchKey != "" {
		return si.MatchKey
	}
	serviceKey := si.GetServiceKey()
	si.MatchKey = common.MatchKey(serviceKey, si.Protocol)
	return si.MatchKey
}

func (si *ServiceInfo) GetServiceKey() string {
	if si.ServiceKey != "" {
		return si.ServiceKey
	}
	si.ServiceKey = common.ServiceKey(si.Name, si.Group, si.Version)
	return si.ServiceKey
}

// DeepCopy returns a fully independent copy of ServiceInfo with lazy fields eagerly populated.
func (si *ServiceInfo) DeepCopy() *ServiceInfo {
	params := make(map[string]string, len(si.Params))
	maps.Copy(params, si.Params)
	return &ServiceInfo{
		Name:       si.Name,
		Group:      si.Group,
		Version:    si.Version,
		Protocol:   si.Protocol,
		Port:       si.Port,
		Path:       si.Path,
		Params:     params,
		ServiceKey: si.GetServiceKey(),
		MatchKey:   si.GetMatchKey(),
		URL:        si.URL,
	}
}

// toDescString returns a deterministic string representation of ServiceInfo
// for revision calculation. It strictly mirrors the Java dubbo
// ServiceInfo.toDescString() algorithm so that CalRevision produces the exact
// same 32-char lowercase MD5 digest as the Java side.
//
// Format (no separators between segments):
//
//	getMatchKey() + port + path + sortedTreeMap(params).toString()
//
// where:
//   - getMatchKey() = serviceKey + ":" + protocol (protocol must be non-empty)
//   - port is the int value concatenated verbatim
//   - path is concatenated verbatim
//   - The params TreeMap string uses Java's TreeMap.toString() format:
//     "{k1=v1, k2=v2}" — braces wrapped, "key=value" joined by ", ",
//     keys in natural ascending order. An empty params map renders as "{}".
//   - The methods entry remains in params and participates in the revision.
func (si *ServiceInfo) toDescString() string {
	return si.GetMatchKey() + strconv.Itoa(si.Port) + si.Path + renderParams(si.Params)
}

// renderParams renders a param map as a Java TreeMap.toString() equivalent:
// "{k1=v1, k2=v2}" with keys in natural ascending order, joined by ", ".
// An empty map renders as "{}". This mirrors Java's
// `new TreeMap<>(params).toString()` used by ServiceInfo.toDescString(), which
// is what makes the revision digest byte-for-byte identical to the Java side.
func renderParams(params map[string]string) string {
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var b strings.Builder
	b.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(params[k])
	}
	b.WriteByte('}')
	return b.String()
}

// CalRevision calculates a deterministic revision string from canonical ServiceInfo objects.
// Returns "0" if services is empty (aligned with Java EMPTY_REVISION).
// Services are sorted by matchKey before serialization to ensure deterministic output
// (aligned with Java's TreeMap ordering by key).
// The revision is a standard 32-char lowercase MD5 hex digest of:
// app + sorted toDescString() of each ServiceInfo.
func CalRevision(app string, services map[string]*ServiceInfo) string {
	if len(services) == 0 {
		return "0"
	}

	// collect and sort matchKeys for deterministic iteration (Java uses a TreeMap)
	matchKeys := make([]string, 0, len(services))
	for mk := range services {
		matchKeys = append(matchKeys, mk)
	}
	sort.Strings(matchKeys)

	h := md5.New()
	h.Write([]byte(app))
	for _, mk := range matchKeys {
		h.Write([]byte(services[mk].toDescString()))
	}

	return fmt.Sprintf("%x", h.Sum(nil))
}
