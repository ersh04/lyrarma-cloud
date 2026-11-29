#!/usr/bin/env bash
set -euo pipefail
umask 077

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)"
cd -- "$SCRIPT_DIR"

START_CLOUD_DB=true
START_USERS_DB=true
for option in "$@"; do
    case "$option" in
        --skip-users-db) START_USERS_DB=false ;;
        --pause-scanner) export SCANNER_PAUSED=true ;;
        --skip-databases) START_CLOUD_DB=false; START_USERS_DB=false ;;
        *) printf 'Usage: %s [--skip-users-db | --skip-databases] [--pause-scanner]\n' "$0" >&2; exit 2 ;;
    esac
done

for dependency in go flock; do
    if ! command -v "$dependency" >/dev/null 2>&1; then
        printf 'ERROR: command %s not found. Install it and add to PATH.\n' "$dependency" >&2
        exit 1
    fi
done
if "$START_CLOUD_DB" || "$START_USERS_DB"; then
    if ! command -v docker >/dev/null 2>&1 || ! docker compose version >/dev/null 2>&1; then
        printf 'ERROR: Docker Compose is not available.\n' >&2
        exit 1
    fi
fi

mkdir -p bin .run
exec 9>.run/start.lock
flock -n 9 || { printf 'ERROR: Another startup is already running.\n' >&2; exit 1; }

STARTUP_TIMEOUT="${LYRARMA_STARTUP_TIMEOUT:-150}"
if [[ ! "$STARTUP_TIMEOUT" =~ ^[1-9][0-9]*$ ]]; then
    printf 'ERROR: LYRARMA_STARTUP_TIMEOUT must be a positive number of seconds.\n' >&2
    exit 1
fi
BINARY="$SCRIPT_DIR/bin/lyrarma-cloud"
PID_FILE="$SCRIPT_DIR/.run/lyrarma-cloud.pid"
NEXT_BINARY="$(mktemp "$SCRIPT_DIR/bin/.lyrarma-cloud.XXXXXX")"
STARTING_PID=""
process_running() {
    local process_status
    kill -0 "$1" 2>/dev/null || return 1
    IFS= read -r process_status < "/proc/$1/stat" 2>/dev/null || return 1
    [[ "${process_status##*) }" != Z* ]]
}
cleanup() {
    rm -f -- "$NEXT_BINARY"
    if [[ -n "$STARTING_PID" ]] && process_running "$STARTING_PID"; then
        kill -TERM "$STARTING_PID" 2>/dev/null || true
    fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# Build in the foreground before stopping the running instance.
printf 'Building Lyrarma Cloud (one compiler, limited build memory)...\n' | tee -a log
if ! GOMAXPROCS="${LYRARMA_BUILD_PROCS:-1}" GOGC="${LYRARMA_BUILD_GOGC:-50}" \
    GOMEMLIMIT="${LYRARMA_BUILD_MEMORY:-256MiB}" go build -buildvcs=false -p 1 -o "$NEXT_BINARY" ./src 2>&1 | tee -a log; then
    printf 'ERROR: Build failed. The existing application has not been stopped. See log.\n' >&2
    exit 1
fi
if ! "$NEXT_BINARY" --check-config 9>&- 2>&1 | tee -a log; then
    printf 'ERROR: Configuration check failed. The existing application has not been stopped. See log.\n' >&2
    exit 1
fi

if "$START_CLOUD_DB"; then
    printf 'Starting cloud PostgreSQL and waiting for readiness...\n'
    docker compose -f compose.db.yaml up -d --wait --wait-timeout 60
fi
if "$START_USERS_DB"; then
    printf 'Starting users PostgreSQL and waiting for readiness...\n'
    docker compose -f compose.users_db.yaml up -d --wait --wait-timeout 60
fi

# Verify the PID file and executable path to avoid stopping unrelated processes.
if [[ -f "$PID_FILE" ]]; then
    OLD_PID="$(cat "$PID_FILE")"
    if [[ "$OLD_PID" =~ ^[1-9][0-9]*$ ]] && process_running "$OLD_PID"; then
        if [[ "$(readlink "/proc/$OLD_PID/exe" || true)" != "$BINARY" ]]; then
            printf 'ERROR: Saved PID belongs to another executable; refusing to stop it.\n' >&2
            exit 1
        fi
        printf 'Stopping previous Lyrarma Cloud process %s...\n' "$OLD_PID"
        kill -TERM "$OLD_PID"
        STOP_DEADLINE=$((SECONDS + 45))
        while process_running "$OLD_PID"; do
            if (( SECONDS >= STOP_DEADLINE )); then
                printf 'ERROR: Previous process did not stop within 45 seconds.\n' >&2
                exit 1
            fi
            sleep 1
        done
    fi
    rm -f -- "$PID_FILE"
fi

mv -f -- "$NEXT_BINARY" "$BINARY"
printf '\nStarting Lyrarma Cloud at %s...\n' "$(date -Is)" >> log
nohup "$BINARY" >> log 2>&1 < /dev/null 9>&- &
STARTING_PID=$!
printf '%s\n' "$STARTING_PID" > "$PID_FILE"
printf 'Waiting for HTTP readiness (PID %s)...\n' "$STARTING_PID"
START_DEADLINE=$((SECONDS + STARTUP_TIMEOUT))
while true; do
    if ! process_running "$STARTING_PID"; then
        EXIT_STATUS=0
        wait "$STARTING_PID" || EXIT_STATUS=$?
        rm -f -- "$PID_FILE"
        printf 'ERROR: Lyrarma Cloud exited during startup (status %s). Last log lines:\n' "$EXIT_STATUS" >&2
        tail -n 60 log >&2
        exit 1
    fi
    if "$BINARY" --check-health --health-pid "$STARTING_PID" >/dev/null 2>&1 9>&-; then
        sleep 1
        if process_running "$STARTING_PID"; then
            printf 'Lyrarma Cloud is ready (PID %s). Logs: %s/log\n' "$STARTING_PID" "$SCRIPT_DIR"
            STARTING_PID=""
            exit 0
        fi
    fi
    if (( SECONDS >= START_DEADLINE )); then
        printf 'ERROR: HTTP readiness timed out. Last log lines:\n' >&2
        tail -n 60 log >&2
        exit 1
    fi
    sleep 1
done
