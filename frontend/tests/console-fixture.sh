#!/bin/bash
set -euo pipefail
umask 077
ulimit -c 0
# Standalone, disposable management-console fixture. Never run against an existing site.
# Run from a restricted, empty environment. See the release report for the browser command.
[[ ${1:-} = --disposable && $# = 3 && $EUID != 0 ]] || exit 2
for name in "${!RUNISLE_@}"; do echo "Remove inherited RunIsle settings first." >&2; exit 2; done
export PATH=/usr/bin:/bin
root=$(cd "$(dirname "$0")" && pwd -P)
api=$(realpath -e "$2")
web=$(realpath -e "$3")
test -x "$api" && test -s "$web/index.html" || exit 2
test -z "$(ss -H -ltn '( sport = :18970 or sport = :18971 )')"
# The parent process owns the temporary tree and cleans it after worker shutdown.
if [[ -z ${CONSOLE_TEST_ROOT:-} ]]; then
 exec python3 -IB "$root/console-fixture.py" run "$api" "$web"
fi
[[ $CONSOLE_TEST_ROOT =~ ^/tmp/ri-console-[a-zA-Z0-9_-]+$ && $(stat -c %u:%a "$CONSOLE_TEST_ROOT") = "$UID:700" ]]
mkdir "$CONSOLE_TEST_ROOT/fixture"
cd "$CONSOLE_TEST_ROOT/fixture"

mkdir pg objects
name="runisle-web-$(openssl rand -hex 8)"
api_pid= tls_pid= metrics_pid= id=
finish(){
 for pid in "$tls_pid" "$api_pid" "$metrics_pid"; do
   if [[ $pid ]]; then kill "$pid" 2>/dev/null || true; wait "$pid" || true; fi
 done
 if [[ $id ]]; then docker stop --time 10 "$id" >/dev/null; fi
}
trap finish EXIT
trap 'exit 1' INT TERM
[[ $api =~ ^/[A-Za-z0-9_./-]+$ ]]
# Test the same proxy with a private local API process replacing the SSH peer.
for f in "$root"/../../scripts/single-node/https/{proxy,issue,config}.go; do
 sed -e '/^[[:space:]]*cg := /d' -e 's/49D2/4A1A/g' -e 's@os.ReadFile("/sys/fs/cgroup" + cg + "/cgroup.procs")@os.ReadFile("api.pid")@' -e "s@/usr/bin/ssh@$api@" -e 's/18898/18970/g' -e 's/0\.0\.0\.0:18899/127.0.0.1:18971/g' -e 's/18899/18971/g' "$f" >"${f##*/}"
done
go build -trimpath -o proxy proxy.go issue.go config.go
printf '%s\n' 'https://127.0.0.1:18971,https://localhost:18971' > origins
openssl rand -hex 32 >proxy.hex
./proxy issue
id=$(docker run --pull=never -d --name "$name" --rm --network none --user "$(id -u):$(id -g)" --mount "type=bind,source=$PWD/pg,target=/run/postgresql" -e POSTGRES_HOST_AUTH_METHOD=trust -e POSTGRES_DB=runisle -e PGDATA=/tmp/data postgres:17.12-alpine postgres -c listen_addresses= -c unix_socket_directories=/run/postgresql)
for i in {1..60}; do
 if docker exec "$id" grep -qx postgres /proc/1/comm && docker exec "$id" pg_isready -h /run/postgresql -U postgres -d runisle >/dev/null; then break; fi
 [[ $i != 60 ]] || exit 3
 sleep .3
done
chmod 00700 pg
printf 'host=%s/pg user=postgres dbname=runisle sslmode=disable\n' "$PWD" > db
export RUNISLE_DATABASE_URL_FILE=$PWD/db RUNISLE_OBJECT_DIR=$PWD/objects
"$api" init-admin studio Studio Administrator >key.json
uid=$(python3 -IBc 'import json;print(json.load(open("key.json"))["user_id"])')
"$api" init-web-admin studio "$uid" "$PWD/admin.json" >/dev/null
python3 -IBc 'import json; data=json.load(open("admin.json")); assert data["username"]=="admin" and data["user_id"]==json.load(open("key.json"))["user_id"];open("password","x").write(data["temporary_password"])'
export RUNISLE_WEB_LOGIN_TENANT=studio RUNISLE_WEB_LOGIN_ORIGINS="$(cat origins)" RUNISLE_WEB_PROXY_TOKEN_FILE=$PWD/proxy.hex
export RUNISLE_WEB_ROOT=$web RUNISLE_LISTEN=127.0.0.1:18970 RUNISLE_EXTERNAL_WORKER=1
python3 -IB "$root/console-fixture.py" provider >scope.log 2>&1 &
metrics_pid=$!
for i in {1..25};do kill -0 "$metrics_pid"; [[ -s metrics ]] && break; sleep .1;done
export RUNISLE_E2B_API_ORIGIN=$(cat metrics) RUNISLE_E2B_PROXY_ORIGIN=$(cat metrics)
export RUNISLE_E2B_API_KEY_FILE=$PWD/mock-key RUNISLE_E2B_GUEST_USER=agent RUNISLE_E2B_TEAM_ID=73b410aa-d03f-4490-9c68-a194843abfc8
export RUNISLE_E2B_TENANT=studio RUNISLE_E2B_INSTANCE=fixture-studio RUNISLE_E2B_TEMPLATE_REVISION=template-1
export RUNISLE_E2B_BUILD_REF=studio/guest:f47ac10b-58cc-4372-a567-0e02b2c3d479 RUNISLE_E2B_BUILD_MARKER_SHA256=$(printf 'verified-e2b-fixture-build\n'|sha256sum|cut -d' ' -f1)
"$api" serve > api.log 2>&1 &
api_pid=$!
echo "$api_pid" >api.pid
./proxy serve &
tls_pid=$!
for i in {1..40}; do
 kill -0 "$api_pid" "$tls_pid"
 if [[ $(curl -q --noproxy '*' --max-time 2 --cacert identity/runisle-local-ca.crt -s -o /dev/null -w '%{http_code}' https://127.0.0.1:18971/readyz) == 204 ]]; then break; fi
 [[ $i != 40 ]] || exit 4
 sleep .25
done
[[ /proc/$api_pid/exe -ef $api && /proc/$tls_pid/exe -ef proxy ]]
python3 -IB "$root/console-fixture.py" seed
printf 'READY RUNISLE_UI_DISPOSABLE_FIXTURE=%s\n' "$PWD"
for i in {1..1800}; do
 kill -0 "$api_pid" "$tls_pid" "$metrics_pid"
 [[ ! -e stop ]] || exit 0
 sleep 1
done
