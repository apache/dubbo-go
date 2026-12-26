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
	"errors"
	"math/rand"
	"sync"
	"sync/atomic"
	"time"
)

import (
	getty "github.com/apache/dubbo-getty"

	"github.com/dubbogo/gost/log/logger"
	gxsync "github.com/dubbogo/gost/sync"

	perrors "github.com/pkg/errors"

	"go.yaml.in/yaml/v4"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	commonCfg "dubbo.apache.org/dubbo-go/v3/common/config"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/rpcerror"
	"dubbo.apache.org/dubbo-go/v3/global"
	"dubbo.apache.org/dubbo-go/v3/remoting"
	dubbotls "dubbo.apache.org/dubbo-go/v3/tls"
)

var (
	// Transport-level failures: no usable session, or the getty client is closed.
	errSessionNotExist = rpcerror.Mark(errors.New("session not exist"), rpcerror.Network)
	errClientClosed    = rpcerror.Mark(errors.New("client closed"), rpcerror.Network)
	// No response arrived within the request timeout.
	errClientReadTimeout = rpcerror.NewKindError(rpcerror.KindTimeout, "maybe the client read timeout or fail to decode tcp stream in Writer.Write")

	clientConf atomic.Pointer[ClientConfig]
)

func init() {
	clientConf.Store(GetDefaultClientConfig())
}

// it is init client for single protocol.
func initClient(url *common.URL) {
	cfg, ok := resolveClientConfig(getClientConf(), url)
	clientConf.Store(&cfg)
	if ok {
		rand.Seed(time.Now().UnixNano())
	}
}

func resolveClientConfig(cfg ClientConfig, url *common.URL) (ClientConfig, bool) {
	if url.Protocol == "" {
		return cfg, false
	}

	// Ensure application config is available via URL attribute
	commonCfg.EnsureApplicationAttribute(url)

	protocolConfRaw, ok := url.GetAttribute(constant.ProtocolConfigKey)
	if !ok || protocolConfRaw == nil {
		logger.Warn("[Remoting][Getty] protocolConfig not found in URL attributes")
		return cfg, false
	}
	protocolConfMap, ok := protocolConfRaw.(map[string]*global.ProtocolConfig)
	if !ok || protocolConfMap == nil {
		logger.Warn("[Remoting][Getty] protocolConfig assert failed or is nil")
		return cfg, false
	}

	protocolConf := protocolConfMap[url.Protocol]
	if protocolConf == nil {
		logger.Info("[Remoting][Getty] use default getty client config")
		return cfg, false
	}

	// client tls config
	if tlsConfRaw, ok := url.GetAttribute(constant.TLSConfigKey); ok {
		tlsConf, ok := tlsConfRaw.(*global.TLSConfig)
		if !ok {
			logger.Error("[Remoting][Getty] getty client initialized the TLSConfig configuration failed")
			return cfg, false
		}
		if dubbotls.IsClientTLSValid(tlsConf) {
			cfg.SSLEnabled = true
			cfg.TLSBuilder = &getty.ClientTlsConfigBuilder{
				ClientKeyCertChainPath:        tlsConf.TLSCertFile,
				ClientPrivateKeyPath:          tlsConf.TLSKeyFile,
				ClientTrustCertCollectionPath: tlsConf.CACertFile,
			}
			logger.Info("[Remoting][Getty] getty client initialized the TLSConfig configuration")
		}
	}
	//getty params
	gettyClientConfig := protocolConf.Params
	if gettyClientConfig == nil {
		logger.Debug("[Remoting][Getty] gettyClientConfig is nil")
		return cfg, false
	}
	gettyClientConfigBytes, err := yaml.Marshal(gettyClientConfig)
	if err != nil {
		panic(err)
	}
	if err = yaml.Unmarshal(gettyClientConfigBytes, &cfg); err != nil {
		panic(err)
	}
	if err := cfg.CheckValidity(); err != nil {
		logger.Warnf("[Remoting][Getty] checkValidity error, err=%v", err)
		return cfg, false
	}
	return cfg, true
}

