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

package nacos

import (
	"fmt"
	"maps"
	"math"
	"regexp"
	"strconv"
	"sync"
)

import (
	gxset "github.com/dubbogo/gost/container/set"
	nacosClient "github.com/dubbogo/gost/database/kv/nacos"
	gxpage "github.com/dubbogo/gost/hash/page"
	"github.com/dubbogo/gost/log/logger"

	"github.com/nacos-group/nacos-sdk-go/v2/model"
	"github.com/nacos-group/nacos-sdk-go/v2/vo"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/registry"
	"dubbo.apache.org/dubbo-go/v3/remoting/nacos"
)

const (
	defaultGroup = constant.ServiceDiscoveryDefaultGroup
	idKey        = "id"
)

func init() {
	extension.SetServiceDiscovery(constant.NacosKey, newNacosServiceDiscovery)
}

// nacosServiceDiscovery is the implementation of service discovery based on nacos.
// There is a problem, the go namingClient for nacos does not support the id field.
// we will use the metadata to store the id of ServiceInstance
type nacosServiceDiscovery struct {
	group string
	// descriptor is a short string about the basic information of this instance
	descriptor string

	// namingClient is the Nacos' namingClient
	namingClient *nacosClient.NacosNamingClient
	// cache registry instances
	registryInstances []registry.ServiceInstance

	serviceNameInstancesMap map[string][]registry.ServiceInstance // Batch registration for the same service
	// instancesLock guards registryInstances and serviceNameInstancesMap.
	instancesLock sync.Mutex

	// registryURL stores the URL used for registration, used to fetch dynamic config like weight
	registryURL *common.URL

	instanceListenerMap map[string]*gxset.HashSet
	listenerLock        sync.Mutex
}

// Destroy will close the service discovery.
// Actually, it only marks the naming namingClient as null and then return
func (n *nacosServiceDiscovery) Destroy() error {
	n.instancesLock.Lock()
	registered := append([]registry.ServiceInstance(nil), n.registryInstances...)
	n.instancesLock.Unlock()
	for _, inst := range registered {
		err := n.Unregister(inst)
		logger.Infof("[Registry][Nacos] unRegister nacos instance=%+v", inst)
		if err != nil {
			logger.Errorf("[Registry][Nacos] unRegister nacos instance=%+v, err=%+v", inst, err)
		}
	}

	// Clean up listeners to prevent potential leaks
	n.listenerLock.Lock()
	defer n.listenerLock.Unlock()
	// Unsubscribe from all services to stop callbacks
	for serviceName := range n.instanceListenerMap {
		err := n.namingClient.Client().Unsubscribe(&vo.SubscribeParam{
			ServiceName: serviceName,
			GroupName:   n.group,
		})
		if err != nil {
			logger.Warnf("[Registry][Nacos] failed to unsubscribe from service, service=%s err=%v", serviceName, err)
		}
	}
	// Clear the listener map
	n.instanceListenerMap = make(map[string]*gxset.HashSet)

	n.namingClient.Close()
	return nil
}

// Register will register the service to nacos. The instances of one service
// are published as one batch, which Nacos keeps as one entry per client, so
// an instance registered again replaces its earlier entry in the batch.
func (n *nacosServiceDiscovery) Register(instance registry.ServiceInstance) error {
	n.instancesLock.Lock()
	defer n.instancesLock.Unlock()

	instSrvName := instance.GetServiceName()
	batch := replaceInstance(n.serviceNameInstancesMap[instSrvName], instance)
	brins := n.toBatchRegisterInstances(batch)
	ok, err := n.namingClient.Client().BatchRegisterInstance(brins)
	if err != nil || !ok {
		return fmt.Errorf("register nacos instances failed, err:%+v", err)
	}
	if n.serviceNameInstancesMap == nil {
		n.serviceNameInstancesMap = make(map[string][]registry.ServiceInstance)
	}
	n.serviceNameInstancesMap[instSrvName] = batch
	n.registryInstances = replaceInstance(n.registryInstances, instance) // all_instances
	return nil
}

// Update will update the information. Nacos has no update API, so the batch
// is registered again with the new instance in place of the old one, which
// keeps the instance registered throughout.
func (n *nacosServiceDiscovery) Update(instance registry.ServiceInstance) error {
	return n.Register(instance)
}

