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
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

import (
	dubboGetty "github.com/apache/dubbo-getty"

	hessian "github.com/apache/dubbo-go-hessian2"

	"github.com/dubbogo/gost/log/logger"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/global"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
	"dubbo.apache.org/dubbo-go/v3/proxy/proxy_factory"
	"dubbo.apache.org/dubbo-go/v3/remoting"
)

type closeTrackingGettyClient struct {
	dubboGetty.Client
	closeOnce sync.Once
	closed    chan struct{}
}

func (c *closeTrackingGettyClient) Close() {
	c.closeOnce.Do(func() { close(c.closed) })
}

func TestRunSuite(t *testing.T) {
	svr, url := InitTest(t)
	client := getClient(url)
	assert.NotNil(t, client)
	testRequestOneWay(t, client)
	testClient_AsyncCall(t, client)
	svr.Stop()
}

func testRequestOneWay(t *testing.T, client *Client) {
	request := remoting.NewRequest("2.0.2")
	invocation := createInvocation("GetUser", nil, nil, []any{"1", "username"},
		[]reflect.Value{reflect.ValueOf("1"), reflect.ValueOf("username")})
	attachment := map[string]string{constant.InterfaceKey: "com.ikurento.user.UserProvider"}
	setAttachment(invocation, attachment)
	request.Data = invocation
	request.Event = false
	request.TwoWay = false
	err := client.Request(request, 3*time.Second, nil)
	require.NoError(t, err)
}

func createInvocation(methodName string, callback any, reply any, arguments []any,
	parameterValues []reflect.Value) *invocation.RPCInvocation {
	return invocation.NewRPCInvocationWithOptions(invocation.WithMethodName(methodName),
		invocation.WithArguments(arguments), invocation.WithReply(reply),
		invocation.WithCallBack(callback), invocation.WithParameterValues(parameterValues))
}

func setAttachment(invocation *invocation.RPCInvocation, attachments map[string]string) {
	for key, value := range attachments {
		invocation.SetAttachment(key, value)
	}
}

func getClient(url *common.URL) *Client {
	client := NewClient(Options{
		// todo fix timeout
		ConnectTimeout: 3 * time.Second, // config.GetConsumerConfig().ConnectTimeout,
	})
	if err := client.Connect(url); err != nil {
		return nil
	}
	return client
}

func testClient_AsyncCall(t *testing.T, client *Client) {
	user := &User{}
	wg := sync.WaitGroup{}
	request := remoting.NewRequest("2.0.2")
	invocation := createInvocation("GetUser0", nil, nil, []any{"4", nil, "username"},
		[]reflect.Value{reflect.ValueOf("4"), reflect.ValueOf(nil), reflect.ValueOf("username")})
	attachment := map[string]string{constant.InterfaceKey: "com.ikurento.user.UserProvider"}
	setAttachment(invocation, attachment)
	request.Data = invocation
	request.Event = false
	request.TwoWay = true
	rsp := remoting.NewPendingResponse(request.ID)
	rsp.SetResponse(remoting.NewResponse(request.ID, "2.0.2"))
	remoting.AddPendingResponse(rsp)
	rsp.Reply = user
	rsp.Callback = func(response common.CallbackResponse) {
		r := response.(remoting.AsyncCallbackResponse)
		rst := *r.Reply.(*remoting.Response).Result.(*result.RPCResult)
		assert.Equal(t, User{ID: "4", Name: "username"}, *(rst.Rest.(*User)))
		wg.Done()
	}
	wg.Add(1)
	err := client.Request(request, 3*time.Second, rsp)
	require.NoError(t, err)
	assert.Equal(t, User{}, *user)
	wg.Done()
}

