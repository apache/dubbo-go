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
	"flag"
	"fmt"
	"log"
)

import (
	"dubbo.apache.org/dubbo-go/v3"
	_ "dubbo.apache.org/dubbo-go/v3/imports"
	"dubbo.apache.org/dubbo-go/v3/protocol"
	"dubbo.apache.org/dubbo-go/v3/server"
)

// LegacyEchoProvider is a minimal Hessian2/Dubbo2 service kept separate from triple-node
// so legacy protocol E2E tests do not bloat the primary Triple fixture.
type LegacyEchoProvider struct {
	instanceID string
}

func (p *LegacyEchoProvider) Echo(_ context.Context, msg string) (string, error) {
	return fmt.Sprintf("%s:%s", p.instanceID, msg), nil
}

func (*LegacyEchoProvider) Reference() string {
	return "dubbo.e2e.v1.LegacyEchoService"
}

func main() {
	var (
		appName    string
		instanceID string
		host       string
		port       int
		group      string
		version    string
	)
	flag.StringVar(&appName, "app-name", "dubbo-e2e-legacy-node", "application name")
	flag.StringVar(&instanceID, "instance-id", "legacy-node-1", "unique instance identifier")
	flag.StringVar(&host, "host", "127.0.0.1", "bind host")
	flag.IntVar(&port, "port", 20001, "dubbo protocol listen port")
	flag.StringVar(&group, "group", "", "service group")
	flag.StringVar(&version, "version", "", "service version")
	flag.Parse()

	ins, err := dubbo.NewInstance(
		dubbo.WithName(appName),
		dubbo.WithProtocol(
			protocol.WithDubbo(),
			protocol.WithIp(host),
			protocol.WithPort(port),
		),
	)
	if err != nil {
		log.Fatalf("create dubbo instance: %v", err)
	}

	srv, err := ins.NewServer(server.WithServerNotRegister())
	if err != nil {
		log.Fatalf("create dubbo server: %v", err)
	}

	svcOpts := []server.ServiceOption{server.WithNotRegister()}
	if group != "" {
		svcOpts = append(svcOpts, server.WithGroup(group))
	}
	if version != "" {
		svcOpts = append(svcOpts, server.WithVersion(version))
	}

	if err := srv.RegisterService(&LegacyEchoProvider{instanceID: instanceID}, svcOpts...); err != nil {
		log.Fatalf("register legacy service: %v", err)
	}

	if err := srv.Serve(); err != nil {
		log.Fatalf("serve legacy node: %v", err)
	}
}
