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

package adaptive

import (
	"math"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
)

// beta weighs the previous latency in the EWMA, as in Dubbo Java.
const beta = 0.5

// stats is what a consumer knows about one provider of one service. The
// fields and the formulas follow AdaptiveMetrics of Dubbo Java 3.3, so Go and
// Java consumers rank the same providers alike. Times are in milliseconds.
type stats struct {
	mu                  sync.Mutex
	currentProviderTime int64
	currentTime         int64
	providerLoad        float64
	lastLatency         int64
	pickTime            int64
	ewma                float64
	requests            int64
	successes           int64
	failures            int64
}

var registry sync.Map // stats key -> *stats

// idleStatsTTL is how long a provider stays tracked after its last pick once
// no call to it is in flight. Provider addresses that rotate away during
// rollouts are dropped after it; a provider that comes back starts afresh, as
// one left out for twice the timeout already scores 0.
const idleStatsTTL = 10 * time.Minute

// lastSweep is when idle stats were last dropped, in milliseconds.
var lastSweep atomic.Int64

// statsKey identifies a provider of a service over a protocol.
func statsKey(url *common.URL) string {
	return url.Protocol + "://" + url.Location + "/" + url.ServiceKey()
}

func statsOf(url *common.URL) *stats {
	key := statsKey(url)
	if s, ok := registry.Load(key); ok {
		return s.(*stats)
	}
	// The registry only grows here, so this is where idle entries are dropped.
	now := nowMillis()
	sweepIdleStats(now)
	s, _ := registry.LoadOrStore(key, &stats{pickTime: now})
	return s.(*stats)
}

// sweepIdleStats drops the stats of providers idle for idleStatsTTL, at most
// once per idleStatsTTL. A stats entry with a call in flight is kept, so the
// response is recorded where its pick was.
func sweepIdleStats(now int64) {
	ttl := idleStatsTTL.Milliseconds()
	last := lastSweep.Load()
	if now-last < ttl || !lastSweep.CompareAndSwap(last, now) {
		return
	}
	registry.Range(func(key, value any) bool {
		if value.(*stats).idle(now, ttl) {
			registry.CompareAndDelete(key, value)
		}
		return true
	})
}

func (s *stats) idle(now, ttl int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return now-s.pickTime > ttl && s.requests == s.successes+s.failures
}

var nowMillis = func() int64 { return time.Now().UnixMilli() }

// load scores a provider; a lower score is preferred.
func (s *stats) load(weight, timeout, now int64) float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	// A provider left out for twice the timeout is picked again.
	if now-s.pickTime > timeout*2 {
		return 0
	}
	if s.currentTime > 0 {
		multiple := (now-s.currentTime)/timeout + 1
		if multiple > 0 {
			if s.currentProviderTime == s.currentTime {
				s.lastLatency = timeout * 2 // penalty value
			} else {
				s.lastLatency >>= multiple & 63 // Java masks a long shift to 6 bits
			}
			s.ewma = beta*s.ewma + (1-beta)*float64(s.lastLatency)
			s.currentTime = now
		}
	}
	inflight := s.requests - s.successes - s.failures
	return s.providerLoad *
		(math.Sqrt(s.ewma) + 1) *
		float64(inflight+1) /
		((float64(s.successes)/float64(s.requests+1))*float64(weight) + 1)
}

func (s *stats) picked(now int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests++
	s.pickTime = now
}

func (s *stats) failed() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failures++
}

// succeeded records a response and the load report it carried, if any.
func (s *stats) succeeded(report map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.successes++
	if report == nil {
		return
	}
	serviceTime := parseInt(report["curTime"])
	// A report older than the last one is discarded.
	if s.currentProviderTime > serviceTime {
		return
	}
	s.currentProviderTime = serviceTime
	s.currentTime = serviceTime
	s.providerLoad = parseFloat(report["load"])
	s.lastLatency = parseInt(report["rt"])
	s.ewma = beta*s.ewma + (1-beta)*float64(s.lastLatency)
}

// parseReport reads "curTime:<ms>,load:<value>" from a provider response.
func parseReport(attachment string) map[string]string {
	if attachment == "" {
		return nil
	}
	report := make(map[string]string, 3)
	for part := range strings.SplitSeq(attachment, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), ":")
		if ok && k != "" && v != "" && !strings.Contains(v, ":") {
			report[k] = v
		}
	}
	return report
}

// isNumeric accepts what Java's StringUtils.isNumeric accepts: digits, and
// with allowDot at most one dot.
func isNumeric(v string, allowDot bool) bool {
	if v == "" {
		return false
	}
	dot := false
	for _, c := range v {
		switch {
		case c >= '0' && c <= '9':
		case c == '.' && allowDot && !dot:
			dot = true
		default:
			return false
		}
	}
	return true
}

func parseInt(v string) int64 {
	if !isNumeric(v, false) {
		return 0
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0
	}
	return n
}

func parseFloat(v string) float64 {
	if !isNumeric(v, true) {
		return 0
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || math.IsInf(f, 0) {
		return 0
	}
	return f
}

// timeoutMillis is the call timeout of method, as the load formula uses it.
func timeoutMillis(url *common.URL, method string) int64 {
	v := url.GetMethodParam(method, constant.TimeoutKey, url.GetParam(constant.TimeoutKey, ""))
	if d, err := time.ParseDuration(v); err == nil && d >= time.Millisecond {
		return d.Milliseconds()
	}
	return constant.DefaultTimeout
}

func itoa(n int64) string {
	return strconv.FormatInt(n, 10)
}
