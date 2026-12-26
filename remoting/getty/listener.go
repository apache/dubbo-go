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
	"sync"
	"sync/atomic"
	"time"
)

import (
	getty "github.com/apache/dubbo-getty"

	hessian "github.com/apache/dubbo-go-hessian2"

	"github.com/dubbogo/gost/log/logger"

	perrors "github.com/pkg/errors"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
	"dubbo.apache.org/dubbo-go/v3/remoting"
)

const (
	WritePkg_Timeout = 5 * time.Second // TODO: WritePkg_Timeout will entry *.yml
)

var (
	errTooManySessions      = errors.New("too many sessions")
	errHeartbeatReadTimeout = errors.New("heartbeat read timeout")
)

type rpcSession struct {
	session getty.Session
	reqNum  int32
	ctx     context.Context
	cancel  context.CancelFunc
}

func (s *rpcSession) AddReqNum(num int32) {
	atomic.AddInt32(&s.reqNum, num)
}

func (s *rpcSession) GetReqNum() int32 {
	return atomic.LoadInt32(&s.reqNum)
}

type rpcSessionKey struct{}

// RpcClientHandler handles client-side getty session lifecycle and messages.
type RpcClientHandler struct {
	conn         *gettyRPCClient
	timeoutTimes int
}

// NewRpcClientHandler constructs a RpcClientHandler.
func NewRpcClientHandler(client *gettyRPCClient) *RpcClientHandler {
	return &RpcClientHandler{conn: client}
}

// OnOpen call the getty client session opened, add the session to getty client session list
func (h *RpcClientHandler) OnOpen(session getty.Session) error {
	if h.conn != nil && h.conn.rpcClient != nil && !h.conn.rpcClient.acquireSession() {
		return errClientClosed
	}
	h.conn.addSession(session)
	return nil
}

// OnError the getty client session has errored, so remove the session from the getty client session list
func (h *RpcClientHandler) OnError(session getty.Session, err error) {
	logger.Infof("[Remoting][Getty] session got error, will be closed, session=%s err=%v", session.Stat(), err)
	h.conn.removeSession(session)
}

// OnClose close the session, remove it from the getty session list
func (h *RpcClientHandler) OnClose(session getty.Session) {
	logger.Infof("[Remoting][Getty] session is closing, session=%s", session.Stat())
	h.conn.removeSession(session)
	if h.conn != nil && h.conn.rpcClient != nil {
		h.conn.rpcClient.releaseSession()
	}
}

// OnMessage get response from getty server, and update the session to the getty client session list
func (h *RpcClientHandler) OnMessage(session getty.Session, pkg any) {
	result, ok := pkg.(*remoting.DecodeResult)
	if !ok || result == ((*remoting.DecodeResult)(nil)) {
		logger.Errorf("[Remoting][Getty] getty client gets an unexpected rpc result=%#v", result)
		return
	}
	// get heartbeat request from server
	if result.IsRequest {
		req := result.Result.(*remoting.Request)
		if req.Event {
			logger.Debugf("[Remoting][Getty] getty client gets a heartbeat request: %#v", req)
			resp := remoting.NewResponse(req.ID, req.Version)
			resp.Status = hessian.Response_OK
			resp.Event = req.Event
			resp.SerialID = req.SerialID
			resp.Version = "2.0.2"
			reply(session, resp)
			return
		}
		logger.Errorf("[Remoting][Getty] unexpected heartbeat request=%#v", req)
		return
	}
	h.timeoutTimes = 0
	p := result.Result.(*remoting.Response)
	// get heartbeat
	if p.Event {
		logger.Debugf("[Remoting][Getty] getty client received a heartbeat response: %s", p)
		if p.Error != nil {
			logger.Errorf("[Remoting][Getty] a heartbeat response received by the getty client "+
				"encounters an error: %v", p.Error)
		}
		p.Handle()
		return
	}

	logger.Debugf("[Remoting][Getty] getty client received a response: %s", p)

	h.conn.updateSession(session)

	p.Handle()
}

