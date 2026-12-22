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

package triple_protocol

import (
	"context"
	"crypto/tls"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

import (
	"github.com/dubbogo/gost/log/logger"

	"github.com/dubbogo/grpc-go"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"

	"golang.org/x/sync/errgroup"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/global"
	"dubbo.apache.org/dubbo-go/v3/protocol/triple/internal/http3config"
	"dubbo.apache.org/dubbo-go/v3/protocol/triple/internal/transportstat"
	"dubbo.apache.org/dubbo-go/v3/protocol/triple/openapi"
	"dubbo.apache.org/dubbo-go/v3/serialization"
)

// netListen and netListenPacket create the pre-bound sockets in
// startHttp2AndHttp3. Tests override them to simulate Serve failures, and
// netListen to count the reads and writes on the sockets of startHttp2.
// wrapHandler wraps the handler of startHttp2; tests override it to observe
// the responses.
var (
	netListen       = net.Listen
	netListenPacket = net.ListenPacket
	wrapHandler     = func(h http.Handler) http.Handler { return h }
)

type Server struct {
	addr               string
	mux                *methodRouteMux
	handlers           map[string]*Handler
	handlersMu         sync.Mutex
	httpSrv            atomic.Pointer[http.Server]
	http3Srv           atomic.Pointer[http3.Server]
	stopCount          atomic.Uint32
	stopping           atomic.Pointer[stopSignal]
	tripleConfig       *global.TripleConfig // Configuration for the triple protocol
	openapiIntegration *openapi.OpenAPIIntegration
}

// stopSignal is closed when the run of the server it belongs to starts
// stopping.
type stopSignal struct {
	ch   chan struct{}
	once sync.Once
}

func (sig *stopSignal) close() {
	sig.once.Do(func() { close(sig.ch) })
}

type stoppingKey struct{}

// ServerStopping returns a channel that is closed when the Triple server
// serving the request starts to stop, and nil outside a Triple server request.
// Long-lived handlers, such as health watches, end on it so that a graceful
// stop can drain the server.
func ServerStopping(ctx context.Context) <-chan struct{} {
	ch, _ := ctx.Value(stoppingKey{}).(chan struct{})
	return ch
}

// PauseStream temporarily removes the current request from the Triple TCP
// active-stream gauge until the returned restore function is called.
// Long-lived handlers, such as health watches, defer the returned function so
// they do not appear as in-flight streams while keeping normal RPCs free of
// per-request overhead.
func PauseStream(ctx context.Context) func() {
	return transportstat.PauseRequest(ctx)
}

// newStopSignal starts a run: requests served from now on observe its stop.
func (s *Server) newStopSignal() *stopSignal {
	sig := &stopSignal{ch: make(chan struct{})}
	s.stopping.Store(sig)
	return sig
}

func (sig *stopSignal) baseContext(net.Listener) context.Context {
	ctx := context.WithValue(context.Background(), stoppingKey{}, sig.ch)
	return transportstat.WithGauge(ctx, &transportstat.ProviderStreams)
}

func (sig *stopSignal) connContext(ctx context.Context, _ *quic.Conn) context.Context {
	return context.WithValue(ctx, stoppingKey{}, sig.ch)
}

func (s *Server) signalStopping() {
	if sig := s.stopping.Load(); sig != nil {
		sig.close()
	}
}

// registerHandler keeps the per-procedure HTTP router stable while replacing
// each group/version's full immutable context. Registrations may race with RPCs.
func (s *Server) registerHandler(procedure string, next *Handler) error {
	s.handlersMu.Lock()
	defer s.handlersMu.Unlock()
	if current, ok := s.handlers[procedure]; ok {
		current.replaceVariants(next)
	} else {
		router := newHandlerRouter(next)
		s.handlers[procedure] = router
		s.mux.Handle(procedure, router)
	}
	return nil
}

func (s *Server) RegisterUnaryHandler(procedure string, reqInitFunc func() any, unary func(context.Context, *Request) (*Response, error), options ...HandlerOption) error {
	return s.registerHandler(procedure, NewUnaryHandler(procedure, reqInitFunc, unary, options...))
}
func (s *Server) RegisterClientStreamHandler(procedure string, stream func(context.Context, *ClientStream) (*Response, error), options ...HandlerOption) error {
	return s.registerHandler(procedure, NewClientStreamHandler(procedure, stream, options...))
}
func (s *Server) RegisterServerStreamHandler(procedure string, reqInitFunc func() any, stream func(context.Context, *Request, *ServerStream) error, options ...HandlerOption) error {
	return s.registerHandler(procedure, NewServerStreamHandler(procedure, reqInitFunc, stream, options...))
}
func (s *Server) RegisterBidiStreamHandler(procedure string, stream func(context.Context, *BidiStream) error, options ...HandlerOption) error {
	return s.registerHandler(procedure, NewBidiStreamHandler(procedure, stream, options...))
}
func (s *Server) RegisterCompatUnaryHandler(procedure, method string, srv any, unary MethodHandler, options ...HandlerOption) error {
	return s.registerHandler(procedure, NewCompatUnaryHandler(procedure, method, srv, unary, options...))
}
func (s *Server) RegisterCompatStreamHandler(procedure string, srv any, typ StreamType, streamFunc func(any, grpc.ServerStream) error, options ...HandlerOption) error {
	return s.registerHandler(procedure, NewCompatStreamHandler(procedure, srv, typ, streamFunc, options...))
}

func (s *Server) SetFallbackHTTPHandler(h http.Handler) {
	if s.mux == nil {
		return
	}
	s.mux.SetFallbackHandler(h)
}

// Start starts the server for the given protocol without blocking. It
// snapshots the startup epoch synchronously before the transport goroutine
// runs, so run's checkpoint detects a Stop that completes before the
// goroutine executes. Serve errors are logged; use Run when the error must
// be returned synchronously.
func (s *Server) Start(callProtocol string, tlsConf *tls.Config) {
	epoch := s.beginStart()
	go func() {
		if runErr := s.run(callProtocol, tlsConf, epoch); runErr != nil {
			logger.Errorf("[Triple][Server] server serve failed, err=%v", runErr)
		}
	}()
}

// beginStart snapshots the startup epoch before the transport goroutine
// runs. It must be called synchronously on the start path so run's
// checkpoint can detect a Stop that completes before run reads the counter.
func (s *Server) beginStart() uint32 {
	return s.stopCount.Load()
}

// Run starts the server for the given protocol and blocks until the server
// is closed. It keeps the pre-3640 two-argument signature: the startup epoch
// is snapshotted here, so a Stop that completes before this call executes
// cannot be detected. Callers that need that guarantee use Start.
func (s *Server) Run(callProtocol string, tlsConf *tls.Config) error {
	return s.run(callProtocol, tlsConf, s.stopCount.Load())
}

func (s *Server) run(callProtocol string, tlsConf *tls.Config, epoch uint32) error {
	// A Stop that completed after the synchronous epoch snapshot but before
	// this checkpoint aborts the startup here, before any socket is bound or
	// served.
	if s.stopCount.Load() != epoch {
		return nil
	}

	// Support for starting HTTP/2 and HTTP/3 servers simultaneously.
	switch callProtocol {
	case constant.CallHTTP2:
		return s.startHttp2(tlsConf, epoch)
	case constant.CallHTTP3:
		return s.startHttp3(tlsConf, epoch)
	case constant.CallHTTP2AndHTTP3:
		return s.startHttp2AndHttp3(tlsConf, epoch)
	default:
		return fmt.Errorf("unsupported protocol: %s, only http2, http3, or http2-and-http3 are supported", callProtocol)
	}
}

// ServerHTTP2Config returns the HTTP/2 keepalive and flow-control settings of
// a Triple server configured with tripleConf, or an error if its keepalive
// durations cannot be parsed. Like the client, the server pings a connection
// that has received nothing for KeepAliveInterval and closes it when no reply
// arrives within KeepAliveTimeout, which cancels the handlers of a consumer
// that has gone away without closing its connection. The flow-control settings
// widen the connection and stream receive windows. Both the cleartext and the
// TLS servers read these settings from http.Server.
func ServerHTTP2Config(tripleConf *global.TripleConfig) (*http.HTTP2Config, error) {
	interval, timeout := constant.DefaultKeepAliveInterval, constant.DefaultKeepAliveTimeout
	if tripleConf != nil {
		if tripleConf.KeepAliveInterval != "" {
			interval = tripleConf.KeepAliveInterval
		}
		if tripleConf.KeepAliveTimeout != "" {
			timeout = tripleConf.KeepAliveTimeout
		}
	}
	// The client passes the same fields to its HTTP/2 transport as they are,
	// so the server accepts the same values with net/http's meaning: an
	// interval of 0 or less disables the pings, and a timeout of 0 or less
	// uses net/http's default of 15s.
	sendPingTimeout, err := time.ParseDuration(interval)
	if err != nil {
		return nil, fmt.Errorf("invalid triple keep-alive-interval %q: %w", interval, err)
	}
	pingTimeout, err := time.ParseDuration(timeout)
	if err != nil {
		return nil, fmt.Errorf("invalid triple keep-alive-timeout %q: %w", timeout, err)
	}
	return &http.HTTP2Config{
		SendPingTimeout: sendPingTimeout,
		PingTimeout:     pingTimeout,
		// net/http defaults both flow-control windows to 1 MiB, which a
		// hundred concurrent 16 KiB requests already exhaust.
		MaxReceiveBufferPerConnection: serverReceiveWindow,
		MaxReceiveBufferPerStream:     serverReceiveWindow,
	}, nil
}

// serverReceiveWindow is the HTTP/2 flow-control window of a Triple server,
// for a connection and for each of its streams: the most request data a client
// may send before the server reads it.
const serverReceiveWindow = 4 << 20

func (s *Server) startHttp2(tlsConf *tls.Config, epoch uint32) error {
	http2Conf, err := ServerHTTP2Config(s.tripleConfig)
	if err != nil {
		return err
	}
	// net/http serves HTTP/2 over cleartext TCP (prior knowledge) itself, so
	// Close and Shutdown also reach those connections; a hijacking h2c
	// handler keeps them out of the server's reach.
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetHTTP2(true)
	protocols.SetUnencryptedHTTP2(true)
	sig := s.newStopSignal()
	s.httpSrv.Store(&http.Server{
		Addr:        s.addr,
		Handler:     wrapHandler(transportstat.Handler(s.mux, &transportstat.ProviderStreams)),
		TLSConfig:   tlsConf,
		Protocols:   protocols,
		HTTP2:       http2Conf,
		BaseContext: sig.baseContext,
	})

	// A Stop that landed after the entry checkpoint but before this server
	// was published closed nothing; abort so no listener is served.
	if s.stopCount.Load() != epoch {
		return nil
	}

	ln, err := netListen("tcp", s.addr)
	if err != nil {
		return err
	}
	// ServeTLS returns without closing the listener when the TLS setup fails,
	// and a Stop during the bind closed nothing.
	defer ln.Close()
	if s.stopCount.Load() != epoch {
		return nil
	}
	if tlsConf == nil {
		ln = &h2cBufferedListener{Listener: ln}
	}
	ln = transportstat.Listener(ln, &transportstat.ProviderConnections)

	logger.Debugf("[Triple][Server] triple HTTP/2 Server starting on %v", s.addr)

	srv := s.httpSrv.Load()
	if tlsConf != nil {
		err = srv.ServeTLS(ln, "", "")
	} else {
		err = srv.Serve(ln)
	}
	if err != nil && err != http.ErrServerClosed {
		return err
	}
	return nil
}

func (s *Server) startHttp3(tlsConf *tls.Config, epoch uint32) error {
	if tlsConf == nil {
		return fmt.Errorf("TRIPLE HTTP/3 Server must have TLS config, but TLS config is nil")
	}

	var http3Config *global.Http3Config
	if s.tripleConfig != nil {
		http3Config = s.tripleConfig.Http3
	}

	quicConfig, err := http3config.NewQUICConfig(http3Config, nil)
	if err != nil {
		return err
	}

	sig := s.newStopSignal()
	s.http3Srv.Store(&http3.Server{
		Addr:        s.addr,
		Handler:     s.mux,
		ConnContext: sig.connContext,
		// Adapt and enhance a generic tls.Config object into a configuration
		// specifically for HTTP/3 services.
		// ref: https://quic-go.net/docs/http3/server/#setting-up-a-http3server
		TLSConfig:  http3.ConfigureTLSConfig(tlsConf),
		QUICConfig: quicConfig,
		// quic-go logs some stream failures without checking for a nil
		// logger, which would crash the process.
		Logger: slog.Default(),
	})

	// A Stop that landed after the entry checkpoint but before this server
	// was published closed nothing; abort so no listener is served.
	if s.stopCount.Load() != epoch {
		return nil
	}

	logger.Debugf("[Triple][Server] triple HTTP/3 Server starting on %v", s.addr)

	err = s.http3Srv.Load().ListenAndServe()
	if err != nil && err != http.ErrServerClosed {
		return err
	}
	return nil
}

func (s *Server) startHttp2AndHttp3(tlsConf *tls.Config, epoch uint32) error {
	// Check if TLS config is provided for HTTP/3
	if tlsConf == nil {
		return fmt.Errorf("TRIPLE HTTP/2 and HTTP/3 Server must have TLS config, but TLS config is nil")
	}
	http2Conf, err := ServerHTTP2Config(s.tripleConfig)
	if err != nil {
		return err
	}

	var http3Config *global.Http3Config
	if s.tripleConfig != nil {
		http3Config = s.tripleConfig.Http3
	}

	quicConfig, err := http3config.NewQUICConfig(http3Config, nil)
	if err != nil {
		return err
	}

	if len(tlsConf.Certificates) == 0 &&
		tlsConf.GetCertificate == nil &&
		tlsConf.GetConfigForClient == nil {
		return fmt.Errorf("TRIPLE HTTP/2 and HTTP/3 Server must have a TLS certificate configured, but none of Certificates/GetCertificate/GetConfigForClient is set")
	}

	// Pre-bind the TCP (HTTP/2) listener before serving any request:
	// fail fast with the bind error when the port is occupied.
	tcpLn, err := netListen("tcp", s.addr)
	if err != nil {
		return fmt.Errorf("HTTP/2 server bind error: %w", err)
	}
	defer tcpLn.Close()

	// Pre-bind the UDP (HTTP/3) socket as well; on failure close the
	// already-bound TCP listener and return, no request has been served yet.
	udpConn, err := netListenPacket("udp", s.addr)
	if err != nil {
		return fmt.Errorf("HTTP/3 server bind error: %w", err)
	}
	defer udpConn.Close()

	// Start HTTP/3 server first to get its configuration
	sig := s.newStopSignal()
	s.http3Srv.Store(&http3.Server{
		Addr:       s.addr,
		Handler:    s.mux,
		TLSConfig:  http3.ConfigureTLSConfig(tlsConf),
		QUICConfig: quicConfig,
		// quic-go logs some stream failures without checking for a nil
		// logger, which would crash the process.
		Logger:      slog.Default(),
		ConnContext: sig.connContext,
	})

	// Create Alt-Svc handler wrapper for HTTP/2 server
	var negotiation bool
	if s.tripleConfig != nil && s.tripleConfig.Http3 != nil {
		negotiation = s.tripleConfig.Http3.Negotiation
	}
	altSvcHandler := NewAltSvcHandler(s.mux, s.http3Srv.Load(), negotiation)

	// Start HTTP/2 server with Alt-Svc handler wrapper
	s.httpSrv.Store(&http.Server{
		Addr:        s.addr,
		Handler:     transportstat.Handler(altSvcHandler, &transportstat.ProviderStreams),
		TLSConfig:   tlsConf,
		HTTP2:       http2Conf,
		BaseContext: sig.baseContext,
	})

	// A Stop during the bind or store steps closed nothing; abort so the
	// deferred closes release the sockets.
	if s.stopCount.Load() != epoch {
		return nil
	}

	logger.Debugf("[Triple][Server] triple HTTP/2 and HTTP/3 Server starting on %v", s.addr)

	// Use errgroup to manage concurrent server startup
	eg, _ := errgroup.WithContext(context.Background())

	// Start HTTP/2 server in a goroutine
	eg.Go(func() error {
		ln := transportstat.Listener(tcpLn, &transportstat.ProviderConnections)
		if err := s.httpSrv.Load().ServeTLS(ln, "", ""); err != nil && err != http.ErrServerClosed {
			// Close the HTTP/3 server so its Serve call returns and
			// eg.Wait does not block on the still-listening UDP socket.
			_ = s.http3Srv.Load().Close()
			return fmt.Errorf("HTTP/2 server error: %w", err)
		}
		return nil
	})

	// Start HTTP/3 server in a goroutine
	eg.Go(func() error {
		if err := s.http3Srv.Load().Serve(udpConn); err != nil && err != http.ErrServerClosed {
			// Close the HTTP/2 server so its Serve call returns and
			// eg.Wait does not block on the still-listening TCP listener.
			_ = s.httpSrv.Load().Close()
			return fmt.Errorf("HTTP/3 server error: %w", err)
		}
		return nil
	})

	// Wait for the first error from either server
	return eg.Wait()
}

// Stop the Triple server for both HTTP/2 and HTTP/3.
func (s *Server) Stop() error {
	// Record the stop first so an in-flight startup aborts at its checkpoint.
	s.stopCount.Add(1)
	s.signalStopping()

	eg, _ := errgroup.WithContext(context.Background())

	// stop HTTP server
	if srv := s.httpSrv.Load(); srv != nil {
		eg.Go(func() error {
			if err := srv.Close(); err != nil {
				return fmt.Errorf("http server close failed: %w", err)
			}
			return nil
		})
	}

	// stop HTTP/3 server
	if srv3 := s.http3Srv.Load(); srv3 != nil {
		eg.Go(func() error {
			if err := srv3.Close(); err != nil {
				return fmt.Errorf("http3 server close failed: %w", err)
			}
			return nil
		})
	}

	// Wait for all goroutines to complete and collect any errors
	return eg.Wait()
}

// Gracefulstop shutdown the Triple server for both HTTP/2 and HTTP/3 gracefully.
func (s *Server) GracefulStop(ctx context.Context) error {
	// Record the stop first so an in-flight startup aborts at its checkpoint.
	s.stopCount.Add(1)
	s.signalStopping()

	eg, ctx := errgroup.WithContext(ctx)

	// shutdown HTTP server
	if srv := s.httpSrv.Load(); srv != nil {
		eg.Go(func() error {
			if err := srv.Shutdown(ctx); err != nil {
				return fmt.Errorf("http server shutdown failed: %w", err)
			}
			return nil
		})
	}

	// shutdown HTTP/3 server
	if srv3 := s.http3Srv.Load(); srv3 != nil {
		eg.Go(func() error {
			if err := srv3.Shutdown(ctx); err != nil {
				return fmt.Errorf("http3 server shutdown failed: %w", err)
			}
			return nil
		})
	}

	// Wait for all goroutines to complete and collect any errors
	return eg.Wait()
}

func NewServer(addr string, tripleConf *global.TripleConfig) *Server {
	s := &Server{
		mux:          newMethodRouteMux(),
		addr:         addr,
		handlers:     make(map[string]*Handler),
		tripleConfig: tripleConf,
	}

	var openapiIntegration *openapi.OpenAPIIntegration
	if tripleConf != nil && tripleConf.OpenAPI != nil && tripleConf.OpenAPI.Enabled {
		openapiIntegration = openapi.NewOpenAPIIntegration(tripleConf.OpenAPI)
	}
	s.openapiIntegration = openapiIntegration

	openapiHandler := openapi.NewHTTPHandler(openapiIntegration)
	basePath := "/dubbo/openapi"
	if tripleConf != nil && tripleConf.OpenAPI != nil && tripleConf.OpenAPI.Path != "" {
		basePath = tripleConf.OpenAPI.Path
	}
	s.mux.Handle(basePath, openapiHandler)
	s.mux.Handle(basePath+"/", openapiHandler)
	s.mux.Handle(basePath+"/swagger-ui/", openapiHandler)
	s.mux.Handle(basePath+"/redoc/", openapiHandler)
	s.mux.Handle(basePath+"/openapi.json", openapiHandler)
	s.mux.Handle(basePath+"/openapi.yaml", openapiHandler)
	s.mux.Handle(basePath+"/openapi.yml", openapiHandler)
	s.mux.Handle(basePath+"/api-docs/", openapiHandler)

	return s
}

func (s *Server) RegisterOpenAPIService(interfaceName string, info *common.ServiceInfo, openapiGroup string, dubboGroup string, dubboVersion string) {
	if s.openapiIntegration != nil {
		s.openapiIntegration.RegisterService(interfaceName, info, openapiGroup, dubboGroup, dubboVersion)
	}
}

// RemoveSerializationOwner retires only variants belonging to this export.
// Requests that captured a variant retain their immutable context until done.
func (s *Server) RemoveSerializationOwner(owner *serialization.Resources) {
	if owner == nil {
		return
	}
	s.handlersMu.Lock()
	defer s.handlersMu.Unlock()
	for _, router := range s.handlers {
		router.mu.Lock()
		for id, selected := range router.variants {
			if selected.serializationOwner == owner {
				delete(router.variants, id)
			}
		}
		router.mu.Unlock()
	}
}
