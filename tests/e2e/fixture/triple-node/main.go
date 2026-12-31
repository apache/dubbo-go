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

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

import (
	"dubbo.apache.org/dubbo-go/v3"
	"dubbo.apache.org/dubbo-go/v3/common/constant"
	"dubbo.apache.org/dubbo-go/v3/graceful_shutdown"
	_ "dubbo.apache.org/dubbo-go/v3/imports"
	"dubbo.apache.org/dubbo-go/v3/metrics"
	"dubbo.apache.org/dubbo-go/v3/otel/trace"
	"dubbo.apache.org/dubbo-go/v3/protocol"
	"dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol"
	"dubbo.apache.org/dubbo-go/v3/qos"
	"dubbo.apache.org/dubbo-go/v3/registry"
	"dubbo.apache.org/dubbo-go/v3/server"
	"dubbo.apache.org/dubbo-go/v3/tests/e2e/harness"
	e2epb "dubbo.apache.org/dubbo-go/v3/tests/e2e/proto"
)

type nodeConfig struct {
	appName           string
	instanceID        string
	host              string
	port              int
	tag               string
	group             string
	version           string
	serialization     string
	token             string
	registryAddr      string
	registryGroup     string
	registryNamespace string
	registryType      string
	registryTTL       time.Duration
	qosPort           int
	metricsPort       int
	otlpEndpoint      string
	failCount         int64
	failCode          string
	defaultDelay      time.Duration
	shutdownTimeout   time.Duration
}

type EchoHandler struct {
	cfg       nodeConfig
	callCount atomic.Int64
}

func (h *EchoHandler) Echo(ctx context.Context, req *e2epb.EchoRequest) (*e2epb.EchoResponse, error) {
	n := h.callCount.Add(1)
	headers := extractE2EHeaders(ctx)

	if err := h.applyDelay(ctx, req.GetDelayMs(), headers); err != nil {
		return nil, err
	}
	if err := h.applyFault(n, req.GetErrorCode(), req.GetErrorMessage(), headers); err != nil {
		return nil, err
	}

	return h.buildResponse(ctx, req.GetMessage(), req.GetPayload(), headers, n), nil
}

func (h *EchoHandler) ClientStream(ctx context.Context, stream e2epb.EchoService_ClientStreamServer) (*e2epb.EchoResponse, error) {
	n := h.callCount.Add(1)
	var msgs []string
	for stream.Recv() {
		msgs = append(msgs, stream.Msg().GetMessage())
	}
	if err := stream.Err(); err != nil {
		return nil, err
	}
	return h.buildResponse(ctx, strings.Join(msgs, ","), nil, extractE2EHeaders(ctx), n), nil
}

func (h *EchoHandler) ServerStream(ctx context.Context, req *e2epb.EchoRequest, stream e2epb.EchoService_ServerStreamServer) error {
	n := h.callCount.Add(1)
	headers := extractE2EHeaders(ctx)
	count := req.GetRepeat()
	if count <= 0 {
		count = 1
	}
	for i := int32(0); i < count; i++ {
		if err := h.applyDelay(ctx, req.GetDelayMs(), headers); err != nil {
			return err
		}
		resp := h.buildResponse(ctx, fmt.Sprintf("%s#%d", req.GetMessage(), i), req.GetPayload(), headers, n)
		if err := stream.Send(resp); err != nil {
			return err
		}
	}
	return nil
}

func (h *EchoHandler) BidiStream(ctx context.Context, stream e2epb.EchoService_BidiStreamServer) error {
	headers := extractE2EHeaders(ctx)
	for {
		req, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		n := h.callCount.Add(1)
		if delayErr := h.applyDelay(ctx, req.GetDelayMs(), headers); delayErr != nil {
			return delayErr
		}
		resp := h.buildResponse(ctx, req.GetMessage(), req.GetPayload(), headers, n)
		if sendErr := stream.Send(resp); sendErr != nil {
			return sendErr
		}
	}
}