// SetClientConf ClientConf
func SetClientConf(c ClientConfig) {
	cfg := c
	err := cfg.CheckValidity()
	clientConf.Store(&cfg)
	if err != nil {
		logger.Warnf("[Remoting][Getty] clientConfig checkValidity error, err=%v", err)
	}
}

func getClientConf() ClientConfig {
	return *clientConf.Load()
}

// Options : param config
type Options struct {
	ConnectTimeout time.Duration
	RequestTimeout time.Duration
}

// Client : some configuration for network communication.
type Client struct {
	addr           string
	opts           Options
	conf           ClientConfig
	grPool         gxsync.GenericTaskPool
	connectMu      sync.Mutex
	closeOnce      sync.Once
	done           chan struct{}
	sslEnabled     bool
	closed         atomic.Bool
	sessionMu      sync.Mutex
	sessionWG      sync.WaitGroup
	gettyClient    *gettyRPCClient
	gettyClientMux sync.RWMutex
	codec          remoting.Codec
	codecMu        sync.Mutex
	releaseCodec   func() error
}

// NewClient create client
func NewClient(opt Options) *Client {
	switch {
	case opt.ConnectTimeout == 0:
		opt.ConnectTimeout = 3 * time.Second
		fallthrough
	case opt.RequestTimeout == 0:
		opt.RequestTimeout = 3 * time.Second
	}

	c := &Client{
		opts: opt,
		done: make(chan struct{}),
	}
	return c
}

func (c *Client) SetExchangeClient(client *remoting.ExchangeClient) {
}

// Connect init client and try to connection.
func (c *Client) Connect(url *common.URL) error {
	c.codecMu.Lock()
	defer c.codecMu.Unlock()
	if c.closed.Load() {
		return errClientClosed
	}
	cfg, _ := resolveClientConfig(getClientConf(), url)
	c.conf = cfg
	c.sslEnabled = c.conf.SSLEnabled
	if c.grPool == nil {
		c.grPool = gxsync.NewTaskPoolSimple(cfg.GrPoolSize)
	}
	// codec
	if c.releaseCodec == nil {
		selectedCodec, release, codecErr := remoting.AcquireCodec(url)
		if codecErr != nil {
			return codecErr
		}
		c.codec, c.releaseCodec = selectedCodec, release
	}
	c.addr = url.Location
	_, _, err := c.selectSession(c.addr)
	if err != nil {
		logger.Errorf("[Remoting][Getty] try to connect server %v failed, err=%v", url.Location, err)
		_ = c.releaseCodec()
		c.releaseCodec = nil
	}
	return err
}

func (c *Client) acquireSession() bool {
	c.sessionMu.Lock()
	defer c.sessionMu.Unlock()
	if c.closed.Load() {
		return false
	}
	c.sessionWG.Add(1)
	return true
}

func (c *Client) releaseSession() {
	c.sessionWG.Done()
}

// Close close network connection
func (c *Client) Close() {
	c.closeOnce.Do(func() {
		c.sessionMu.Lock()
		c.closed.Store(true)
		c.sessionMu.Unlock()
		if c.done != nil {
			close(c.done)
		}
		c.gettyClientMux.Lock()
		client := c.gettyClient
		c.gettyClient = nil
		c.gettyClientMux.Unlock()
		if client != nil {
			client.close()
		}
		c.codecMu.Lock()
		if c.releaseCodec != nil {
			_ = c.releaseCodec()
			c.releaseCodec = nil
		}
		grPool := c.grPool
		c.codecMu.Unlock()
		if client != nil {
			client.waitClosed()
		}
		c.sessionWG.Wait()
		if grPool != nil {
			grPool.Close()
		}
	})
}

// Request send request
func (c *Client) Request(request *remoting.Request, timeout time.Duration, response *remoting.PendingResponse) error {
	return c.RequestContext(context.Background(), request, timeout, response)
}