// OnCron check the session health periodic. if the session's sessionTimeout has reached, just close the session
func (h *RpcClientHandler) OnCron(session getty.Session) {
	rs, err := h.conn.getClientRpcSession(session)
	if err != nil {
		logger.Errorf("[Remoting][Getty] client.getClientSession, session=%s err=%v",
			session.Stat(), perrors.WithStack(err))
		return
	}
	if h.conn.rpcClient.conf.sessionTimeout.Nanoseconds() < time.Since(session.GetActive()).Nanoseconds() {
		logger.Warnf("[Remoting][Getty] session timeout, session=%s timeout=%s reqNum=%d",
			session.Stat(), time.Since(session.GetActive()).String(), rs.reqNum)
		h.conn.removeSession(session) // -> h.conn.close() -> h.conn.pool.remove(h.conn)
		return
	}

	heartbeatCallBack := func(err error) {
		if err != nil {
			logger.Warnf("[Remoting][Getty] failed to send heartbeat, err=%v", err)
			if h.timeoutTimes >= 3 {
				h.conn.removeSession(session)
				return
			}
			h.timeoutTimes++
			return
		}
		h.timeoutTimes = 0
	}

	if err := heartbeat(session, h.conn.rpcClient.conf.heartbeatTimeout, heartbeatCallBack); err != nil {
		logger.Warnf("[Remoting][Getty] failed to send heartbeat, err=%v", err)
	}
}

// RpcServerHandler handles server-side getty sessions and request processing.
type RpcServerHandler struct {
	maxSessionNum  int
	sessionTimeout time.Duration
	sessionMap     map[getty.Session]*rpcSession
	rwlock         sync.RWMutex
	server         *Server
	timeoutTimes   int
}

// NewRpcServerHandler constructs a RpcServerHandler.
func NewRpcServerHandler(maxSessionNum int, sessionTimeout time.Duration, serverP *Server) *RpcServerHandler {
	return &RpcServerHandler{
		maxSessionNum:  maxSessionNum,
		sessionTimeout: sessionTimeout,
		sessionMap:     make(map[getty.Session]*rpcSession),
		server:         serverP,
	}
}

// OnOpen call server session opened, add the session to getty server session list. also onOpen
// will check the max getty server session number
func (h *RpcServerHandler) OnOpen(session getty.Session) error {
	var err error
	h.rwlock.RLock()
	if h.maxSessionNum <= len(h.sessionMap) {
		err = errTooManySessions
	}
	h.rwlock.RUnlock()
	if err != nil {
		return perrors.WithStack(err)
	}

	logger.Infof("[Remoting][Getty] got session=%s", session.Stat())
	ctx, cancel := context.WithCancel(context.Background())
	rs := &rpcSession{session: session, ctx: ctx, cancel: cancel}
	h.rwlock.Lock()
	h.sessionMap[session] = rs
	h.rwlock.Unlock()
	session.SetAttribute(rpcSessionKey{}, rs)
	return nil
}

// OnError the getty server session has errored, so remove the session from the getty server session list
func (h *RpcServerHandler) OnError(session getty.Session, err error) {
	logger.Infof("[Remoting][Getty] session got error, will be closed, session=%s err=%v", session.Stat(), err)
	h.releaseSession(session)
}

// OnClose close the session, remove it from the getty server list
func (h *RpcServerHandler) OnClose(session getty.Session) {
	logger.Infof("[Remoting][Getty] session is closing, session=%s", session.Stat())
	h.releaseSession(session)
}