func (h *EchoHandler) applyDelay(ctx context.Context, reqDelayMs int64, headers map[string]string) error {
	delay := h.cfg.defaultDelay
	if reqDelayMs > 0 {
		delay = time.Duration(reqDelayMs) * time.Millisecond
	}
	if raw, ok := headers[harness.HeaderDelayMs]; ok && raw != "" {
		if parsed, err := strconv.ParseInt(raw, 10, 64); err == nil && parsed > 0 {
			delay = time.Duration(parsed) * time.Millisecond
		}
	}
	if delay <= 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (h *EchoHandler) applyFault(callNum int64, reqCode, reqMsg string, headers map[string]string) error {
	codeStr := reqCode
	msg := reqMsg
	if codeStr == "" {
		codeStr = headers[harness.HeaderStatusCode]
	}
	if msg == "" {
		msg = headers[harness.HeaderErrorMsg]
	}
	if codeStr == "" && h.cfg.failCount > 0 && callNum <= h.cfg.failCount {
		codeStr = h.cfg.failCode
		if codeStr == "" {
			codeStr = triple_protocol.CodeUnavailable.String()
		}
		msg = fmt.Sprintf("injected failure %d/%d from %s", callNum, h.cfg.failCount, h.cfg.instanceID)
	}
	if codeStr == "" {
		return nil
	}

	var code triple_protocol.Code
	if err := code.UnmarshalText([]byte(strings.ToLower(strings.TrimSpace(codeStr)))); err != nil {
		code = triple_protocol.CodeInternal
	}
	if msg == "" {
		msg = fmt.Sprintf("injected error (%s) from %s", code.String(), h.cfg.instanceID)
	}
	return triple_protocol.NewError(code, errors.New(msg))
}

func (h *EchoHandler) buildResponse(ctx context.Context, msg string, payload []byte, headers map[string]string, n int64) *e2epb.EchoResponse {
	var remainingMs int64
	if dl, ok := ctx.Deadline(); ok {
		remainingMs = time.Until(dl).Milliseconds()
		if remainingMs < 0 {
			remainingMs = 0
		}
	}
	return &e2epb.EchoResponse{
		Message:             msg,
		InstanceId:          h.cfg.instanceID,
		Tag:                 h.cfg.tag,
		Group:               h.cfg.group,
		Version:             h.cfg.version,
		Headers:             headers,
		RemainingDeadlineMs: remainingMs,
		Payload:             payload,
		CallCount:           n,
	}
}

func extractE2EHeaders(ctx context.Context) map[string]string {
	raw, ok := ctx.Value(constant.AttachmentKey).(map[string]any)
	if !ok || len(raw) == 0 {
		return nil
	}
	out := make(map[string]string)
	for k, v := range raw {
		lower := strings.ToLower(k)
		if !strings.HasPrefix(lower, harness.HeaderPrefix) {
			continue
		}
		switch val := v.(type) {
		case string:
			out[lower] = val
		case []string:
			if len(val) > 0 {
				out[lower] = val[0]
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func main() { //NOSONAR
	var cfg nodeConfig
	flag.StringVar(&cfg.appName, "app-name", "dubbo-e2e-triple-node", "application name")
	flag.StringVar(&cfg.instanceID, "instance-id", "triple-node-1", "unique instance identifier returned in EchoResponse")
	flag.StringVar(&cfg.host, "host", "127.0.0.1", "bind host")
	flag.IntVar(&cfg.port, "port", 20000, "triple listen port")
	flag.StringVar(&cfg.tag, "tag", "", "provider routing tag")
	flag.StringVar(&cfg.group, "group", "", "service group")
	flag.StringVar(&cfg.version, "version", "", "service version")
	flag.StringVar(&cfg.serialization, "serialization", constant.ProtobufSerialization, "wire serialization (protobuf/json/hessian2)")
	flag.StringVar(&cfg.token, "token", "", "optional token filter secret")
	flag.StringVar(&cfg.registryAddr, "registry", "", "optional registry URL (e.g. zookeeper://127.0.0.1:2181)")
	flag.StringVar(&cfg.registryGroup, "registry-group", "", "optional registry group")
	flag.StringVar(&cfg.registryNamespace, "registry-namespace", "", "optional registry namespace")
	flag.StringVar(&cfg.registryType, "registry-type", "", "optional registry type (service/interface/all)")
	flag.DurationVar(&cfg.registryTTL, "registry-ttl", 0, "optional registry lease TTL")
	flag.IntVar(&cfg.qosPort, "qos-port", 0, "enable QoS HTTP server on this port when > 0")
	flag.IntVar(&cfg.metricsPort, "metrics-port", 0, "enable Prometheus metrics exporter on this port when > 0")
	flag.StringVar(&cfg.otlpEndpoint, "otlp-endpoint", "", "enable OTLP HTTP trace exporter to host:port when non-empty")
	flag.Int64Var(&cfg.failCount, "fail-count", 0, "inject failures for the first N calls")
	flag.StringVar(&cfg.failCode, "fail-code", triple_protocol.CodeUnavailable.String(), "Triple status code for --fail-count")
	flag.DurationVar(&cfg.defaultDelay, "default-delay", 0, "default response delay")
	flag.DurationVar(&cfg.shutdownTimeout, "shutdown-timeout", 10*time.Second, "graceful shutdown timeout")
	flag.Parse()

	insOpts := []dubbo.InstanceOption{
		dubbo.WithName(cfg.appName),
		dubbo.WithProtocol(
			protocol.WithTriple(),
			protocol.WithIp(cfg.host),
			protocol.WithPort(cfg.port),
		),
		dubbo.WithShutdown(
			graceful_shutdown.WithTimeout(cfg.shutdownTimeout),
			graceful_shutdown.WithStepTimeout(cfg.shutdownTimeout),
			graceful_shutdown.WithNotifyTimeout(time.Second),
			graceful_shutdown.WithConsumerUpdateWaitTime(0),
			graceful_shutdown.WithOfflineRequestWindowTimeout(0),
		),
	}

	if cfg.tag != "" {
		insOpts = append(insOpts, dubbo.WithTag(cfg.tag))
	}
	if cfg.registryAddr != "" {
		regOpts := []registry.Option{registry.WithAddress(cfg.registryAddr)}
		if cfg.registryGroup != "" {
			regOpts = append(regOpts, registry.WithGroup(cfg.registryGroup))
		}
		if cfg.registryNamespace != "" {
			regOpts = append(regOpts, registry.WithNamespace(cfg.registryNamespace))
		}
		if cfg.registryTTL > 0 {
			regOpts = append(regOpts, registry.WithTTL(cfg.registryTTL))
		}
		switch cfg.registryType {
		case constant.RegistryTypeInterface:
			regOpts = append(regOpts, registry.WithRegisterInterface())
		case constant.RegistryTypeService:
			regOpts = append(regOpts, registry.WithRegisterService())
		case constant.RegistryTypeAll:
			regOpts = append(regOpts, registry.WithRegisterServiceAndInterface())
		}
		insOpts = append(insOpts, dubbo.WithRegistry(regOpts...))
	}
	if cfg.qosPort > 0 {
		insOpts = append(insOpts, dubbo.WithQos(
			qos.WithEnabled(),
			qos.WithHost(cfg.host),
			qos.WithPort(cfg.qosPort),
			qos.WithCheck(),
		))
	}
	if cfg.metricsPort > 0 {
		insOpts = append(insOpts, dubbo.WithMetrics(
			metrics.WithEnabled(),
			metrics.WithPrometheus(),
			metrics.WithPrometheusExporterEnabled(),
			metrics.WithHistogramEnabled(),
			metrics.WithPort(cfg.metricsPort),
		))
	}
	if cfg.otlpEndpoint != "" {
		insOpts = append(insOpts, dubbo.WithTracing(
			trace.WithEnabled(),
			trace.WithOtlpHttpExporter(),
			trace.WithEndpoint(cfg.otlpEndpoint),
			trace.WithInsecure(),
			trace.WithW3cPropagator(),
			trace.WithAlwaysMode(),
		))
	}

	ins, err := dubbo.NewInstance(insOpts...)
	if err != nil {
		log.Fatalf("create dubbo instance: %v", err)
	}

	var srvOpts []server.ServerOption
	if cfg.registryAddr == "" {
		srvOpts = append(srvOpts, server.WithServerNotRegister())
	}
	if cfg.token != "" {
		srvOpts = append(srvOpts, server.WithServerToken(cfg.token), server.WithServerFilter(constant.TokenFilterKey))
	}

	srv, err := ins.NewServer(srvOpts...)
	if err != nil {
		log.Fatalf("create dubbo server: %v", err)
	}

	var svcOpts []server.ServiceOption
	if cfg.group != "" {
		svcOpts = append(svcOpts, server.WithGroup(cfg.group))
	}
	if cfg.version != "" {
		svcOpts = append(svcOpts, server.WithVersion(cfg.version))
	}
	if cfg.serialization != "" {
		svcOpts = append(svcOpts, server.WithSerialization(cfg.serialization))
	}

	if err := e2epb.RegisterEchoServiceHandler(srv, &EchoHandler{cfg: cfg}, svcOpts...); err != nil {
		log.Fatalf("register EchoService handler: %v", err)
	}

	if err := srv.Serve(); err != nil {
		log.Fatalf("serve triple node: %v", err)
	}
}
