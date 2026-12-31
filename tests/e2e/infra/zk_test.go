//go:build e2e_zk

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

package infra_test

import (
	"testing"
	"time"
)

import (
	"github.com/stretchr/testify/require"
)

import (
	"dubbo.apache.org/dubbo-go/v3/tests/e2e/harness"
)

// TestZookeeperInfraReady verifies that the ZooKeeper E2E environment is reachable.
// Full registry, dynamic topology, metadata report, and config-center E2E suites belong here.
func TestZookeeperInfraReady(t *testing.T) {
	addr := harness.InfraAddr("E2E_ZK_ADDR", "127.0.0.1:2181")
	harness.WaitTCP(t, addr, 30*time.Second)
	require.NotEmpty(t, harness.UniqueNamespace(t, "zk"))
}
