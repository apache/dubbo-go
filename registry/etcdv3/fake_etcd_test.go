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

package etcdv3

import (
	"bytes"
	"context"
	"io"
	"net"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
)

import (
	"github.com/stretchr/testify/require"

	"go.etcd.io/etcd/api/v3/etcdserverpb"
	"go.etcd.io/etcd/api/v3/mvccpb"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type fakeWatcher struct {
	id       int64
	key      []byte
	rangeEnd []byte
	sendCh   chan *etcdserverpb.WatchResponse
}

func (w *fakeWatcher) matches(key []byte) bool {
	if len(w.rangeEnd) == 0 {
		return bytes.Equal(key, w.key)
	}
	if len(w.rangeEnd) == 1 && w.rangeEnd[0] == 0 {
		return bytes.Compare(key, w.key) >= 0
	}
	return bytes.Compare(key, w.key) >= 0 && bytes.Compare(key, w.rangeEnd) < 0
}

type fakeHistoryEntry struct {
	rev   int64
	event *mvccpb.Event
}

type fakeEtcdServer struct {
	etcdserverpb.UnimplementedKVServer
	etcdserverpb.UnimplementedWatchServer
	etcdserverpb.UnimplementedLeaseServer

	mu         sync.RWMutex
	kvs        map[string]*mvccpb.KeyValue
	revision   int64
	compactRev int64
	history    []fakeHistoryEntry
	nextID     atomic.Int64

	watchMu           sync.Mutex
	watchers          map[int64]*fakeWatcher
	activeWatchers    atomic.Int32
	totalWatchCreates atomic.Int32

	leaseMu          sync.Mutex
	leaseCancels     map[int64]chan struct{}
	failLeasedPuts   atomic.Int32
	leasedPutCounter atomic.Int32
	failNextRanges   atomic.Int32

	hookMu         sync.Mutex
	afterRangeHook func()

	addr     string
	lis      net.Listener
	server   *grpc.Server
	stopOnce sync.Once
}

func startFakeEtcdServer(t *testing.T) *fakeEtcdServer {
	t.Helper()

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	s := &fakeEtcdServer{
		kvs:          make(map[string]*mvccpb.KeyValue),
		watchers:     make(map[int64]*fakeWatcher),
		leaseCancels: make(map[int64]chan struct{}),
		addr:         lis.Addr().String(),
		lis:          lis,
		server:       grpc.NewServer(),
	}
	etcdserverpb.RegisterKVServer(s.server, s)
	etcdserverpb.RegisterWatchServer(s.server, s)
	etcdserverpb.RegisterLeaseServer(s.server, s)

	go func() {
		_ = s.server.Serve(lis)
	}()

	t.Cleanup(func() {
		s.stop()
	})
	return s
}

func (s *fakeEtcdServer) stop() {
	s.stopOnce.Do(func() {
		s.server.Stop()
		_ = s.lis.Close()
	})
}

func (s *fakeEtcdServer) setFailLeasedPuts(n int32) {
	s.failLeasedPuts.Store(n)
}

func (s *fakeEtcdServer) setFailNextRanges(n int32) {
	s.failNextRanges.Store(n)
}

func (s *fakeEtcdServer) setAfterRangeHook(fn func()) {
	s.hookMu.Lock()
	s.afterRangeHook = fn
	s.hookMu.Unlock()
}

func (s *fakeEtcdServer) takeAfterRangeHook() func() {
	s.hookMu.Lock()
	fn := s.afterRangeHook
	s.afterRangeHook = nil
	s.hookMu.Unlock()
	return fn
}

func (s *fakeEtcdServer) compact(rev int64) {
	s.mu.Lock()
	if rev > s.compactRev {
		s.compactRev = rev
	}
	s.mu.Unlock()
}

func (s *fakeEtcdServer) currentRevision() int64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.revision
}

func (s *fakeEtcdServer) serverPut(key, val string) {
	_, _ = s.Put(context.Background(), &etcdserverpb.PutRequest{
		Key:   []byte(key),
		Value: []byte(val),
	})
}