// Unregister will unregister the instance. Deregistering one instance drops
// the whole batch of its service in Nacos, so while other instances of the
// service remain, the batch is registered again without this one.
func (n *nacosServiceDiscovery) Unregister(instance registry.ServiceInstance) error {
	n.instancesLock.Lock()
	defer n.instancesLock.Unlock()

	instSrvName := instance.GetServiceName()
	remaining := removeInstance(n.serviceNameInstancesMap[instSrvName], instance)
	var (
		ok  bool
		err error
	)
	if len(remaining) > 0 {
		ok, err = n.namingClient.Client().BatchRegisterInstance(n.toBatchRegisterInstances(remaining))
	} else {
		ok, err = n.namingClient.Client().DeregisterInstance(n.toDeregisterInstance(instance))
	}
	if err != nil || !ok {
		return fmt.Errorf("Could not unregister the instance. "+instance.GetServiceName()+": %w", err)
	}
	if len(remaining) > 0 {
		n.serviceNameInstancesMap[instSrvName] = remaining
	} else {
		delete(n.serviceNameInstancesMap, instSrvName)
	}
	n.registryInstances = removeInstance(n.registryInstances, instance)
	return nil
}

// sameInstance reports whether a and b are the same registration: instances of
// different services can share an ID, such as the same host and port.
func sameInstance(a, b registry.ServiceInstance) bool {
	return a.GetServiceName() == b.GetServiceName() && a.GetID() == b.GetID()
}

// replaceInstance returns a copy of instances with the same registration as
// instance replaced, or instance appended when there is none.
func replaceInstance(instances []registry.ServiceInstance, instance registry.ServiceInstance) []registry.ServiceInstance {
	res := make([]registry.ServiceInstance, 0, len(instances)+1)
	replaced := false
	for _, existing := range instances {
		if !sameInstance(existing, instance) {
			res = append(res, existing)
			continue
		}
		if !replaced {
			res = append(res, instance)
			replaced = true
		}
	}
	if !replaced {
		res = append(res, instance)
	}
	return res
}

// removeInstance returns a copy of instances without the registration of
// instance.
func removeInstance(instances []registry.ServiceInstance, instance registry.ServiceInstance) []registry.ServiceInstance {
	res := make([]registry.ServiceInstance, 0, len(instances))
	for _, existing := range instances {
		if !sameInstance(existing, instance) {
			res = append(res, existing)
		}
	}
	return res
}

// GetDefaultPageSize will return the constant registry.DefaultPageSize
func (n *nacosServiceDiscovery) GetDefaultPageSize() int {
	return registry.DefaultPageSize
}

// GetServices will return the all services
func (n *nacosServiceDiscovery) GetServices() *gxset.HashSet {
	res := gxset.NewSet()

	// Filter out interface-level service DataIds
	const pattern = `^providers:[\w\.]+(?::[\w\.]*:|::[\w\.]*)?$`
	re := regexp.MustCompile(pattern)
	for pageNo := uint32(1); ; pageNo++ {
		services, err := n.namingClient.Client().GetAllServicesInfo(vo.GetAllServiceInfoParam{
			PageSize:  uint32(n.GetDefaultPageSize()),
			PageNo:    pageNo,
			GroupName: n.group,
		})
		if err != nil {
			logger.Errorf("[Registry][Nacos] could not query the services, err=%v", err)
			return res
		}
		for _, e := range services.Doms {
			if !re.MatchString(e) {
				res.Add(e)
			}
		}

		if int(services.Count) < n.GetDefaultPageSize() {
			return res
		}
	}
}

// GetInstances will return the instances of serviceName and the group
func (n *nacosServiceDiscovery) GetInstances(serviceName string) []registry.ServiceInstance {
	instances, err := n.namingClient.Client().SelectAllInstances(vo.SelectAllInstancesParam{
		ServiceName: serviceName,
		GroupName:   n.group,
	})
	if err != nil {
		logger.Errorf("[Registry][Nacos] could not query the instances for service, service=%+v group=%+v err=%+v",
			serviceName, n.group, err)
		return make([]registry.ServiceInstance, 0)
	}
	res := make([]registry.ServiceInstance, 0, len(instances))
	for _, ins := range instances {
		metadata := ins.Metadata
		id := metadata[idKey]
		tag := metadata[constant.Tagkey]

		delete(metadata, idKey)

		res = append(res, &registry.DefaultServiceInstance{
			ID: id,
			// ins.ServiceName is nacos service name like 'DEFAULT_GROUP@@MyAppName",
			// which is not the service name we wanted, so we use serviceName directly.
			ServiceName: serviceName,
			Host:        ins.Ip,
			Port:        int(ins.Port),
			Weight:      int64(math.Round(ins.Weight)),
			Enable:      ins.Enable,
			Healthy:     ins.Healthy,
			Metadata:    metadata,
			GroupName:   n.group,
			Tag:         tag,
		})
	}
	return res
}

