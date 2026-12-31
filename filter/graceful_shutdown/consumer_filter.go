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

package graceful_shutdown

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

import (
	"github.com/dubbogo/gost/log/logger"

	"google.golang.org/grpc/codes"

	"google.golang.org/grpc/status"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/common/extension"
	"dubbo.apache.org/dubbo-go/v3/filter"
	"dubbo.apache.org/dubbo-go/v3/global"
	gracefulshutdown "dubbo.apache.org/dubbo-go/v3/graceful_shutdown"
	"dubbo.apache.org/dubbo-go/v3/protocol/base"
	"dubbo.apache.org/dubbo-go/v3/protocol/result"
)

var (
	csfOnce sync.Once
	csf     *consumerGracefulShutdownFilter
)

func init() {
	// `init()` is performed before config.Load(), so shutdownConfig will be retrieved after config was loaded.
	extension.SetFilter(constant.GracefulShutdownConsumerFilterKey, func() filter.Filter {
		return newConsumerGracefulShutdownFilter()
	})

}

type consumerGracefulShutdownFilter struct {
	shutdownConfig      *global.ShutdownConfig
	closingEventHandler gracefulshutdown.ClosingEventHandler
	closingInvokers     sync.Map // map[string]*closingEntry (url key -> entry)
	// closingCount is the number of entries in closingInvokers, so calls skip
	// building the URL key while no invoker is closing.
	closingCount atomic.Int64
	// nextSweep is the earliest expiry, in Unix nanoseconds, of the entries in
	// closingInvokers. The first call after it removes the expired entries,
	// including those of invokers that are not called again.
	nextSweep atomic.Int64
	// now returns the current time; nil means time.Now. Tests set it.
	now func() time.Time
}

// closingEntry records an invoker marked as closing and when the mark expires.
type closingEntry struct {
	expireAt time.Time
	invoker  base.Invoker
}

const consumerCountMarkedKey = "dubbo-go-graceful-shutdown-consumer-counted"

func newConsumerGracefulShutdownFilter() filter.Filter {
	if csf == nil {
		csfOnce.Do(func() {
			csf = &consumerGracefulShutdownFilter{
				closingEventHandler: gracefulshutdown.DefaultClosingEventHandler(),
			}
		})
	}
	return csf
}

// Invoke adds the requests count and checks if invoker is closing
func (f *consumerGracefulShutdownFilter) Invoke(ctx context.Context, invoker base.Invoker, invocation base.Invocation) result.Result {
	// check if invoker is closing
	if f.isClosingInvoker(invoker) {
		logger.CtxWarnf(ctx, "[Filter][GracefulShutdown] skipping closing invoker, url=%s", invoker.GetURL().String())
		return &result.RPCResult{Err: errors.New("provider is closing")}
	}

	// use the same config for Inc and the deferred Dec, even if Set replaces it during the call
	shutdownConfig := f.shutdownConfig
	if shutdownConfig == nil {
		return invoker.Invoke(ctx, invocation)
	}
	shutdownConfig.ConsumerActiveCount.Inc()

	// OnResponse lowers the count, but it is not called when the invoker panics.
	// A server that calls other services recovers such a panic per request, so
	// lower the count here, or shutdown waits for a call that no longer runs.
	returned := false
	defer func() {
		if !returned {
			shutdownConfig.ConsumerActiveCount.Dec()
		}
	}()
	res := markCountedResult(invoker.Invoke(ctx, invocation))
	returned = true
	return res
}

// OnResponse reduces the number of active processes then return the process result
func (f *consumerGracefulShutdownFilter) OnResponse(ctx context.Context, result result.Result, invoker base.Invoker, invocation base.Invocation) result.Result {
	if f.shutdownConfig != nil && shouldDecrementConsumerActive(result) {
		f.shutdownConfig.ConsumerActiveCount.Dec()
	}

	// check closing flag in response
	if f.isClosingResponse(result) {
		f.markClosingInvoker(invoker)
		f.handleClosingEvent(invoker, "passive-attachment")
	}

	// handle request error
	if result.Error() != nil {
		f.handleRequestError(invoker, result.Error())
	}

	return result
}

