/*
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements.  See the NOTICE file distributed with
 * this work for additional information regarding copyright ownership.
 * The ASF licenses this file to You under the Apache License, Version 2.0
 * (the "License"); you may not use this file except in compliance with
 * the License.  You may obtain a copy of the License at
 *
 *       http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package main

import (
	"fmt"
	"math/rand/v2"
)

import (
	"dubbo.apache.org/dubbo-go/v3/tools/benchmark/client/payload"
)

// workload picks the request payload and the requested response size of each
// call. With a fixed payload size it sends the same bytes every time and the
// server echoes them; with distributions each call draws its own sizes.
type workload struct {
	buf      []byte
	fixed    int
	request  *payload.Dist
	response *payload.Dist
}

func newWorkload(fixedSize int, requestDist, responseDist string) (*workload, error) {
	w := &workload{fixed: fixedSize}
	maxSize := fixedSize
	if requestDist != "" {
		d, err := payload.ParseDist(requestDist, payload.Request)
		if err != nil {
			return nil, fmt.Errorf("payload distribution: %w", err)
		}
		w.request = d
		maxSize = d.Max()
	}
	if responseDist != "" {
		d, err := payload.ParseDist(responseDist, payload.Response)
		if err != nil {
			return nil, fmt.Errorf("response distribution: %w", err)
		}
		w.response = d
	}
	if maxSize < MinPayloadSize || maxSize > MaxPayloadSize {
		return nil, fmt.Errorf("payload size %d outside %d..%d bytes", maxSize, MinPayloadSize, MaxPayloadSize)
	}
	if w.response != nil && w.response.Max() > MaxPayloadSize {
		return nil, fmt.Errorf("response size %d exceeds %d bytes", w.response.Max(), MaxPayloadSize)
	}
	w.buf = payload.NewPayloadGenerator().Generate(maxSize)
	return w, nil
}

// next returns the payload to send and the response size to ask for; zero
// asks the server to echo the payload.
func (w *workload) next() ([]byte, int32) {
	var respSize int32
	if w.response != nil {
		respSize = int32(w.response.Size(rand.Float64()))
	}
	if w.request == nil {
		return w.buf[:w.fixed], respSize
	}
	return w.buf[:w.request.Size(rand.Float64())], respSize
}

// label names the payload in result file names: the fixed size or the
// request distribution, followed by the response distribution when set.
// Custom anchors are named "dist".
func (w *workload) label() string {
	name := func(d *payload.Dist) string {
		if d.String() == payload.PresetGoogleRPC2023 {
			return payload.PresetGoogleRPC2023
		}
		return "dist"
	}
	label := fmt.Sprint(w.fixed)
	if w.request != nil {
		label = name(w.request)
	}
	if w.response != nil {
		label += "-resp-" + name(w.response)
	}
	return label
}