func InitTest(t *testing.T) (*Server, *common.URL) {
	hessian.RegisterPOJO(&User{})
	remoting.RegistryCodec("dubbo", &DubboTestCodec{})

	methods, err := common.ServiceMap.Register("com.ikurento.user.UserProvider", "dubbo", "", "", &UserProvider{})
	require.NoError(t, err)
	assert.Equal(t, "GetBigPkg,getBigPkg,GetUser,getUser,GetUser0,getUser0,GetUser1,getUser1,GetUser2,getUser2,GetUser3,getUser3,GetUser4,getUser4,GetUser5,getUser5,GetUser6,getUser6", methods)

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

	url, err := common.NewURL("dubbo://127.0.0.1:20060/com.ikurento.user.UserProvider?anyhost=true&" +
		"application=BDTService&category=providers&default.timeout=10000&dubbo=dubbo-provider-golang-1.0.0&" +
		"environment=dev&interface=com.ikurento.user.UserProvider&ip=127.0.0.1&methods=GetUser%2C&" +
		"module=dubbogo+user-info+server&org=ikurento.com&owner=ZX&pid=1447&revision=0.0.1&" +
		"side=provider&timeout=3000&timestamp=1556509797245&bean.name=UserProvider")
	require.NoError(t, err)
	// init server
	userProvider := &UserProvider{}
	_, err = common.ServiceMap.Register("", url.Protocol, "", "0.0.1", userProvider)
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

//////////////////////////////////
// provider
//////////////////////////////////

type (
	User struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}

	UserProvider struct { // user map[string]User
	}
)

// size:4801228
func (u *UserProvider) GetBigPkg(ctx context.Context, req []any, rsp *User) error {
	argBuf := new(bytes.Buffer)
	for range 400 {
		argBuf.WriteString("击鼓其镗，踊跃用兵。土国城漕，我独南行。从孙子仲，平陈与宋。不我以归，忧心有忡。爰居爰处？爰丧其马？于以求之？于林之下。死生契阔，与子成说。执子之手，与子偕老。于嗟阔兮，不我活兮。于嗟洵兮，不我信兮。")
		argBuf.WriteString("击鼓其镗，踊跃用兵。土国城漕，我独南行。从孙子仲，平陈与宋。不我以归，忧心有忡。爰居爰处？爰丧其马？于以求之？于林之下。死生契阔，与子成说。执子之手，与子偕老。于嗟阔兮，不我活兮。于嗟洵兮，不我信兮。")
	}
	rsp.ID = argBuf.String()
	rsp.Name = argBuf.String()
	return nil
}

func (u *UserProvider) GetUser(ctx context.Context, req []any, rsp *User) error {
	rsp.ID = req[0].(string)
	rsp.Name = req[1].(string)
	return nil
}

func (u *UserProvider) GetUser0(id string, k *User, name string) (User, error) {
	// fix testClient_AsyncCall assertion bug(#1233)
	time.Sleep(1 * time.Second)
	return User{ID: id, Name: name}, nil
}

func (u *UserProvider) GetUser1() error {
	return nil
}

func (u *UserProvider) GetUser2() error {
	return errors.New("error")
}

func (u *UserProvider) GetUser3(rsp *[]any) error {
	*rsp = append(*rsp, User{ID: "1", Name: "username"})
	return nil
}

func (u *UserProvider) GetUser4(ctx context.Context, req []any) ([]any, error) {
	return []any{User{ID: req[0].([]any)[0].(string), Name: req[0].([]any)[1].(string)}}, nil
}

func (u *UserProvider) GetUser5(ctx context.Context, req []any) (map[any]any, error) {
	return map[any]any{"key": User{ID: req[0].(map[any]any)["id"].(string), Name: req[0].(map[any]any)["name"].(string)}}, nil
}

func (u *UserProvider) GetUser6(id int64) (*User, error) {
	if id == 0 {
		return nil, nil
	}
	return &User{ID: "1"}, nil
}

func (u *UserProvider) Reference() string {
	return "UserProvider"
}

func (u User) JavaClassName() string {
	return "com.ikurento.user.User"
}

func TestInitClient(t *testing.T) {
	url, err := common.NewURL("dubbo://127.0.0.1:20003/test")
	require.NoError(t, err)
	url.SetAttribute(constant.ProtocolConfigKey, map[string]*global.ProtocolConfig{
		"dubbo": {
			Name: "dubbo",
			Ip:   "127.0.0.1",
			Port: "20003",
		},
	})
	url.SetAttribute(constant.ApplicationKey, global.ApplicationConfig{})
	initClient(url)
}

