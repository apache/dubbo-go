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

package getty

import (
	"context"
	"reflect"
	"sync"
	"testing"
	"time"
)

import (
	hessian "github.com/apache/dubbo-go-hessian2"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/dubbo/impl"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
	"dubbo.apache.org/dubbo-go/v3/proxy/proxy_factory"
	"dubbo.apache.org/dubbo-go/v3/remoting"
)

func TestTCPPackageHandle(t *testing.T) {
	svr, url := getServer(t)
	client := getClient(url)
	testDecodeTCPPackage(t, svr, client)
	svr.Stop()
}

func testDecodeTCPPackage(t *testing.T, svr *Server, client *Client) {
	request := remoting.NewRequest("2.0.2")
	ap := &AdminProvider{}
	rpcInvocation := createInvocation("GetAdmin", nil, nil, []any{[]any{"1", "username"}},
		[]reflect.Value{reflect.ValueOf([]any{"1", "username"}), reflect.ValueOf(ap)})
	attachment := map[string]string{
		constant.InterfaceKey: "com.ikurento.user.AdminProvider",
		constant.PathKey:      "AdminProvider",
		constant.VersionKey:   "1.0.0",
	}
	setAttachment(rpcInvocation, attachment)
	request.Data = rpcInvocation
	request.Event = false
	request.TwoWay = false

	pkgWriteHandler := NewRpcClientPackageHandler(client)
	pkgBytes, err := pkgWriteHandler.Write(nil, request)
	require.NoError(t, err)
	pkgReadHandler := NewRpcServerPackageHandler(svr)
	_, pkgLen, err := pkgReadHandler.Read(nil, pkgBytes)
	require.NoError(t, err)
	assert.Len(t, pkgBytes, pkgLen)

	// simulate incomplete tcp package
	incompletePkgLen := len(pkgBytes) - 10
	assert.GreaterOrEqual(t, incompletePkgLen, impl.HEADER_LENGTH, "header buffer too short")
	incompletePkg := pkgBytes[0 : incompletePkgLen-1]
	pkg, pkgLen, err := pkgReadHandler.Read(nil, incompletePkg)
	assert.Equal(t, "body buffer too short", err.Error())
	assert.Nil(t, pkg.(*remoting.DecodeResult).Result)
	assert.Equal(t, 0, pkgLen)
}

