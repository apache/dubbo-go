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

package forking

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.uber.org/goleak"

	"google.golang.org/protobuf/types/known/wrapperspb"
)

import (
	"dubbo.apache.org/dubbo-go/v3/cluster/directory/static"
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/invocation"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
)

type fnTestInvoker struct {
	*base.BaseInvoker
	invoke func(context.Context, base.Invocation) result.Result
}

func (f *fnTestInvoker) Invoke(ctx context.Context, inv base.Invocation) result.Result {
	return f.invoke(ctx, inv)
}

func setReplyString(inv base.Invocation, val string) {
	if r, ok := inv.Reply().(*string); ok {
		*r = val
	}
}

func setHeaderAttr(inv base.Invocation, key string, hdr http.Header) {
	if h, ok := inv.GetAttribute(key); ok {
		*h.(*http.Header) = hdr
	}
}

func mutateAttachmentSlice(inv base.Invocation, key, val string) string {
	vals, ok := inv.Attachments()[key].([]string)
	if !ok || len(vals) == 0 {
		return ""
	}
	prev := vals[0]
	vals[0] = val
	return prev
}

func TestForkingIsolatesInvocationPerFork(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())

	u := common.NewURLWithOptions(common.WithProtocol("dubbo"))
	u.AddParam(constant.ForksKey, "-1")
	u.AddParam(constant.TimeoutKey, "2s")

	releaseLoser := make(chan struct{})
	loserDone := make(chan struct{})
	var (
		mu             sync.Mutex
		seenInvs       []base.Invocation
		origSliceRef   = []string{"v1"}
		seenSliceValue string
	)
	recordInv := func(inv base.Invocation) {
		mu.Lock()
		seenInvs = append(seenInvs, inv)
		mu.Unlock()
	}

	loser := &fnTestInvoker{
		BaseInvoker: base.NewBaseInvoker(u),
		invoke: func(_ context.Context, inv base.Invocation) result.Result {
			recordInv(inv)
			inv.SetAttachment("token", "token-loser")
			mutateAttachmentSlice(inv, "slice", "mutated-by-loser")
			inv.SetAttribute("provider", "loser")
			<-releaseLoser
			setReplyString(inv, "body-loser")
			setHeaderAttr(inv, constant.ResponseHeaderKey, http.Header{"X-Provider": []string{"loser"}})
			setHeaderAttr(inv, constant.ResponseTrailerKey, http.Header{"X-Trailer": []string{"loser"}})
			close(loserDone)
			return &result.RPCResult{Rest: inv.Reply()}
		},
	}
	winner := &fnTestInvoker{
		BaseInvoker: base.NewBaseInvoker(u),
		invoke: func(_ context.Context, inv base.Invocation) result.Result {
			recordInv(inv)
			inv.SetAttachment("token", "token-winner")
			prev := mutateAttachmentSlice(inv, "slice", "mutated-by-winner")
			mu.Lock()
			seenSliceValue = prev
			mu.Unlock()
			inv.SetAttribute("provider", "winner")
			setReplyString(inv, "body-winner")
			setHeaderAttr(inv, constant.ResponseHeaderKey, http.Header{"X-Provider": []string{"winner"}})
			setHeaderAttr(inv, constant.ResponseTrailerKey, http.Header{"X-Trailer": []string{"winner"}})
			return &result.RPCResult{Rest: inv.Reply()}
		},
	}

	reply := "initial"
	var respHeader, respTrailer http.Header
	origInv := invocation.NewRPCInvocationWithOptions(
		invocation.WithMethodName("Echo"),
		invocation.WithParameterRawValues([]any{"req", &reply}),
		invocation.WithReply(&reply),
		invocation.WithAttachments(map[string]any{
			"token": "token-orig",
			"slice": origSliceRef,
		}),
	)
	origInv.SetAttribute(constant.CallTypeKey, constant.CallUnary)
	origInv.SetAttribute("provider", "orig")
	origInv.SetAttribute(constant.ResponseHeaderKey, &respHeader)
	origInv.SetAttribute(constant.ResponseTrailerKey, &respTrailer)

	clusterInvoker := newForkingClusterInvoker(static.NewDirectory([]base.Invoker{loser, winner}))
	res := clusterInvoker.Invoke(t.Context(), origInv)
	require.NoError(t, res.Error())

	assert.Equal(t, "body-winner", reply)
	assert.Same(t, &reply, res.Result())
	assert.Equal(t, "winner", respHeader.Get("X-Provider"))
	assert.Equal(t, "winner", respTrailer.Get("X-Trailer"))

	// Let the losing fork finish and overwrite its own copies.
	close(releaseLoser)
	select {
	case <-loserDone:
	case <-time.After(5 * time.Second):
		t.Fatal("losing fork did not finish")
	}

	// Caller state and original invocation remain strictly isolated from both forks.
	assert.Equal(t, "body-winner", reply)
	assert.Equal(t, "winner", respHeader.Get("X-Provider"))
	assert.Equal(t, "winner", respTrailer.Get("X-Trailer"))
	assert.Equal(t, "token-orig", origInv.GetAttachmentWithDefaultValue("token", ""))
	assert.Equal(t, []string{"v1"}, origSliceRef)
	assert.Equal(t, "v1", seenSliceValue)
	assert.Equal(t, "orig", origInv.GetAttributeWithDefaultValue("provider", ""))
	assert.Same(t, &reply, origInv.ParameterRawValues()[1])
	require.Len(t, seenInvs, 2)
	assert.NotSame(t, seenInvs[0], seenInvs[1])
	assert.NotSame(t, origInv, seenInvs[0])
	assert.NotSame(t, origInv, seenInvs[1])
}