func TestInitClientTLS(t *testing.T) {
	newURL := func() *common.URL {
		url, err := common.NewURL("dubbo://127.0.0.1:20003/test")
		require.NoError(t, err)
		url.SetAttribute(constant.ProtocolConfigKey, map[string]*global.ProtocolConfig{
			"dubbo": {
				Name:   "dubbo",
				Ip:     "127.0.0.1",
				Port:   "20003",
				Params: map[string]any{},
			},
		})
		url.SetAttribute(constant.ApplicationKey, global.ApplicationConfig{})
		return url
	}

	t.Run("valid TLS config enables SSLEnabled and TLSBuilder", func(t *testing.T) {
		SetClientConf(*GetDefaultClientConfig())
		url := newURL()
		url.SetAttribute(constant.TLSConfigKey, &global.TLSConfig{
			CACertFile: "/path/to/ca.crt",
		})
		initClient(url)
		cfg := getClientConf()
		assert.True(t, cfg.SSLEnabled)
		assert.NotNil(t, cfg.TLSBuilder)
	})

	t.Run("invalid TLS config keeps TLS disabled", func(t *testing.T) {
		SetClientConf(*GetDefaultClientConfig())
		url := newURL()
		url.SetAttribute(constant.TLSConfigKey, &global.TLSConfig{
			CACertFile: "",
		})
		initClient(url)
		assert.False(t, getClientConf().SSLEnabled)
	})

	t.Run("wrong TLSConfigKey type returns early without panic", func(t *testing.T) {
		SetClientConf(*GetDefaultClientConfig())
		url := newURL()
		url.SetAttribute(constant.TLSConfigKey, "not a *global.TLSConfig")
		initClient(url)
		assert.False(t, getClientConf().SSLEnabled)
	})
}

func TestGettyConnectWaitStopsWhenClosed(t *testing.T) {
	client := NewClient(Options{ConnectTimeout: 5 * time.Second})
	started := make(chan struct{})
	var startOnce sync.Once
	available := func() bool {
		startOnce.Do(func() { close(started) })
		return false
	}
	waitDone := make(chan error, 1)
	go func() {
		waitDone <- waitForGettyClient("127.0.0.1:1", client.opts.ConnectTimeout, available, client.done)
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("connection wait did not start")
	}

	start := time.Now()
	client.Close()
	err := <-waitDone

	require.Error(t, err)
	require.ErrorIs(t, err, errClientClosed)
	require.Less(t, time.Since(start), time.Second)
}

func TestGettyCloseAfterConnectionReadyBeforePublish(t *testing.T) {
	client := NewClient(Options{ConnectTimeout: time.Second})
	fakeGettyClient := &closeTrackingGettyClient{closed: make(chan struct{})}
	fakeRPCClient := &gettyRPCClient{gettyClient: fakeGettyClient}
	factoryReady := make(chan struct{})
	releaseFactory := make(chan struct{})
	connectDone := make(chan error, 1)

	go func() {
		_, err := client.getOrCreateGettyClient("", func(_ *Client, _ string) (*gettyRPCClient, error) {
			close(factoryReady)
			<-releaseFactory
			return fakeRPCClient, nil
		})
		connectDone <- err
	}()

	select {
	case <-factoryReady:
	case <-time.After(time.Second):
		t.Fatal("connection factory did not become ready")
	}

	client.Close()
	close(releaseFactory)

	select {
	case err := <-connectDone:
		require.ErrorIs(t, err, errClientClosed)
	case <-time.After(time.Second):
		t.Fatal("connection creation did not finish after release")
	}

	select {
	case <-fakeGettyClient.closed:
	case <-time.After(time.Second):
		t.Fatal("unpublished connection was not closed")
	}

	client.gettyClientMux.RLock()
	require.Nil(t, client.gettyClient)
	client.gettyClientMux.RUnlock()
}

func TestGettyConnectWaitHonorsTimeout(t *testing.T) {
	start := time.Now()
	err := waitForGettyClient("127.0.0.1:1", 30*time.Millisecond,
		func() bool { return false },
		nil,
	)

	require.Error(t, err)
	require.NotErrorIs(t, err, errClientClosed)
	require.Less(t, time.Since(start), time.Second)
}