func (s *fakeEtcdServer) serverDelete(key string) {
	_, _ = s.DeleteRange(context.Background(), &etcdserverpb.DeleteRangeRequest{
		Key: []byte(key),
	})
}

func (s *fakeEtcdServer) leasedPutCount() int32 {
	return s.leasedPutCounter.Load()
}

func (s *fakeEtcdServer) expireSessions() {
	s.leaseMu.Lock()
	cancels := s.leaseCancels
	s.leaseCancels = make(map[int64]chan struct{})
	s.leaseMu.Unlock()

	for _, ch := range cancels {
		close(ch)
	}

	// Expire ephemeral keys attached to leases just like real etcd.
	s.mu.Lock()
	deleted := make([]*mvccpb.KeyValue, 0)
	for k, kv := range s.kvs {
		if kv.Lease != 0 {
			deleted = append(deleted, kv)
			delete(s.kvs, k)
		}
	}
	if len(deleted) > 0 {
		s.revision++
	}
	rev := s.revision
	events := make([]*mvccpb.Event, 0, len(deleted))
	for _, kv := range deleted {
		ev := &mvccpb.Event{Type: mvccpb.DELETE, Kv: kv}
		s.history = append(s.history, fakeHistoryEntry{rev: rev, event: ev})
		events = append(events, ev)
	}
	s.mu.Unlock()

	for _, ev := range events {
		s.notifyWatchers(rev, ev)
	}
}

func (s *fakeEtcdServer) activeWatcherCount() int32 {
	return s.activeWatchers.Load()
}

func (s *fakeEtcdServer) totalWatchCreateCount() int32 {
	return s.totalWatchCreates.Load()
}

func (s *fakeEtcdServer) header(rev int64) *etcdserverpb.ResponseHeader {
	return &etcdserverpb.ResponseHeader{Revision: rev}
}

func (s *fakeEtcdServer) notifyWatchers(rev int64, event *mvccpb.Event) {
	s.watchMu.Lock()
	defer s.watchMu.Unlock()

	for _, w := range s.watchers {
		if !w.matches(event.Kv.Key) {
			continue
		}
		resp := &etcdserverpb.WatchResponse{
			Header:  s.header(rev),
			WatchId: w.id,
			Events:  []*mvccpb.Event{event},
		}
		select {
		case w.sendCh <- resp:
		default:
		}
	}
}

func matchRange(key, start, end []byte) bool {
	if len(end) == 0 {
		return bytes.Equal(key, start)
	}
	if len(end) == 1 && end[0] == 0 {
		return bytes.Compare(key, start) >= 0
	}
	return bytes.Compare(key, start) >= 0 && bytes.Compare(key, end) < 0
}

func (s *fakeEtcdServer) Put(_ context.Context, req *etcdserverpb.PutRequest) (*etcdserverpb.PutResponse, error) {
	if req.Lease != 0 {
		if s.failLeasedPuts.Add(-1) >= 0 {
			return nil, status.Error(codes.Unavailable, "injected transient leased put failure")
		}
		s.leasedPutCounter.Add(1)
	}

	s.mu.Lock()
	s.revision++
	rev := s.revision
	keyStr := string(req.Key)
	prev := s.kvs[keyStr]
	createRev := rev
	version := int64(1)
	if prev != nil {
		createRev = prev.CreateRevision
		version = prev.Version + 1
	}
	kv := &mvccpb.KeyValue{
		Key:            append([]byte(nil), req.Key...),
		Value:          append([]byte(nil), req.Value...),
		CreateRevision: createRev,
		ModRevision:    rev,
		Version:        version,
		Lease:          req.Lease,
	}
	s.kvs[keyStr] = kv
	ev := &mvccpb.Event{Type: mvccpb.PUT, Kv: kv}
	s.history = append(s.history, fakeHistoryEntry{rev: rev, event: ev})
	s.mu.Unlock()

	s.notifyWatchers(rev, ev)
	return &etcdserverpb.PutResponse{Header: s.header(rev)}, nil
}

