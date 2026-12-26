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
	"os"
	"os/exec"
	"strings"
	"testing"
)

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// matrixCase is one [CASE] line of a run_matrix.sh dry run.
type matrixCase struct {
	name, port, server string
}

// dryRunMatrix runs scripts/run_matrix.sh with DRY_RUN=1 and the given
// environment and returns its cases and its combined output.
func dryRunMatrix(t *testing.T, env ...string) ([]matrixCase, string, error) {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not found")
	}
	cmd := exec.Command("bash", "../scripts/run_matrix.sh")
	// Empty values take the defaults of the script; env overrides them.
	base := []string{"DRY_RUN=1", "FRAMEWORKS=", "SIZES=", "CONCURRENCIES=", "SERIALIZATION=", "COMPRESSION="}
	cmd.Env = append(append(os.Environ(), base...), env...)
	out, err := cmd.CombinedOutput()
	var cases []matrixCase
	for line := range strings.Lines(string(out)) {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "[CASE] ")
		if !ok {
			continue
		}
		fields := strings.SplitN(rest, " ", 3)
		require.Len(t, fields, 3, line)
		cases = append(cases, matrixCase{name: fields[0], port: fields[1], server: fields[2]})
	}
	return cases, string(out), err
}

func TestMatrixDefaultCases(t *testing.T) {
	cases, out, err := dryRunMatrix(t)
	require.NoError(t, err, out)
	// Four frameworks, four sizes and two concurrencies.
	require.Len(t, cases, 32, out)

	byName := map[string]matrixCase{}
	for _, c := range cases {
		byName[c.name] = c
		fw, _, _ := strings.Cut(c.name, "_")
		assert.True(t, validFrameworks[fw], "the client accepts %s", fw)
		assert.True(t, strings.HasSuffix(defaultAddr(fw), ":"+c.port), "%s listens where the client looks for it", fw)
	}
	grpc, grpcServer := byName["grpc_1024_protobuf_none_100_unary"], byName["grpc-server_1024_protobuf_none_100_unary"]
	assert.Equal(t, "server/grpc/benchmark-grpc --port 50051", grpc.server)
	assert.Equal(t, grpc.server, grpcServer.server, "grpc-server runs the gRPC-Go server of grpc unchanged")
	assert.Equal(t, grpc.port, grpcServer.port)

	// The frameworks take turns within each size and concurrency.
	var first []string
	for _, c := range cases[:4] {
		first = append(first, c.name)
	}
	assert.Equal(t, []string{
		"dubbo-go_128_protobuf_none_50_unary", "dubbo-java_128_protobuf_none_50_unary",
		"grpc_128_protobuf_none_50_unary", "grpc-server_128_protobuf_none_50_unary",
	}, first)
}

func TestMatrixSelectsFrameworks(t *testing.T) {
	cases, out, err := dryRunMatrix(t, "FRAMEWORKS=grpc grpc-server", "SIZES=128", "CONCURRENCIES=100")
	require.NoError(t, err, out)
	require.Equal(t, []matrixCase{
		{name: "grpc_128_protobuf_none_100_unary", port: "50051", server: "server/grpc/benchmark-grpc --port 50051"},
		{name: "grpc-server_128_protobuf_none_100_unary", port: "50051", server: "server/grpc/benchmark-grpc --port 50051"},
	}, cases)

	_, out, err = dryRunMatrix(t, "FRAMEWORKS=grpc bogus")
	require.Error(t, err)
	assert.Contains(t, out, "Unsupported framework: bogus")

	// Any value but 0 is a dry run.
	cases, out, err = dryRunMatrix(t, "DRY_RUN=true", "FRAMEWORKS=grpc", "SIZES=128", "CONCURRENCIES=100")
	require.NoError(t, err, out)
	require.Len(t, cases, 1)
}

func TestMatrixRejectsSerializationBeforeBuilding(t *testing.T) {
	for _, fw := range []string{"dubbo-java", "grpc-server"} {
		cases, out, err := dryRunMatrix(t, "FRAMEWORKS=dubbo-go "+fw, "SERIALIZATION=hessian2")
		require.Error(t, err, fw)
		assert.Contains(t, out, fw+" supports protobuf only, not SERIALIZATION=hessian2")
		assert.Empty(t, cases)
	}
	cases, out, err := dryRunMatrix(t, "FRAMEWORKS=dubbo-go", "SERIALIZATION=hessian2", "SIZES=128", "CONCURRENCIES=100")
	require.NoError(t, err, out)
	assert.Equal(t, []matrixCase{{
		name: "dubbo-go_128_hessian2_none_100_unary", port: "20000",
		server: "server/dubbo-go/benchmark-dubbo-go --serialization hessian2 --compression none --port 20000",
	}}, cases)
}

func TestDefaultAddr(t *testing.T) {
	assert.Equal(t, "127.0.0.1:20000", defaultAddr(FrameworkDubboGo))
	assert.Equal(t, "127.0.0.1:20001", defaultAddr(FrameworkDubboJava))
	assert.Equal(t, "127.0.0.1:50051", defaultAddr(FrameworkGRPC))
	assert.Equal(t, "127.0.0.1:50051", defaultAddr(FrameworkGRPCServer), "grpc-server drives the gRPC-Go server")
}