// GetInstancesByPage will return the instances
// Due to nacos namingClient does not support pagination, so we have to query all instances and then return part of them
func (n *nacosServiceDiscovery) GetInstancesByPage(serviceName string, offset int, pageSize int) gxpage.Pager {
	all := n.GetInstances(serviceName)
	res := make([]any, 0, pageSize)
	// could not use res = all[a:b] here because the res should be []any, not []ServiceInstance
	for i := offset; i < len(all) && i < offset+pageSize; i++ {
		res = append(res, all[i])
	}
	return gxpage.NewPage(offset, pageSize, res, len(all))
}

// GetHealthyInstancesByPage will return the instance
// The nacos namingClient has an API SelectInstances, which has a parameter call HealthyOnly.
// However, the healthy parameter in this method maybe false. So we can not use that API.
// Thus, we must query all instances and then do filter
func (n *nacosServiceDiscovery) GetHealthyInstancesByPage(serviceName string, offset int, pageSize int, healthy bool) gxpage.Pager {
	all := n.GetInstances(serviceName)
	res := make([]any, 0, pageSize)
	// could not use res = all[a:b] here because the res should be []any, not []ServiceInstance
	var (
		i     = offset
		count = 0
	)
	for i < len(all) && count < pageSize {
		ins := all[i]
		if ins.IsHealthy() == healthy {
			res = append(res, all[i])
			count++
		}
		i++
	}
	return gxpage.NewPage(offset, pageSize, res, len(all))
}

// GetRequestInstances will return the instances
// The nacos namingClient doesn't have batch API, so we should query those serviceNames one by one.
func (n *nacosServiceDiscovery) GetRequestInstances(serviceNames []string, offset int, requestedSize int) map[string]gxpage.Pager {
	res := make(map[string]gxpage.Pager, len(serviceNames))
	for _, name := range serviceNames {
		res[name] = n.GetInstancesByPage(name, offset, requestedSize)
	}
	return res
}

func (n *nacosServiceDiscovery) registerInstanceListener(listener registry.ServiceInstancesChangedListener) {
	n.listenerLock.Lock()
	defer n.listenerLock.Unlock()

	for _, t := range listener.GetServiceNames().Values() {
		serviceName, ok := t.(string)
		if !ok {
			logger.Errorf("[Registry][Nacos] service name error, name=%v", t)
			continue
		}
		listenerSet, found := n.instanceListenerMap[serviceName]
		if !found {
			listenerSet = gxset.NewSet(listener)
			listenerSet.Add(listener)
			n.instanceListenerMap[serviceName] = listenerSet
		} else {
			listenerSet.Add(listener)
		}
	}
}