func (s *fakeEtcdServer) Range(_ context.Context, req *etcdserverpb.RangeRequest) (*etcdserverpb.RangeResponse, error) {
	if s.failNextRanges.Add(-1) >= 0 {
		return nil, status.Error(codes.Unavailable, "injected transient range failure")
	}

	s.mu.RLock()
	rev := s.revision
	matched := make([]*mvccpb.KeyValue, 0)
	for _, kv := range s.kvs {
		if matchRange(kv.Key, req.Key, req.RangeEnd) {
			matched = append(matched, kv)
		}
	}
	s.mu.RUnlock()

	if hook := s.takeAfterRangeHook(); hook != nil {
		hook()
	}

	sort.Slice(matched, func(i, j int) bool {
		return bytes.Compare(matched[i].Key, matched[j].Key) < 0
	})
	return &etcdserverpb.RangeResponse{
		Header: s.header(rev),
		Kvs:    matched,
		Count:  int64(len(matched)),
	}, nil
}

func (s *fakeEtcdServer) DeleteRange(_ context.Context, req *etcdserverpb.DeleteRangeRequest) (*etcdserverpb.DeleteRangeResponse, error) {
	s.mu.Lock()
	deleted := make([]*mvccpb.KeyValue, 0)
	for k, kv := range s.kvs {
		if matchRange(kv.Key, req.Key, req.RangeEnd) {
			deleted = append(deleted, kv)
			delete(s.kvs, k)
		}
	}
	if len(deleted) > 0 {
		s.revision++
	}
	rev := s.revision
	events := make([]*mvccpb.Event, 0, len(deleted))
	for _, kv := range deleted {
		ev := &mvccpb.Event{Type: mvccpb.DELETE, Kv: kv}
		s.history = append(s.history, fakeHistoryEntry{rev: rev, event: ev})
		events = append(events, ev)
	}
	s.mu.Unlock()

	for _, ev := range events {
		s.notifyWatchers(rev, ev)
	}
	return &etcdserverpb.DeleteRangeResponse{
		Header:  s.header(rev),
		Deleted: int64(len(deleted)),
	}, nil
}

func (s *fakeEtcdServer) evalCompare(cmp *etcdserverpb.Compare) bool {
	s.mu.RLock()
	kv := s.kvs[string(cmp.Key)]
	s.mu.RUnlock()

	var actual int64
	if kv != nil {
		switch cmp.Target {
		case etcdserverpb.Compare_CREATE:
			actual = kv.CreateRevision
		case etcdserverpb.Compare_VERSION:
			actual = kv.Version
		case etcdserverpb.Compare_MOD:
			actual = kv.ModRevision
		}
	}

	var target int64
	switch u := cmp.TargetUnion.(type) {
	case *etcdserverpb.Compare_CreateRevision:
		target = u.CreateRevision
	case *etcdserverpb.Compare_Version:
		target = u.Version
	case *etcdserverpb.Compare_ModRevision:
		target = u.ModRevision
	}

	switch cmp.Result {
	case etcdserverpb.Compare_EQUAL:
		return actual == target
	case etcdserverpb.Compare_NOT_EQUAL:
		return actual != target
	case etcdserverpb.Compare_GREATER:
		return actual > target
	case etcdserverpb.Compare_LESS:
		return actual < target
	default:
		return false
	}
}

func (s *fakeEtcdServer) execTxnOp(ctx context.Context, op *etcdserverpb.RequestOp) (*etcdserverpb.ResponseOp, error) {
	switch r := op.Request.(type) {
	case *etcdserverpb.RequestOp_RequestPut:
		resp, err := s.Put(ctx, r.RequestPut)
		return &etcdserverpb.ResponseOp{Response: &etcdserverpb.ResponseOp_ResponsePut{ResponsePut: resp}}, err
	case *etcdserverpb.RequestOp_RequestRange:
		resp, err := s.Range(ctx, r.RequestRange)
		return &etcdserverpb.ResponseOp{Response: &etcdserverpb.ResponseOp_ResponseRange{ResponseRange: resp}}, err
	case *etcdserverpb.RequestOp_RequestDeleteRange:
		resp, err := s.DeleteRange(ctx, r.RequestDeleteRange)
		return &etcdserverpb.ResponseOp{Response: &etcdserverpb.ResponseOp_ResponseDeleteRange{ResponseDeleteRange: resp}}, err
	default:
		return &etcdserverpb.ResponseOp{}, nil
	}
}