// OnMessage get request from getty client, update the session reqNum and reply response to client
func (h *RpcServerHandler) OnMessage(session getty.Session, pkg any) {
	if rs, _ := session.GetAttribute(rpcSessionKey{}).(*rpcSession); rs != nil {
		rs.AddReqNum(1)
	}

	decodeResult, drOK := pkg.(*remoting.DecodeResult)
	if !drOK || decodeResult == ((*remoting.DecodeResult)(nil)) {
		logger.Errorf("[Remoting][Getty] illegal package=%#v", pkg)
		return
	}
	if !decodeResult.IsRequest {
		res := decodeResult.Result.(*remoting.Response)
		if res.Event {
			logger.Debugf("[Remoting][Getty] get rpc heartbeat response=%#v", res)
			if res.Error != nil {
				logger.Errorf("[Remoting][Getty] rpc heartbeat response error=%#v", res.Error)
			}
			res.Handle()
			return
		}
		logger.Errorf("[Remoting][Getty] illegal package but not heartbeat, pkg=%#v", pkg)
		return
	}
	req := decodeResult.Result.(*remoting.Request)

	resp := remoting.NewResponse(req.ID, req.Version)
	resp.Status = hessian.Response_OK
	resp.Event = req.Event
	resp.SerialID = req.SerialID
	resp.Version = "2.0.2"

	// heartbeat
	if req.Event {
		logger.Debugf("[Remoting][Getty] get rpc heartbeat request=%#v", resp)
		reply(session, resp)
		return
	}

	invoc, ok := req.Data.(*invocation.RPCInvocation)
	if !ok {
		panic("create invocation occur some exception for the type is not suitable one.")
	}
	attachments := invoc.Attachments()
	attachments[constant.LocalAddr] = session.LocalAddr()
	attachments[constant.RemoteAddr] = session.RemoteAddr()

	reqCancel := h.bindRequestContext(session, invoc)
	var cancelOnce sync.Once
	cancel := func() { cancelOnce.Do(reqCancel) }
	defer cancel()

	result := h.server.requestHandler(invoc)
	// Release the request context as soon as the handler returns, before
	// two-way response encoding and WritePkg. A blocked reply must not
	// keep handler-derived goroutines alive. reply() only receives the
	// session and response, so it does not need this context.
	cancel()
	if !req.TwoWay {
		return
	}
	resp.Result = result

	reply(session, resp)
}

// OnCron check the session health periodic. if the session's sessionTimeout has reached, just close the session
func (h *RpcServerHandler) OnCron(session getty.Session) {
	var (
		flag   bool
		active time.Time
	)

	h.rwlock.RLock()
	if _, ok := h.sessionMap[session]; ok {
		active = session.GetActive()
		if h.sessionTimeout.Nanoseconds() < time.Since(active).Nanoseconds() {
			flag = true
			logger.Warnf("[Remoting][Getty] session timeout, session=%s timeout=%s reqNum=%d",
				session.Stat(), time.Since(active).String(), h.sessionMap[session].GetReqNum())
		}
	}
	h.rwlock.RUnlock()

	if flag {
		h.releaseSession(session)
		session.Close()
	}

	heartbeatCallBack := func(err error) {
		if err != nil {
			logger.Warnf("[Remoting][Getty] failed to send heartbeat, err=%v", err)
			if h.timeoutTimes >= 3 {
				h.releaseSession(session)
				session.Close()
				return
			}
			h.timeoutTimes++
			return
		}
		h.timeoutTimes = 0
	}

	if err := heartbeat(session, h.server.conf.heartbeatTimeout, heartbeatCallBack); err != nil {
		logger.Warnf("[Remoting][Getty] failed to send heartbeat, err=%v", err)
	}
}

func reply(session getty.Session, resp *remoting.Response) {
	if totalLen, sendLen, err := session.WritePkg(resp, WritePkg_Timeout); err != nil {
		if sendLen != 0 && totalLen != sendLen {
			logger.Warnf("[Remoting][Getty] start to close the session at replying because %d of %d bytes data is sent success. err=%+v", sendLen, totalLen, err)
			go session.Close()
		}
		logger.Errorf("[Remoting][Getty] writePkg error, err=%v resp=%#v", perrors.WithStack(err), resp)
	}
}

