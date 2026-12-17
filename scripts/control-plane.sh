#!/usr/bin/env bash
set -euo pipefail
umask 077

usage() {
    cat >&2 <<'HELP'
Usage:
  RUNISLE_DISK_ANCHOR=/ bash scripts/control-plane.sh check-disk STATE_DIR
  RUNISLE_DISK_ANCHOR=/ bash scripts/control-plane.sh enroll-disk STATE_DIR
  bash scripts/control-plane.sh up STATE_DIR [LOOPBACK_PORT]
  bash scripts/control-plane.sh init-admin STATE_DIR TENANT_ID TENANT_NAME ADMIN_NAME
  bash scripts/control-plane.sh backup STATE_DIR NEW_BACKUP_DIR
  bash scripts/control-plane.sh restore NEW_STATE_DIR BACKUP_DIR [LOOPBACK_PORT] [--isolated]
  bash scripts/control-plane.sh review STATE_DIR
  bash scripts/control-plane.sh reconcile STATE_DIR ACTION [ID ...] [VERSION] < PRIVATE_AUTH_JSON
  bash scripts/control-plane.sh release STATE_DIR --confirm-reconciled REVIEW_SHA256
  bash scripts/control-plane.sh compose STATE_DIR COMPOSE_COMMAND [ARG ...]
HELP
    exit 2
}

fail() { printf '%s\n' "$*" >&2; exit 1; }