func (s *fakeEtcdServer) Txn(ctx context.Context, req *etcdserverpb.TxnRequest) (*etcdserverpb.TxnResponse, error) {
	succeeded := true
	for _, cmp := range req.Compare {
		if !s.evalCompare(cmp) {
			succeeded = false
			break
		}
	}

	ops := req.Failure
	if succeeded {
		ops = req.Success
	}
	resps := make([]*etcdserverpb.ResponseOp, 0, len(ops))
	for _, op := range ops {
		r, err := s.execTxnOp(ctx, op)
		if err != nil {
			return nil, err
		}
		resps = append(resps, r)
	}

	s.mu.RLock()
	rev := s.revision
	s.mu.RUnlock()
	return &etcdserverpb.TxnResponse{
		Header:    s.header(rev),
		Succeeded: succeeded,
		Responses: resps,
	}, nil
}

func (s *fakeEtcdServer) LeaseGrant(_ context.Context, req *etcdserverpb.LeaseGrantRequest) (*etcdserverpb.LeaseGrantResponse, error) {
	id := s.nextID.Add(1)
	s.mu.RLock()
	rev := s.revision
	s.mu.RUnlock()
	return &etcdserverpb.LeaseGrantResponse{
		Header: s.header(rev),
		ID:     id,
		TTL:    req.TTL,
	}, nil
}

func (s *fakeEtcdServer) registerLeaseStream(leaseID int64) chan struct{} {
	ch := make(chan struct{})
	s.leaseMu.Lock()
	if old, ok := s.leaseCancels[leaseID]; ok {
		close(old)
	}
	s.leaseCancels[leaseID] = ch
	s.leaseMu.Unlock()
	return ch
}

func (s *fakeEtcdServer) unregisterLeaseStream(leaseID int64, ch chan struct{}) {
	s.leaseMu.Lock()
	if cur, ok := s.leaseCancels[leaseID]; ok && cur == ch {
		delete(s.leaseCancels, leaseID)
	}
	s.leaseMu.Unlock()
}

func (s *fakeEtcdServer) LeaseKeepAlive(stream etcdserverpb.Lease_LeaseKeepAliveServer) error {
	reqCh := make(chan *etcdserverpb.LeaseKeepAliveRequest, 1)
	errCh := make(chan error, 1)
	go func() {
		for {
			req, err := stream.Recv()
			if err != nil {
				errCh <- err
				return
			}
			select {
			case reqCh <- req:
			case <-stream.Context().Done():
				return
			}
		}
	}()

	var (
		leaseID  int64
		expireCh chan struct{}
	)
	defer func() {
		if expireCh != nil {
			s.unregisterLeaseStream(leaseID, expireCh)
		}
	}()

	for {
		select {
		case <-expireCh:
			s.mu.RLock()
			rev := s.revision
			s.mu.RUnlock()
			_ = stream.Send(&etcdserverpb.LeaseKeepAliveResponse{
				Header: s.header(rev),
				ID:     leaseID,
				TTL:    0,
			})
			return nil
		case err := <-errCh:
			if err == io.EOF {
				return nil
			}
			return err
		case req := <-reqCh:
			if expireCh == nil {
				leaseID = req.ID
				expireCh = s.registerLeaseStream(leaseID)
			}
			s.mu.RLock()
			rev := s.revision
			s.mu.RUnlock()
			if err := stream.Send(&etcdserverpb.LeaseKeepAliveResponse{
				Header: s.header(rev),
				ID:     req.ID,
				TTL:    60,
			}); err != nil {
				return err
			}
		}
	}
}

func (s *fakeEtcdServer) LeaseRevoke(_ context.Context, _ *etcdserverpb.LeaseRevokeRequest) (*etcdserverpb.LeaseRevokeResponse, error) {
	s.mu.RLock()
	rev := s.revision
	s.mu.RUnlock()
	return &etcdserverpb.LeaseRevokeResponse{Header: s.header(rev)}, nil
}

