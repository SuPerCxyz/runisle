#!/usr/bin/env bash
# Dedicated transient PG instance for the mixed-source REST proof.
set -euo pipefail
set +x
umask 077
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.."
[[ $# == 1 && "$1" == --loopback ]]
[[ -z ${DOCKER_CONTEXT:-} && -z ${DOCKER_HOST:-} && -S /var/run/docker.sock ]]
export DOCKER_HOST=unix:///var/run/docker.sock
image=$(python3 -B -c 'import json; print(json.load(open("versions.lock.json"))["control_plane"]["postgres_image"])')
[[ "$image" =~ ^postgres:[0-9.]+-alpine@sha256:[a-f0-9]{64}$ ]]
pg=""
cleanup(){
    local result=$?
    trap - EXIT INT TERM
    if [[ -n "$pg" ]]; then
        docker stop --time 5 "$pg" >/dev/null || result=1
        remaining=$(docker ps -aq --no-trunc --filter "id=$pg") || result=1
        [[ -z "$remaining" ]] || result=1
    fi
    exit "$result"
}
trap cleanup EXIT
trap 'exit 130' INT TERM
export POSTGRES_PASSWORD
POSTGRES_PASSWORD=$(python3 -B -c 'import secrets; print(secrets.token_hex(24))')
pg=$(docker run --rm --pull never --detach --publish 127.0.0.1::5432 \
    --tmpfs /var/lib/postgresql/data:rw,nosuid,nodev,size=512m \
    --env POSTGRES_PASSWORD --env POSTGRES_DB=mixed_proof "$image")
for attempt in {1..45}; do
    if docker exec "$pg" pg_isready -q -h 127.0.0.1 -d mixed_proof -U postgres; then break; fi
    [[ "$attempt" != 45 ]] || exit 1
    sleep 0.25
done
address=$(docker port "$pg" 5432/tcp)
[[ "$address" =~ ^127\.0\.0\.1:[0-9]+$ ]]
export RUNISLE_MIXED_PROOF_DSN="postgres://postgres:$POSTGRES_PASSWORD@$address/mixed_proof?sslmode=disable"
unset POSTGRES_PASSWORD
GOPROXY=off go test -buildvcs=false -race -count=1 -timeout 120s -v ./scripts/syncproof

