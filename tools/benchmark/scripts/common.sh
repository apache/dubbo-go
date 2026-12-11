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

# Helpers shared by the benchmark runner scripts. Source it after setting
# SERVER_CPUS / CLIENT_CPUS / SERVER_PROCS / CLIENT_PROCS if needed; it sets
# SERVER_PIN and CLIENT_PIN, the command prefixes that place each process.
# shellcheck disable=SC2034 # SERVER_PIN and CLIENT_PIN are read by the sourcing script

wait_for_port() {
    local port=$1 elapsed=0
    while [[ $elapsed -lt 30 ]]; do
        if nc -z 127.0.0.1 "$port" 2>/dev/null; then
            return 0
        fi
        sleep 1
        elapsed=$((elapsed + 1))
    done
    return 1
}

# split_cpus prints "<server cpus> <client cpus>": the CPUs this shell may use,
# grouped by physical core, the first half of the cores for the server and
# the rest for the client. With a single core, its threads are split.
split_cpus() {
    local allowed
    allowed=$(awk '/^Cpus_allowed_list/ {print $2}' /proc/self/status)
    lscpu -p=CPU,CORE | awk -F, -v allowed="$allowed" '
        BEGIN {
            n = split(allowed, parts, ",")
            for (i = 1; i <= n; i++) {
                if (split(parts[i], r, "-") == 2) { for (c = r[1] + 0; c <= r[2] + 0; c++) ok[c] = 1 }
                else ok[parts[i] + 0] = 1
            }
        }
        /^#/ { next }
        ok[$1 + 0] {
            if (!($2 in cpus)) order[++cores] = $2
            cpus[$2] = ($2 in cpus) ? cpus[$2] "," $1 : $1
        }
        END {
            if (cores >= 2) {
                half = int(cores / 2)
                for (i = 1; i <= cores; i++) {
                    if (i <= half) server = server (server == "" ? "" : ",") cpus[order[i]]
                    else client = client (client == "" ? "" : ",") cpus[order[i]]
                }
            } else if (cores == 1) {
                m = split(cpus[order[1]], t, ",")
                for (i = 1; i <= m; i++) {
                    if (i <= int(m / 2)) server = server (server == "" ? "" : ",") t[i]
                    else client = client (client == "" ? "" : ",") t[i]
                }
            }
            print server, client
        }'
}

SERVER_PIN=()
CLIENT_PIN=()
if command -v taskset >/dev/null 2>&1 && command -v lscpu >/dev/null 2>&1; then
    read -r DEFAULT_SERVER_CPUS DEFAULT_CLIENT_CPUS <<< "$(split_cpus)"
    SERVER_CPUS="${SERVER_CPUS:-$DEFAULT_SERVER_CPUS}"
    CLIENT_CPUS="${CLIENT_CPUS:-$DEFAULT_CLIENT_CPUS}"
    if [[ -n "$SERVER_CPUS" ]] && [[ -n "$CLIENT_CPUS" ]]; then
        SERVER_PIN=(taskset -c "$SERVER_CPUS")
        CLIENT_PIN=(taskset -c "$CLIENT_CPUS")
        echo "[INFO] Server on CPUs $SERVER_CPUS, client on CPUs $CLIENT_CPUS"
        lscpu -p=CPU,CORE | grep -v '^#' | sed 's/^/[INFO] cpu,core: /'
    else
        echo "[WARN] Too few CPUs to pin server and client apart" >&2
    fi
else
    echo "[WARN] taskset not found: server and client share all CPUs" >&2
    if [[ -n "${SERVER_PROCS:-}" ]]; then
        SERVER_PIN=(env GOMAXPROCS="$SERVER_PROCS")
    fi
    if [[ -n "${CLIENT_PROCS:-}" ]]; then
        CLIENT_PIN=(env GOMAXPROCS="$CLIENT_PROCS")
    fi
fi
