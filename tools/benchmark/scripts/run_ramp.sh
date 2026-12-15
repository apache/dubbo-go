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

# Runs an open-loop ramp against one server, finds the knee and profiles the
# knee and the step before it. On Linux the server and the client are pinned
# with taskset to separate physical cores (SMT siblings stay on one side), so
# they do not compete for cores.
#
# Usage: run_ramp.sh [framework] [ramp] [extra client flags...]
#   framework  dubbo-go (default) / grpc
#   ramp       a,b,c or start:stop:step (default 2000:40000:2000)
#
# Environment:
#   SERVER_CPUS  CPU list for the server (default: the first half of the
#                physical cores this shell may use, with their SMT siblings)
#   CLIENT_CPUS  CPU list for the client (default: the other half)
#   SERVER_PROCS, CLIENT_PROCS  without taskset (macOS), GOMAXPROCS of each
#                process; this caps the cores Go uses but shares the CPUs
#   STEP_WARMUP  warmup per step (default 3s)
#   STEP_DURATION measurement per step (default 15s)
#   PPROF_ADDR   server pprof address (default 127.0.0.1:6060)

set -euo pipefail

BASE_DIR=$(cd "$(dirname "$0")/.." && pwd)
LOG_DIR="$BASE_DIR/logs"
DATA_DIR="$BASE_DIR/data"
PROFILE_DIR="$BASE_DIR/profiles"
mkdir -p "$LOG_DIR" "$DATA_DIR" "$PROFILE_DIR"

FRAMEWORK="${1:-dubbo-go}"
RAMP="${2:-2000:40000:2000}"
shift $(( $# > 2 ? 2 : $# ))
STEP_WARMUP="${STEP_WARMUP:-3s}"
STEP_DURATION="${STEP_DURATION:-15s}"
PPROF_ADDR="${PPROF_ADDR:-127.0.0.1:6060}"

SERVER_PID=""
cleanup() {
    if [[ -n "$SERVER_PID" ]] && kill -0 "$SERVER_PID" 2>/dev/null; then
        kill "$SERVER_PID" 2>/dev/null || true
        sleep 1
        kill -9 "$SERVER_PID" 2>/dev/null || true
    fi
}
trap cleanup EXIT INT TERM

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

echo "[INFO] Building..."
case "$FRAMEWORK" in
    dubbo-go)
        (cd "$BASE_DIR/server/dubbo-go" && go build -o benchmark-dubbo-go .)
        SERVER_CMD=("$BASE_DIR/server/dubbo-go/benchmark-dubbo-go" --port 20000 --pprof "$PPROF_ADDR")
        SERVER_PORT=20000
        ;;
    grpc)
        (cd "$BASE_DIR/server/grpc" && go build -o benchmark-grpc .)
        SERVER_CMD=("$BASE_DIR/server/grpc/benchmark-grpc" --port 50051 --pprof "$PPROF_ADDR")
        SERVER_PORT=50051
        ;;
    *)
        echo "[ERROR] Unsupported framework for ramp: $FRAMEWORK (dubbo-go, grpc)" >&2
        exit 1
        ;;
esac
(cd "$BASE_DIR/client" && go build -o benchmark-client .)

PPROF_PORT="${PPROF_ADDR##*:}"
for port in "$SERVER_PORT" "$PPROF_PORT"; do
    if nc -z 127.0.0.1 "$port" 2>/dev/null; then
        echo "[ERROR] Port $port is already in use; stop the process holding it first" >&2
        exit 1
    fi
done

LOG_FILE="$LOG_DIR/${FRAMEWORK}_ramp"
echo "[INFO] Starting server..."
${SERVER_PIN[@]+"${SERVER_PIN[@]}"} "${SERVER_CMD[@]}" > "$LOG_FILE.server.log" 2>&1 &
SERVER_PID=$!
if ! wait_for_port "$SERVER_PORT" || ! kill -0 "$SERVER_PID" 2>/dev/null; then
    echo "[ERROR] Server failed to start, see $LOG_FILE.server.log" >&2
    exit 1
fi

echo "[INFO] Running ramp $RAMP..."
${CLIENT_PIN[@]+"${CLIENT_PIN[@]}"} "$BASE_DIR/client/benchmark-client" \
    --framework "$FRAMEWORK" \
    --load ramp \
    --ramp "$RAMP" \
    --warmup "$STEP_WARMUP" \
    --duration "$STEP_DURATION" \
    --pid "$SERVER_PID" \
    --server-pprof "$PPROF_ADDR" \
    --profile-dir "$PROFILE_DIR" \
    --output "$DATA_DIR" \
    "$@" 2>&1 | tee -i "$LOG_FILE.log"

echo "[INFO] Results in $DATA_DIR, profiles in $PROFILE_DIR"
echo "[INFO] Inspect a profile with: go tool pprof -top $PROFILE_DIR/<file>.cpu.pprof"
