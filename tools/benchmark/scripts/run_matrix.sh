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

# Runs the closed-loop unary matrix of the benchmark report: every payload
# size and concurrency against every framework, the servers one after another.
# The frameworks take turns within each size and concurrency, so a drift of
# the machine reaches all of them alike. Pinning follows run_ramp.sh.
#
# Usage: run_matrix.sh [extra client flags...]
#
# Extra client flags go to every case. They must leave the matrix dimensions
# (framework, payload, concurrency, serialization, compression, load mode)
# alone: the result names are built from the variables below.
#
# A framework names the server; the Dubbo-Go Triple client drives every
# server but the one of grpc, which runs the gRPC-Go client. grpc-server is
# the gRPC-Go server of grpc driven by the Dubbo-Go client on the gRPC wire,
# so grpc-server against grpc isolates the client and dubbo-go against
# grpc-server the server.
#
# Environment:
#   FRAMEWORKS     frameworks to run (default "dubbo-go dubbo-java grpc grpc-server")
#   SIZES          payload sizes in bytes (default "128 1024 16384 1048576")
#   CONCURRENCIES  closed-loop concurrency levels (default "50 100")
#   SERIALIZATION  serialization of dubbo-go (default protobuf); dubbo-java
#                  and grpc-server take protobuf only
#   COMPRESSION    compression of dubbo-go (default none)
#   WARMUP         warmup of each case (default 15s)
#   DURATION       measurement of each case (default 30s)
#   SERVER_CPUS, CLIENT_CPUS, SERVER_PROCS, CLIENT_PROCS as in run_ramp.sh
#   SERVER_GOGC, SERVER_GOMEMLIMIT, SERVER_PGO, CLIENT_GOGC, CLIENT_GOMEMLIMIT,
#   CLIENT_PGO     Go runtime and build knobs, see tuning.sh
#   DRY_RUN        set to anything but 0 to print each case (result name,
#                  port, server command) on a [CASE] line and exit without
#                  running them
#
# A case fails when its server or client fails, when the client writes no
# result or when no call succeeded; it is logged and skipped, and the script
# exits non-zero after the matrix. A case where only some calls failed, or
# that a signal cut short, is a warning: its result stays for the report.

set -euo pipefail

BASE_DIR=$(cd "$(dirname "$0")/.." && pwd)
LOG_DIR="$BASE_DIR/logs"
DATA_DIR="$BASE_DIR/data"

FRAMEWORKS="${FRAMEWORKS:-dubbo-go dubbo-java grpc grpc-server}"
SIZES="${SIZES:-128 1024 16384 1048576}"
CONCURRENCIES="${CONCURRENCIES:-50 100}"
SERIALIZATION="${SERIALIZATION:-protobuf}"
COMPRESSION="${COMPRESSION:-none}"
WARMUP="${WARMUP:-15s}"
DURATION="${DURATION:-30s}"

SERVER_PID=""
stop_server() {
    if [[ -n "$SERVER_PID" ]] && kill -0 "$SERVER_PID" 2>/dev/null; then
        kill "$SERVER_PID" 2>/dev/null || true
        for _ in 1 2 3 4 5 6 7 8 9 10; do
            kill -0 "$SERVER_PID" 2>/dev/null || break
            sleep 1
        done
        kill -9 "$SERVER_PID" 2>/dev/null || true
    fi
    SERVER_PID=""
}
trap stop_server EXIT
trap 'exit 130' INT TERM

# shellcheck source=SCRIPTDIR/common.sh
source "$(dirname "$0")/common.sh"
# shellcheck source=SCRIPTDIR/tuning.sh
source "$(dirname "$0")/tuning.sh"

# cpu_count prints how many CPUs a list such as 0,2-3 names.
cpu_count() {
    local cpus=$1
    awk -F, '{
        n = 0
        for (i = 1; i <= NF; i++) {
            if (split($i, r, "-") == 2) n += r[2] - r[1] + 1
            else n++
        }
        print n
    }' <<< "$cpus"
}

# The client cannot ask the Dubbo-Java server for its GOMAXPROCS, so every
# server gets the same CPU allotment for the bottleneck verdict.
SERVER_CPU_ARGS=()
if [[ ${#SERVER_PIN[@]} -gt 0 ]] && [[ -n "${SERVER_CPUS:-}" ]]; then
    SERVER_CPU_ARGS=(--server-cpus "$(cpu_count "$SERVER_CPUS")")
elif [[ -n "${SERVER_PROCS:-}" ]]; then
    SERVER_CPU_ARGS=(--server-cpus "$SERVER_PROCS")
fi

unsupported() {
    echo "[ERROR] Unsupported framework: $1 (dubbo-go, dubbo-java, grpc, grpc-server)" >&2
    exit 1
}

port_of() {
    case "$1" in
        dubbo-go) echo 20000 ;;
        grpc | grpc-server) echo 50051 ;;
        dubbo-java) echo 20001 ;;
        *) unsupported "$1" ;;
    esac
}

# server_cmd sets SERVER_CMD to the command that starts the server of a
# framework on its port.
server_cmd() {
    local framework=$1 port
    port=$(port_of "$framework")
    case "$framework" in
        dubbo-go)
            SERVER_CMD=("$BASE_DIR/server/dubbo-go/benchmark-dubbo-go" --serialization "$SERIALIZATION" --compression "$COMPRESSION" --port "$port")
            ;;
        grpc | grpc-server)
            SERVER_CMD=("$BASE_DIR/server/grpc/benchmark-grpc" --port "$port")
            ;;
        dubbo-java)
            SERVER_CMD=(java -jar "$BASE_DIR/server/dubbo-java/target/benchmark-dubbo-java.jar")
            ;;
    esac
}

