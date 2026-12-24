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
	"crypto/tls"
	"fmt"
	"net"
	"sync"
)

import (
	getty "github.com/apache/dubbo-getty"

	"github.com/dubbogo/gost/log/logger"
	gxsync "github.com/dubbogo/gost/sync"

	"go.yaml.in/yaml/v4"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	commonCfg "dubbo.apache.org/dubbo-go/v3/common/config"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/global"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
	"dubbo.apache.org/dubbo-go/v3/remoting"
	dubbotls "dubbo.apache.org/dubbo-go/v3/tls"
)

var (
	srvConfMu sync.RWMutex
	srvConf   = GetDefaultServerConfig()
)

func initServer(url *common.URL) {
	srvConfMu.Lock()
	defer srvConfMu.Unlock()
	initServerLocked(url)
}

func initServerLocked(url *common.URL) {
	if url.Protocol == "" {
		return
	}

	// Ensure application config is available via URL attribute
	commonCfg.EnsureApplicationAttribute(url)

	protocolConfRaw, ok := url.GetAttribute(constant.ProtocolConfigKey)
	if !ok || protocolConfRaw == nil {
		logger.Warn("[Remoting][Getty] protocolConfig not found in URL attributes")
		return
	}
	protocolConfMap, ok := protocolConfRaw.(map[string]*global.ProtocolConfig)
	if !ok || protocolConfMap == nil {
		logger.Warn("[Remoting][Getty] protocolConfig assert failed or is nil")
		return
	}

	protocolConf := protocolConfMap[url.Protocol]
	if protocolConf == nil {
		logger.Debug("[Remoting][Getty] use default getty server config")
		return
	} else {
		// server tls config
		if tlsConfRaw, ok := url.GetAttribute(constant.TLSConfigKey); ok {
			tlsConf, ok := tlsConfRaw.(*global.TLSConfig)
			if !ok {
				logger.Error("[Remoting][Getty] getty server initialized the TLSConfig configuration failed")
				return
			}
			if dubbotls.IsServerTLSValid(tlsConf) {
				srvConf.SSLEnabled = true
				srvConf.TLSBuilder = &getty.ServerTlsConfigBuilder{
					ServerKeyCertChainPath:        tlsConf.TLSCertFile,
					ServerPrivateKeyPath:          tlsConf.TLSKeyFile,
					ServerTrustCertCollectionPath: tlsConf.CACertFile,
				}
				logger.Info("[Remoting][Getty] getty server initialized the TLSConfig configuration")
			}
		}
		//getty params
		gettyServerConfig := protocolConf.Params
		if gettyServerConfig == nil {
			logger.Debug("[Remoting][Getty] gettyServerConfig is nil")
			return
		}

		gettyServerConfigBytes, err := yaml.Marshal(gettyServerConfig)
		if err != nil {
			panic(err)
		}
		err = yaml.Unmarshal(gettyServerConfigBytes, srvConf)
		if err != nil {
			panic(err)
		}
	}

	if err := srvConf.CheckValidity(); err != nil {
		panic(err)
	}
}

// SetServerConfig set dubbo server config.
func SetServerConfig(s ServerConfig) {
	srvConfMu.Lock()
	defer srvConfMu.Unlock()
	srvConf = &s
	err := srvConf.CheckValidity()
	if err != nil {
		logger.Warnf("[Remoting][Getty] serverConfig checkValidity, err=%v", err)
		return
	}
}

// GetServerConfig get getty server config.
func GetServerConfig() ServerConfig {
	srvConfMu.RLock()
	defer srvConfMu.RUnlock()
	return *srvConf
}

// Server define getty server
type Server struct {
	codecURL       *common.URL
	conf           ServerConfig
	addr           string
	codec          remoting.Codec
	tcpServer      getty.Server
	rpcHandler     *RpcServerHandler
	requestHandler func(*invocation.RPCInvocation) result.RPCResult
}

// NewServer create a new Server
func NewServer(url *common.URL, handlers func(*invocation.RPCInvocation) result.RPCResult) *Server {
	server, err := NewServerWithError(url, handlers)
	if err != nil {
		panic(err)
	}
	return server
}

func NewServerWithError(url *common.URL, handlers func(*invocation.RPCInvocation) result.RPCResult) (*Server, error) {
	if err := remoting.PrepareCodec(url); err != nil {
		return nil, err
	}
	selectedCodec, err := remoting.NewCodec(url)
	if err != nil {
		return nil, err
	}

	srvConfMu.Lock()
	initServerLocked(url)
	conf := *srvConf
	srvConfMu.Unlock()

	s := &Server{
		codecURL:       url.Clone(),
		conf:           conf,
		addr:           url.Location,
		codec:          selectedCodec,
		requestHandler: handlers,
	}

	s.rpcHandler = NewRpcServerHandler(s.conf.SessionNumber, s.conf.sessionTimeout, s)

	return s, nil
}

