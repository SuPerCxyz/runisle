#!/usr/bin/env bash
set -euo pipefail
umask 077

cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.."
if [[ $# -ne 2 || ( "$1" != --prepare && "$1" != --isolated-host ) ]]; then
    printf '%s\n' 'Usage: bash scripts/test-native-jailer.sh --prepare NEW_ASSET_DIR' \
        '       bash scripts/test-native-jailer.sh --isolated-host TRUSTED_ASSET_DIR (root on an authorized KVM host)' >&2
    exit 2
fi
mode=$1
assets=$(realpath -m -- "$2")
lock() {
    python3 -c 'import json,sys; print(json.load(open("versions.lock.json"))["native_runtime"][sys.argv[1]])' "$1"
}
if [[ $mode == --prepare ]]; then
    temporary=$(mktemp -d)
    trap 'python3 -c '\''import shutil,sys; shutil.rmtree(sys.argv[1])'\'' "$temporary"' EXIT
    version=$(lock firecracker)
    kernel=$(lock guest_kernel_source)
    if [[ -n ${RUNISLE_NATIVE_SMOKE_CACHE:-} ]]; then
        cp -- "$RUNISLE_NATIVE_SMOKE_CACHE/"{firecracker.tgz,vmlinux,kernel.config} "$temporary/"
    else
        curl --fail --silent --show-error --location --max-time 90 \
            "https://github.com/firecracker-microvm/firecracker/releases/download/$version/firecracker-$version-x86_64.tgz" -o "$temporary/firecracker.tgz"
        curl --fail --silent --show-error --location --max-time 90 "$kernel" -o "$temporary/vmlinux"
        curl --fail --silent --show-error --location --max-time 90 "$kernel.config" -o "$temporary/kernel.config"
    fi
    printf '%s  %s\n' "$(lock release_sha256)" "$temporary/firecracker.tgz" \
        "$(lock guest_kernel_sha256)" "$temporary/vmlinux" "$(lock guest_kernel_config_sha256)" "$temporary/kernel.config" | sha256sum -c
    release_dir=release-$version-x86_64
    for binary in firecracker jailer; do
        tar -xzf "$temporary/firecracker.tgz" -O "$release_dir/$binary-$version-x86_64" > "$temporary/$binary"
        chmod 0500 "$temporary/$binary"
        printf '%s  %s\n' "$(lock "${binary}_sha256")" "$temporary/$binary" | sha256sum -c
    done
    guest="$temporary/guest"
    # Keep the staging root private. mkfs.ext4 preserves builder UID and
    # directory modes, but the Guest runs BusyBox as UID 1000.
    mkdir -- "$guest"
    mkdir -m 0755 -- "$guest"/{bin,etc}
    mkdir -p "$guest"/{sbin,usr/local/share,proc,sys/fs/cgroup,tmp,workspace,dev}
    busybox=${RUNISLE_NATIVE_SMOKE_BUSYBOX:-/usr/bin/busybox}
    if [[ ! -x $busybox ]] || readelf -l "$busybox" | grep -q INTERP; then
        printf '%s\n' 'Provide a static BusyBox for the Jailer Guest.' >&2
        exit 2
    fi
    install -m 0555 "$busybox" "$guest/bin/busybox"
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -buildvcs=false -trimpath -o "$guest/sbin/runisle-guest" ./cmd/runisle-guest
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -buildvcs=false -trimpath -o "$temporary/runisle-native-host" ./cmd/runisle-native-host
    printf '%s\n' 'root:x:0:0::/:/bin/false' 'runisle:x:1000:1000::/workspace:/bin/false' > "$guest/etc/passwd"
    printf 'RunIsle Jailer smoke / Firecracker %s\n' "$version" > "$temporary/marker"
    cp -- "$temporary/marker" "$guest/usr/local/share/runisle-build"
    truncate -s 32M "$temporary/root.ext4" "$temporary/work.ext4"
    mkfs.ext4 -q -F -m 0 -d "$guest" "$temporary/root.ext4"
    mkfs.ext4 -q -F -m 0 "$temporary/work.ext4"
    mkdir -- "$assets"
    mv -- "$temporary/"{firecracker,jailer,vmlinux,root.ext4,work.ext4,marker,runisle-native-host} "$assets/"
    (
        cd -- "$assets"
        sha256sum firecracker jailer vmlinux root.ext4 work.ext4 marker runisle-native-host | tee SHA256SUMS
    )
    exit 0
fi

if [[ $(id -u) != 0 || $(uname -m) != x86_64 || $(stat -fc %T /sys/fs/cgroup) != cgroup2fs ||
      ! -c /dev/kvm || ! -c /dev/net/tun ]] || ! command -v debugfs >/dev/null; then
    printf '%s\n' 'Native Jailer requires a root x86_64 KVM test host with cgroup v2, TUN and debugfs.' >&2
    exit 2
fi
for controller in cpu memory pids; do
    if ! grep -qw "$controller" /sys/fs/cgroup/cgroup.subtree_control; then
        printf 'Required cgroup v2 controller is disabled: %s\n' "$controller" >&2
        exit 2
    fi
done
stage=$(mktemp -d /opt/rnj-XXXXXXXX)
cgroup=/sys/fs/cgroup/${stage##*/}
created_cgroup=0
host_pid=
phase=start
cleanup() {
    local result=$?
    if [[ -n $host_pid ]]; then
        if kill -0 "$host_pid" 2>/dev/null; then
            kill -TERM "$host_pid" || result=1
        fi
        wait "$host_pid" || result=1
    fi
    if [[ $created_cgroup == 1 && -d $cgroup ]] && ! rmdir -- "$cgroup"; then
        printf 'Test cgroup supports recovery with the retained Host configuration: %s\n' "$stage" >&2
        return 1
    fi
    if (( result != 0 )); then
        printf 'jailer_test_failed phase=%s stage=%s\n' "$phase" "$stage" >&2
        if [[ -s "$stage/host.log" ]]; then
            tail -20 -- "$stage/host.log" >&2
        fi
    fi
    python3 -c 'import shutil,sys; shutil.rmtree(sys.argv[1])' "$stage" || result=1
    if [[ -e $stage || -e $cgroup ]]; then
        result=1
    elif ((result == 0)); then
        printf '%s\n' 'jailer_test_temp_directory=removed jailer_test_cgroup=removed'
    fi
    return "$result"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
install -m 0500 -- "$assets/"{firecracker,jailer,runisle-native-host} "$stage/"
install -m 0400 -- "$assets/"{vmlinux,root.ext4,work.ext4,marker,SHA256SUMS} "$stage/"
(
    cd -- "$stage"
    sha256sum -c SHA256SUMS
)
printf '%s  %s\n' "$(lock firecracker_sha256)" "$stage/firecracker" "$(lock jailer_sha256)" "$stage/jailer" \
    "$(lock guest_kernel_sha256)" "$stage/vmlinux" | sha256sum -c
mkdir "$cgroup"
created_cgroup=1
printf '%s\n' '+cpu +memory +pids' > "$cgroup/cgroup.subtree_control"
mkdir -m 0711 "$stage/rpc"
chmod 0711 "$stage"
python3 - "$stage" <<'PY'
import hashlib
import json
import pathlib
import secrets
import sys

stage = pathlib.Path(sys.argv[1])

def asset(name):
    path = stage / name
    digest = hashlib.sha256()
    with path.open("rb") as content:
        for block in iter(lambda: content.read(1 << 20), b""):
            digest.update(block)
    return {"Path": str(path), "SHA256": digest.hexdigest()}

client = 65534
used = set()
for entry in pathlib.Path("/proc").glob("[0-9]*/status"):
    try:
        for field in entry.read_text().splitlines():
            key, _, value = field.partition(":")
            if key in ("Uid", "Gid"):
                used.update(int(item) for item in value.split())
    except (FileNotFoundError, ProcessLookupError):
        pass
for account_file in ("/etc/passwd", "/etc/group"):
    used.update(int(line.split(":")[2]) for line in pathlib.Path(account_file).read_text().splitlines() if ":" in line)
while (owner := 1000000000 + secrets.randbelow(1000000000)) in used:
    pass

config = {
    "Socket": str(stage / "rpc" / "control.sock"),
    "ClientUID": client,
    "ClientGID": client,
    "Host": {
        "Root": str(stage / "state"), "Firecracker": asset("firecracker"), "Jailer": asset("jailer"),
        "Kernel": asset("vmlinux"), "RootFS": asset("root.ext4"), "Scratch": asset("work.ext4"),
        "MarkerSHA256": asset("marker")["SHA256"], "ParentCgroup": stage.name,
        "FirstUID": owner, "FirstGID": owner, "MaxVMs": 1, "MaxCPUCount": 1, "MaxMemoryMB": 192,
    },
}
(stage / "config.json").write_text(json.dumps(config))
PY

run_host() {
    "$stage/runisle-native-host" "$stage/config.json" >> "$stage/host.log" 2>&1 &
    host_pid=$!
    for _ in {1..50}; do
        if [[ -S "$stage/rpc/control.sock" ]]; then
            return
        fi
        kill -0 "$host_pid"
        sleep 0.1
    done
    return 1
}
rpc() {
    python3 -c 'import json,sys
request=json.load(sys.stdin)
if request["Action"] != "describe":
    request.setdefault("ExpectedDescription",json.loads(sys.argv[1])["Description"])
json.dump(request,sys.stdout)' "${description:-}" <<< "$1" | setpriv --reuid=65534 --regid=65534 --clear-groups --no-new-privs \
        curl --fail --silent --show-error --noproxy '*' --max-time 25 --unix-socket "$stage/rpc/control.sock" -H 'Content-Type: application/json' \
        --data-binary @- http://localhost/rpc
}
expect_host_usage() {
    rpc '{"Action":"status"}' | python3 -c 'import json,sys
reply=json.load(sys.stdin)
assert reply["Error"] is None,reply
status=reply["HostStatus"]
assert status["kvm_verified"] and status["architecture"]=="amd64",status
assert status["jailer_version"]==status["firecracker_version"]==sys.argv[2],status
assert status["available_memory_mib"]>0 and status["cpu_count"]>0,status
assert status["guest_disk_bytes"]>64*1024*1024 and status["guest_slots"]==1,status
assert status["active_guests"]==int(sys.argv[1]),status
print("host_agent=" + status["agent_version"] + " kvm_verified=true active_guests=" + sys.argv[1])' "$1" "$(lock firecracker)"
}
expect_state() {
    python3 -c 'import json,sys; value=json.load(sys.stdin); assert value["Error"] is None and value["Instance"]["provider_state"] == sys.argv[1], value' "$1"
}

write_recovery_marker() {
    local ref=$1 tag=$2 payload=$3 content
    content=$(printf '%s' "$payload" | base64 -w0)
    rpc "{\"Action\":\"write\",$ref,\"Path\":\"recovery-marker\",\"Tag\":\"$tag\",\"Content\":\"$content\"}" |
        python3 -c 'import json,sys; v=json.load(sys.stdin); assert v["Error"] is None,v'
    rpc "{\"Action\":\"exec\",$ref,\"Command\":{\"Executable\":\"/bin/busybox\",\"Args\":[\"sync\"],\"Directory\":\"/workspace\",\"Timeout\":5000000000,\"Tag\":\"sync-recovery-marker\"}}" |
        python3 -c 'import json,sys; v=json.load(sys.stdin); assert v["Error"] is None and v["Exit"]["Code"] == 0,v'
}

verify_recovery_disk() {
    local asset_id=$1 ref=$2 payload=$3 target="$stage/state/recovery/$1.ext4"
    [[ -f "$target" && $(stat -c '%u:%g:%a' "$target") == 0:0:600 ]]
    [[ $(debugfs -R 'cat /recovery-marker' "$target" 2>/dev/null) == "$payload" ]]
    rpc "{\"Action\":\"get\",$ref}" | python3 -c 'import json,sys; v=json.load(sys.stdin); i=v["Instance"]; asset=i["WorkspaceRecovery"]
assert v["Error"] is None and i["provider_state"] == "stopped", v
assert asset["asset_id"] == sys.argv[1] and asset["tenant_id"] == "jailer-fixture" and asset["project_id"] == "recovery-test" and asset["sandbox_id"] == sys.argv[1], asset
assert asset["workspace_id"] == "fixture-workspace" and asset["incarnation_id"] == sys.argv[1] and asset["generation"] == 7 and asset["lease_epoch"] == 3,asset
assert asset["size_bytes"] > 0 and "path" not in asset, asset
print("native_recovery_disk=" + asset["asset_id"] + " size=" + str(asset["size_bytes"]))' "$asset_id"
}

create_bound_guest() {
    local id=$1 duration=$2
    rpc "{\"Action\":\"create\",\"Create\":{\"BuildRef\":\"$build\",\"CreationKey\":\"$id\",\"Timeout\":$duration,
        \"NativeWorkspace\":{\"tenant_id\":\"jailer-fixture\",\"project_id\":\"recovery-test\",\"sandbox_id\":\"$id\",\"workspace_id\":\"fixture-workspace\",
        \"incarnation_id\":\"$id\",\"generation\":7,\"lease_epoch\":3}}}" | expect_state running
}

run_host
test "$(curl --silent --show-error --noproxy '*' --max-time 5 --unix-socket "$stage/rpc/control.sock" --output /dev/null \
    --write-out '%{http_code}' --data-binary '{"Action":"describe"}' http://localhost/rpc)" = 403
description=$(rpc '{"Action":"describe"}')
read -r build marker fingerprint < <(python3 -c 'import json,sys; v=json.load(sys.stdin); assert v["Error"] is None,v
d=v["Description"]; print(d["BuildRef"],d["MarkerSHA256"],d["Fingerprint"])' <<< "$description")
ref='"Ref":{"ID":"jailer-smoke","CreationKey":"jailer-smoke"}'
expect_host_usage 0
rpc '{"Action":"status","ExpectedDescription":{}}' | python3 -c 'import json,sys
v=json.load(sys.stdin)
assert v["Error"]["Code"]=="RUNTIME_OWNER_MISMATCH",v'
create_bound_guest jailer-smoke 120000000000
expect_host_usage 1
rpc "{\"Action\":\"probe\",$ref,\"MarkerSHA256\":\"$marker\"}" | python3 -c 'import json,sys; v=json.load(sys.stdin)
r=v["Readiness"]; assert v["Error"] is None and r["GuestAgentReady"] and r["BuildVerified"],v
print("guest_agent=" + r["GuestAgentVersion"])'
rpc "{\"Action\":\"exec\",$ref,\"Command\":{\"Executable\":\"/bin/busybox\",\"Args\":[\"id\",\"-u\"],\"Directory\":\"/workspace\",\"Timeout\":5000000000,\"Tag\":\"verify-guest-uid\"}}" |
    python3 -c 'import json,sys; v=json.load(sys.stdin); e=v["Exit"]
assert v["Error"] is None and e["Code"] == 0 and e["Stdout"].strip() == "1000",v
print("guest_uid=1000")'
write_recovery_marker "$ref" recovery-crash 'Jailer restored uncheckpointed Guest data'

phase=isolation
child="$cgroup/jailer-smoke"
jail="$stage/state/j/firecracker/jailer-smoke/root"
mapfile -t jailed_pids < "$child/cgroup.procs"
pid=
for candidate in "${jailed_pids[@]}"; do
    if [[ $(cat "/proc/$candidate/comm" 2>/dev/null) == firecracker ]]; then
        test -z "$pid"
        pid=$candidate
    fi
done
test -n "$pid"
vmm_root=$(readlink "/proc/$pid/root")
vmm_root_inode=$(stat -Lc '%d:%i' "/proc/$pid/root")
vmm_uid=$(awk '/^Uid:/{print $2}' "/proc/$pid/status")
vmm_gid=$(awk '/^Gid:/{print $2}' "/proc/$pid/status")
read -r expected_uid expected_gid < <(python3 -c 'import json,sys; h=json.load(open(sys.argv[1]))["Host"]; print(h["FirstUID"],h["FirstGID"])' "$stage/config.json")
cpu_limit=$(cat "$child/cpu.max")
memory_limit=$(cat "$child/memory.max")
process_limit=$(cat "$child/pids.max")
printf 'jailer_pid=%s uid=%s gid=%s root=%s cpu.max=%s memory.max=%s pids.max=%s\n' \
    "$pid" "$vmm_uid" "$vmm_gid" "$vmm_root" "$cpu_limit" "$memory_limit" "$process_limit"
test "$vmm_root_inode" = "$(stat -Lc '%d:%i' "$jail")"
test "$vmm_root_inode" != "$(stat -Lc '%d:%i' /)"
test "$(readlink "/proc/$pid/ns/mnt")" != "$(readlink "/proc/$$/ns/mnt")"
printf '%s\n' 'jailer_root_inode=verified mount_namespace=isolated'
test "$vmm_uid" = "$expected_uid"
test "$vmm_gid" = "$expected_gid"
test "$cpu_limit" = '100000 100000'
test "$memory_limit" = 402653184
test "$process_limit" = 68
test -S "$jail/api.sock"
test -S "$jail/v.sock"
test "$(stat -c %u "$jail")" = "$expected_uid"
test "$(stat -c %g "$jail")" = "$expected_gid"
foreign='"Ref":{"ID":"jailer-smoke","CreationKey":"other-owner"}'
rpc "{\"Action\":\"get\",$foreign}" | python3 -c 'import json,sys; v=json.load(sys.stdin); assert v["Error"]["Code"] == "PROVIDER_NOT_FOUND",v'

phase=recover
kill -KILL "$host_pid"
set +e
wait "$host_pid"
status=$?
set -e
host_pid=
test "$status" = 137
test -f "$stage/state/claims/jailer-smoke.json"
test -d "$jail"
# Mirror the service manager's removal of its RuntimeDirectory between runs.
rm -- "$stage/rpc/control.sock"
run_host
after=$(rpc '{"Action":"describe"}')
test "$(python3 -c 'import json,sys; v=json.load(sys.stdin); assert v["Error"] is None,v; print(v["Description"]["Fingerprint"])' <<< "$after")" = "$fingerprint"
rpc "{\"Action\":\"get\",$ref}" | expect_state stopped
expect_host_usage 0
test ! -e "$child"
test ! -e "$jail"
test ! -e "$stage/state/vms/jailer-smoke"
for candidate in "${jailed_pids[@]}"; do
    if [[ -r /proc/$candidate/status ]]; then
        awk '/^State:/ { if ($2 != "Z") exit 1 }' "/proc/$candidate/status"
    fi
done
printf 'jailer_recovery=stopped jailer_disk_and_sockets=removed jailed_processes=%s\n' "${#jailed_pids[@]}"
verify_recovery_disk jailer-smoke "$ref" 'Jailer restored uncheckpointed Guest data'

phase=deadline
ref='"Ref":{"ID":"jailer-deadline","CreationKey":"jailer-deadline"}'
create_bound_guest jailer-deadline 15000000000
rpc "{\"Action\":\"probe\",$ref,\"MarkerSHA256\":\"$marker\"}" | python3 -c 'import json,sys; v=json.load(sys.stdin)
assert v["Error"] is None and v["Readiness"]["GuestAgentReady"],v'
write_recovery_marker "$ref" recovery-deadline 'Jailer retained Guest writes after hard deadline'
for _ in {1..225}; do
    if [[ -f "$stage/state/recovery/jailer-deadline.ext4" && ! -e "$cgroup/jailer-deadline" &&
        ! -e "$stage/state/vms/jailer-deadline" && ! -e "$stage/state/j/firecracker/jailer-deadline" ]]; then
        break
    fi
    sleep 0.1
done
test ! -e "$cgroup/jailer-deadline"
test ! -e "$stage/state/vms/jailer-deadline"
test ! -e "$stage/state/j/firecracker/jailer-deadline"
verify_recovery_disk jailer-deadline "$ref" 'Jailer retained Guest writes after hard deadline'
printf '%s\n' 'native_deadline_timer=stopped native_disk_contents=verified'