for framework in $FRAMEWORKS; do
    port_of "$framework" > /dev/null
    case "$framework" in
        dubbo-java | grpc-server)
            if [[ "$SERIALIZATION" != protobuf ]]; then
                echo "[ERROR] $framework supports protobuf only, not SERIALIZATION=$SERIALIZATION" >&2
                exit 1
            fi
            ;;
    esac
done

if [[ -n "${DRY_RUN:-}" && "$DRY_RUN" != 0 ]]; then
    for size in $SIZES; do
        for concurrency in $CONCURRENCIES; do
            for framework in $FRAMEWORKS; do
                server_cmd "$framework"
                echo "[CASE] ${framework}_${size}_${SERIALIZATION}_${COMPRESSION}_${concurrency}_unary $(port_of "$framework") ${SERVER_CMD[*]#"$BASE_DIR/"}"
            done
        done
    done
    exit 0
fi

mkdir -p "$LOG_DIR" "$DATA_DIR"
echo "[INFO] Building..."
for framework in $FRAMEWORKS; do
    case "$framework" in
        dubbo-go)
            (cd "$BASE_DIR/server/dubbo-go" && go build ${SERVER_BUILD_FLAGS[@]+"${SERVER_BUILD_FLAGS[@]}"} -o benchmark-dubbo-go .)
            ;;
        grpc | grpc-server)
            (cd "$BASE_DIR/server/grpc" && go build -o benchmark-grpc .)
            ;;
        dubbo-java)
            (cd "$BASE_DIR/server/dubbo-java" && mvn -B -q clean package -DskipTests)
            ;;
    esac
done
(cd "$BASE_DIR/client" && go build ${CLIENT_BUILD_FLAGS[@]+"${CLIENT_BUILD_FLAGS[@]}"} -o benchmark-client .)

for framework in $FRAMEWORKS; do
    if nc -z 127.0.0.1 "$(port_of "$framework")" 2>/dev/null; then
        echo "[ERROR] Port $(port_of "$framework") is already in use; stop the process holding it first" >&2
        exit 1
    fi
done

FAILED=()
WARNED=()
TOTAL=0
for size in $SIZES; do
    for concurrency in $CONCURRENCIES; do
        for framework in $FRAMEWORKS; do
            TOTAL=$((TOTAL + 1))
            name="${framework}_${size}_${SERIALIZATION}_${COMPRESSION}_${concurrency}_unary"
            log="$LOG_DIR/$name"
            result="$DATA_DIR/$name.json"
            rm -f "$result"
            port=$(port_of "$framework")
            server_cmd "$framework"

            echo "[INFO] $name: starting server..."
            # The GC settings go to every Go server; the JVM has no use for them.
            server_env=()
            if [[ "$framework" != dubbo-java ]]; then
                server_env=(${SERVER_ENV[@]+"${SERVER_ENV[@]}"})
            fi
            ${server_env[@]+"${server_env[@]}"} ${SERVER_PIN[@]+"${SERVER_PIN[@]}"} "${SERVER_CMD[@]}" > "$log.server.log" 2>&1 &
            SERVER_PID=$!
            if ! wait_for_port "$port" || ! kill -0 "$SERVER_PID" 2>/dev/null; then
                echo "[ERROR] $name: server failed to start, see $log.server.log" >&2
                tail -n 20 "$log.server.log" >&2 || true
                FAILED+=("$name")
                stop_server
                continue
            fi
            # The Dubbo-Java server opens its port before it finishes exporting.
            sleep 2

            echo "[INFO] $name: running $concurrency workers for $DURATION after $WARMUP warmup..."
            if ! ${CLIENT_ENV[@]+"${CLIENT_ENV[@]}"} ${CLIENT_PIN[@]+"${CLIENT_PIN[@]}"} "$BASE_DIR/client/benchmark-client" \
                --framework "$framework" \
                --addr "127.0.0.1:$port" \
                --payload "$size" \
                --serialization "$SERIALIZATION" \
                --compression "$COMPRESSION" \
                --mode unary \
                --load closed \
                --concurrency "$concurrency" \
                --warmup "$WARMUP" \
                --duration "$DURATION" \
                --pid "$SERVER_PID" \
                ${SERVER_CPU_ARGS[@]+"${SERVER_CPU_ARGS[@]}"} \
                --name "$name" \
                --output "$DATA_DIR" \
                "$@" > "$log.log" 2>&1; then
                echo "[ERROR] $name: client failed, see $log.log" >&2
                tail -n 20 "$log.log" >&2 || true
                FAILED+=("$name")
            elif [[ ! -f "$result" ]]; then
                echo "[ERROR] $name: the client wrote no result, see $log.log" >&2
                FAILED+=("$name")
            elif grep -q '"success": 0,' "$result"; then
                echo "[ERROR] $name: no call succeeded, see $log.log" >&2
                FAILED+=("$name")
            elif ! grep -Eq '"success_rate": 100(,|$)' "$result" || grep -q '"interrupted": true' "$result"; then
                echo "[WARN] $name: some calls failed or the window was cut short, see $result" >&2
                WARNED+=("$name")
            fi
            stop_server
            for _ in $(seq 1 30); do
                nc -z 127.0.0.1 "$port" 2>/dev/null || break
                sleep 1
            done
        done
    done
done

echo "[INFO] $TOTAL cases, ${#FAILED[@]} failed, ${#WARNED[@]} with failed calls; results in $DATA_DIR, logs in $LOG_DIR"
if [[ ${#WARNED[@]} -gt 0 ]]; then
    printf '[WARN] Some calls failed: %s\n' "${WARNED[@]}" >&2
fi
if [[ ${#FAILED[@]} -gt 0 ]]; then
    printf '[ERROR] Failed: %s\n' "${FAILED[@]}" >&2
    exit 1
fi