func TestGettyNewConnectionStopsWhenClientCloses(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := listener.Addr().String()
	require.NoError(t, listener.Close())

	client := NewClient(Options{ConnectTimeout: 5 * time.Second})
	client.conf = *GetDefaultClientConfig()
	connectDone := make(chan error, 1)
	go func() {
		_, connectErr := newGettyRPCClientConn(client, addr)
		connectDone <- connectErr
	}()
	time.AfterFunc(20*time.Millisecond, client.Close)

	start := time.Now()
	select {
	case err := <-connectDone:
		require.Error(t, err)
		require.ErrorIs(t, err, errClientClosed)
	case <-time.After(time.Second):
		t.Fatal("newGettyRPCClientConn remained blocked after Close")
	}
	require.Less(t, time.Since(start), time.Second)
}

func TestClientCloseDoesNotWaitForConnectLock(t *testing.T) {
	client := NewClient(Options{ConnectTimeout: time.Second, RequestTimeout: time.Second})
	client.connectMu.Lock()
	closeDone := make(chan struct{})
	go func() {
		client.Close()
		close(closeDone)
	}()

	select {
	case <-closeDone:
	case <-time.After(time.Second):
		t.Fatal("Client.Close waited for the connection lock")
	}
	client.connectMu.Unlock()

	require.True(t, client.closed.Load())
	_, _, err := client.selectSession("")
	require.Error(t, err)
	require.ErrorIs(t, err, errClientClosed)
}

// mockWriteOnlySession embeds the getty.Session interface and overrides only
// WritePkg. It never delivers a response, so a two-way request must eventually
// hit the read-timeout branch.
type mockWriteOnlySession struct {
	dubboGetty.Session
}

func (m *mockWriteOnlySession) WritePkg(pkg any, _ time.Duration) (int, int, error) {
	return 0, 0, nil
}

func (m *mockWriteOnlySession) IsClosed() bool { return false }

func (m *mockWriteOnlySession) Stat() string { return "mock-session" }

func (m *mockWriteOnlySession) Close() {}

// TestRequestContextReadTimeout is a regression test for the request timeout
// wait: when no response arrives within the timeout, RequestContext must return
// errClientReadTimeout.
func TestRequestContextReadTimeout(t *testing.T) {
	client := NewClient(Options{RequestTimeout: 30 * time.Millisecond})
	client.gettyClient = &gettyRPCClient{
		rpcClient: client,
		sessions:  []*rpcSession{{session: &mockWriteOnlySession{}}},
	}

	request := remoting.NewRequest("2.0.2")
	request.TwoWay = true
	rsp := remoting.NewPendingResponse(request.ID)

	start := time.Now()
	err := client.RequestContext(context.Background(), request, 30*time.Millisecond, rsp)
	require.Error(t, err)
	require.ErrorIs(t, err, errClientReadTimeout)
	require.Less(t, time.Since(start), time.Second)
}

type leaseCloseCodec struct {
	DubboTestCodec
	closes atomic.Int64
}

func (c *leaseCloseCodec) Close() error { c.closes.Add(1); return nil }

func TestClientCloseReleasesOnlyItsCodecLease(t *testing.T) {
	const name = "getty-client-lease"
	codec := &leaseCloseCodec{}
	require.NoError(t, remoting.RegisterCodec(remoting.CodecRegistration{Protocol: name, Name: name, New: func(*common.URL) (remoting.Codec, error) { return codec, nil }}))
	ref := common.NewURLWithOptions(common.WithProtocol(name))
	require.NoError(t, remoting.PrepareCodec(ref))
	a, b := NewClient(Options{}), NewClient(Options{})
	var err error
	a.codec, a.releaseCodec, err = remoting.AcquireCodec(ref.Clone())
	require.NoError(t, err)
	b.codec, b.releaseCodec, err = remoting.AcquireCodec(ref.Clone())
	require.NoError(t, err)
	a.Close()
	a.Close()
	require.Zero(t, codec.closes.Load())
	b.Close()
	b.Close()
	require.EqualValues(t, 1, codec.closes.Load())
}

