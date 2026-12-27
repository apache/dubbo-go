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

# Runs the AI streaming scenario against one server: first closed-loop
# Generate streams at increasing concurrency, then a fixed concurrency next to
# a slow client that stops reading its streams. For dubbo-go each slow-client
# count runs with and without a stream send timeout on the server. Pinning
# follows run_ramp.sh; the slow client shares the client's CPUs.
#
# Usage: run_stream.sh [framework] [extra client flags...]
#   framework  dubbo-go (default) / grpc
#
# Environment:
#   SWEEP          concurrency levels of the first part, empty to skip it
#                  (default "50 200 800")
#   CONCURRENCY    concurrent normal streams next to the slow client (default 50)
#   WARMUP         warmup of each run (default 5s)
#   DURATION       measurement of each run (default 30s)
#   SLOW_STREAMS   slow-client stream counts to run (default "0 200")
#   SLOW_HOLD      how long a slow stream stays unread (default 20s)
#   SEND_TIMEOUTS  server stream send timeouts for dubbo-go, 0 for none
#                  (default "0 5s"); grpc runs without one
#   TIMELINE       server sampling interval (default 1s)
#   SERVER_CPUS, CLIENT_CPUS, SERVER_PROCS, CLIENT_PROCS, PPROF_ADDR as in
#                  run_ramp.sh

set -euo pipefail

BASE_DIR=$(cd "$(dirname "$0")/.." && pwd)
LOG_DIR="$BASE_DIR/logs"
DATA_DIR="$BASE_DIR/data"
mkdir -p "$LOG_DIR" "$DATA_DIR"

FRAMEWORK="${1:-dubbo-go}"
shift $(( $# > 1 ? 1 : $# ))
SWEEP="${SWEEP-50 200 800}"
CONCURRENCY="${CONCURRENCY:-50}"
WARMUP="${WARMUP:-5s}"
DURATION="${DURATION:-30s}"
SLOW_STREAMS="${SLOW_STREAMS:-0 200}"
SLOW_HOLD="${SLOW_HOLD:-20s}"
SEND_TIMEOUTS="${SEND_TIMEOUTS:-0 5s}"
TIMELINE="${TIMELINE:-1s}"
PPROF_ADDR="${PPROF_ADDR:-127.0.0.1:6060}"

SERVER_PID=""
SLOW_PID=""
stop_pid() {
    local pid=$1
    if [[ -n "$pid" ]] && kill -0 "$pid" 2>/dev/null; then
        kill "$pid" 2>/dev/null || true
        for _ in 1 2 3 4 5 6 7 8 9 10; do
            kill -0 "$pid" 2>/dev/null || return 0
            sleep 1
        done
        kill -9 "$pid" 2>/dev/null || true
    fi
}
cleanup() {
    stop_pid "$SLOW_PID"
    stop_pid "$SERVER_PID"
}
# A signal ends the whole matrix; the EXIT trap then stops what is running.
trap cleanup EXIT
trap 'exit 130' INT TERM

# shellcheck source=SCRIPTDIR/common.sh
source "$(dirname "$0")/common.sh"

echo "[INFO] Building..."
case "$FRAMEWORK" in
    dubbo-go)
        (cd "$BASE_DIR/server/dubbo-go" && go build -o benchmark-dubbo-go .)
        SERVER_BIN="$BASE_DIR/server/dubbo-go/benchmark-dubbo-go"
        SERVER_PORT=20000
        ;;
    grpc)
        (cd "$BASE_DIR/server/grpc" && go build -o benchmark-grpc .)
        SERVER_BIN="$BASE_DIR/server/grpc/benchmark-grpc"
        SERVER_PORT=50051
        SEND_TIMEOUTS=0
        ;;
    *)
        echo "[ERROR] Unsupported framework for streaming: $FRAMEWORK (dubbo-go, grpc)" >&2
        exit 1
        ;;
