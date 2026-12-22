#!/bin/bash
#
# Licensed to the Apache Software Foundation (ASF) under one or more
# contributor license agreements.  See the NOTICE file distributed with
# this work for additional information regarding copyright ownership.
# The ASF licenses this file to You under the Apache License, Version 2.0
# (the "License"); you may not use this file except in compliance with
# the License.  You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.
#

# Go runtime and build knobs of run_matrix.sh and run_single.sh, set apart
# for the Go servers and the client. Unset knobs keep the Go defaults.
#
#   SERVER_GOGC, CLIENT_GOGC              GOGC of the Go servers / the client
#   SERVER_GOMEMLIMIT, CLIENT_GOMEMLIMIT  GOMEMLIMIT of the Go servers / the client
#   SERVER_PGO, CLIENT_PGO                CPU profile to build the Dubbo-Go
#                                         server / the client with (go build -pgo)
#
# Sourcing it sets SERVER_ENV and CLIENT_ENV, the command prefixes that pass
# the GC settings (empty when none is set), and SERVER_BUILD_FLAGS and
# CLIENT_BUILD_FLAGS, the go build flags. The client records both sides'
# settings in the env of each result.
# shellcheck disable=SC2034 # the arrays are read by the sourcing script

# go_env prints one VAR=value line per GC setting that is set.
go_env() {
    local gogc=$1 memlimit=$2
    if [[ -n "$gogc" ]]; then
        echo "GOGC=$gogc"
    fi
    if [[ -n "$memlimit" ]]; then
        echo "GOMEMLIMIT=$memlimit"
    fi
}

# pgo_flag prints the go build flag that applies a profile, with its path
# made absolute because the builds run in the module directories.
pgo_flag() {
    local profile=$1
    if [[ -z "$profile" ]]; then
        return 0
    fi
    if [[ ! -f "$profile" ]]; then
        echo "[ERROR] PGO profile $profile not found" >&2
        return 1
    fi
    local dir base
    dir=$(CDPATH="" cd -- "$(dirname -- "$profile")" >/dev/null && pwd) || return 1
    base=$(basename -- "$profile") || return 1
    printf '%s\n' "-pgo=$dir/$base"
}

SERVER_ENV=()
CLIENT_ENV=()
while IFS= read -r v; do SERVER_ENV+=("$v"); done < <(go_env "${SERVER_GOGC:-}" "${SERVER_GOMEMLIMIT:-}")
while IFS= read -r v; do CLIENT_ENV+=("$v"); done < <(go_env "${CLIENT_GOGC:-}" "${CLIENT_GOMEMLIMIT:-}")
if [[ ${#SERVER_ENV[@]} -gt 0 ]]; then
    SERVER_ENV=(env "${SERVER_ENV[@]}")
    echo "[INFO] Go servers run with ${SERVER_ENV[*]:1}"
fi
if [[ ${#CLIENT_ENV[@]} -gt 0 ]]; then
    CLIENT_ENV=(env "${CLIENT_ENV[@]}")
    echo "[INFO] Client runs with ${CLIENT_ENV[*]:1}"
fi

SERVER_BUILD_FLAGS=()
CLIENT_BUILD_FLAGS=()
flag=$(pgo_flag "${SERVER_PGO:-}") || exit 1
if [[ -n "$flag" ]]; then
    SERVER_BUILD_FLAGS=("$flag")
    echo "[INFO] Dubbo-Go server built with $flag"
fi
flag=$(pgo_flag "${CLIENT_PGO:-}") || exit 1
if [[ -n "$flag" ]]; then
    CLIENT_BUILD_FLAGS=("$flag")
    echo "[INFO] Client built with $flag"
fi
unset flag