func TestCodecGettyRetryAndPublicationLeases(t *testing.T) {
	const name = "codec-getty-retry"
	var made, closed atomic.Int64
	require.NoError(t, remoting.RegisterCodec(remoting.CodecRegistration{Protocol: name, Name: name, New: func(*common.URL) (remoting.Codec, error) {
		made.Add(1)
		return &leaseCounterCodec{closed: &closed}, nil
	}}))
	ref := common.NewURLWithOptions(common.WithProtocol(name))
	require.NoError(t, remoting.PrepareCodec(ref))
	client := NewClient(Options{ConnectTimeout: 30 * time.Millisecond})
	defer client.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	url, err := common.NewURL(name + "://" + listener.Addr().String())
	require.NoError(t, err)
	url = url.MergeURL(ref)
	require.NoError(t, listener.Close())
	require.Error(t, client.Connect(url))
	require.EqualValues(t, 1, closed.Load())
	established := &gettyRPCClient{gettyClient: &closeTrackingGettyClient{closed: make(chan struct{})}, sessions: []*rpcSession{{session: &mockWriteOnlySession{}}}}
	client.gettyClient = established
	require.NoError(t, client.Connect(url))
	require.EqualValues(t, 2, made.Load())
	require.EqualValues(t, 1, closed.Load())
	// Detach the fake pool before exercising the connection publication barrier.
	client.gettyClient = nil
	established.sessions = nil
	_ = established.close()
	// A ready-but-unpublished connection is discarded after Close; its lease
	// is released once even if connection completion runs later.
	require.NotNil(t, client.releaseCodec)
	raw := &closeTrackingGettyClient{closed: make(chan struct{})}
	ready, gate, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	var once sync.Once
	defer once.Do(func() { close(gate) })
	go func() {
		_, err := client.getOrCreateGettyClient("", func(*Client, string) (*gettyRPCClient, error) {
			close(ready)
			<-gate
			return &gettyRPCClient{gettyClient: raw}, nil
		})
		done <- err
	}()
	select {
	case <-ready:
	case <-time.After(3 * time.Second):
		t.Fatal("connection barrier")
	}
	client.Close()
	once.Do(func() { close(gate) })
	select {
	case err := <-done:
		require.ErrorIs(t, err, errClientClosed)
	case <-time.After(3 * time.Second):
		t.Fatal("connection completion")
	}
	require.EqualValues(t, 2, closed.Load())
	require.Nil(t, client.gettyClient)
	select {
	case <-raw.closed:
	case <-time.After(3 * time.Second):
		t.Fatal("unpublished transport leaked")
	}
}

type leaseCounterCodec struct {
	DubboTestCodec
	closed *atomic.Int64
}

func (c *leaseCounterCodec) Close() error { c.closed.Add(1); return nil }

// cancelAfterWriteSession writes successfully, then cancels the request
// context so RequestContext hits the ctx.Done wait branch without sleeping.
type cancelAfterWriteSession struct {
	dubboGetty.Session
	mu         sync.Mutex
	closeCount int
	afterWrite func()
}

func (s *cancelAfterWriteSession) WritePkg(pkg any, _ time.Duration) (int, int, error) {
	s.mu.Lock()
	cb := s.afterWrite
	s.mu.Unlock()
	if cb != nil {
		cb()
	}
	return 0, 0, nil
}

func (s *cancelAfterWriteSession) IsClosed() bool { return false }

func (s *cancelAfterWriteSession) Stat() string { return "mock-session" }

func (s *cancelAfterWriteSession) Close() {
	s.mu.Lock()
	s.closeCount++
	s.mu.Unlock()
}

func (s *cancelAfterWriteSession) closes() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closeCount
}

func (s *cancelAfterWriteSession) setAfterWrite(cb func()) {
	s.mu.Lock()
	s.afterWrite = cb
	s.mu.Unlock()
}

// levelRecorder captures Errorf and Debugf calls and delegates the rest to
// the logger it replaces.
type levelRecorder struct {
	logger.Logger
	mu     sync.Mutex
	debugs []string
	errors []string
}

