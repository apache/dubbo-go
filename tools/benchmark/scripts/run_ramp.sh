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
#   framework  dubbo-go (default) / grpc / grpc-server (the gRPC-Go server
#              driven by the Dubbo-Go client)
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
trap cleanup EXIT
trap 'exit 130' INT TERM

# shellcheck source=SCRIPTDIR/common.sh
source "$(dirname "$0")/common.sh"

echo "[INFO] Building..."
case "$FRAMEWORK" in
    dubbo-go)
        (cd "$BASE_DIR/server/dubbo-go" && go build -o benchmark-dubbo-go .)
        SERVER_CMD=("$BASE_DIR/server/dubbo-go/benchmark-dubbo-go" --port 20000 --pprof "$PPROF_ADDR")
        SERVER_PORT=20000
        ;;
    grpc | grpc-server)
        (cd "$BASE_DIR/server/grpc" && go build -o benchmark-grpc .)
        SERVER_CMD=("$BASE_DIR/server/grpc/benchmark-grpc" --port 50051 --pprof "$PPROF_ADDR")
        SERVER_PORT=50051
        ;;
    *)
        echo "[ERROR] Unsupported framework for ramp: $FRAMEWORK (dubbo-go, grpc, grpc-server)" >&2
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
