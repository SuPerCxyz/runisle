#!/bin/bash
# Upgrade the verified 0073-single-row layout to 0074 on the original single disk.
# The operator must keep all client entry points quiescent until admission.
set +x
set -euo pipefail
umask 077
ulimit -c 0
export PATH=/usr/sbin:/usr/bin:/sbin:/bin LC_ALL=C
[[ $# = 5 && $5 = --from-0073-single-row ]]
source_release=$5
prior=0072_repository_access.sql
target=0074_snapshot_reclamation.sql
clone=${RUNISLE_BACKUP_REFLINK-never}
[[ $clone = always || $clone = never ]]
[[ $EUID = 0 && $1 =~ ^(preflight|upgrade|verify|admit|rollback)$ ]]
action=$1 bundle=$2 pin=$3 b=$4
[[ $b =~ ^/root/ri-upgrade-[A-Za-z0-9_-]{4,64}$ && $pin =~ ^[0-9a-f]{64}$ ]]
cd "$(dirname "$0")/../.."
source scripts/single-node/output-agent.sh
pg=/opt/runisle-postgres
data=$pg/var/lib/postgresql/data
store=/var/lib/runisle
native=/var/lib/runisle-native
web=/opt/runisle-web
api=/usr/local/bin/runisle
host=/usr/local/bin/runisle-native-host
config=/etc/runisle/worker.env
drop=/etc/systemd/system/runisle-native-host.service.d/factory.conf
egress=${drop%/*}/70-runisle-egress.conf
egress_unit(){ printf '%s\n' '[Service]' 'Environment=RUNISLE_NATIVE_EGRESS=1'; }
# 0070 introduced the Host drop-ins. Never replace or remove them during this migration.
uplink=${drop%/*}/80-runisle-uplink.conf
limits=${drop%/*}/85-runisle-limits.conf
uplink_mode=${RUNISLE_REQUIRE_UPLINK:-auto}
[[ $uplink_mode = auto || $uplink_mode = always ]]
network_assets=(/etc/systemd/system/runisle-cgroup.service.d/70-runisle-cpu.conf)
if [[ $uplink_mode = always || -e $uplink || -L $uplink || -e /etc/systemd/system/runisle-uplink.service ]];then
    uplink_mode=always
    network_assets+=(/etc/NetworkManager/conf.d/95-runisle-uplink.conf /etc/systemd/system/runisle-uplink.service /usr/local/sbin/runisle-uplink)
fi
check_egress(){
    local pid file
    [[ -f $egress && ! -L $egress && $(stat -c %u:%g:%a:%h "$egress") = 0:0:644:1 ]]
    egress_unit | cmp -s - "$egress"
    systemctl is-active --quiet runisle-native-host
    pid=$(systemctl show runisle-native-host -p MainPID --value)
    [[ $pid -gt 1 && /proc/$pid/exe -ef $host ]]
    grep -zFxq RUNISLE_NATIVE_EGRESS=1 "/proc/$pid/environ"
    [[ $(systemctl show runisle-cgroup -p CPUWeight --value) = 100 ]]
    for file in "${network_assets[@]}";do
        [[ -f $file && ! -L $file && $(stat -c %u:%g "$file") = 0:0 ]]
    done
    if [[ $uplink_mode = always ]];then
        [[ -f $uplink && ! -L $uplink && -f $limits && ! -L $limits ]]
        [[ $(stat -c %u:%g:%a "$limits") = 0:0:600 ]]
        systemctl is-active --quiet runisle-uplink
        [[ /proc/$pid/ns/net -ef /run/netns/runisle-uplink && ! /proc/$pid/ns/net -ef /proc/1/ns/net ]]
        [[ -z $(ip -4 route show default) ]]
        ip -n runisle-uplink -4 route show default | grep -Eq '^default via 10[.]223[.]71[.]2 dev ri-out( |$)'
        grep -zEq '^RUNISLE_RESERVED_CIDRS=.+' "/proc/$pid/environ"
    fi
}
check_bindings(){
    local file
    [[ $(cat "$b/uplink-mode") = "$uplink_mode" ]]
    for file in "${output_services[@]}";do
        diff -qr --exclude="$output_name" "$b/cold/runisle-$file.service.d" "/etc/systemd/system/runisle-$file.service.d" >/dev/null
    done
    for file in "${network_assets[@]}"; do cmp -s "$file" "$b/cold/network$file";done
}
repository(){ bash scripts/single-node/repository-service.sh "$@"; }
repo_state=/var/lib/runisle-repository
# Never copy the broker key into a database backup. The service checks its
# permissions. Bind the same untouched file across switch and rollback.
repository_identity(){
    stat -c '%d:%i:%u:%g:%a:%h:%s:%z' "$repo_state/master"
}
start_repository(){
    systemctl start runisle-repository
    for n in {1..80};do [[ -S /run/runisle-repository/broker.sock ]] && break;sleep .25;done
    repository check
}
stop_repository(){
    systemctl stop runisle-repository
    [[ $(systemctl show runisle-repository -p ActiveState --value) = inactive ]]
}
factory=/opt/runisle/image-factory
socket=/run/runisle-native/control.sock
sha(){ sha256sum "$1" | cut -d' ' -f1; }
db(){ chroot --userspec=70:70 "$pg" /usr/local/bin/psql -X -qAt -v ON_ERROR_STOP=1 -h /var/lib/postgresql -U postgres -d runisle "$@"; }
schema(){ [[ $(db -c 'SELECT max(version) FROM schema_migrations') = "$1" ]]; }
idle(){
    [[ -z $(ss -Htn state established 'sport = :8080') ]]
    [[ -z $(find /sys/fs/cgroup/runisle-native -mindepth 1 -type d -print -quit) ]]
    [[ $(db <<'SQL'
BEGIN READ ONLY;
SELECT NOT EXISTS (SELECT 1 FROM workspaces WHERE writer_id IS NOT NULL)
AND NOT EXISTS (SELECT 1 FROM operations WHERE status NOT IN ('succeeded','failed','cancelled'))
AND NOT EXISTS (SELECT 1 FROM runtime_sandboxes WHERE state NOT IN ('STOPPED','KILLED','DELETED'))
AND NOT EXISTS (SELECT 1 FROM runtime_executions WHERE state IN ('pending','running'))
AND NOT EXISTS (SELECT 1 FROM runtime_ptys WHERE closed_at IS NULL AND deadline_at>now())
AND NOT EXISTS (SELECT 1 FROM test_runs WHERE state IN ('queued','planning','running','cancelling'))
AND NOT EXISTS (SELECT 1 FROM agent_tasks WHERE state IN ('pending','running','cancel_requested'));
COMMIT;
SQL
) = t ]]
}
image_idle(){
    [[ $(db -c "SELECT NOT EXISTS (SELECT 1 FROM vm_image_revisions WHERE state IN ('uploading','queued','building','verifying','deleting','delete_failed') OR cleanup_pending)") = t ]]
    [[ -z $(find "$native/images" -maxdepth 1 -name '.*' -print -quit) ]]
}
image_rows(){
    db -c 'SELECT to_jsonb(v) FROM vm_image_revisions v ORDER BY tenant_id,id' | sha256sum | cut -d' ' -f1
}
same_images(){
    [[ $(repository_identity) = "$(cat "$b/repository-identity")" ]]
    cmp -s "$b/cold/runisle-repository.service" /etc/systemd/system/runisle-repository.service
    if [[ -e $native/snapshots || -e $b/cold/runisle-native/snapshots ]];then
        diff -qr "$b/cold/runisle-native/snapshots" "$native/snapshots" >/dev/null
    fi
    diff -qr "$b/cold/runisle-native/images" "$native/images" >/dev/null
    diff -qr "$b/cold/runisle/image-store" "$store/image-store" >/dev/null
    diff -qr "$b/cold/image-factory" "$factory" >/dev/null
    cmp -s "$b/cold/settings/worker.env" "$config"
    cmp -s "$b/cold/runisle-native-host.service.d/factory.conf" "$drop"
}
rows(){
    db <<'SQL' | sha256sum | cut -d' ' -f1
BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;
SELECT to_jsonb(m) FROM schema_migrations m WHERE version <= '0072_repository_access.sql' ORDER BY version;
SELECT to_jsonb(e) FROM runtime_executions e ORDER BY tenant_id,id;
SELECT to_jsonb(k) FROM api_keys k ORDER BY tenant_id,id;
SELECT to_jsonb(m) FROM tenant_memberships m ORDER BY tenant_id,user_id;
SELECT to_jsonb(c) FROM web_credentials c ORDER BY tenant_id,user_id;
SELECT to_jsonb(p) FROM projects p ORDER BY to_jsonb(p)::text;
SELECT to_jsonb(w) FROM workspaces w ORDER BY to_jsonb(w)::text;
SELECT to_jsonb(a) FROM sandbox_artifacts a ORDER BY tenant_id,id;
SELECT to_jsonb(s) FROM runtime_sandboxes s ORDER BY tenant_id,id;
SELECT to_jsonb(p) FROM project_members p ORDER BY tenant_id,project_id,user_id;
SELECT to_jsonb(p) FROM project_outbound_policies p ORDER BY tenant_id,project_id;
SELECT to_jsonb(g) FROM sandbox_guest_settings g ORDER BY tenant_id,sandbox_id;
SELECT to_jsonb(p) FROM personal_guest_settings p ORDER BY 1;
SELECT to_jsonb(s) FROM sandbox_personal_settings s ORDER BY 1;
SELECT to_jsonb(r) FROM project_revision_manifests r ORDER BY 1;
SELECT to_jsonb(w) FROM workspace_checkpoints w ORDER BY 1;
SELECT to_jsonb(e) FROM environment_images e ORDER BY 1;
SELECT to_jsonb(i) FROM image_builds i ORDER BY 1;
SELECT to_jsonb(v) FROM volumes v ORDER BY 1;
SELECT to_jsonb(s) FROM runtime_native_snapshots s ORDER BY 1;
SELECT to_jsonb(r) FROM personal_repository_access r ORDER BY 1;
SELECT to_jsonb(r) FROM sandbox_repository_bindings r ORDER BY 1;
COMMIT;
SQL
}
stop_db(){
    systemctl stop runisle-postgres
    [[ $(systemctl show runisle-postgres -p ActiveState --value) = inactive && ! -e $data/postmaster.pid ]]
    chroot --userspec=70:70 "$pg" /usr/local/bin/pg_controldata /var/lib/postgresql/data | grep -Eq '^Database cluster state: +shut down$'
}
start_db(){
    systemctl start runisle-postgres
    for i in {1..120};do
        if chroot --userspec=70:70 "$pg" /usr/local/bin/pg_isready -q -h /var/lib/postgresql -U postgres -d postgres;then return 0;fi
        sleep .25
    done
    return 1
}
start_host(){
    systemctl start runisle-native-host
    for i in {1..160};do
        if [[ -S $socket && $(stat -c %u:%g:%a "$socket") = 0:1477:660 ]];then return 0;fi
        sleep .25
    done
    return 1
}
open_api(){
    systemctl start runisle-worker runisle-api
    for i in {1..120};do
        if curl -q --noproxy '*' -fs --max-time 2 http://127.0.0.1:8080/readyz >/dev/null;then break;fi
        sleep .25
    done
    bash scripts/install-v4-single.sh status
    curl -q --noproxy '*' -fs --max-time 3 http://127.0.0.1:8080/ | cmp -s - "$web/index.html"
}
restore_original(){
    [[ ! -e $b/changing ]]
    start_db
    start_host
    check_egress
    start_repository
    open_api
}
# Existing receipts already occupy disk. Charge unsealed reservations in full,
# in addition to the 1.5 GiB image reserve and 1 GiB of operating headroom.
check_space(){
    local phase=$1 extra=${2:-0} held free
    held=$(db -c 'SELECT coalesce(sum(reservation),0) FROM vm_image_revisions WHERE receipt IS NULL')
    free=$(df --output=avail -B1 / | tail -1 | tr -d ' ')
    [[ $held =~ ^[0-9]{1,17}$ && $extra =~ ^[0-9]{1,17}$ && $free =~ ^[0-9]{1,17}$ ]]
    printf 'space %s: available=%s pending=%s additional=%s\n' "$phase" "$free" "$held" "$extra"
    (( free > held + 2684354560 + extra ))
}
check_budget(){
    local size reserve path
    for path in /root "$repo_state" "$data" "$native" "$store" "$web" "$factory" "$bundle";do
        [[ $(stat -c %d "$path") = "$(stat -c %d /)" ]]
    done
    size=$(du -sxB1 -c "$native" "$store" "$data" "$web" "$host" "$api" /etc/runisle "$factory" /etc/systemd/system/runisle-{api,worker,native-host,postgres,repository}.service* | awk 'END {print $1}')
    reserve=$(du -sxB1 -c "$data" "$bundle/web" "$bundle/runisle" "$bundle/runisle-native-host" | awk 'END {print $1}')
    [[ $size =~ ^[0-9]+$ && $reserve =~ ^[0-9]+$ && $(df --output=avail -B1 / | tail -1) -gt $((size+reserve+2147483648)) ]]
    [[ $(df --output=iavail /|tail -1) -gt $(($(find "$native" "$data" "$store" "$web" /etc/runisle|wc -l)*2+10000)) ]]
    if [[ $clone = always ]];then
        check_space clone "$((reserve + 268435456))"
    else
        check_space full "$((reserve + size))"
    fi
}
probe_clone(){
    [[ $clone = always ]] || return 0
    cp --reflink=always "$bundle/runisle" "$b/clone-check"
    cmp -s "$bundle/runisle" "$b/clone-check"
}
copy_cold(){
    cp -a --reflink="$clone" "$data" "$native" "$store" "$web" "$b/cold/"
}
base_schema(){
    schema "$prior"
    [[ $(db -c "SELECT to_regclass('runtime_snapshot_reclamation') IS NULL AND to_regclass('runtime_execution_outputs') IS NULL AND to_regclass('runtime_execution_chunks') IS NULL") = t ]]
}
new_schema(){
    schema "$target"
    [[ $(db -c 'SELECT NOT EXISTS (SELECT 1 FROM runtime_snapshot_reclamation) AND NOT EXISTS (SELECT 1 FROM runtime_execution_outputs) AND NOT EXISTS (SELECT 1 FROM runtime_execution_chunks)') = t ]]
}
preflight(){
    [[ ! -e $b && ! -L $b ]]
    bash scripts/install-v4-single.sh status
    idle
    base_schema
    [[ $(sha "$api") = 95c2d990c0071ce9643ef0f201c449585a74fbf59e48997e4bd78dfcacd2c5b1 ]]
    [[ $(sha "$host") = 3729baf7040fb8cc0231e77ad5a6c65ed6bc01de7c162dc81bcf1136a260553f ]]
    repository check
    [[ $(cd "$web" && find . -type f -printf '%P\0'|sort -z|xargs -0 sha256sum|sha256sum|cut -d' ' -f1) = 3bd50c31bf5df1f9f888a45ab1bc397d136bafae6cfea4c03b582d38ffe6eb47 ]]
    [[ $(sha "$bundle/image-init") = c4b064c947668b87db40d2d30f13486f6af76bcb306c70c42bf96a2fa06c1fc0 ]]
    output_preflight
    [[ $(sha "$bundle/output-guest-agent") = c80b7797938df387f2a13c80535912bfb0a5fc046be93d883fbeeb07d283f616 ]]
    [[ -f $drop && ! -L $drop && -d $factory && ! -L $factory && -d $native/images && -d $store/image-store ]]
    [[ $(stat -c %u:%g:%a "$store/image-store") = 1477:1477:700 ]]
    grep -Fxq 'RUNISLE_IMAGE_STORE=/var/lib/runisle/image-store' "$config"
    for item in "$host.next" "$api.next";do [[ ! -e $item && ! -L $item ]];done
    [[ ! -L ${drop%/*} && -c /dev/net/tun && -x /usr/sbin/ip ]]
    check_egress
    image_idle
    [[ $(stat -c %u:%g:%a:%h "$config") = 0:0:600:1 ]]
    [[ $(sha "$bundle/guest-agent") = bd19a2e8a9208832c5dc0e317e69f99d9f3a56a8a45984c72fe7f111628727be ]]
    [[ $(grep -c '^RUNISLE_OUTPUT_AGENT_SHA256=' "$config") = 0 ]]
    for file in api worker native-host;do
        [[ -d /etc/systemd/system/runisle-$file.service.d ]]
    done
    [[ $(stat -c %d /opt/runisle) = "$(stat -c %d /)" ]]
    [[ $(stat -c %u:%g:%a:%h "$factory/helper.ext4") = 0:0:400:1 ]]
    debugfs -R 'cat /sbin/runisle-guest' "$factory/helper.ext4" 2>/dev/null | cmp -s - "$bundle/guest-agent"
    [[ $(debugfs -R 'cat /sbin/image-init' "$factory/helper.ext4" 2>/dev/null | sha256sum | cut -d' ' -f1) = d20ff34e7f66791059263bc4ac0cd0a24c6645a5fcc1ea20334542e23d9c187d ]]
    grep -Fxq "RUNISLE_NATIVE_GUEST_AGENT_SHA256=$(sha "$bundle/guest-agent")" "$config"
    for file in jailer firecracker vmlinux marker root.ext4 work.ext4;do
        cmp -s "$bundle/$file" "/opt/runisle/$file"
    done
    [[ -z $(find "$data" "$store" "$web" "$native" ! -type d ! -type f -print -quit) ]]
    check_budget
}
backup(){
    mkdir -m0700 "$b"
    printf '%s\n' "$clone" >"$b/clone-mode"
    echo "$uplink_mode" >"$b/uplink-mode"
    probe_clone
    check_budget
    printf '%s\n' "$pin" >"$b/pin"
    trap 'if [[ ! -e $b/changing ]];then restore_original;fi' EXIT
    idle
    systemctl stop runisle-api runisle-worker
    idle
    base_schema
    rows >"$b/rows"
    printf '%s\n' "$prior" >"$b/prior"
    echo "$source_release" >"$b/source-release"
    image_idle
    image_rows >"$b/images"
    check_budget
    systemctl stop runisle-native-host
    stop_repository
    stop_db
    /usr/local/sbin/runisle-node-check
    mkdir "$b/cold"
    copy_cold
    cp -a /etc/runisle "$b/cold/settings"
    repository_identity >"$b/repository-identity"
    cp -a "$api" "$b/cold/api"
    cp -a "$host" "$b/cold/host"
    cp -a /etc/systemd/system/runisle-{api,worker,native-host,postgres,repository}.service* "$b/cold/"
    mkdir "$b/cold/network"
    cp -a --parents "${network_assets[@]}" "$b/cold/network/"
    check_bindings
    cp -a "$factory" "$b/cold/"
    same_images
    for path in "$data" "$native" "$store" "$web";do diff -qr "$path" "$b/cold/$(basename "$path")" >/dev/null;done
    diff -qr /etc/runisle "$b/cold/settings" >/dev/null
    cmp -s "$api" "$b/cold/api"
    cmp -s "$host" "$b/cold/host"
    (cd "$b/cold";find . -type f -print0|sort -z|xargs -0 sha256sum) >"$b/cold.sha256"
    sync -f "$b"
    start_db
    check_space cold 268435456
    touch "$b/changing"
    trap - EXIT
    echo 'Verified cold backup. API and worker remain closed.'
}
switch_web(){
    mv -T "$web/assets" "$b/previous-assets"
    mkdir -m0755 "$web/assets"
    install -m0644 "$bundle"/web/assets/* "$web/assets/"
    install -m0644 "$bundle/web/index.html" "$web/"
}
switch_build(){
    install -m0555 "$bundle/runisle" "$api.next"
    install -m0555 "$bundle/runisle-native-host" "$host.next"
    mv -T "$api.next" "$api"
    mv -T "$host.next" "$host"
    switch_web
    restorecon "$api" "$host"
    restorecon -R "$web"
    (cd "$store";setpriv --reuid=riapi --regid=riapi --clear-groups --no-new-privs env -i HOME="$store" PATH=/usr/local/bin:/usr/bin:/bin \
        RUNISLE_DATABASE_URL_FILE="$store/db" RUNISLE_OBJECT_DIR="$store/objects" "$api" migrate)
    new_schema
    output_install
    systemctl daemon-reload
    start_host
    start_repository
}
bound_backup(){
    [[ ! -L $b && $(stat -c %u:%g:%a "$b") = 0:0:700 && -f $b/changing && ! -e $b/admitted && ! -e $b/failed ]]
    [[ $(cat "$b/pin") = "$pin" && $(cat "$b/prior") = "$prior" ]]
    [[ $(cat "$b/source-release") = "$source_release" ]]
    check_bindings
    [[ $(cat "$b/clone-mode") = "$clone" ]]
    cmp -s /etc/runisle/single-node.json "$b/cold/settings/single-node.json"
    cmp -s "$native/host.id" "$b/cold/runisle-native/host.id"
    cmp -s "$host" "$b/cold/host" || cmp -s "$host" "$bundle/runisle-native-host"
    /usr/local/sbin/runisle-node-check
    for service in api worker; do [[ $(systemctl show "runisle-$service" -p ActiveState --value) = inactive ]]; done
    [[ -z $(ss -H -ltn 'sport = :8080') ]]
}
verify(){
    bound_backup
    (cd "$b/cold";sha256sum --quiet -c ../cold.sha256)
    repository check
    new_schema
    output_check
    output_running native-host
    idle
    [[ $(rows) = "$(cat "$b/rows")" ]]
    image_idle
    [[ $(image_rows) = "$(cat "$b/images")" ]]
    same_images
    cmp -s "$api" "$bundle/runisle"
    cmp -s "$host" "$bundle/runisle-native-host"
    diff -qr "$bundle/web" "$web" >/dev/null
    diff -qr "$b/cold/runisle/objects" "$store/objects" >/dev/null
    [[ $(stat -c %u:%g:%a "$store/image-store") = 1477:1477:700 ]]
    [[ -S $socket && -d $native/images && $(stat -c %u:%g:%a "$socket") = 0:1477:660 ]]
    systemctl is-active --quiet runisle-native-host
    grep -Fxq 'RUNISLE_IMAGE_STORE=/var/lib/runisle/image-store' "$config"
    check_egress
    check_space verified
    echo '0074 and prior data verified. API and worker remain closed.'
}
rollback(){
    bound_backup
    (cd "$b/cold";sha256sum --quiet -c ../cold.sha256)
    [[ -z $(find /sys/fs/cgroup/runisle-native -mindepth 1 -type d -print -quit) ]]
    diff -qr "$b/cold/runisle/objects" "$store/objects" >/dev/null
    image_idle
    [[ $(image_rows) = "$(cat "$b/images")" ]]
    same_images
    idle
    [[ $(rows) = "$(cat "$b/rows")" ]]
    if [[ $(db -c 'SELECT max(version) FROM schema_migrations') = "$prior" ]];then
        base_schema
    else
        new_schema
    fi
    check_space rollback "$(du -sxB1 "$b/cold/data" | cut -f1)"
    systemctl stop runisle-native-host
    stop_repository
    stop_db
    mkdir "$b/failed" "$b/failed/web" "$b/failed/data"
    output_rollback
    shopt -s dotglob nullglob
    changed=("$api" "$api.next" "$host" "$host.next")
    # Restore the verified cold cluster in its original directory, before admission only.
    mv -- "$data"/* "$b/failed/data/"
    cp -a --reflink="$clone" -- "$b/cold/data/." "$data/"
    diff -qr "$b/cold/data" "$data" >/dev/null
    mv -- "$web"/* "$b/failed/web/"
    cp -a -- "$b/cold/runisle-web/." "$web/"
    restorecon -R "$web"
    for path in "${changed[@]}"; do
        if [[ -e $path ]];then mv -T "$path" "$b/failed/$(basename "$path")";fi
    done
    cp -a "$b/cold/api" "$api"
    cp -a "$b/cold/host" "$host"
    restorecon "$api" "$host"
    /usr/local/sbin/runisle-node-check
    start_db
    base_schema
    [[ $(rows) = "$(cat "$b/rows")" ]]
    [[ $(image_rows) = "$(cat "$b/images")" ]]
    start_host
    check_egress
    start_repository
    open_api
}
if [[ $action != rollback ]];then
    python3 -IB scripts/single-node/node.py verify "$bundle" "$pin"
fi
case "$action" in
    preflight) preflight ;;
    upgrade) preflight; backup; switch_build; verify ;;
    verify) verify ;;
    admit)
        verify
        check_space admission
        # No automated return to the old DB after the first opportunity for writes.
        (set -C; date -u >"$b/admitted")
        sync -f "$b"
        open_api
        output_running native-host api worker ;;
    rollback) rollback ;;
esac