func (l *levelRecorder) Errorf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.errors = append(l.errors, fmt.Sprintf(format, args...))
}

func (l *levelRecorder) Debugf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.debugs = append(l.debugs, fmt.Sprintf(format, args...))
}

func (l *levelRecorder) snapshot() (debugs, errs []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string{}, l.debugs...), append([]string{}, l.errors...)
}

func installLevelRecorder(t *testing.T) *levelRecorder {
	t.Helper()
	prev := logger.GetLogger()
	rec := &levelRecorder{Logger: prev}
	logger.SetLogger(rec)
	t.Cleanup(func() { logger.SetLogger(prev) })
	return rec
}

// TestRequestContextCancelRemovesPending is a regression test for the
// ctx.Done() wait branch. Cancellation must return ctx.Err(), drop the
// pending response, leave the shared session open for reuse, and log a
// late Handle at debug instead of error. Unlike the read-timeout path,
// cancellation must not close the session.
func TestRequestContextCancelRemovesPending(t *testing.T) {
	session := &cancelAfterWriteSession{}
	client := NewClient(Options{RequestTimeout: 2 * time.Second})
	client.gettyClient = &gettyRPCClient{
		rpcClient: client,
		sessions:  []*rpcSession{{session: session}},
	}

	runCanceled := func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		session.setAfterWrite(cancel)

		request := remoting.NewRequest("2.0.2")
		request.TwoWay = true
		rsp := remoting.NewPendingResponse(request.ID)
		remoting.AddPendingResponse(rsp)
		t.Cleanup(func() {
			remoting.RemovePendingResponse(remoting.SequenceType(request.ID))
		})

		err := client.RequestContext(ctx, request, 2*time.Second, rsp)
		require.ErrorIs(t, err, context.Canceled)
		require.Nil(t, remoting.GetPendingResponse(remoting.SequenceType(request.ID)),
			"pending response must be removed after cancellation")
		require.Equal(t, 0, session.closes(), "cancellation must not close the shared session")

		rec := installLevelRecorder(t)
		require.NotPanics(t, func() {
			remoting.NewResponse(request.ID, "2.0.2").Handle()
		})
		debugs, errs := rec.snapshot()
		require.Empty(t, errs, "late response after cancellation must not log at error: %v", errs)
		require.NotEmpty(t, debugs, "late response after cancellation must log at debug")
	}

	t.Run("first request", runCanceled)
	t.Run("reused session", runCanceled)
}

func TestRequestContextCancelAndLateHandleRace(t *testing.T) {
	session := &cancelAfterWriteSession{}
	client := NewClient(Options{RequestTimeout: 2 * time.Second})
	client.gettyClient = &gettyRPCClient{
		rpcClient: client,
		sessions:  []*rpcSession{{session: session}},
	}

	for range 8 {
		ctx, cancel := context.WithCancel(context.Background())
		session.setAfterWrite(cancel)

		request := remoting.NewRequest("2.0.2")
		request.TwoWay = true
		rsp := remoting.NewPendingResponse(request.ID)
		remoting.AddPendingResponse(rsp)
		t.Cleanup(func() {
			remoting.RemovePendingResponse(remoting.SequenceType(request.ID))
		})

		var wg sync.WaitGroup
		wg.Add(2)
		errCh := make(chan error, 1)
		go func() {
			defer wg.Done()
			errCh <- client.RequestContext(ctx, request, 2*time.Second, rsp)
		}()
		go func() {
			defer wg.Done()
			remoting.NewResponse(request.ID, "2.0.2").Handle()
		}()

		waitDone := make(chan struct{})
		go func() {
			wg.Wait()
			close(waitDone)
		}()
		select {
		case <-waitDone:
		case <-time.After(2 * time.Second):
			cancel()
			t.Fatal("cancel and late Handle did not finish")
		}
		cancel()

		select {
		case err := <-errCh:
			if err != nil {
				require.ErrorIs(t, err, context.Canceled)
			}
		default:
			t.Fatal("RequestContext returned no error value")
		}
		require.Nil(t, remoting.GetPendingResponse(remoting.SequenceType(request.ID)))
		require.Equal(t, 0, session.closes())
	}
}

