#!/usr/bin/env bash
# GIT-025 + PE-028. Explicit offline assets only. Run on a dedicated test host.
set -euo pipefail
set +x
umask 077
if [[ $# -ne 2 || ! $1 =~ ^--(prepare|prepare-power|isolated-host|isolated-power)$ ]]; then
    printf '%s\n' 'Usage: test-native-agent-git.sh --prepare[-power] NEW_DIR | --isolated-{host,power} TRUSTED_DIR' >&2
    exit 2
fi
assets=$(realpath -m -- "$2")
files=(firecracker jailer vmlinux root.ext4 work.ext4 marker guest-agent runisle-native-host native-test versions.lock.json test-native-agent-git.sh single_disk.py disk.py)
power=false
if [[ "$1" == *-power ]]; then
    files+=(runisle observe.py)
    power=true
fi
if [[ "$1" == --prepare* ]]; then
    cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.."
    : "${RUNISLE_NATIVE_SMOKE_CACHE:?use a local release cache}"
    : "${RUNISLE_NATIVE_SMOKE_BUSYBOX:?supply the pinned static BusyBox}"
    : "${RUNISLE_NATIVE_SMOKE_GO_CACHE:?supply the pinned offline Go archives}"
    : "${RUNISLE_NATIVE_SMOKE_GIT_ROOT:?supply the Git fixture root}"
    [[ ! -e "$assets" && ! -L "$assets" ]]
    temporary=$(mktemp -d)
    trap 'python3 -c '\''import shutil,sys; shutil.rmtree(sys.argv[1])'\'' "$temporary"' EXIT
    build="$temporary/build"
    guest="$temporary/guest"
    printf '%s  %s\n' df12634c17fcdca839ae5dc47d7627b7558511f7645de7c99ccf097a0f28ed5b "$RUNISLE_NATIVE_SMOKE_BUSYBOX" | sha256sum -c
    # Reuse the production Jailer asset verifier. No fixture build tags.
    bash scripts/test-native-jailer.sh --prepare "$build"
    export CGO_ENABLED=0 GOOS=linux GOARCH=amd64
    if "$power"; then
        cp -- scripts/nativesnapshot/observe.py "$build/"
        go build -buildvcs=false -trimpath -o "$build/runisle" ./cmd/runisle
        go test -buildvcs=false -trimpath -c -o "$build/native-test" ./scripts/nativesnapshot
    else
        go test -buildvcs=false -trimpath -c -o "$build/native-test" ./scripts/nativeagent
    fi
    go build -buildvcs=false -trimpath -o "$build/guest-agent" ./cmd/runisle-guest
    (
        umask 022
        mkdir -p "$guest"/{bin,sbin,usr/local/share,usr/bin,proc,sys/fs/cgroup,tmp,workspace,dev,etc,opt,lib64,lib/x86_64-linux-gnu}
        install -m 0555 "$RUNISLE_NATIVE_SMOKE_BUSYBOX" "$guest/bin/busybox"
        install -m 0555 "$build/guest-agent" "$guest/sbin/runisle-guest"
        while read -r digest name; do
            install -m 0555 "$RUNISLE_NATIVE_SMOKE_GIT_ROOT/$name" "$guest/$name"
            printf '%s  %s\n' "$digest" "$guest/$name" | sha256sum -c
        done <<'GITFILES'
2a8c18fbf43da9f692d75474c72bea9dfd796c260b0f3dfe456376abc3bbd668 usr/bin/git
1cd555ac46b7887edeaf3c42aac5408c8135e52f6b37870da2cf82d5fe14e829 lib/x86_64-linux-gnu/ld-linux-x86-64.so.2
d8db8739a1633c972cec6a4fe0566bdcec6fd088f98723492ab0361f66238f75 lib/x86_64-linux-gnu/libc.so.6
e00576d71d81d3ba0cfa4903c835a44a8723aac96f72f79ff75200b4cff9071b lib/x86_64-linux-gnu/libpcre2-8.so.0
9b64150b28505a33d6bc3ecf709c279f6de97a1c184dbda65d06ee4537f6d286 lib/x86_64-linux-gnu/libz.so.1
GITFILES
        ln -s ../lib/x86_64-linux-gnu/ld-linux-x86-64.so.2 "$guest/lib64/ld-linux-x86-64.so.2"
        while read -r version digest path; do
            archive="go$version.linux-amd64.tar.gz"
            cp -- "$RUNISLE_NATIVE_SMOKE_GO_CACHE/$archive" "$temporary/$archive"
            printf '%s  %s\n' "$digest" "$temporary/$archive" | sha256sum -c
            mkdir -- "$guest/$path"
            tar --no-same-owner --same-permissions --strip-components=1 -xzf "$temporary/$archive" -C "$guest/$path"
        done <<'GOFILES'
1.24.0 dea9ca38a0b852a74e81c26134671af7c0fbe65d81b0dc1c5bfe22cf7d4c8858 usr/local/go
1.25.0 2852af0cb20a13139b3448992e69b868e50ed0f8a1e5940ee1de9e19a123b613 opt/go-1.25.0
GOFILES
        ln -s /opt/go-1.25.0/bin/go "$guest/usr/bin/go"
        printf '%s\n' 'root:x:0:0::/:/bin/false' 'runisle:x:1000:1000::/workspace:/bin/false' > "$guest/etc/passwd"
        printf '%s\n' 'PATH=/usr/local/bin:/usr/bin:/bin' > "$guest/etc/profile"
        printf '%s\n' '[init]' 'defaultBranch = main' > "$guest/etc/gitconfig"
        printf '%s\n' 'RunIsle isolated Git and Go agents' > "$guest/usr/local/share/runisle-build"
        cp -- "$guest/usr/local/share/runisle-build" "$build/marker"
    )
    truncate -s 720M "$build/root.ext4"
    mkfs.ext4 -q -F -m 0 -d "$guest" "$build/root.ext4"
    truncate -s 128M "$build/work.ext4"
    mkfs.ext4 -q -F -m 0 "$build/work.ext4"
    cp -- versions.lock.json scripts/test-native-agent-git.sh scripts/single_disk.py scripts/nativeagent/disk.py "$build/"
    mkdir -- "$assets"
    for asset in "${files[@]}"; do mv -- "$build/$asset" "$assets/"; done
    (cd "$assets"; sha256sum "${files[@]}" > SHA256SUMS; sha256sum SHA256SUMS)
    exit 0
fi

# The manifest digest must be taken from the trusted preparation step.
[[ ${RUNISLE_AGENT_HOST_CONFIRM:-} == isolated-kvm && ${RUNISLE_AGENT_MANIFEST_SHA256:-} =~ ^[a-f0-9]{64}$ ]]
[[ $(id -u) == 0 && $(uname -m) == x86_64 && $(stat -fc %T /sys/fs/cgroup) == cgroup2fs ]]
[[ -c /dev/kvm && -c /dev/net/tun && -x /usr/bin/git && -S /var/run/docker.sock ]]
[[ -z ${DOCKER_HOST:-} && -z ${DOCKER_CONTEXT:-} ]]
while IFS= read -r variable; do
    if [[ "$variable" =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]]; then export -n "$variable"; fi
done < <(compgen -e)
export PATH=/usr/sbin:/usr/bin:/sbin:/bin DOCKER_HOST=unix:///var/run/docker.sock
export LC_ALL=C
# The optional host-local interpreter is used only by the production disk proof.
proof_python=${RUNISLE_AGENT_DISK_PYTHON:-/usr/bin/python3}
[[ "$proof_python" == /* && -x "$proof_python" && -f "$proof_python" ]]
proof_python=$(realpath -e -- "$proof_python")
[[ $(stat -c %u "$proof_python") == 0 && $(( 8#$(stat -c %a "$proof_python") & 022 )) == 0 ]]
parent=$(dirname -- "$proof_python")
while [[ "$parent" != / ]]; do
    mode=$(( 8#$(stat -c %a "$parent") ))
    [[ $(stat -c %u "$parent") == 0 ]] && (( (mode & 022) == 0 || (mode & 01000) != 0 )) || exit 2
    parent=$(dirname -- "$parent")
done
"$proof_python" -I -B -S -c 'import hashlib, pathlib, sys, tomllib; sys.exit(0 if sys.version_info >= (3, 11) and hasattr(hashlib, "file_digest") else 1)'
for controller in cpu memory pids; do grep -qw "$controller" /sys/fs/cgroup/cgroup.subtree_control; done
[[ $(stat -c %u:%a "$assets") == 0:700 ]]
script=$(realpath -- "${BASH_SOURCE[0]}")
cd "$assets"
for asset in "${files[@]}" SHA256SUMS; do
    [[ -f "$asset" && ! -L "$asset" && $(stat -c %u:%h "$asset") == 0:1 ]]
done
printf '%s  SHA256SUMS\n' "$RUNISLE_AGENT_MANIFEST_SHA256" | sha256sum -c
sha256sum "${files[@]}" | cmp - SHA256SUMS
cmp "$script" test-native-agent-git.sh
image=$(python3 -c 'import json; print(json.load(open("versions.lock.json"))["control_plane"]["postgres_image"])')
[[ "$image" =~ ^postgres:[0-9.]+-alpine@sha256:[a-f0-9]{64}$ ]]
docker image inspect "$image" >/dev/null
stage=$(mktemp -d /opt/rnj-XXXXXXXX)
cg=/sys/fs/cgroup/${stage##*/}
host=
driver=
pg=
pgvolume=
created=0
cleanup() {
    local result=$?
    trap - EXIT INT TERM
    for pid in "$driver" "$host"; do
        if [[ -n "$pid" ]]; then
            if kill -0 "$pid" 2>/dev/null; then kill -TERM "$pid" || result=1; fi
            wait "$pid" || result=1
        fi
    done
    if [[ -n "$pg" ]]; then
        docker stop --time 5 "$pg" >/dev/null || result=1
        remaining=$(docker ps -aq --no-trunc --filter "id=$pg") || result=1
        [[ -z "$remaining" ]] || result=1
        if [[ -n "$pgvolume" ]]; then
            for _ in {1..20}; do
                volumes=$(docker volume ls -q --filter "name=^$pgvolume$") || result=1
                [[ -z "$volumes" && ! -e "$pgroot" ]] && break
                sleep 0.1
            done
            [[ -z "$volumes" && ! -e "$pgroot" ]] || result=1
        fi
    fi
    if [[ "$created" == 1 && -d "$cg" ]] && ! rmdir -- "$cg"; then
        printf '%s\n' 'The isolated cgroup remains populated. Preserving test state.' >&2
        exit 1
    fi
    python3 -c 'import pathlib,shutil,sys; path=pathlib.Path(sys.argv[1]); assert path.parent==pathlib.Path("/opt") and path.name.startswith("rnj-"); shutil.rmtree(path)' "$stage" || result=1
    if [[ -e "$stage" || -e "$cg" ]]; then result=1; fi
    printf 'isolated_runtime_cleanup_exit=%d\n' "$result"
    exit "$result"
}
trap cleanup EXIT
trap 'exit 130' INT TERM
mkdir -m 0700 "$stage/docker"
export DOCKER_CONFIG="$stage/docker"
install -m 0500 firecracker jailer runisle-native-host "$stage"
install -m 0555 native-test "$stage"
if "$power"; then install -m 0555 runisle "$stage"; fi
install -m 0400 vmlinux root.ext4 work.ext4 marker "$stage"
mkdir -- "$cg"
created=1
printf '%s\n' '+cpu +memory +pids' > "$cg/cgroup.subtree_control"
mkdir -m 0711 -- "$stage/rpc"
chmod 0711 -- "$stage"
client=$(python3 - "$stage" "$power" <<'PY'
import hashlib,json,pathlib,secrets,sys
stage=pathlib.Path(sys.argv[1])
def asset(name):
    file=stage/name
    digest=hashlib.sha256()
    with file.open("rb") as stream:
        for chunk in iter(lambda: stream.read(1<<20), b""):
            digest.update(chunk)
    return {"Path": str(file), "SHA256": digest.hexdigest()}
used=set()
for f in pathlib.Path("/proc").glob("[0-9]*/status"):
    try:
        for line in f.read_text().splitlines():
            if line.startswith(("Uid:","Gid:")):
                used.update(map(int,line.split()[1:]))
    except (FileNotFoundError,ProcessLookupError):
        pass
for path in ("/etc/passwd","/etc/group"):
    used.update(int(line.split(":")[2]) for line in pathlib.Path(path).read_text().splitlines() if ":" in line)
while True:
    uid=1_000_000_000+secrets.randbelow(1_000_000_000)
    if used.isdisjoint({uid,uid+1,uid+2}):
        break
config={"Socket":str(stage/"rpc"/"control.sock"),"ClientUID":uid+2,"ClientGID":uid+2,
        "Host":{"Root":str(stage/"state"),"Firecracker":asset("firecracker"),"Jailer":asset("jailer"),
                "Kernel":asset("vmlinux"),"RootFS":asset("root.ext4"),"Scratch":asset("work.ext4"),
                "MarkerSHA256":asset("marker")["SHA256"],"ParentCgroup":stage.name,"FirstUID":uid,"FirstGID":uid,
                "MaxVMs":2,"MaxCPUCount":1,"MaxMemoryMB":256,"GracefulStop":True}}
if sys.argv[2]=="true":
    config["Host"].update(ResidentPause=True, FullSnapshot=True)
(stage/"config.json").write_text(json.dumps(config))
print(uid+2)
PY
)
install -d -m 0700 -o "$client" -g "$client" "$stage/objects"
"$stage/runisle-native-host" "$stage/config.json" >"$stage/host.log" 2>&1 &
host=$!
for _ in {1..60}; do
    [[ ! -S "$stage/rpc/control.sock" ]] || break
    kill -0 "$host"
    sleep 0.1
done
test -S "$stage/rpc/control.sock"
"$proof_python" -I -B -S disk.py "$stage" before
export POSTGRES_PASSWORD
POSTGRES_PASSWORD=$(python3 -c 'import secrets; print(secrets.token_hex(24))')
pg=$(docker run --rm --pull=never --detach --publish 127.0.0.1::5432 \
    --env POSTGRES_PASSWORD --env POSTGRES_USER=runisle_agent --env POSTGRES_DB=runisle_agent "$image")
for attempt in {1..35}; do
    if docker exec "$pg" pg_isready -q -h 127.0.0.1 -d runisle_agent -U runisle_agent; then break; fi
    [[ "$attempt" != 35 ]] || exit 1
    sleep 0.4
done
pgaddr=$(docker port "$pg" 5432/tcp)
[[ "$pgaddr" =~ ^127\.0\.0\.1:[0-9]+$ ]]
pgroot=$(docker inspect --format '{{range .Mounts}}{{if eq .Destination "/var/lib/postgresql/data"}}{{.Source}}{{end}}{{end}}' "$pg")
test -n "$pgroot"
pgvolume=$(docker inspect --format '{{range .Mounts}}{{if eq .Destination "/var/lib/postgresql/data"}}{{.Name}}{{end}}{{end}}' "$pg")
[[ "$pgvolume" =~ ^[a-f0-9]{64}$ ]]
device=$(stat -Lc %d "$stage")
for path in "$stage/objects" "$stage/state" "$pgroot"; do test "$(stat -Lc %d "$path")" = "$device"; done
printf 'same_storage_device=%s postgres+objects+host\n' "$device"
guest_digest=$(sha256sum guest-agent | cut -d ' ' -f1)
expected_root=$(sha256sum root.ext4 | cut -d ' ' -f1)
# Pass the ephemeral URL only to the test client, never in argv or its child Git processes.
(
    export RUNISLE_TEST_DATABASE_URL="postgres://runisle_agent:$POSTGRES_PASSWORD@$pgaddr/runisle_agent?sslmode=disable"
    unset POSTGRES_PASSWORD DOCKER_HOST DOCKER_CONFIG
    export RUNISLE_NATIVE_SOCKET="$stage/rpc/control.sock"
    export RUNISLE_NATIVE_GUEST_AGENT_SHA256="$guest_digest"
    if "$power"; then
        export RUNISLE_AGENT_POWER_KVM=1
        test_case='^TestNativePowerKVM$'
    else
        export RUNISLE_AGENT_GIT_KVM=1
        test_case='^TestNativeAgentGitKVM$'
    fi
    export TMPDIR="$stage/objects" HOME="$stage/objects" PATH=/usr/bin:/bin
    cd "$stage"
    exec setpriv --reuid="$client" --regid="$client" --clear-groups --no-new-privs \
        "$stage/native-test" -test.v -test.timeout 180s -test.run "$test_case"
) &
driver=$!
unset POSTGRES_PASSWORD
if "$power"; then
    python3 -B observe.py "$stage" "$driver"
else
for _ in {1..700}; do
    [[ ! -f "$stage/objects/observe" ]] || break
    if ! kill -0 "$driver" 2>/dev/null; then
        status=0
        wait "$driver" || status=$?
        driver=
        printf 'driver_ended_before_observation=%d\n' "$status" >&2
        exit 1
    fi
    sleep 0.2
done
[[ -f "$stage/objects/observe" ]]
python3 - "$stage" "$cg" "$expected_root" "$device" "$client" <<'PY'
import hashlib, os, pathlib, stat, sys

stage, cg = map(pathlib.Path, sys.argv[1:3])
root_hash, device, client = sys.argv[3], int(sys.argv[4]), int(sys.argv[5])
def require(condition, message):
    if not condition:
        raise RuntimeError(message)

disks = sorted((stage / "state/j/firecracker").glob("*/root/work.ext4"))
require(len(disks) == 2, "expected exactly two private workspace files")
ids, owners, pids, mounts = set(), set(), set(), set()
for disk in disks:
    work = disk.lstat()
    require(stat.S_ISREG(work.st_mode) and stat.S_IMODE(work.st_mode)==0o600 and work.st_nlink==1, "unsafe workspace file")
    require(work.st_dev==device and work.st_uid==work.st_gid, "unexpected workspace storage or owner")
    ids.add(work.st_ino)
    owners.add(work.st_uid)
    jail = disk.parent
    group = cg / jail.parent.name
    candidates = set((group / "cgroup.procs").read_text().split())
    vmms = [item for item in candidates if (pathlib.Path("/proc") / item / "comm").read_text().strip() == "firecracker"]
    require(len(vmms) == 1, "expected one firecracker in this cgroup")
    pid = vmms[0]
    proc = pathlib.Path("/proc") / pid
    passed = {row.split()[0]: int(row.split()[1]) for row in (proc / "status").read_text().splitlines() if row.startswith(("Uid:", "Gid:"))}
    require(passed["Uid:"]==work.st_uid and passed["Gid:"]==work.st_gid,"VMM owner does not match work disk")
    pids.add(pid)
    mounts.add(os.readlink(proc / "ns/mnt"))
    require(os.path.samefile(proc / "root", jail), "unexpected Jailer root")
    require((group / "cpu.max").read_text().strip()=="100000 100000" and
            int((group / "memory.max").read_text())==(256+192)<<20 and
            int((group / "pids.max").read_text())==68, "unexpected cgroup limits")
    require(any(os.path.samestat(fd.stat(),work) for fd in (proc / "fd").iterdir()), "VMM lacks the workspace descriptor")
    root = jail / "root.ext4"
    require(stat.S_IMODE(root.lstat().st_mode)&0o222==0, "rootfs writable")
    digest=hashlib.sha256()
    with root.open("rb") as stream:
        for chunk in iter(lambda: stream.read(1<<20), b""):
            digest.update(chunk)
    require(digest.hexdigest()==root_hash, "unexpected Guest rootfs")
require(owners=={client-2,client-1} and len(ids)==len(pids)==len(mounts)==2, "shared Guest owner, disk, VMM or namespace")
print(f"same_device={device} private_ext4_inodes={sorted(ids)} isolated_vmm=2 confirmed_readonly_rootfs={root_hash}")
PY
touch -- "$stage/observed"
fi
result=0
wait "$driver" || result=$?
driver=
if (( result==0 )); then
    "$proof_python" -I -B -S disk.py "$stage" after
fi
exit "$result"
