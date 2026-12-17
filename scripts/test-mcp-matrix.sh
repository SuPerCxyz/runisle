#!/usr/bin/env bash
# Run only the isolated MCP tests. The caller may pipe stdout to mcp-evidence.py.
set -euo pipefail
umask 077
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.."
stage=$(mktemp -d)
pg=''
cleanup() {
    if [[ -n "$pg" ]]; then
        docker stop --time 3 "$pg" >/dev/null || return 1
    fi
    rm -rf -- "$stage"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
pg_image=$(python3 -c 'import json; print(json.load(open("versions.lock.json"))["control_plane"]["postgres_image"])')
POSTGRES_PASSWORD=$(python3 -c 'import secrets; print(secrets.token_hex(24))')
export POSTGRES_PASSWORD
pg=$(docker run --rm --detach --pull=never --publish 127.0.0.1::5432 \
    --env POSTGRES_PASSWORD --env POSTGRES_DB=runisle_test "$pg_image")
for attempt in {1..60}; do
    if docker exec "$pg" pg_isready -q -h 127.0.0.1 -d runisle_test -U postgres; then
        break
    fi
    [[ "$attempt" != 60 ]] || exit 1
    sleep 0.5
done
address=$(docker port "$pg" 5432/tcp)
export RUNISLE_TEST_DATABASE_URL="postgres://postgres:${POSTGRES_PASSWORD}@${address}/runisle_test?sslmode=disable"
unset POSTGRES_PASSWORD
go build -buildvcs=false -o "$stage/runisle" ./cmd/runisle
export RUNISLE_TEST_BINARY="$stage/runisle"
export RUNISLE_TEST_MCP_MATRIX=1
mapfile -t tests < <(python3 scripts/mcp-evidence.py list-pg)
[[ ${#tests[@]} == 39 ]]
pattern=$(IFS='|'; printf '^(%s)$' "${tests[*]}")
go test -p 1 -json -count=1 -run "$pattern" ./internal/mcpapi ./internal/httpapi ./internal/platform |
    python3 scripts/mcp-evidence.py capture-pg