[[ $# -ge 2 ]] || usage
isolated=false
action=$1
if [[ -n ${RUNISLE_PREVIEW_ORIGIN:-} || -n ${RUNISLE_PREVIEW_LISTEN:-} ]]; then
    fail 'FEATURE_DISABLED: V4 does not enable Guest ingress. Stop the V3 preview gateway and unset RUNISLE_PREVIEW_ORIGIN and RUNISLE_PREVIEW_LISTEN.'
fi
state=$(realpath -m -- "$2")
[[ "$state" == "$(realpath -ms -- "$2")" ]] || fail "A deployment cannot use a symlink path."
export RUNISLE_STATE_DIGEST
RUNISLE_STATE_DIGEST=$(printf '%s' "$state" | sha256sum | cut -d' ' -f1)
export RUNISLE_BOUND_CLUSTER=
initial=false
legacy_state=false
single_disk=false
offline=false
unset RUNISLE_OFFLINE_API_ID RUNISLE_OFFLINE_PG_ID
shift 2
repo=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd -P)

disk_check() {
    python3 -B "$repo/scripts/single_disk.py" "$1" "$state"
}

verify_embed_bridge() {
    local embed
    embed=$(python3 -c 'import json,sys;print(json.load(open(sys.argv[1]))["policy"]["embed_dir"])' "$state/single-disk.json") || return 1
    python3 -B "$repo/scripts/local-e2b-bridge.py" --verify --state "$state" --embed "$embed"
}

disk_mode() {
    single_disk=true
    disk_check engine
    # From here on use the same local socket, regardless of a later CLI context switch.
    export DOCKER_HOST=unix:///var/run/docker.sock
}

offline_images() {
    [[ -n ${RUNISLE_OFFLINE_IMAGES_FILE:-} ]] || return 0
    local result
    result=$(python3 -B "$repo/scripts/offline-images.py" verify "$RUNISLE_OFFLINE_IMAGES_FILE")
    read -r RUNISLE_OFFLINE_API_ID RUNISLE_OFFLINE_PG_ID <<< "$result"
    [[ "$RUNISLE_OFFLINE_API_ID" =~ ^sha256:[0-9a-f]{64}$ && "$RUNISLE_OFFLINE_PG_ID" =~ ^sha256:[0-9a-f]{64}$ ]] ||
        fail "Unexpected image identity."
    export RUNISLE_OFFLINE_API_ID RUNISLE_OFFLINE_PG_ID
    offline=true
}

build_api() {
    if "$offline"; then
        offline_images
    else
        compose build api
    fi
}

ensure_new() {
    [[ ! -e "$1" && ! -L "$1" ]] || fail "Destination already exists: $1"
}

prepare_state() {
    local port=$1 service_uid service_gid project
    [[ "$port" =~ ^(0|[1-9][0-9]{0,4})$ && "$port" -le 65535 ]] || fail "Invalid loopback port."
    ensure_new "$state"
    if [[ -n ${RUNISLE_DISK_ANCHOR:-} ]]; then
        if [[ -n ${RUNISLE_E2B_API_ORIGIN:-} ]] && ! "$isolated"; then
            fail "A remote runtime is not allowed. First create the project without providers, then start the verified local bridge."
        fi
        disk_mode
        disk_check preflight >/dev/null
    fi
    offline_images
    local prior
    prior=$(docker volume ls --filter "label=io.runisle.state-sha256=$RUNISLE_STATE_DIGEST" --format '{{.Name}}')
    [[ -z "$prior" ]] || fail "A previous database volume is associated with this path. Recover its original private state or restore to a new directory."
    initial=true
    mkdir -m 0700 -- "$state"
    if [[ "${2:-}" == restoring ]]; then
        : > "$state/restore-pending"
    fi
    mkdir -m 0700 -- "$state/secrets" "$state/objects"
    service_uid=$(id -u)
    service_gid=$(id -g)
    if [[ "$service_uid" == 0 ]]; then
        service_uid=10001
        service_gid=10001
    fi
    project=$(python3 - "$state" <<'PY'
from pathlib import Path
import secrets
import sys

directory = Path(sys.argv[1]) / "secrets"
database_password = secrets.token_hex(32)
(directory / "database-url").write_text(
    f"postgres://runisle:{database_password}@db:5432/runisle?sslmode=disable\n",
    encoding="ascii",
)
(directory / "postgres-password").write_text(secrets.token_hex(32) + "\n", encoding="ascii")
print("runisle-" + secrets.token_hex(8))
PY
)
    if [[ $(id -u) == 0 ]]; then
        chown -- "$service_uid:$service_gid" "$state/objects" "$state/secrets/database-url"
    fi
    printf '%s\n' "$project" "$port" "$service_uid" "$service_gid" > "$state/settings"
    if "$isolated"; then
        printf '%s\n' 'isolated-restore' >> "$state/settings"
    else
        printf '%s\n' 'local-install' >> "$state/settings"
    fi
    if "$single_disk"; then
        printf '%s\n' single-disk-v1 >> "$state/settings"
    fi
}

load_state() {
    [[ -d "$state" && -O "$state" && $(stat -c '%a' -- "$state") == 700 && -f "$state/settings" ]] ||
        fail "State directory must be private, initialized and owned by the invoking account."
    local settings=() pinned=() report=
    mapfile -t settings < "$state/settings"
    [[ ( ${#settings[@]} -eq 4 || ( ${#settings[@]} -eq 5 && "${settings[4]}" =~ ^(local-install|isolated-restore)$ ) ||
          ( ${#settings[@]} -eq 6 && "${settings[4]}" =~ ^(local-install|isolated-restore|legacy)$ && "${settings[5]}" == single-disk-v1 ) ) && "${settings[0]}" =~ ^runisle-[0-9a-f]{16}$ &&
        "${settings[1]}" =~ ^(0|[1-9][0-9]{0,4})$ && "${settings[1]}" -le 65535 &&
        "${settings[2]}" =~ ^[1-9][0-9]{0,8}$ && "${settings[3]}" =~ ^[0-9]{1,9}$ ]] ||
        fail "Invalid deployment settings."
    if [[ ${#settings[@]} -eq 4 || ${settings[4]:-} == legacy ]]; then legacy_state=true; fi
    if [[ ${#settings[@]} -eq 6 ]]; then
        disk_mode
        [[ "$action" != enroll-disk ]] || fail "Already enrolled. Run check-disk."
        if [[ "$action" == compose ]]; then
            case "$1" in
                down) [[ "${2:-}" == "" ]] || fail "Single-disk down retains its database volume. Use down without flags." ;;
                restart) [[ $# == 2 && $2 == api ]] || fail "Use up for a verified database or worker restart." ;;
                ps|logs|stop|port|exec) ;;
                *) fail "Use up for a verified single-disk restart or down to retain data." ;;
            esac
        fi
    elif [[ "$action" == enroll-disk || "$action" == check-disk ]]; then
        disk_mode
    elif [[ -n ${RUNISLE_DISK_ANCHOR:-} || -e "$state/single-disk.json" || -L "$state/single-disk.json" ]]; then
        fail "Existing installation. Verify check-disk, take it down and use enroll-disk."
    fi
    [[ ! -L "$state/.lock" && ! -L "$state/settings" ]] || fail "Unsafe state metadata."
    if [[ "$action" == check-disk ]]; then
        exec {runisle_lock_fd}<"$state/.lock"
    else
        exec {runisle_lock_fd}>>"$state/.lock"
    fi
    flock -n "$runisle_lock_fd" || fail "An operation is already using this deployment."
    if [[ -e "$state/restore-pending" || -L "$state/restore-pending" ]]; then
        case "$action:${1:-}" in
            restore:|compose:down|compose:logs|compose:ps) ;;
            *) fail "This destination did not finish restoring. Restore the backup to a new state directory." ;;
        esac
    fi
    mapfile -t pinned < <(python3 - "$repo/versions.lock.json" <<'PY'
import json
import sys
with open(sys.argv[1], encoding="utf-8") as file:
    lock = json.load(file)
print(lock["control_plane"]["postgres_image"])
for name in ("go_image", "node_image", "base_image", "pnpm"):
    print(lock["build_environment"][name])
PY
)
    [[ ${#pinned[@]} -eq 5 ]] || fail "The image version lock is incomplete."
    export RUNISLE_STATE_DIR="$state" RUNISLE_PROJECT_NAME="${settings[0]}" RUNISLE_HOST_PORT="${settings[1]}"
    export RUNISLE_SERVICE_UID="${settings[2]}" RUNISLE_SERVICE_GID="${settings[3]}"
    export RUNISLE_POSTGRES_IMAGE="${pinned[0]}" RUNISLE_GO_IMAGE="${pinned[1]}" RUNISLE_NODE_IMAGE="${pinned[2]}"
    export RUNISLE_BASE_IMAGE="${pinned[3]}" RUNISLE_PNPM_VERSION="${pinned[4]}"
    if [[ "${settings[4]:-}" == isolated-restore && ! -e "$state/recovery-isolated" ]]; then
        [[ -f "$state/recovery-released" && ! -L "$state/recovery-released" && -s "$state/recovery-review.log" &&
           ! -L "$state/recovery-review.log" ]] || fail "Missing recovery status. Keep the deployment offline."
    fi
    if [[ -e "$state/recovery-isolated" || -L "$state/recovery-isolated" ]]; then
        isolated=true
        [[ -f "$state/recovery-isolated" && ! -L "$state/recovery-isolated" && -O "$state/recovery-isolated" ]] ||
            fail "Invalid recovery marker. Keep this deployment offline."
        case "$action:${1:-}" in
            check-disk:|up:|restore:|review:|release:|reconcile:|compose:down|compose:ps|compose:port|compose:logs|compose:restart) ;;
            *) fail "Recovery is isolated. Review the restored authorizations and release explicitly." ;;
        esac
        unset RUNISLE_E2B_API_ORIGIN RUNISLE_E2B_PROXY_ORIGIN RUNISLE_PREVIEW_ORIGIN RUNISLE_CONSOLE_ORIGIN RUNISLE_PREVIEW_LISTEN
        unset RUNISLE_REPOSITORY_PROBE_ORIGINS RUNISLE_MCP_ALLOWED_ORIGINS
    elif [[ "$action" == "review" || "$action" == "release" || "$action" == "reconcile" ]]; then
        fail "Only an isolated restore supports this action."
    fi
    case "$action:${1:-}" in
        compose:ps|compose:down|compose:logs|compose:stop|compose:port) ;;
        *)
            if "$single_disk" && ! "$initial"; then
                if [[ "${#settings[@]}" == 6 ]]; then
                    report=$(disk_check verify)
                elif [[ "$action" == check-disk ]]; then
                    report=$(disk_check audit)
                fi
            fi
            if ! "$initial"; then offline_images; fi
            if "$initial"; then
                python3 "$repo/scripts/local-storage.py" new
            elif [[ ${#settings[@]} -eq 4 && ! -e "$state/local-storage.json" && ! -L "$state/local-storage.json" ]]; then
                [[ "$action" == up ]] || fail "Run up to verify this earlier v3 state before use."
                python3 "$repo/scripts/local-storage.py" legacy
                RUNISLE_BOUND_CLUSTER=legacy
            else
                RUNISLE_BOUND_CLUSTER=$(python3 "$repo/scripts/local-storage.py" verify)
                [[ "$RUNISLE_BOUND_CLUSTER" =~ ^[1-9][0-9]{9,21}$ ]] || fail "Invalid database identity."
            fi
            ;;
    esac
    if [[ "$action" == check-disk ]]; then printf '%s\n' "$report"; return; fi
    if [[ "$action" == enroll-disk ]]; then return; fi
    if "$single_disk" && [[ -n ${RUNISLE_E2B_API_ORIGIN:-} ]] &&
       [[ "$action" == up || "$action:${1:-}" == compose:restart || "$action" == backup ]]; then
        verify_embed_bridge
    fi
}

compose() {
    local runtime_files=(--file "$repo/deploy/runisle.local-storage.compose.yaml")
    if "$single_disk"; then runtime_files+=(--file "$repo/deploy/runisle.single-disk.compose.yaml"); fi
    if "$offline"; then runtime_files+=(--file "$repo/deploy/runisle.offline.compose.yaml"); fi
    if ! "$legacy_state"; then
        runtime_files+=(--file "$repo/deploy/runisle.local-volume.compose.yaml")
    fi
    if "$isolated"; then
        runtime_files+=(--file "$repo/deploy/runisle.recovery.compose.yaml")
    fi
    if [[ -n ${RUNISLE_E2B_API_ORIGIN:-} ]]; then
        runtime_files+=(--file "$repo/deploy/runisle.e2b.compose.yaml")
    fi
    local cmd=(docker compose --env-file /dev/null --project-name "$RUNISLE_PROJECT_NAME"
        --project-directory "$repo" --file "$repo/compose.yaml" "${runtime_files[@]}")
    if [[ "$1" == snapshot-backup-internal ]]; then
        [[ "$action" == backup ]] || usage
        python3 "$repo/scripts/backup-point.py" "$2" "${cmd[@]}"
    else
        "${cmd[@]}" "$@"
    fi
}

db_psql() {
    compose exec -T --user postgres db psql --no-psqlrc --username=postgres --dbname=postgres \
        --set=ON_ERROR_STOP=1 "$@"
}

verify_service() {
    local id
    id=$(compose ps --all --quiet "$1")
    python3 -B "$repo/scripts/single_disk.py" service "$state" "$1" "$id"
}

prepare_database() {
    local point=
    if "$single_disk"; then
        if "$initial"; then
            # Provision the named volume, inspect it before any PostgreSQL initialization.
            compose create --no-build db
            disk_check pin
        fi
        point=$(disk_check volume)
        if ! "$initial"; then compose create --no-build db; fi
        verify_service db
    fi
    compose up -d --wait --wait-timeout 75 db
    if "$single_disk"; then
        verify_service db
        [[ $(compose exec -T db sh -ec 'stat -c %d "$PGDATA"') == "$(stat -c %d -- "$point")" ]] ||
            fail "The active database is not on the verified volume device."
    fi
    if ! "$initial"; then
        # Authenticate with the original DSN before any migration or role change.
        local dsn
        IFS= read -r dsn < "$state/secrets/database-url"
        [[ "$dsn" =~ ^postgres://runisle:([0-9a-f]{64})@db:5432/runisle\?sslmode=disable$ ]] || fail "Invalid database credential format."
        printf '%s\n' "${BASH_REMATCH[1]}" | compose exec -T --user postgres db sh -ceu '
          IFS= read -r PGPASSWORD
          export PGPASSWORD
          psql -X -w -qAt --set=ON_ERROR_STOP=1 -h db -U runisle -d runisle -c "SELECT 1 FROM schema_migrations WHERE version IS NOT NULL LIMIT 1"
        ' | grep -qx 1 || fail "The database identity, role or schema is missing."
        if [[ "$RUNISLE_BOUND_CLUSTER" == legacy ]]; then
            build_api
            compose run --pull never --no-deps --rm -T api inventory-internal >/dev/null || fail "Original object inventory could not be verified."
        fi
        bind_storage
        return
    fi
    db_psql --quiet <<'SQL'
SELECT 'CREATE ROLE runisle LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION'
    WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'runisle') \gexec
SELECT 'CREATE DATABASE runisle OWNER runisle'
    WHERE NOT EXISTS (SELECT 1 FROM pg_database WHERE datname = 'runisle') \gexec
SQL
    local needs_password dsn password
    needs_password=$(db_psql -Atc "SELECT rolpassword IS NULL FROM pg_authid WHERE rolname = 'runisle'")
    if [[ "$needs_password" == t ]]; then
        IFS= read -r dsn < "$state/secrets/database-url"
        [[ "$dsn" =~ ^postgres://runisle:([0-9a-f]{64})@db:5432/runisle\?sslmode=disable$ ]] ||
            fail "Invalid database credential format."
        password=${BASH_REMATCH[1]}
        printf '%s\n' '\password runisle' "$password" "$password" | db_psql --quiet >/dev/null 2>&1 ||
            fail "Could not initialize the application database password."
    fi
    bind_storage
}

bind_storage() {
    local current
    current=$(db_psql -Atc "SELECT system_identifier FROM pg_control_system()")
    [[ "$current" =~ ^[1-9][0-9]{9,21}$ ]] || fail "No verifiable PostgreSQL cluster."
    if [[ "$RUNISLE_BOUND_CLUSTER" == "legacy" ]] || "$initial"; then
        python3 "$repo/scripts/local-storage.py" pin "$current"
        RUNISLE_BOUND_CLUSTER=$current
        sync -f -- "$state"
    fi
    [[ "$current" == "$RUNISLE_BOUND_CLUSTER" ]] || fail "PostgreSQL cluster identity mismatch."
}

start_services() {
    build_api
    local services=(api)
    if ! "$isolated"; then services+=(worker); fi
    if "$single_disk"; then
        disk_check verify >/dev/null
        compose create --no-build --pull never "${services[@]}"
        verify_service db
        for name in "${services[@]}"; do verify_service "$name"; done
    fi
    compose up -d --no-build --pull never --wait --wait-timeout 75 "${services[@]}"
    if "$isolated"; then
        printf '%s\n' 'Private recovery. No published ports or worker. Use review and reconcile before releasing.'
    else
        compose port api 8080
    fi
}

initialize_admin() {
    local tenant=$1 destination
    [[ "$tenant" =~ ^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$ ]] || fail "Invalid tenant ID."
    destination="$state/secrets/admin-$tenant.json"
    ensure_new "$destination"
    (
        set -o noclobber
        compose exec -T api runisle init-admin "$@" > "$destination"
    ) || fail "Administrator initialization failed. Inspect the private credential file before retrying."
    printf '%s\n' "$destination"
}

backup_restart_checks() (
    disk_check verify >/dev/null || exit 1
    local current
    current=$(python3 -B "$repo/scripts/local-storage.py" verify) || exit 1
    [[ "$current" == "$RUNISLE_BOUND_CLUSTER" ]] || exit 1
    current=$(db_psql -Atc "SELECT system_identifier FROM pg_control_system()") || exit 1
    [[ "$current" == "$RUNISLE_BOUND_CLUSTER" ]] || exit 1
    verify_service db || exit 1
    for name in "$@"; do verify_service "$name" || exit 1; done
    # A bridge checked at backup entry may have exited while both services were stopped.
    if [[ -n ${RUNISLE_E2B_API_ORIGIN:-} ]]; then verify_embed_bridge || exit 1; fi
)

write_backup() (
    local destination stage
    destination=$(realpath -m -- "$1")
    [[ "$destination" != "$state" && "$destination" != "$state/"* ]] || fail "Choose a backup directory outside the deployment state."
    ensure_new "$destination"
    local running=() service_list
    service_list=$(compose ps --status running --services api worker)
    if [[ -n "$service_list" ]]; then
        mapfile -t running <<< "$service_list"
    fi
    stage=$(mktemp -d -- "$(dirname -- "$destination")/.runisle-backup.XXXXXX")
    finish_backup() {
        local result=$?
        trap - EXIT
        if [[ ${#running[@]} -gt 0 ]]; then
            if "$single_disk"; then
                # Re-enter through a fresh attestation, even when the backup itself failed.
                if ! backup_restart_checks "${running[@]}"; then
                    printf '%s\n' 'Backup restart blocked. Keep services stopped and recheck the original disk and cluster.' >&2
                    result=1
                    running=()
                fi
            fi
            if [[ ${#running[@]} -gt 0 ]] && ! compose start "${running[@]}"; then result=1; fi
        fi
        python3 - "$stage" <<'PY'
import shutil
import sys
shutil.rmtree(sys.argv[1], ignore_errors=True)
PY
        exit "$result"
    }
    trap finish_backup EXIT
    trap 'exit 130' INT
    trap 'exit 143' TERM
    compose stop api worker
    [[ $(db_psql -Atc "SELECT count(*) FROM pg_stat_activity WHERE datname = 'runisle'") == 0 ]] ||
        fail "Other database clients remain connected. Stop stdio and other writers before backing up."
    bind_storage
    compose snapshot-backup-internal "$stage"
    # Compose 以服务 UID 读出对象目录，适用于非 root 以及 root 安装的私有数据目录。
    compose run --rm --no-deps -T --entrypoint /bin/tar api \
        -C /var/lib/runisle -cf - objects > "$stage/objects.tar"
    python3 "$repo/scripts/deployment-backup.py" manifest "$stage" "$RUNISLE_POSTGRES_IMAGE"
    mv -Tn -- "$stage" "$destination"
    [[ ! -d "$stage" ]] || fail "The backup destination became occupied."
    sync -f -- "$destination"
    printf '%s\n' "$destination"
)

restore_backup() (
    local backup stage pinned_postgres
    printf '%s\n' 'WARNING: restore reinstates historical accounts, API keys, access grants, secret references and queued work. Reapply later revocations before admitting traffic.' >&2
    if ! "$isolated"; then
        printf '%s\n' 'This mode starts API AND worker. Use --isolated to prevent restored jobs and provider configuration from becoming active.' >&2
    fi
    if [[ -n ${RUNISLE_DISK_ANCHOR:-} ]]; then
        if [[ -n ${RUNISLE_E2B_API_ORIGIN:-} ]] && ! "$isolated"; then
            fail "A remote runtime is not allowed. First create the project without providers, then start the verified local bridge."
        fi
        disk_mode
        disk_check preflight >/dev/null
        offline_images
    fi
    backup=$(realpath -e -- "$1")
    ensure_new "$state"
    pinned_postgres=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["control_plane"]["postgres_image"])' "$repo/versions.lock.json")
    stage=$(mktemp -d -- "$(dirname -- "$state")/.runisle-restore.XXXXXX")
    trap 'python3 -c "import shutil, sys; shutil.rmtree(sys.argv[1])" "$stage"' EXIT
    trap 'exit 130' INT
    trap 'exit 143' TERM
    python3 "$repo/scripts/deployment-backup.py" stage-restore "$backup" "$stage" "$pinned_postgres"
    local port=${2:-8080}
    if "$isolated"; then
        [[ "${2:-0}" == 0 ]] || fail "Isolated recovery does not publish a port. Omit the port or use 0."
        port=0
    fi
    prepare_state "$port" restoring
    if "$isolated"; then
        sha256sum "$stage/backup.json" | cut -d' ' -f1 >"$state/recovery-isolated"
        sync -f -- "$state"
    fi
    load_state
    sync -f -- "$state"
    python3 "$repo/scripts/deployment-backup.py" unpack "$stage" "$state" "$RUNISLE_SERVICE_UID" "$RUNISLE_SERVICE_GID"
    sync -f -- "$state/objects"
    prepare_database
    compose exec -T --user postgres db pg_restore --username=runisle --dbname=runisle --no-owner \
        --no-privileges --single-transaction --exit-on-error < "$stage/database.dump"
    build_api
    compose run --rm --no-deps -T --pull never api migrate
    compose run --rm --no-deps -T --pull never api inventory-internal > "$stage/restored.jsonl"
    if [[ -e "$stage/checkpoint-inventory.jsonl" ]]; then
        cmp -s "$stage/checkpoint-inventory.jsonl" "$stage/restored.jsonl" || fail "Checkpoint inventory mismatch. Keep the deployment offline."
        printf '%s\n' 'Complete local checkpoint inventory matches the original backup snapshot.'
    else
        printf '%s\n' 'Earlier backup. Local bytes were verified but no source inventory was available for comparison.'
    fi
    mv -T -- "$stage/restored.jsonl" "$state/restored-inventory.jsonl"
    unlink "$state/restore-pending"
    sync -f -- "$state"
    start_services
)

# Always hash the inventory with the restored source and state identity.
# Review and release use the deployment's lock and DB, never a supplied file.
recovery_review() (
    local temp digest
    bind_storage
    temp=$(mktemp -d -- "$state/.review.XXXXXXXX")
    trap 'rm -f -- "$temp/rows"; rmdir -- "$temp"' EXIT
    compose exec -T db psql -X -qAt --set=ON_ERROR_STOP=1 --username=runisle --dbname=runisle \
        <"$repo/scripts/restore-review.sql" > "$temp/rows"
    [[ -s "$temp/rows" ]] || fail "No access records. Keep this deployment isolated."
    digest=$(cat "$state/settings" "$state/local-storage.json" "$state/recovery-isolated" "$temp/rows" | sha256sum | cut -d' ' -f1)
    if [[ "$action" == review ]]; then
        cat "$temp/rows"
        printf 'review_sha256=%s\n' "$digest"
    fi
    python3 - "$temp/rows" <<'PYTHON'
import json
import sys
with open(sys.argv[1], encoding="utf-8") as rows:
    for line in rows:
        if json.loads(line).get("blocked") is not False:
            raise SystemExit("Unresolved operations, runtime owners or approvals. Do not release.")
PYTHON
    if [[ "$action" == release ]]; then
        [[ "$digest" == "$1" ]] || fail "Review changed. Reopen the isolated API with up and repeat review."
        [[ $(db_psql -Atc "SELECT count(*) FROM pg_stat_activity WHERE datname='runisle'") == 0 ]] ||
            fail "Unexpected database clients during release."
        compose down
        printf '%s %s %s %s\n' "$(date -u +%FT%TZ)" "$(id -u)" "$digest" "$(cat "$state/recovery-isolated")" > "$state/recovery-review.log"
        sync -f -- "$state"
        mv -T -- "$state/recovery-isolated" "$state/recovery-released"
        sync -f -- "$state"
        printf '%s\n' 'Released offline. Reconfigure trusted providers and explicitly run up to start the reviewed deployment.'
    fi
)

if [[ -z ${RUNISLE_DISK_ANCHOR:-} && ( -n ${RUNISLE_DISK_EMBED_DIR:-} || -n ${RUNISLE_DISK_NATIVE_CONFIG:-} ||
      -n ${RUNISLE_DISK_MIN_INODES:-} || -n ${RUNISLE_DISK_MIN_FREE_MIB:-} ) && ! -e "$state/single-disk.json" ]]; then
    fail "Set RUNISLE_DISK_ANCHOR for the new disk policy."
fi

case "$action" in
    check-disk)
        [[ $# == 0 ]] || usage
        if [[ -e "$state" ]]; then
            load_state
        else
            ensure_new "$state"
            disk_mode
            offline_images
            disk_check preflight
        fi
        ;;
    enroll-disk)
        [[ $# == 0 ]] || usage
        load_state
        disk_check enroll
        sync -f -- "$state"
        printf '%s\n' 'Bound the existing private state without moving its data. Use up to start it.'
        ;;
    up)
        [[ $# -le 1 ]] || usage
        if [[ ! -e "$state" ]]; then prepare_state "${1:-8080}"; fi
        load_state
        [[ $# -eq 0 || "$1" == "$RUNISLE_HOST_PORT" ]] || fail "This deployment already has a different loopback port."
        prepare_database
        start_services
        ;;
    init-admin)
        [[ $# -eq 3 ]] || usage
        load_state
        initialize_admin "$@"
        ;;
    backup)
        [[ $# -eq 1 ]] || usage
        load_state
        write_backup "$1"
        ;;
    restore)
        if [[ $# -ge 2 && "${!#}" == '--isolated' ]]; then
            isolated=true
            set -- "${@:1:$#-1}"
        fi
        [[ $# -ge 1 && $# -le 2 ]] || usage
        restore_backup "$@"
        ;;
    reconcile)
        [[ $# -ge 1 ]] || usage
        load_state
        compose exec -T api runisle reconcile-internal "$@"
        ;;
    review)
        [[ $# == 0 ]] || usage
        load_state
        recovery_review
        ;;
    release)
        [[ $# == 2 && "$1" == '--confirm-reconciled' && "$2" =~ ^[a-f0-9]{64}$ ]] || usage
        load_state
        compose stop api
        recovery_review "$2"
        ;;
    compose)
        [[ $# -ge 1 ]] || usage
        load_state "$@"
        if "$isolated"; then
            case "$1" in
                restart) [[ $# == 2 && "$2" == api ]] || usage ;;
                down) [[ $# == 1 || ( $# == 2 && "$2" == --volumes ) ]] || usage ;;
            esac
        fi
        if "$single_disk" && [[ "$1" == restart ]]; then
            backup_restart_checks api
        fi
        compose "$@"
        ;;
    *) usage ;;
esac