func getServer(t *testing.T) (*Server, *common.URL) {
	hessian.RegisterPOJO(&User{})
	remoting.RegistryCodec("dubbo", &DubboTestCodec{})

	methods, err := common.ServiceMap.Register("com.ikurento.user.AdminProvider", "dubbo", "", "", &AdminProvider{})
	require.NoError(t, err)
	assert.Equal(t, "GetAdmin,getAdmin", methods)

	// config
	SetClientConf(ClientConfig{
		ConnectionNum:   2,
		HeartbeatPeriod: "5s",
		SessionTimeout:  "20s",
		GettySessionParam: GettySessionParam{
			CompressEncoding: false,
			TcpNoDelay:       true,
			TcpKeepAlive:     true,
			KeepAlivePeriod:  "120s",
			TcpRBufSize:      262144,
			TcpWBufSize:      65536,
			TcpReadTimeout:   "4s",
			TcpWriteTimeout:  "5s",
			WaitTimeout:      "1s",
			MaxMsgLen:        10240000000,
			SessionName:      "client",
		},
	})
	cliCfg := getClientConf()
	require.NoError(t, cliCfg.CheckValidity())
	SetServerConfig(ServerConfig{
		SessionNumber:  700,
		SessionTimeout: "20s",
		GettySessionParam: GettySessionParam{
			CompressEncoding: false,
			TcpNoDelay:       true,
			TcpKeepAlive:     true,
			KeepAlivePeriod:  "120s",
			TcpRBufSize:      262144,
			TcpWBufSize:      65536,
			TcpReadTimeout:   "1s",
			TcpWriteTimeout:  "5s",
			WaitTimeout:      "1s",
			MaxMsgLen:        10240000000,
			SessionName:      "server",
		},
	})
	srvCfg := GetServerConfig()
	require.NoError(t, srvCfg.CheckValidity())

	url, err := common.NewURL("dubbo://127.0.0.1:20061/com.ikurento.user.AdminProvider?anyhost=true&" +
		"application=BDTService&category=providers&default.timeout=10000&dubbo=dubbo-provider-golang-1.0.0&" +
		"environment=dev&interface=com.ikurento.user.AdminProvider&ip=127.0.0.1&methods=GetAdmin%2C&" +
		"module=dubbogo+user-info+server&org=ikurento.com&owner=ZX&pid=1447&revision=0.0.1&" +
		"side=provider&timeout=3000&timestamp=1556509797245&bean.name=AdminProvider")
	require.NoError(t, err)
	// init server
	adminProvider := &AdminProvider{}
	_, err = common.ServiceMap.Register("com.ikurento.user.AdminProvider", url.Protocol, "", "0.0.1", adminProvider)
	require.NoError(t, err)
	invoker := &proxy_factory.ProxyInvoker{
		BaseInvoker: *base.NewBaseInvoker(url),
	}
	handler := func(invocation *invocation.RPCInvocation) result.RPCResult {
		// result := protocol.RPCResult{}
		r := invoker.Invoke(context.Background(), invocation)
		res := result.RPCResult{
			Err:   r.Error(),
			Rest:  r.Result(),
			Attrs: r.Attachments(),
		}
		return res
	}
	server := NewServer(url, handler)
	server.Start()

	time.Sleep(time.Second * 2)

	return server, url
}

type AdminProvider struct{}

func (a *AdminProvider) GetAdmin(ctx context.Context, req []any, rsp *User) error {
	rsp.ID = req[0].(string)
	rsp.Name = req[1].(string)
	return nil
}

func (a *AdminProvider) Reference() string {
	return "AdminProvider"
}

func TestPackageHandlerWriteConfigIsolation(t *testing.T) {
	remoting.RegistryCodec("dubbo", &DubboTestCodec{})
	url, err := common.NewURL("dubbo://127.0.0.1:20062/com.ikurento.user.AdminProvider")
	require.NoError(t, err)

	origClient := getClientConf()
	origServer := GetServerConfig()
	t.Cleanup(func() {
		SetClientConf(origClient)
		SetServerConfig(origServer)
	})

	clientCfg := *GetDefaultClientConfig()
	clientCfg.GettySessionParam.MaxMsgLen = 102400
	SetClientConf(clientCfg)
	serverCfg := *GetDefaultServerConfig()
	serverCfg.GettySessionParam.MaxMsgLen = 102400
	SetServerConfig(serverCfg)

	codec, err := remoting.NewCodec(url)
	require.NoError(t, err)

	cli := &Client{conf: getClientConf(), codec: codec}
	srv := &Server{conf: GetServerConfig(), codec: codec}
	cliHandler := NewRpcClientPackageHandler(cli)
	srvHandler := NewRpcServerPackageHandler(srv)

	req := remoting.NewRequest("2.0.2")
	req.Event = true
	res := remoting.NewResponse(req.ID, "2.0.2")
	res.Event = true

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for j := range 20 {
				_, err := cliHandler.Write(nil, req)
				assert.NoError(t, err)
				_, err = srvHandler.Write(nil, res)
				assert.NoError(t, err)

				nextSrv := serverCfg
				nextSrv.GettySessionParam.MaxMsgLen = 1024 + idx*10 + j
				SetServerConfig(nextSrv)
				_ = GetServerConfig()

				nextCli := clientCfg
				nextCli.GettySessionParam.MaxMsgLen = 1024 + idx*10 + j
				SetClientConf(nextCli)
			}
		}(i)
	}
	wg.Wait()
}