func TestClientGrPoolOwnership(t *testing.T) {
	remoting.RegistryCodec("test-grpool", &DubboTestCodec{})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	var (
		connsMu sync.Mutex
		conns   []net.Conn
	)
	go func() {
		for {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			connsMu.Lock()
			conns = append(conns, conn)
			connsMu.Unlock()
		}
	}()

	newClientURL := func(poolSize int) *common.URL {
		u, urlErr := common.NewURL("test-grpool://" + ln.Addr().String() + "/test")
		require.NoError(t, urlErr)
		u.SetAttribute(constant.ApplicationKey, global.ApplicationConfig{})
		u.SetAttribute(constant.ProtocolConfigKey, map[string]*global.ProtocolConfig{
			"test-grpool": {
				Name: "test-grpool",
				Ip:   "127.0.0.1",
				Params: map[string]any{
					"connection-number": 1,
					"gr-pool-size":      poolSize,
				},
			},
		})
		return u
	}

	c1 := NewClient(Options{ConnectTimeout: 3 * time.Second})
	c2 := NewClient(Options{ConnectTimeout: 3 * time.Second})
	t.Cleanup(func() {
		_ = ln.Close()
		connsMu.Lock()
		for _, conn := range conns {
			_ = conn.Close()
		}
		connsMu.Unlock()
	})

	u1 := newClientURL(4)
	u2 := newClientURL(16)

	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		errs[0] = c1.Connect(u1)
	}()
	go func() {
		defer wg.Done()
		errs[1] = c2.Connect(u2)
	}()
	wg.Wait()

	require.NoError(t, errs[0])
	require.NoError(t, errs[1])
	require.NotNil(t, c1.grPool)
	require.NotNil(t, c2.grPool)
	assert.NotSame(t, c1.grPool, c2.grPool)
	assert.Equal(t, 4, c1.conf.GrPoolSize)
	assert.Equal(t, 16, c2.conf.GrPoolSize)
	assert.Equal(t, 4, reflect.ValueOf(c1.grPool).Elem().FieldByName("sem").Cap())
	assert.Equal(t, 16, reflect.ValueOf(c2.grPool).Elem().FieldByName("sem").Cap())

	c1.gettyClientMux.RLock()
	gc1 := c1.gettyClient.gettyClient
	c1.gettyClientMux.RUnlock()
	c2.gettyClientMux.RLock()
	gc2 := c2.gettyClient.gettyClient
	c2.gettyClientMux.RUnlock()
	assert.Same(t, c1.grPool, gc1.GetTaskPool())
	assert.Same(t, c2.grPool, gc2.GetTaskPool())

	firstPool := c1.grPool
	require.NoError(t, c1.Connect(newClientURL(32)))
	assert.Same(t, firstPool, c1.grPool)

	// Start a real worker on c1.grPool and wait for the task to complete before closing.
	addTask := reflect.ValueOf(c1.grPool).MethodByName("AddTaskAlways")
	taskDone := make(chan struct{})
	taskFn := reflect.MakeFunc(addTask.Type().In(0), func(_ []reflect.Value) []reflect.Value {
		close(taskDone)
		return nil
	})
	addTask.Call([]reflect.Value{taskFn})
	select {
	case <-taskDone:
	case <-time.After(time.Second):
		t.Fatal("c1.grPool task did not complete")
	}

	_ = ln.Close()
	connsMu.Lock()
	for _, conn := range conns {
		_ = conn.Close()
	}
	connsMu.Unlock()
	require.Eventually(t, func() bool {
		c1.gettyClientMux.RLock()
		gc1 := c1.gettyClient
		c1.gettyClientMux.RUnlock()
		c2.gettyClientMux.RLock()
		gc2 := c2.gettyClient
		c2.gettyClientMux.RUnlock()
		return (gc1 == nil || !gc1.isAvailable()) && (gc2 == nil || !gc2.isAvailable())
	}, time.Second, 5*time.Millisecond)

	c1.Close()
	c2.Close()
	c1.Close()
	assert.True(t, c1.grPool.IsClosed())
	assert.True(t, c2.grPool.IsClosed())
}