func (f *consumerGracefulShutdownFilter) Set(name string, conf any) {
	switch name {
	case constant.GracefulShutdownFilterShutdownConfig:
		switch ct := conf.(type) {
		case *global.ShutdownConfig:
			f.shutdownConfig = ct
		default:
			logger.Warnf("[Filter][GracefulShutdown] the type of config for %s should be *global.ShutdownConfig", constant.GracefulShutdownFilterShutdownConfig)
		}
		return
	default:
		// do nothing
	}
}

// isClosingInvoker checks if invoker is in closing list
func (f *consumerGracefulShutdownFilter) isClosingInvoker(invoker base.Invoker) bool {
	if f.closingCount.Load() == 0 {
		return false
	}
	now := f.currentTime()
	f.sweepClosingInvokers(now)
	key := invoker.GetURL().String()
	if value, ok := f.closingInvokers.Load(key); ok {
		entry := value.(*closingEntry)
		if now.Before(entry.expireAt) {
			return true
		}
		f.expireClosingInvoker(key, entry)
	}
	return false
}

func (f *consumerGracefulShutdownFilter) currentTime() time.Time {
	if f.now != nil {
		return f.now()
	}
	return time.Now()
}

// sweepClosingInvokers removes the expired entries once now reaches nextSweep,
// and moves nextSweep to the earliest expiry left. The caller that resets
// nextSweep starts the sweep; since the traversal lowers nextSweep again as it
// meets live entries, another caller can start a second sweep before the first
// ends. That is harmless: an entry is removed and restored at most once.
func (f *consumerGracefulShutdownFilter) sweepClosingInvokers(now time.Time) {
	next := f.nextSweep.Load()
	if now.UnixNano() < next || !f.nextSweep.CompareAndSwap(next, math.MaxInt64) {
		return
	}
	f.closingInvokers.Range(func(key, value any) bool {
		entry := value.(*closingEntry)
		if now.Before(entry.expireAt) {
			f.lowerNextSweep(entry.expireAt)
		} else {
			f.expireClosingInvoker(key.(string), entry)
		}
		return true
	})
}

// lowerNextSweep moves nextSweep to expireAt if that is earlier.
func (f *consumerGracefulShutdownFilter) lowerNextSweep(expireAt time.Time) {
	at := expireAt.UnixNano()
	for {
		next := f.nextSweep.Load()
		if at >= next || f.nextSweep.CompareAndSwap(next, at) {
			return
		}
	}
}

// expireClosingInvoker removes entry, unless a newer mark replaced it, and
// makes its invoker available again unless it has been destroyed.
func (f *consumerGracefulShutdownFilter) expireClosingInvoker(key string, entry *closingEntry) {
	if !f.closingInvokers.CompareAndDelete(key, entry) {
		return
	}
	f.closingCount.Add(-1)
	if restoreAvailability(entry.invoker) {
		logger.Infof("[Filter][GracefulShutdown] recovered invoker availability after closing TTL, key=%s", key)
	}
}

// invokerDestroyed reports whether invoker has been destroyed. Invokers that do
// not expose IsDestroyed are treated as alive.
func invokerDestroyed(invoker base.Invoker) bool {
	destroyed, ok := invoker.(interface{ IsDestroyed() bool })
	return ok && destroyed != nil && destroyed.IsDestroyed()
}

// restoreAvailability makes invoker available again, unless it is destroyed,
// and reports whether it did. Destroy marks an invoker destroyed before it
// makes it unavailable, so checking again after the store keeps a concurrent
// Destroy final.
func restoreAvailability(invoker base.Invoker) bool {
	setter, ok := invoker.(base.AvailabilitySetter)
	if !ok {
		return false
	}
	if invokerDestroyed(invoker) {
		return false
	}
	setter.SetAvailable(true)
	if invokerDestroyed(invoker) {
		setter.SetAvailable(false)
		return false
	}
	return true
}