func (s *fakeEtcdServer) addWatcher(cr *etcdserverpb.WatchCreateRequest, sendCh chan *etcdserverpb.WatchResponse) (int64, *fakeWatcher) {
	id := s.nextID.Add(1)
	w := &fakeWatcher{
		id:       id,
		key:      append([]byte(nil), cr.Key...),
		rangeEnd: append([]byte(nil), cr.RangeEnd...),
		sendCh:   sendCh,
	}
	s.watchMu.Lock()
	s.watchers[id] = w
	s.watchMu.Unlock()
	s.activeWatchers.Add(1)
	s.totalWatchCreates.Add(1)
	return id, w
}

func (s *fakeEtcdServer) removeWatcher(id int64) bool {
	s.watchMu.Lock()
	_, ok := s.watchers[id]
	if ok {
		delete(s.watchers, id)
	}
	s.watchMu.Unlock()
	if ok {
		s.activeWatchers.Add(-1)
	}
	return ok
}

func (s *fakeEtcdServer) Watch(stream etcdserverpb.Watch_WatchServer) error {
	sendCh := make(chan *etcdserverpb.WatchResponse, 64)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for resp := range sendCh {
			if err := stream.Send(resp); err != nil {
				return
			}
		}
	}()

	owned := make(map[int64]struct{})
	defer func() {
		for id := range owned {
			s.removeWatcher(id)
		}
		close(sendCh)
		<-done
	}()

	for {
		req, err := stream.Recv()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		s.handleWatchRequest(req, sendCh, owned)
	}
}

func (s *fakeEtcdServer) handleWatchRequest(
	req *etcdserverpb.WatchRequest,
	sendCh chan *etcdserverpb.WatchResponse,
	owned map[int64]struct{},
) {
	switch u := req.RequestUnion.(type) {
	case *etcdserverpb.WatchRequest_CreateRequest:
		s.handleWatchCreate(u.CreateRequest, sendCh, owned)
	case *etcdserverpb.WatchRequest_CancelRequest:
		s.mu.RLock()
		rev := s.revision
		s.mu.RUnlock()
		id := u.CancelRequest.WatchId
		if s.removeWatcher(id) {
			delete(owned, id)
		}
		sendCh <- &etcdserverpb.WatchResponse{
			Header:   s.header(rev),
			WatchId:  id,
			Canceled: true,
		}
	}
}

func (s *fakeEtcdServer) handleWatchCreate(
	cr *etcdserverpb.WatchCreateRequest,
	sendCh chan *etcdserverpb.WatchResponse,
	owned map[int64]struct{},
) {
	s.mu.RLock()
	rev := s.revision
	compactRev := s.compactRev
	if compactRev > 0 && cr.StartRevision > 0 && cr.StartRevision < compactRev {
		s.mu.RUnlock()
		id := s.nextID.Add(1)
		s.totalWatchCreates.Add(1)
		sendCh <- &etcdserverpb.WatchResponse{
			Header:  s.header(rev),
			WatchId: id,
			Created: true,
		}
		sendCh <- &etcdserverpb.WatchResponse{
			Header:          s.header(rev),
			WatchId:         id,
			Canceled:        true,
			CompactRevision: compactRev,
		}
		return
	}

	id, w := s.addWatcher(cr, sendCh)
	owned[id] = struct{}{}

	var replay []fakeHistoryEntry
	if cr.StartRevision > 0 {
		for _, entry := range s.history {
			if entry.rev >= cr.StartRevision && w.matches(entry.event.Kv.Key) {
				replay = append(replay, entry)
			}
		}
	}
	s.mu.RUnlock()

	sendCh <- &etcdserverpb.WatchResponse{
		Header:  s.header(rev),
		WatchId: id,
		Created: true,
	}
	for _, entry := range replay {
		sendCh <- &etcdserverpb.WatchResponse{
			Header:  s.header(entry.rev),
			WatchId: id,
			Events:  []*mvccpb.Event{entry.event},
		}
	}
}