esac
(cd "$BASE_DIR/client" && go build -o benchmark-client .)
(cd "$BASE_DIR/slowclient" && go build -o benchmark-slowclient .)

PPROF_PORT="${PPROF_ADDR##*:}"
port_free() {
    local port
    for port in "$SERVER_PORT" "$PPROF_PORT"; do
        if nc -z 127.0.0.1 "$port" 2>/dev/null; then
            return 1
        fi
    done
}
if ! port_free; then
    echo "[ERROR] Port $SERVER_PORT or $PPROF_PORT is already in use; stop the process holding it first" >&2
    exit 1
fi

# run_one NAME CONCURRENCY SLOW_STREAMS SEND_TIMEOUT [client flags...]
run_one() {
    local name=$1 concurrency=$2 slow=$3 timeout=$4
    shift 4
    local log="$LOG_DIR/$name"
    local server_args=(--port "$SERVER_PORT" --pprof "$PPROF_ADDR")
    if [[ "$timeout" != 0 ]]; then
        server_args+=(--stream-send-timeout "$timeout")
    fi

    echo "[INFO] $name: starting server..."
    ${SERVER_PIN[@]+"${SERVER_PIN[@]}"} "$SERVER_BIN" "${server_args[@]}" > "$log.server.log" 2>&1 &
    SERVER_PID=$!
    if ! wait_for_port "$SERVER_PORT" || ! kill -0 "$SERVER_PID" 2>/dev/null; then
        echo "[ERROR] Server failed to start, see $log.server.log" >&2
        exit 1
    fi

    if [[ "$slow" -gt 0 ]]; then
        local conns=$(( (slow + 99) / 100 ))
        echo "[INFO] $name: starting $slow slow streams over $conns connections..."
        ${CLIENT_PIN[@]+"${CLIENT_PIN[@]}"} "$BASE_DIR/slowclient/benchmark-slowclient" \
            --addr "127.0.0.1:$SERVER_PORT" \
            --streams "$slow" \
            --conns "$conns" \
            --hold "$SLOW_HOLD" \
            --report "$DATA_DIR/$name.slowclient.json" > "$log.slowclient.log" 2>&1 &
        SLOW_PID=$!
        sleep 1
        if ! kill -0 "$SLOW_PID" 2>/dev/null; then
            echo "[ERROR] Slow client exited, see $log.slowclient.log" >&2
            exit 1
        fi
    fi

    echo "[INFO] $name: running $concurrency normal streams..."
    ${CLIENT_PIN[@]+"${CLIENT_PIN[@]}"} "$BASE_DIR/client/benchmark-client" \
        --framework "$FRAMEWORK" \
        --addr "127.0.0.1:$SERVER_PORT" \
        --mode generate \
        --load closed \
        --concurrency "$concurrency" \
        --warmup "$WARMUP" \
        --duration "$DURATION" \
        --pid "$SERVER_PID" \
        --server-pprof "$PPROF_ADDR" \
        --timeline "$TIMELINE" \
        --name "$name" \
        --output "$DATA_DIR" \
        "$@" 2>&1 | tee -i "$log.log"

    stop_pid "$SLOW_PID"
    SLOW_PID=""
    stop_pid "$SERVER_PID"
    SERVER_PID=""
    for _ in $(seq 1 30); do
        port_free && break
        sleep 1
    done
}

for concurrency in $SWEEP; do
    run_one "${FRAMEWORK}_generate_c${concurrency}" "$concurrency" 0 0 "$@"
done

# slow0 with no timeout repeats a sweep run when CONCURRENCY is in SWEEP; it
# is the control of the slow-client runs, taken right before them.
for slow in $SLOW_STREAMS; do
    for timeout in $SEND_TIMEOUTS; do
        run_one "${FRAMEWORK}_generate_c${CONCURRENCY}_slow${slow}_timeout${timeout}" "$CONCURRENCY" "$slow" "$timeout" "$@"
    done
done

echo "[INFO] Results in $DATA_DIR"