func TestForkingIsolatesProtoReplyAndResetsFields(t *testing.T) {
	for _, tc := range []struct {
		name      string
		winnerVal string
	}{
		{name: "empty winner resets stale field", winnerVal: ""},
		{name: "populated winner replaces stale field", winnerVal: "winner"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer goleak.VerifyNone(t, goleak.IgnoreCurrent())

			u := common.NewURLWithOptions(common.WithProtocol("tri"))
			u.AddParam(constant.ForksKey, "-1")
			u.AddParam(constant.TimeoutKey, "2s")

			releaseLoser := make(chan struct{})
			loserDone := make(chan struct{})

			providers := []base.Invoker{
				&fnTestInvoker{
					BaseInvoker: base.NewBaseInvoker(u),
					invoke: func(_ context.Context, inv base.Invocation) result.Result {
						<-releaseLoser
						inv.Reply().(*wrapperspb.StringValue).Value = "loser"
						close(loserDone)
						return &result.RPCResult{}
					},
				},
				&fnTestInvoker{
					BaseInvoker: base.NewBaseInvoker(u),
					invoke: func(_ context.Context, inv base.Invocation) result.Result {
						inv.Reply().(*wrapperspb.StringValue).Value = tc.winnerVal
						return &result.RPCResult{}
					},
				},
			}

			reply := wrapperspb.String("stale")
			origInv := invocation.NewRPCInvocationWithOptions(
				invocation.WithMethodName("Echo"),
				invocation.WithParameterRawValues([]any{wrapperspb.String("req"), reply}),
				invocation.WithReply(reply),
			)
			origInv.SetAttribute(constant.CallTypeKey, constant.CallUnary)

			res := newForkingClusterInvoker(static.NewDirectory(providers)).Invoke(t.Context(), origInv)
			require.NoError(t, res.Error())
			assert.Equal(t, tc.winnerVal, reply.GetValue())

			close(releaseLoser)
			<-loserDone
			assert.Equal(t, tc.winnerVal, reply.GetValue())
		})
	}
}

func TestForkingIsolatesReplyInParameterRawValuesOnly(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())

	u := common.NewURLWithOptions(common.WithProtocol("tri"))
	u.AddParam(constant.ForksKey, "-1")
	u.AddParam(constant.TimeoutKey, "2s")

	releaseLoser := make(chan struct{})
	loserDone := make(chan struct{})
	var (
		mu             sync.Mutex
		sawNonNilReply bool
	)

	providers := []base.Invoker{
		&fnTestInvoker{
			BaseInvoker: base.NewBaseInvoker(u),
			invoke: func(_ context.Context, inv base.Invocation) result.Result {
				if inv.Reply() != nil {
					mu.Lock()
					sawNonNilReply = true
					mu.Unlock()
				}
				<-releaseLoser
				*inv.ParameterRawValues()[1].(*string) = "loser"
				close(loserDone)
				return &result.RPCResult{}
			},
		},
		&fnTestInvoker{
			BaseInvoker: base.NewBaseInvoker(u),
			invoke: func(_ context.Context, inv base.Invocation) result.Result {
				if inv.Reply() != nil {
					mu.Lock()
					sawNonNilReply = true
					mu.Unlock()
				}
				*inv.ParameterRawValues()[1].(*string) = "winner"
				return &result.RPCResult{}
			},
		},
	}

	var reply string
	origInv := invocation.NewRPCInvocationWithOptions(
		invocation.WithMethodName("Echo"),
		invocation.WithParameterRawValues([]any{"req", &reply}),
	)
	origInv.SetAttribute(constant.CallTypeKey, constant.CallUnary)

	res := newForkingClusterInvoker(static.NewDirectory(providers)).Invoke(t.Context(), origInv)
	require.NoError(t, res.Error())
	assert.Equal(t, "winner", reply)

	close(releaseLoser)
	<-loserDone
	assert.Equal(t, "winner", reply)
	assert.False(t, sawNonNilReply)
}