// isClosingResponse checks if response contains closing flag. Providers set the
// flag as the string "true", while Triple response trailers arrive as []string
// under the lowercase key; other values and types are ignored so a malformed
// flag cannot mark a healthy provider as closing. Only an exact "true" value
// counts.
func (f *consumerGracefulShutdownFilter) isClosingResponse(result result.Result) bool {
	if result == nil {
		return false
	}
	switch v := result.Attachments()[constant.GracefulShutdownClosingKey].(type) {
	case string:
		return v == "true"
	case []string:
		return slices.Contains(v, "true")
	}
	return false
}

// markClosingInvoker marks invoker as closing and sets available=false
func (f *consumerGracefulShutdownFilter) markClosingInvoker(invoker base.Invoker) {
	url := invoker.GetURL()
	if url == nil || invokerDestroyed(invoker) {
		return
	}
	key := url.String()
	expireTime := f.currentTime().Add(f.getClosingInvokerExpireTime())
	if _, replaced := f.closingInvokers.Swap(key, &closingEntry{expireAt: expireTime, invoker: invoker}); !replaced {
		f.closingCount.Add(1)
	}
	f.lowerNextSweep(expireTime)

	// IsAvailable is not logged: on a Triple invoker it can wait for a pending
	// Destroy, which waits for the calls in flight.
	logger.Infof("[Filter][GracefulShutdown] marked invoker as closing, key=%s expireTime=%v",
		key, expireTime)

	if setter, ok := invoker.(base.AvailabilitySetter); ok {
		setter.SetAvailable(false)
		logger.Infof("[Filter][GracefulShutdown] set invoker unavailable, key=%s", key)
	}
}

func (f *consumerGracefulShutdownFilter) handleClosingEvent(invoker base.Invoker, source string) {
	if f.closingEventHandler == nil || invoker == nil {
		return
	}
	url := invoker.GetURL()
	if url == nil || invokerDestroyed(invoker) {
		return
	}

	f.closingEventHandler.HandleClosingEvent(gracefulshutdown.ClosingEvent{
		Source:      source,
		InstanceKey: url.GetCacheInvokerMapKey(),
		ServiceKey:  url.ServiceKey(),
		Address:     url.Location,
	})
}

func (f *consumerGracefulShutdownFilter) getClosingInvokerExpireTime() time.Duration {
	if f.shutdownConfig != nil && f.shutdownConfig.ClosingInvokerExpireTime != "" {
		if duration, err := time.ParseDuration(f.shutdownConfig.ClosingInvokerExpireTime); err == nil && duration > 0 {
			return duration
		}
	}
	return 30 * time.Second
}

// handleRequestError handles request errors and marks invoker as unavailable for connection errors
func (f *consumerGracefulShutdownFilter) handleRequestError(invoker base.Invoker, err error) {
	if err == nil {
		return
	}

	if isClosingError(err) {
		f.markClosingInvoker(invoker)
		f.handleClosingEvent(invoker, "connection-closing-error")
	}
}

func isClosingError(err error) bool {
	if errors.Is(err, base.ErrClientClosed) || errors.Is(err, base.ErrDestroyedInvoker) {
		return true
	}

	if grpcStatus, ok := status.FromError(err); ok {
		switch grpcStatus.Code() {
		case codes.Unavailable, codes.Canceled:
			return true
		}
	}

	errMsg := strings.ToLower(err.Error())
	return strings.Contains(errMsg, "transport is closing") ||
		strings.Contains(errMsg, "client connection is closing") ||
		strings.Contains(errMsg, "provider is closing")
}

func markCountedResult(res result.Result) result.Result {
	if res == nil {
		res = &result.RPCResult{}
	}
	res.AddAttachment(consumerCountMarkedKey, true)
	return res
}

func shouldDecrementConsumerActive(res result.Result) bool {
	if res == nil {
		return false
	}
	marked, ok := res.Attachment(consumerCountMarkedKey, false).(bool)
	return ok && marked
}
