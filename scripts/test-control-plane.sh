#!/usr/bin/env bash
set -euo pipefail

cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.."
source scripts/test-postgres-cleanup.sh
runisle_test_dir=$(mktemp -d)
runisle_pg_container=''
cleanup() {
    local result=$?
    trap - EXIT INT TERM
    runisle_stop_test_postgres "$runisle_pg_container" || result=1
    rm -rf -- "$runisle_test_dir" || result=1
    exit "$result"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

runisle_pg_image=$(python3 -c 'import json; print(json.load(open("versions.lock.json"))["control_plane"]["postgres_image"])')
POSTGRES_PASSWORD=$(python3 -c 'import secrets; print(secrets.token_hex(24))')
export POSTGRES_PASSWORD
runisle_pg_container=$(docker run --rm --detach --publish 127.0.0.1::5432 \
    --env POSTGRES_PASSWORD --env POSTGRES_DB=runisle_test "$runisle_pg_image")
[[ "$runisle_pg_container" =~ ^[0-9a-f]{64}$ ]]
for attempt in {1..60}; do
    if docker exec "$runisle_pg_container" pg_isready -q -h 127.0.0.1 -d runisle_test -U postgres; then
        break
    fi
    if [[ "$attempt" == 60 ]]; then
        printf '%s\n' 'Temporary PostgreSQL did not become ready.' >&2
        exit 1
    fi
    sleep 1
done
runisle_pg_address=$(docker port "$runisle_pg_container" 5432/tcp)
export RUNISLE_TEST_DATABASE_URL="postgres://postgres:${POSTGRES_PASSWORD}@${runisle_pg_address}/runisle_test?sslmode=disable"
unset POSTGRES_PASSWORD

go build -buildvcs=false -o "$runisle_test_dir/runisle" ./cmd/runisle
RUNISLE_DATABASE_URL="$RUNISLE_TEST_DATABASE_URL" "$runisle_test_dir/runisle" migrate
RUNISLE_DATABASE_URL="$RUNISLE_TEST_DATABASE_URL" "$runisle_test_dir/runisle" migrate
RUNISLE_TEST_BINARY="$runisle_test_dir/runisle" go test -p 1 -count=1 -v ./...
go vet ./...