// AddListener will add a listener
func (n *nacosServiceDiscovery) AddListener(listener registry.ServiceInstancesChangedListener) error {
	n.registerInstanceListener(listener)
	for _, t := range listener.GetServiceNames().Values() {
		serviceName := t.(string)
		err := n.namingClient.Client().Subscribe(&vo.SubscribeParam{
			ServiceName: serviceName,
			GroupName:   n.group,
			SubscribeCallback: func(services []model.Instance, err error) {
				if err != nil {
					logger.Errorf("[Registry][Nacos] could not handle the subscribe notification because the err is not nil, "+
						"serviceName=%s err=%v", serviceName, err)
				}
				instances := make([]registry.ServiceInstance, 0, len(services))
				for _, service := range services {
					// we won't use the nacos instance id here but use our instance id
					metadata := service.Metadata
					id := metadata[idKey]

					delete(metadata, idKey)

					instances = append(instances, &registry.DefaultServiceInstance{
						ID:          id,
						ServiceName: serviceName,
						Host:        service.Ip,
						Port:        int(service.Port),
						Weight:      int64(math.Round(service.Weight)),
						Enable:      service.Enable,
						Healthy:     true,
						Metadata:    metadata,
						GroupName:   n.group,
					})
				}

				var e error
				for _, lis := range n.instanceListenerMap[serviceName].Values() {
					instanceListener := lis.(registry.ServiceInstancesChangedListener)
					e = instanceListener.OnEvent(registry.NewServiceInstancesChangedEvent(serviceName, instances))
				}

				if e != nil {
					logger.Errorf("[Registry][Nacos] dispatching event got exception, serviceName=%s err=%v", serviceName, e)
				}
			},
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// toRegisterInstance convert the ServiceInstance to RegisterInstanceParam
// the Ephemeral will be true
func (n *nacosServiceDiscovery) toRegisterInstance(instance registry.ServiceInstance) vo.RegisterInstanceParam {
	// Work on a copy: the id is added below, and the instance's own map is
	// read elsewhere, by the instance and by the Nacos client's redo cache.
	metadata := make(map[string]string, len(instance.GetMetadata())+1)
	maps.Copy(metadata, instance.GetMetadata())

	// Retrieve weight (Provider takes precedence; URL may override)
	w := instance.GetWeight()
	// Set by Provider via WithServerWeight / WithWeight

	// If the registry URL explicitly sets registry.weight, override the value
	if urlW := n.registryURL.GetParam(constant.RegistryKey+"."+constant.WeightKey, ""); urlW != "" {
		if f, err := strconv.ParseFloat(urlW, 64); err == nil {
			w = int64(f)
		} else {
			logger.Warnf("[Registry][Nacos] invalid weight override value '%s', err=%v, using default weight.", urlW, err)
		}
	}

	// Validity check
	switch {
	case w <= 0:
		w = int64(constant.DefaultNacosWeight)
		// Nacos default is 1
	case w > constant.MaxNacosWeight:
		w = constant.MaxNacosWeight
		// Nacos upper limit is 10000
	}

	metadata[idKey] = instance.GetID()
	return vo.RegisterInstanceParam{
		ServiceName: instance.GetServiceName(),
		Ip:          instance.GetHost(),
		Port:        uint64(instance.GetPort()),
		Metadata:    metadata,
		// We must specify the weight since Java nacos namingClient will ignore the instance whose weight is 0
		Weight:    float64(w),
		Enable:    instance.IsEnable(),
		Healthy:   instance.IsHealthy(),
		GroupName: n.group,
		Ephemeral: true,
	}
}

func (n *nacosServiceDiscovery) toBatchRegisterInstances(instances []registry.ServiceInstance) vo.BatchRegisterInstanceParam {
	var brins vo.BatchRegisterInstanceParam
	var rins []vo.RegisterInstanceParam
	for _, instance := range instances {
		rins = append(rins, n.toRegisterInstance(instance))
	}
	if len(rins) == 0 {
		logger.Warn("[Registry][Nacos] no batch register instances found")
		return vo.BatchRegisterInstanceParam{}
	}
	brins.ServiceName = rins[0].ServiceName
	brins.GroupName = n.group
	brins.Instances = rins
	return brins
}

// toDeregisterInstance will convert the ServiceInstance to DeregisterInstanceParam
func (n *nacosServiceDiscovery) toDeregisterInstance(instance registry.ServiceInstance) vo.DeregisterInstanceParam {
	return vo.DeregisterInstanceParam{
		ServiceName: instance.GetServiceName(),
		Ip:          instance.GetHost(),
		Port:        uint64(instance.GetPort()),
		GroupName:   n.group,
		Ephemeral:   true,
	}
}

func (n *nacosServiceDiscovery) String() string {
	return n.descriptor
}

// newNacosServiceDiscovery will create new service discovery instance
func newNacosServiceDiscovery(url *common.URL) (registry.ServiceDiscovery, error) {
	discoveryURL := common.NewURLWithOptions(
		common.WithParams(url.GetParams()),
		common.WithParamsValue(constant.TimeoutKey, url.GetParam(constant.RegistryTimeoutKey, constant.DefaultRegTimeout)),
		common.WithParamsValue(constant.NacosGroupKey, url.GetParam(constant.RegistryGroupKey, defaultGroup)),
		common.WithParamsValue(constant.NacosUsername, url.Username),
		common.WithParamsValue(constant.NacosPassword, url.Password),
		common.WithParamsValue(constant.NacosNamespaceID, url.GetParam(constant.RegistryNamespaceKey, "")))
	discoveryURL.Location = url.Location
	discoveryURL.Username = url.Username
	discoveryURL.Password = url.Password
	client, err := nacos.NewNacosClientByURL(discoveryURL)
	if err != nil {
		return nil, fmt.Errorf("create nacos namingClient failed.: %w", err)
	}

	descriptor := fmt.Sprintf("nacos-service-discovery[%s]", discoveryURL.Location)

	group := url.GetParam(constant.RegistryGroupKey, defaultGroup)
	newInstance := &nacosServiceDiscovery{
		group:                   group,
		namingClient:            client,
		descriptor:              descriptor,
		registryInstances:       []registry.ServiceInstance{},
		serviceNameInstancesMap: make(map[string][]registry.ServiceInstance),
		registryURL:             url,
		instanceListenerMap:     make(map[string]*gxset.HashSet),
	}
	return newInstance, nil
}
