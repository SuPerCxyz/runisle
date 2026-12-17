#!/usr/bin/env bash
set -euo pipefail
umask 077

cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.."
source scripts/test-postgres-cleanup.sh
runisle_test_dir=$(mktemp -d)
runisle_test_db=''
runisle_api_pid=''
runisle_ui_pid=''
cleanup() {
    local result=$?
    trap - EXIT INT TERM
    for runisle_pid in "$runisle_ui_pid" "$runisle_api_pid"; do
        if [[ -n "$runisle_pid" ]]; then
            kill -TERM "$runisle_pid" 2>/dev/null || true
            wait "$runisle_pid" 2>/dev/null || true
        fi
    done
    runisle_stop_test_postgres "$runisle_test_db" || result=1
    rm -rf -- "$runisle_test_dir" || result=1
    exit "$result"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

read -r runisle_api_port runisle_ui_port < <(python3 - <<'PY'
import socket
with socket.socket() as api, socket.socket() as ui:
    api.bind(("127.0.0.1", 0))
    ui.bind(("127.0.0.1", 0))
    print(api.getsockname()[1], ui.getsockname()[1])
PY
)

runisle_pg_image=$(python3 -c 'import json; print(json.load(open("versions.lock.json"))["control_plane"]["postgres_image"])')
POSTGRES_PASSWORD=$(python3 -c 'import secrets; print(secrets.token_hex(24))')
export POSTGRES_PASSWORD
runisle_test_db=$(docker run --rm -d -p 127.0.0.1::5432 --env POSTGRES_PASSWORD --env POSTGRES_DB=runisle_test "$runisle_pg_image")
[[ "$runisle_test_db" =~ ^[0-9a-f]{64}$ ]]
for attempt in {1..40}; do
    if docker exec "$runisle_test_db" pg_isready -q -h 127.0.0.1 -d runisle_test -U postgres; then
        break
    fi
    if [[ "$attempt" == 40 ]]; then
        printf '%s\n' 'Temporary PostgreSQL did not become ready.' >&2
        exit 1
    fi
    sleep 1
done
runisle_pg_address=$(docker port "$runisle_test_db" 5432/tcp)
export RUNISLE_DATABASE_URL="postgres://postgres:${POSTGRES_PASSWORD}@${runisle_pg_address}/runisle_test?sslmode=disable"
unset POSTGRES_PASSWORD
export RUNISLE_OBJECT_DIR="$runisle_test_dir/objects" RUNISLE_LISTEN="127.0.0.1:$runisle_api_port"
export RUNISLE_EXTERNAL_WORKER='0'
if [[ ${RUNISLE_UI_TEST_E2B:-0} == 1 ]]; then
    : "${RUNISLE_E2B_API_ORIGIN:?Use the dedicated acceptance Embed API}"
    export RUNISLE_E2B_TENANT=console-test
else
    export RUNISLE_E2B_API_ORIGIN=''
fi
export RUNISLE_UI_TEST_ADMIN_FILE="$runisle_test_dir/admin.json"
export RUNISLE_UI_TEST_OUTSIDER_FILE="$runisle_test_dir/outsider.json"
export RUNISLE_UI_API_ORIGIN="http://127.0.0.1:$runisle_api_port"
export RUNISLE_UI_TEST_URL="http://127.0.0.1:$runisle_ui_port"

go build -buildvcs=false -o "$runisle_test_dir/runisle" ./cmd/runisle
"$runisle_test_dir/runisle" init-admin console-test 'Console test' 'Admin' >"$RUNISLE_UI_TEST_ADMIN_FILE"
"$runisle_test_dir/runisle" init-admin outsider-test 'Outside test tenant' 'Admin' >"$RUNISLE_UI_TEST_OUTSIDER_FILE"
if [[ ${RUNISLE_UI_TEST_REPOSITORY_SECRETS:-0} == 1 ]]; then
    # Only test data in this script's own disposable database and private directory.
    docker exec -i "$runisle_test_db" psql -q -v ON_ERROR_STOP=1 -U postgres -d runisle_test <<'SQL'
INSERT INTO projects(tenant_id,id,owner_id,name,kind)
 SELECT tenant_id,'fixture-project',user_id,'Repository credential fixture','git'
 FROM tenant_memberships WHERE tenant_id='console-test' AND role='admin';
INSERT INTO project_repositories(tenant_id,project_id,id,creator_id,connector_id,connector_repository_ref)
 SELECT tenant_id,id,'fixture-repository',owner_id,'isolated-fixture','repository'
 FROM projects WHERE tenant_id='console-test' AND id='fixture-project';
SQL
    export RUNISLE_REPOSITORY_PROBE_ORIGINS='https://127.0.0.1:1'
    export RUNISLE_REPOSITORY_SECRETS_FILE="$runisle_test_dir/fixtures.json"
    python3 - <<'PY'
import datetime, json, os, pathlib, secrets
path = pathlib.Path(os.environ["RUNISLE_REPOSITORY_SECRETS_FILE"])
owner = json.loads(pathlib.Path(os.environ["RUNISLE_UI_TEST_ADMIN_FILE"]).read_text())
sources = []
for key in ["first", "replacement"]:
    private = path.parent / key
    private.write_text(secrets.token_hex(32))
    sources.append({"source_id": key, "tenant_id": "console-test", "user_id": owner["user_id"],
                    "project_id": "fixture-project", "repository_id": "fixture-repository",
                    "repository_url": "https://127.0.0.1:1/example/fixture.git", "remote_name": "origin",
                    "purpose": "repository_probe", "username": "fixture-login", "token_file": str(private),
                    "expires_at": (datetime.datetime.now(datetime.timezone.utc) + datetime.timedelta(hours=1)).isoformat()})
path.write_text(json.dumps(sources))
PY
fi
"$runisle_test_dir/runisle" serve >"$runisle_test_dir/api.log" 2>&1 &
runisle_api_pid=$!

cd frontend
pnpm build
node node_modules/vite/bin/vite.js preview --strictPort --port "$runisle_ui_port" >"$runisle_test_dir/ui.log" 2>&1 &
runisle_ui_pid=$!
for attempt in {1..40}; do
    if curl -fs --max-time 2 "$RUNISLE_UI_TEST_URL/readyz" >/dev/null; then
        break
    fi
    if [[ "$attempt" == 40 ]]; then
        tail -n 10 "$runisle_test_dir/api.log" "$runisle_test_dir/ui.log" >&2
        exit 1
    fi
    sleep 1
done

pnpm test:ui "$@"