// RequestContext sends a request and stops waiting when ctx is canceled.
//
// If ctx is already canceled on entry, this function returns immediately
// without removing a pending response the caller may already have
// registered. Callers that register first must check ctx themselves or
// clean up that entry. ExchangeClient does the check before
// AddPendingResponse, so a canceled ctx on the production path does not
// leak. Mid-flight cancellation after a successful send is cleaned up
// here: the pending waiter is marked canceled and removed so a late
// response is logged at Debug rather than Error, and the shared session
// is left open for reuse.
func (c *Client) RequestContext(ctx context.Context, request *remoting.Request, timeout time.Duration, response *remoting.PendingResponse) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if timeout <= 0 {
		timeout = c.opts.RequestTimeout
	}
	rpcClient, session, err := c.selectSession(c.addr)
	if err != nil {
		return perrors.WithStack(err)
	}
	if session == nil {
		return errSessionNotExist
	}
	if response != nil {
		response.Observation.BindSession(session)
	}
	var (
		totalLen int
		sendLen  int
	)
	if totalLen, sendLen, err = c.transfer(session, request, timeout); err != nil {
		if sendLen != 0 && totalLen != sendLen {
			logger.Warnf("[Remoting][Getty] start to close the session at request because %d of %d bytes data is sent success. err=%+v", sendLen, totalLen, err)
			go c.Close()
		}
		return perrors.WithStack(err)
	}

	if !request.TwoWay || response.Callback != nil {
		return nil
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-timer.C:
		remoting.RemovePendingResponse(remoting.SequenceType(request.ID))
		rpcClient.removeSession(session)
		go session.Close()
		return perrors.WithStack(errClientReadTimeout)
	case <-response.Done:
		err = response.Err
		response.Observation.RecordKind(response.Kind)
	case <-ctx.Done():
		// Drop the pending waiter, but keep the shared session. Caller
		// cancellation is not a transport failure; a later request may
		// reuse this connection. The read-timeout branch still closes
		// the session because that path can no longer trust it.
		remoting.RemoveCancelledPendingResponse(remoting.SequenceType(request.ID))
		return perrors.WithStack(ctx.Err())
	}

	return perrors.WithStack(err)
}

// IsAvailable returns true if the connection is available, or it can be re-established.
func (c *Client) IsAvailable() bool {
	client, _, err := c.selectSession(c.addr)
	return err == nil &&
		// defensive check
		client != nil
}

func (c *Client) selectSession(addr string) (*gettyRPCClient, getty.Session, error) {
	if c.closed.Load() {
		return nil, nil, errClientClosed
	}

	c.gettyClientMux.RLock()
	client := c.gettyClient
	c.gettyClientMux.RUnlock()
	if client == nil {
		var err error
		client, err = c.getOrCreateGettyClient(addr, newGettyRPCClientConn)
		if err != nil {
			return nil, nil, perrors.WithStack(err)
		}
	}

	if c.closed.Load() {
		return nil, nil, errClientClosed
	}
	return client, client.selectSession(), nil
}

func (c *Client) getOrCreateGettyClient(addr string, newClientConn func(*Client, string) (*gettyRPCClient, error)) (*gettyRPCClient, error) {
	c.connectMu.Lock()
	defer c.connectMu.Unlock()

	if c.closed.Load() {
		return nil, errClientClosed
	}
	c.gettyClientMux.RLock()
	client := c.gettyClient
	c.gettyClientMux.RUnlock()
	if client != nil {
		return client, nil
	}

	client, err := newClientConn(c, addr)
	if err != nil {
		return nil, err
	}

	c.gettyClientMux.Lock()
	if c.closed.Load() {
		c.gettyClientMux.Unlock()
		_ = client.close()
		return nil, errClientClosed
	}
	c.gettyClient = client
	c.gettyClientMux.Unlock()
	return client, nil
}

func (c *Client) transfer(session getty.Session, request *remoting.Request, timeout time.Duration) (int, int, error) {
	totalLen, sendLen, err := session.WritePkg(request, timeout)
	return totalLen, sendLen, perrors.WithStack(rpcerror.FromNetworkOperation(err))
}

func (c *Client) resetRpcConn(expected *gettyRPCClient) {
	c.connectMu.Lock()
	defer c.connectMu.Unlock()

	c.gettyClientMux.Lock()
	defer c.gettyClientMux.Unlock()
	if c.gettyClient != expected {
		return
	}
	c.gettyClient = nil
}