func heartbeat(session getty.Session, timeout time.Duration, callBack func(err error)) error {
	req := remoting.NewRequest("2.0.2")
	req.TwoWay = true
	req.Event = true
	resp := remoting.NewPendingResponse(req.ID)
	remoting.AddPendingResponse(resp)
	totalLen, sendLen, err := session.WritePkg(req, -1)
	if sendLen != 0 && totalLen != sendLen {
		logger.Warnf("[Remoting][Getty] start to close the session at heartbeat because %d of %d bytes data is sent success. err=%+v", sendLen, totalLen, err)
		go session.Close()
	}

	go func() {
		var err1 error
		select {
		case <-time.After(timeout):
			err1 = errHeartbeatReadTimeout
			remoting.RemovePendingResponse(remoting.SequenceType(req.ID))
		case <-resp.Done:
			err1 = resp.Err
		}
		callBack(err1)
	}()

	return perrors.WithStack(err)
}

// releaseSession cancels the session-scoped context and drops the session
// from the map. It is safe to call more than once.
func (h *RpcServerHandler) releaseSession(session getty.Session) {
	h.rwlock.Lock()
	rs := h.sessionMap[session]
	delete(h.sessionMap, session)
	h.rwlock.Unlock()
	if rs != nil && rs.cancel != nil {
		rs.cancel()
	}
}

// cancelAll cancels every session context, used when the server stops.
func (h *RpcServerHandler) cancelAll() {
	h.rwlock.Lock()
	cancels := make([]context.CancelFunc, 0, len(h.sessionMap))
	for session, rs := range h.sessionMap {
		if rs != nil && rs.cancel != nil {
			cancels = append(cancels, rs.cancel)
		}
		delete(h.sessionMap, session)
	}
	h.rwlock.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

// bindRequestContext derives a per-request context from the session
// lifecycle, optionally bound by a valid timeout attachment, and stores it
// on the invocation. The caller must cancel the returned function when the
// request handler returns. Canceling one request does not close the session.
//
// The *rpcSession is read from the session attribute. Once the session is
// released (OnClose, OnError, cancelAll during Stop) its ctx is canceled, and
// after Close the attribute is gone; both leave the parent canceled.
// The server task pool can run a queued OnMessage after that: addTask
// only checks IsClosed when the task starts, and Stop cancelAll runs
// before tcpServer.Close. A Background parent would leave the business
// context live for the rest of the invoke.
func (h *RpcServerHandler) bindRequestContext(session getty.Session, invoc *invocation.RPCInvocation) context.CancelFunc {
	var parent context.Context
	if rs, _ := session.GetAttribute(rpcSessionKey{}).(*rpcSession); rs != nil {
		parent = rs.ctx
	}
	if parent == nil {
		canceled, cancel := context.WithCancel(context.Background())
		cancel()
		parent = canceled
	}

	var ctx context.Context
	var cancel context.CancelFunc
	if timeout, ok := timeoutFromAttachment(invoc); ok {
		ctx, cancel = context.WithTimeout(parent, timeout)
	} else {
		ctx, cancel = context.WithCancel(parent)
	}
	invoc.SetContext(ctx)
	return cancel
}

// timeoutFromAttachment parses a Dubbo timeout attachment. Values accepted
// by time.ParseDuration or a millisecond integer are used only when positive.
// Invalid, missing, zero, and negative values add no request deadline.
func timeoutFromAttachment(invoc *invocation.RPCInvocation) (time.Duration, bool) {
	raw, ok := invoc.GetAttachment(constant.TimeoutKey)
	if !ok || raw == "" {
		return 0, false
	}
	timeout, err := time.ParseDuration(raw)
	if err != nil {
		timeout, err = time.ParseDuration(raw + "ms")
	}
	if err != nil || timeout <= 0 {
		return 0, false
	}
	return timeout, true
}
