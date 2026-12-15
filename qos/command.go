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

package qos

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
)

import (
	"github.com/dubbogo/gost/log/logger"
)

// Command is a QoS command, reached over HTTP as /<Name>.
type Command struct {
	// Name is the command name used in the URL path.
	Name string
	// Summary is the one-line description that help lists.
	Summary string
	// Example holds usage lines that "help <name>" shows.
	Example []string
	// Level is the permission level a caller needs: PUBLIC, PROTECTED or
	// PRIVATE. The zero value means PROTECTED, the default of Dubbo Java's
	// commands.
	Level PermissionLevel
	// Run executes the command. An error is answered with status 500 and the
	// error text, so the caller sees that text.
	Run func(ctx context.Context, req *Request) (Result, error)
}

// Request is one call of a command.
type Request struct {
	// Args are the arguments decoded from the request.
	Args []string
	// RemoteAddr is the caller's network address.
	RemoteAddr string
	// Application is the name of the application of the server or client
	// that started QoS; one process serves one application.
	Application string
}

// Result is what a command answers.
type Result struct {
	// Status is the HTTP status, from 200 to 999; 0 means 200. Any other value
	// is a command error and answers 500.
	Status int
	// Body is sent as text/plain.
	Body string
}

var (
	commandsMu sync.RWMutex
	commands   = make(map[string]Command)
)

// RegisterCommand adds a command, replacing any command with the same name.
// Extensions use it to add their own commands.
func RegisterCommand(cmd Command) error {
	if cmd.Name == "" || strings.Contains(cmd.Name, "/") {
		return fmt.Errorf("invalid QoS command name %q", cmd.Name)
	}
	if cmd.Run == nil {
		return fmt.Errorf("QoS command %q has no Run function", cmd.Name)
	}
	switch cmd.Level {
	case 0:
		cmd.Level = PermissionProtected
	case PermissionPublic, PermissionProtected, PermissionPrivate:
	default:
		return fmt.Errorf("QoS command %q has invalid level %s", cmd.Name, cmd.Level)
	}
	commandsMu.Lock()
	defer commandsMu.Unlock()
	if _, exists := commands[cmd.Name]; exists {
		logger.Warnf("[QoS] command %q is registered again and replaces the earlier one", cmd.Name)
	}
	commands[cmd.Name] = cmd
	return nil
}

func lookupCommand(name string) (Command, bool) {
	commandsMu.RLock()
	defer commandsMu.RUnlock()
	cmd, ok := commands[name]
	return cmd, ok
}

func listCommands() []Command {
	commandsMu.RLock()
	list := make([]Command, 0, len(commands))
	for _, cmd := range commands {
		list = append(list, cmd)
	}
	commandsMu.RUnlock()
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	return list
}