func TestForkingSingleForkTimeoutDoesNotRaceCaller(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())

	u := common.NewURLWithOptions(common.WithProtocol("tri"))
	u.AddParam(constant.ForksKey, "-1")
	u.AddParam(constant.TimeoutKey, "50ms")

	done := make(chan struct{})
	provider := &fnTestInvoker{
		BaseInvoker: base.NewBaseInvoker(u),
		invoke: func(ctx context.Context, inv base.Invocation) result.Result {
			<-ctx.Done()
			*inv.Reply().(*string) = "late"
			if h, ok := inv.GetAttribute(constant.ResponseHeaderKey); ok {
				*h.(*http.Header) = http.Header{"X-Late": []string{"header"}}
			}
			if tr, ok := inv.GetAttribute(constant.ResponseTrailerKey); ok {
				*tr.(*http.Header) = http.Header{"X-Late": []string{"trailer"}}
			}
			close(done)
			return &result.RPCResult{}
		},
	}

	reply := "original"
	respHeader := http.Header{"X-Keep": []string{"header"}}
	respTrailer := http.Header{"X-Keep": []string{"trailer"}}
	origInv := invocation.NewRPCInvocationWithOptions(
		invocation.WithMethodName("Echo"),
		invocation.WithParameterRawValues([]any{"req", &reply}),
		invocation.WithReply(&reply),
	)
	origInv.SetAttribute(constant.CallTypeKey, constant.CallUnary)
	origInv.SetAttribute(constant.ResponseHeaderKey, &respHeader)
	origInv.SetAttribute(constant.ResponseTrailerKey, &respTrailer)

	res := newForkingClusterInvoker(static.NewDirectory([]base.Invoker{provider})).Invoke(t.Context(), origInv)
	require.Error(t, res.Error())

	<-done
	assert.Equal(t, "original", reply)
	assert.Equal(t, "header", respHeader.Get("X-Keep"))
	assert.Empty(t, respHeader.Get("X-Late"))
	assert.Equal(t, "trailer", respTrailer.Get("X-Keep"))
	assert.Empty(t, respTrailer.Get("X-Late"))
}

