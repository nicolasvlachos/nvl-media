#!/usr/bin/env bash
# The HTTPS path uses an already configured local Herd proxy.
set -euo pipefail
: "${NVL_TEST_POSTGRES_DSN:?Set NVL_TEST_POSTGRES_DSN to an isolated PostgreSQL test URL}"
cd "$(dirname "$0")/../.."
umask 077
export PYTHONDONTWRITEBYTECODE=1
"${PYTHON:-python3}" test/integration/laravel/test_transport.py
export NVL_TEST_MAGICK="${NVL_TEST_MAGICK:-$(command -v magick || true)}"
# Use the worker's policy for the independent identify checks as well.
if [[ -n "${NVL_MAGICK_POLICY:-}" ]]; then
    export MAGICK_CONFIGURE_PATH="$NVL_MAGICK_POLICY"
fi
if [[ "$NVL_TEST_MAGICK" != /* || ! -x "$NVL_TEST_MAGICK" ]]; then
    echo "Set NVL_TEST_MAGICK to the absolute ImageMagick 7 executable for the catalog suite." >&2
    exit 1
fi
dir="$(mktemp -d /tmp/nvl-host.XXXXXXXX)"
pid=""
cleanup() {
    if [[ -n "$pid" ]]; then
        kill "$pid" 2>/dev/null || true
        wait "$pid" || true
    fi
    rm -rf "$dir"
}
trap cleanup EXIT
trap 'exit 130' INT TERM
tags=()
if [[ -n "${NVL_R2_CHECK:-}" ]]; then tags=(-tags=nvl_r2); fi
(cd test/integration/laravel && go build -mod=readonly "${tags[@]+"${tags[@]}"}" -race -o "$dir/host" .)
# A separate queue worker and the restarted server must see the same Redis data.
redis-server --port 0 --unixsocket "$dir/queue.sock" --unixsocketperm 700 \
    --dir "$dir" --save '' --appendonly no --daemonize no > "$dir/redis.log" 2>&1 &
pid=$!
for _ in {1..100}; do
    if [[ -S "$dir/queue.sock" ]]; then break; fi
    if ! kill -0 "$pid" 2>/dev/null; then break; fi
    sleep 0.1
done
if [[ ! -S "$dir/queue.sock" ]]; then
    cat "$dir/redis.log" >&2
    exit 1
fi
export FIXTURE_REDIS="unix://$dir/queue.sock"
if [[ -n "${NVL_HOST_RESULTS:-}" ]]; then
    set -- "$@" --csv "$NVL_HOST_RESULTS"
fi
"${PYTHON:-python3}" test/integration/laravel/probe.py "$dir/host" "$@"
