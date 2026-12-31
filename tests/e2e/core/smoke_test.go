//go:build e2e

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

package core_test

import (
	"context"
	"fmt"
	"strconv"
	"testing"
	"time"
)

import (
	"dubbo.apache.org/dubbo-go/v3/client"
	_ "dubbo.apache.org/dubbo-go/v3/imports"
	"dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol"

	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/tests/e2e/harness"
	e2epb "dubbo.apache.org/dubbo-go/v3/tests/e2e/proto"
)

// TestHarnessSmoke verifies that the E2E harness builds fixtures once, launches an
// isolated provider subprocess on an ephemeral port, performs a real Triple RPC,
// and exercises deterministic fault injection.
func TestHarnessSmoke(t *testing.T) {
	port := harness.AllocPort(t)
	addr := fmt.Sprintf("127.0.0.1:%d", port)

	node := harness.StartNode(t, harness.NodeSpec{
		Name:    "triple-smoke-1",
		BinPath: tripleNodeBin,
		Args: []string{
			"--instance-id=smoke-provider-1",
			"--port=" + strconv.Itoa(port),
			"--tag=canary",
		},
	})
	node.WaitTCPReady(t, addr, 15*time.Second)

	cli, err := client.NewClient(
		client.WithClientURL("tri://" + addr),
	)
	require.NoError(t, err)

	svc, err := e2epb.NewEchoService(cli)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	resp, err := svc.Echo(ctx, &e2epb.EchoRequest{Message: "hello-e2e"})
	require.NoError(t, err)
	require.Equal(t, "hello-e2e", resp.GetMessage())
	require.Equal(t, "smoke-provider-1", resp.GetInstanceId())
	require.Equal(t, "canary", resp.GetTag())
	require.Equal(t, int64(1), resp.GetCallCount())

	errCtx := harness.WithInjectedError(ctx, triple_protocol.CodeInvalidArgument.String(), "bad-input")
	_, err = svc.Echo(errCtx, &e2epb.EchoRequest{Message: "should-fail"})
	require.Error(t, err)
	require.Equal(t, triple_protocol.CodeInvalidArgument, triple_protocol.CodeOf(err))
}