func TestForkingFailedBranchesDoNotMutateCaller(t *testing.T) {
	t.Run("all providers fail", func(t *testing.T) {
		defer goleak.VerifyNone(t, goleak.IgnoreCurrent())

		u := common.NewURLWithOptions(common.WithProtocol("tri"))
		u.AddParam(constant.ForksKey, "-1")
		u.AddParam(constant.TimeoutKey, "1s")

		wantErr := errors.New("boom")
		provider := &fnTestInvoker{
			BaseInvoker: base.NewBaseInvoker(u),
			invoke: func(_ context.Context, inv base.Invocation) result.Result {
				setReplyString(inv, "partial")
				setHeaderAttr(inv, constant.ResponseHeaderKey, http.Header{"X-Err": []string{"header"}})
				setHeaderAttr(inv, constant.ResponseTrailerKey, http.Header{"X-Err": []string{"trailer"}})
				return &result.RPCResult{Err: wantErr}
			},
		}

		reply := "original"
		respHeader := http.Header{"X-Keep": []string{"header"}}
		respTrailer := http.Header{"X-Keep": []string{"trailer"}}
		origInv := invocation.NewRPCInvocationWithOptions(
			invocation.WithMethodName("Echo"),
			invocation.WithParameterRawValues([]any{"req", &reply}),
			invocation.WithReply(&reply),
		)
		origInv.SetAttribute(constant.CallTypeKey, constant.CallUnary)
		origInv.SetAttribute(constant.ResponseHeaderKey, &respHeader)
		origInv.SetAttribute(constant.ResponseTrailerKey, &respTrailer)

		res := newForkingClusterInvoker(static.NewDirectory([]base.Invoker{provider})).Invoke(t.Context(), origInv)
		require.ErrorIs(t, res.Error(), wantErr)
		assert.Equal(t, "original", reply)
		assert.Equal(t, "header", respHeader.Get("X-Keep"))
		assert.Empty(t, respHeader.Get("X-Err"))
		assert.Equal(t, "trailer", respTrailer.Get("X-Keep"))
		assert.Empty(t, respTrailer.Get("X-Err"))
	})

	t.Run("fast failure does not pollute slower winner", func(t *testing.T) {
		defer goleak.VerifyNone(t, goleak.IgnoreCurrent())

		u := common.NewURLWithOptions(common.WithProtocol("tri"))
		u.AddParam(constant.ForksKey, "-1")
		u.AddParam(constant.TimeoutKey, "2s")

		failed := make(chan struct{})
		failingProvider := &fnTestInvoker{
			BaseInvoker: base.NewBaseInvoker(u),
			invoke: func(_ context.Context, inv base.Invocation) result.Result {
				setReplyString(inv, "failed")
				setHeaderAttr(inv, constant.ResponseHeaderKey, http.Header{"X-From": []string{"failed"}})
				setHeaderAttr(inv, constant.ResponseTrailerKey, http.Header{"X-From": []string{"failed"}})
				close(failed)
				return &result.RPCResult{Err: errors.New("fast fail")}
			},
		}
		winnerProvider := &fnTestInvoker{
			BaseInvoker: base.NewBaseInvoker(u),
			invoke: func(_ context.Context, inv base.Invocation) result.Result {
				<-failed
				setReplyString(inv, "winner")
				setHeaderAttr(inv, constant.ResponseHeaderKey, http.Header{"X-From": []string{"winner"}})
				setHeaderAttr(inv, constant.ResponseTrailerKey, http.Header{"X-From": []string{"winner"}})
				return &result.RPCResult{Rest: inv.Reply()}
			},
		}

		reply := "original"
		var respHeader, respTrailer http.Header
		origInv := invocation.NewRPCInvocationWithOptions(
			invocation.WithMethodName("Echo"),
			invocation.WithParameterRawValues([]any{"req", &reply}),
			invocation.WithReply(&reply),
		)
		origInv.SetAttribute(constant.CallTypeKey, constant.CallUnary)
		origInv.SetAttribute(constant.ResponseHeaderKey, &respHeader)
		origInv.SetAttribute(constant.ResponseTrailerKey, &respTrailer)

		res := newForkingClusterInvoker(static.NewDirectory([]base.Invoker{failingProvider, winnerProvider})).Invoke(t.Context(), origInv)
		require.NoError(t, res.Error())
		assert.Equal(t, "winner", reply)
		assert.Same(t, &reply, res.Result())
		assert.Equal(t, "winner", respHeader.Get("X-From"))
		assert.Equal(t, "winner", respTrailer.Get("X-From"))
	})
}

func TestForkingEdgeCasesDoNotPanic(t *testing.T) {
	t.Run("non-pointer and typed-nil reply", func(t *testing.T) {
		var typedNil *wrapperspb.StringValue
		orig := invocation.NewRPCInvocationWithOptions(
			invocation.WithMethodName("Echo"),
			invocation.WithParameterRawValues([]any{[]string{"uncomparable"}, typedNil}),
			invocation.WithReply(typedNil),
		)
		orig.SetAttribute(constant.CallTypeKey, constant.CallUnary)
		orig.SetAttribute(constant.ResponseHeaderKey, (*http.Header)(nil))
		orig.SetAttribute(constant.ResponseTrailerKey, "not-a-header")

		f := cloneForFork(orig)
		require.NotNil(t, f.invocation)
		assert.Nil(t, f.forkReply)
		assert.Nil(t, f.origHeader)
		assert.Nil(t, f.origTrailer)
		assert.Equal(t, "not-a-header", f.invocation.GetAttributeWithDefaultValue(constant.ResponseTrailerKey, ""))
		f.commit(&result.RPCResult{})
	})

	t.Run("uncomparable values in samePointerTarget", func(t *testing.T) {
		assert.False(t, samePointerTarget([]string{"a"}, []string{"a"}))
		assert.False(t, samePointerTarget(map[string]int{"a": 1}, map[string]int{"a": 1}))
	})

	t.Run("non-RPCInvocation passed through", func(t *testing.T) {
		var inv base.Invocation
		f := cloneForFork(inv)
		assert.Nil(t, f.invocation)
		f.commit(&result.RPCResult{})
	})
}