func (s *Server) newSession(session getty.Session) error {
	var (
		ok      bool
		tcpConn *net.TCPConn
		err     error
	)
	conf := s.conf

	if conf.GettySessionParam.CompressEncoding {
		session.SetCompressType(getty.CompressZip)
	}
	if _, ok = session.Conn().(*tls.Conn); ok {
		session.SetName(conf.GettySessionParam.SessionName)
		session.SetMaxMsgLen(conf.GettySessionParam.MaxMsgLen)
		session.SetPkgHandler(NewRpcServerPackageHandler(s))
		session.SetEventListener(s.rpcHandler)
		session.SetReadTimeout(conf.GettySessionParam.tcpReadTimeout)
		session.SetWriteTimeout(conf.GettySessionParam.tcpWriteTimeout)
		session.SetCronPeriod((int)(conf.heartbeatPeriod.Nanoseconds() / 1e6))
		session.SetWaitTime(conf.GettySessionParam.waitTimeout)
		logger.Debugf("[Remoting][Getty] server accepts new session=%s", session.Stat())
		return nil
	}
	if _, ok = session.Conn().(*net.TCPConn); !ok {
		panic(fmt.Sprintf("%s, session.conn{%#v} is not tcp connection\n", session.Stat(), session.Conn()))
	}

	if _, ok = session.Conn().(*tls.Conn); !ok {
		if tcpConn, ok = session.Conn().(*net.TCPConn); !ok {
			return fmt.Errorf("%s, session.conn{%#v} is not tcp connection", session.Stat(), session.Conn())
		}

		if err = tcpConn.SetNoDelay(conf.GettySessionParam.TcpNoDelay); err != nil {
			return err
		}
		if err = tcpConn.SetKeepAlive(conf.GettySessionParam.TcpKeepAlive); err != nil {
			return err
		}
		if conf.GettySessionParam.TcpKeepAlive {
			if err = tcpConn.SetKeepAlivePeriod(conf.GettySessionParam.keepAlivePeriod); err != nil {
				return err
			}
		}
		if err = tcpConn.SetReadBuffer(conf.GettySessionParam.TcpRBufSize); err != nil {
			return err
		}
		if err = tcpConn.SetWriteBuffer(conf.GettySessionParam.TcpWBufSize); err != nil {
			return err
		}
	}

	session.SetName(conf.GettySessionParam.SessionName)
	session.SetMaxMsgLen(conf.GettySessionParam.MaxMsgLen)
	session.SetPkgHandler(NewRpcServerPackageHandler(s))
	session.SetEventListener(s.rpcHandler)
	session.SetReadTimeout(conf.GettySessionParam.tcpReadTimeout)
	session.SetWriteTimeout(conf.GettySessionParam.tcpWriteTimeout)
	session.SetCronPeriod((int)(conf.heartbeatPeriod.Nanoseconds() / 1e6))
	session.SetWaitTime(conf.GettySessionParam.waitTimeout)
	logger.Debugf("[Remoting][Getty] server accepts new session=%s", session.Stat())
	return nil
}

// Start dubbo server.
func (s *Server) Start() {
	var (
		addr      string
		tcpServer getty.Server
	)

	addr = s.addr
	serverOpts := []getty.ServerOption{getty.WithLocalAddress(addr)}
	if s.conf.SSLEnabled {
		serverOpts = append(serverOpts, getty.WithServerSslEnabled(s.conf.SSLEnabled),
			getty.WithServerTlsConfigBuilder(s.conf.TLSBuilder))
		logger.Info("[Remoting][Getty] getty server initialized the TLSConfig configuration")
	}

	serverOpts = append(serverOpts, getty.WithServerTaskPool(gxsync.NewTaskPoolSimple(s.conf.GrPoolSize)))

	tcpServer = getty.NewTCPServer(serverOpts...)
	tcpServer.RunEventLoop(s.newSession)
	logger.Debugf("[Remoting][Getty] s bind addr=%s ok", s.addr)
	s.tcpServer = tcpServer
}

// Stop dubbo server
func (s *Server) Stop() {
	if s.rpcHandler != nil {
		s.rpcHandler.cancelAll()
	}
	if s.tcpServer != nil {
		s.tcpServer.Close()
	}
	// A session may OnOpen after the first cancelAll and before Close
	// finishes; sweep again so it cannot outlive Stop.
	if s.rpcHandler != nil {
		s.rpcHandler.cancelAll()
	}
	_ = remoting.ReleaseCodec(s.codecURL)
}
