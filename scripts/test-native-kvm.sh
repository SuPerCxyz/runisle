#!/usr/bin/env bash
set -euo pipefail

cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.."
tmp=$(mktemp -d)
probe_db=
probe_network=none
cleanup() {
    local result=$?
    local release_stage=1
    if [[ -s "$tmp/container.cid" ]]; then
        local runner
        runner=$(cat "$tmp/container.cid")
        if [[ -n $(docker container ls -aq --no-trunc --filter "id=$runner") ]]; then
            docker stop --time 4 "$runner" >/dev/null || result=1
        fi
        if [[ -n $(docker container ls -aq --no-trunc --filter "id=$runner") ]]; then
            printf 'Probe container cleanup is unconfirmed: %s\n' "$runner" >&2
            result=1
            release_stage=0
        else
            printf 'auto_removed_container=%s\n' "$runner"
        fi
    fi
    if [[ -n "$probe_db" ]]; then
        docker stop --time 3 "$probe_db" >/dev/null || result=1
    fi
    if [[ "$probe_network" != none ]]; then
        docker network rm "$probe_network" >/dev/null || result=1
    fi
    if (( release_stage )); then
        python3 -c 'import shutil, sys; shutil.rmtree(sys.argv[1])' "$tmp" || result=1
    fi
    return "$result"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
lock() {
    python3 -c 'import json,sys; data=json.load(open("versions.lock.json")); print(data[sys.argv[1]][sys.argv[2]])' "$1" "$2"
}

if [[ $(uname -m) != x86_64 || ! -c /dev/kvm ]]; then
    echo 'Native smoke requires an x86_64 Linux Docker host and /dev/kvm.' >&2
    exit 1
fi

catalog_mode=${RUNISLE_NATIVE_SMOKE_CATALOG:-0}
pty_mode=${RUNISLE_NATIVE_SMOKE_PTY:-0}
snapshot_mode=${RUNISLE_NATIVE_SMOKE_SNAPSHOT:-0}
toolchains_mode=${RUNISLE_NATIVE_SMOKE_TOOLCHAINS:-0}
if [[ "$catalog_mode" != [01] || "$pty_mode" != [01] || "$snapshot_mode" != [01] || "$toolchains_mode" != [01] ]] ||
    (( catalog_mode + pty_mode + snapshot_mode + toolchains_mode > 1 )); then
    printf '%s\n' 'Select one Native smoke mode.' >&2
    exit 1
fi

version=$(lock native_runtime firecracker)
release=firecracker-$version-x86_64.tgz
if [[ -n ${RUNISLE_NATIVE_SMOKE_CACHE:-} ]]; then
    cp -- "$RUNISLE_NATIVE_SMOKE_CACHE/firecracker.tgz" "$tmp/$release"
    cp -- "$RUNISLE_NATIVE_SMOKE_CACHE/vmlinux" "$tmp/vmlinux"
    cp -- "$RUNISLE_NATIVE_SMOKE_CACHE/kernel.config" "$tmp/kernel.config"
else
    kernel=$(lock native_runtime guest_kernel_source)
    curl --fail --silent --show-error --location --max-time 90 \
        "https://github.com/firecracker-microvm/firecracker/releases/download/$version/$release" -o "$tmp/$release"
    curl --fail --silent --show-error --location --max-time 90 "$kernel" -o "$tmp/vmlinux"
    curl --fail --silent --show-error --location --max-time 90 "$kernel.config" -o "$tmp/kernel.config"
fi
printf '%s  %s\n' "$(lock native_runtime release_sha256)" "$tmp/$release" \
    "$(lock native_runtime guest_kernel_sha256)" "$tmp/vmlinux" \
    "$(lock native_runtime guest_kernel_config_sha256)" "$tmp/kernel.config" | sha256sum -c
binary_dir=release-$version-x86_64
tar -xzf "$tmp/$release" -C "$tmp" "$binary_dir/firecracker-$version-x86_64" "$binary_dir/jailer-$version-x86_64"
mv -- "$tmp/$binary_dir/firecracker-$version-x86_64" "$tmp/firecracker"
mv -- "$tmp/$binary_dir/jailer-$version-x86_64" "$tmp/jailer"
printf '%s  %s\n' "$(lock native_runtime firecracker_sha256)" "$tmp/firecracker" \
    "$(lock native_runtime jailer_sha256)" "$tmp/jailer" | sha256sum -c
"$tmp/firecracker" --version
"$tmp/jailer" --version

guest_root=$tmp/root
if [[ "$toolchains_mode" == 1 ]]; then
    umask 022
fi
mkdir -p "$guest_root"/{bin,sbin,usr/local/share,proc,sys/fs/cgroup,tmp,workspace,dev,etc}
guest_tags=()
if [[ "$toolchains_mode" == 1 ]]; then
    guest_tags=(-tags runisle_browser_fixture)
fi
CGO_ENABLED=0 go build "${guest_tags[@]}" -buildvcs=false -trimpath -o "$guest_root/sbin/runisle-guest" ./cmd/runisle-guest
if [[ "$catalog_mode" == 1 || "$pty_mode" == 1 || "$toolchains_mode" == 1 ]]; then
    CGO_ENABLED=0 go test -c -tags runisle_browser_fixture -trimpath -o "$tmp/native-test" ./internal/httpapi
else
    CGO_ENABLED=0 go test -c -trimpath -o "$tmp/native-test" ./internal/runtime
fi
busybox=${RUNISLE_NATIVE_SMOKE_BUSYBOX:-/usr/bin/busybox}
if [[ ! -x $busybox ]] || readelf -l "$busybox" | grep -q INTERP; then
    echo 'Provide an executable static BusyBox for the smoke Guest.' >&2
    exit 1
fi
cp -- "$busybox" "$guest_root/bin/busybox"
printf '%s\n' 'root:x:0:0::/:/bin/false' 'runisle:x:1000:1000::/workspace:/bin/false' > "$guest_root/etc/passwd"
printf 'RunIsle Native smoke / Firecracker %s / Linux %s\n' \
    "$version" "$(lock native_runtime guest_kernel)" > "$tmp/marker"
cp -- "$tmp/marker" "$guest_root/usr/local/share/runisle-build"
truncate -s 32M "$tmp/root.ext4" "$tmp/work.ext4"
mkfs.ext4 -q -F -m 0 -d "$guest_root" "$tmp/root.ext4"
mkfs.ext4 -q -F -m 0 "$tmp/work.ext4"
sha256sum "$guest_root/sbin/runisle-guest" "$guest_root/bin/busybox" "$tmp/root.ext4" "$tmp/work.ext4"

image=$(lock control_plane postgres_image)
docker image inspect "$image" --format 'smoke container image={{.Id}}'
uid=$(id -u)
gid=$(id -g)
kvm_gid=${RUNISLE_NATIVE_SMOKE_KVM_GID:-$(stat -c %g /dev/kvm)}
cpu=${RUNISLE_NATIVE_TEST_CPU:-$(python3 -c 'import os; print(min(os.sched_getaffinity(0)))')}
test_pattern='^TestNativeKVM$'
probe_memory=640m
probe_tmpfs=384m
runner_timeout=75s
test_timeout=55s
runner_env=()
assets=(firecracker vmlinux marker root.ext4 work.ext4 native-test)
if [[ "$toolchains_mode" == 1 ]]; then
    if [[ "$uid" == 0 ]]; then
        uid=65534
        gid=65534
    fi
    install_fixture_go() {
        local version=$1 digest=$2 destination=$3 archive
        archive=go$version.linux-amd64.tar.gz
        if [[ -n ${RUNISLE_NATIVE_SMOKE_GO_CACHE:-} ]]; then
            cp -- "$RUNISLE_NATIVE_SMOKE_GO_CACHE/$archive" "$tmp/$archive"
        else
            curl --fail --silent --show-error --location --max-time 120 "https://go.dev/dl/$archive" -o "$tmp/$archive"
        fi
        printf '%s  %s\n' "$digest" "$tmp/$archive" | sha256sum -c
        install -d -m 0755 -- "$destination"
        tar --no-same-owner --same-permissions --strip-components=1 -xzf "$tmp/$archive" -C "$destination"
    }
    install_fixture_go 1.24.0 dea9ca38a0b852a74e81c26134671af7c0fbe65d81b0dc1c5bfe22cf7d4c8858 "$guest_root/usr/local/go"
    install_fixture_go 1.25.0 2852af0cb20a13139b3448992e69b868e50ed0f8a1e5940ee1de9e19a123b613 "$guest_root/opt/go-1.25.0"
    install -d -m 0755 -- "$guest_root/usr/bin"
    ln -s /opt/go-1.25.0/bin/go "$guest_root/usr/bin/go"
    cp -- "$guest_root/sbin/runisle-guest" "$tmp/guest-agent"
    printf '%s\n' 'RunIsle Native two offline Go toolchains' > "$tmp/marker-go"
    cp -- "$tmp/marker-go" "$guest_root/usr/local/share/runisle-build"
    truncate -s 640M "$tmp/root-go.ext4"
    mkfs.ext4 -q -F -m 0 -d "$guest_root" "$tmp/root-go.ext4"
    truncate -s 256M "$tmp/work.ext4"
    mkfs.ext4 -q -F -m 0 "$tmp/work.ext4"
    sha256sum "$tmp/"{guest-agent,root-go.ext4,marker-go,work.ext4}
    assets=(firecracker vmlinux guest-agent marker-go root-go.ext4 work.ext4 native-test)
    mkdir -m 0755 -- "$tmp/toolchain-assets"
    for asset in "${assets[@]}"; do
        mv -- "$tmp/$asset" "$tmp/toolchain-assets/$asset"
    done
    chmod a+r -- "$tmp/toolchain-assets/"*
    chmod a+rx -- "$tmp/toolchain-assets/"{firecracker,native-test}
    test_pattern='^TestNativeToolchainsKVM$'
    probe_memory=5120m
    probe_tmpfs=3300m
    runner_timeout=225s
    test_timeout=200s
elif [[ "$catalog_mode" == 1 || "$pty_mode" == 1 ]]; then
    cp -- "$guest_root/sbin/runisle-guest" "$tmp/guest-agent"
    printf '%s\n' 'Native catalog fixture A' > "$tmp/marker-a"
    printf '%s\n' 'Native catalog fixture B with a catalog-visible BusyBox executable' > "$tmp/marker-b"
    install -d -- "$guest_root/usr/bin"
    mv -- "$guest_root/bin/busybox" "$guest_root/sbin/busybox"
    ln -s /sbin/busybox "$guest_root/usr/bin/uname"
    ln -s /sbin/busybox "$guest_root/usr/bin/cat"
    cp -- "$tmp/marker-a" "$guest_root/usr/local/share/runisle-build"
    truncate -s 32M "$tmp/root-a.ext4"
    mkfs.ext4 -q -F -m 0 -d "$guest_root" "$tmp/root-a.ext4"
    ln -s /sbin/busybox "$guest_root/bin/busybox"
    cp -- "$tmp/marker-b" "$guest_root/usr/local/share/runisle-build"
    truncate -s 32M "$tmp/root-b.ext4"
    mkfs.ext4 -q -F -m 0 -d "$guest_root" "$tmp/root-b.ext4"
    sha256sum "$tmp/"{guest-agent,root-a.ext4,root-b.ext4,marker-a,marker-b}
    assets=(firecracker vmlinux guest-agent marker-a marker-b root-a.ext4 root-b.ext4 work.ext4 native-test)
    test_pattern='^TestNativeRuntimeCatalogKVM$'
    if [[ "$pty_mode" == 1 ]]; then
        test_pattern='^TestNativePTYKVM$'
    fi
    probe_memory=1280m
    probe_tmpfs=512m
    runner_timeout=90s
    test_timeout=65s
elif [[ "$snapshot_mode" == 1 ]]; then
    test_pattern='^TestNativeFullSnapshotKVM$'
    probe_memory=1024m
    probe_tmpfs=640m
fi
if [[ "$catalog_mode" == 1 || "$pty_mode" == 1 || "$toolchains_mode" == 1 ]]; then
    network_name="runisle-native-$(basename -- "$tmp")"
    probe_network=$(docker network create --internal "$network_name")
    export POSTGRES_PASSWORD=$(python3 -c 'import secrets; print(secrets.token_hex(24))')
    probe_db=$(docker run --rm --detach --pull=never --network "$probe_network" --network-alias catalog-db \
        --name "$network_name-db" --memory=512m --pids-limit=120 \
        --env POSTGRES_PASSWORD --env POSTGRES_DB=runisle_catalog "$image")
    for attempt in {1..30}; do
        if docker exec "$probe_db" pg_isready -q -h 127.0.0.1 -d runisle_catalog -U postgres; then
            break
        fi
        [[ "$attempt" != 30 ]] || exit 1
        sleep 0.4
    done
    export RUNISLE_TEST_DATABASE_URL="postgres://postgres:${POSTGRES_PASSWORD}@catalog-db:5432/runisle_catalog?sslmode=disable"
    unset POSTGRES_PASSWORD
    runner_env=(--env RUNISLE_TEST_DATABASE_URL)
    if [[ "$pty_mode" == 1 && ${RUNISLE_TEST_MCP_MATRIX:-0} == 1 ]]; then
        runner_env+=(--env RUNISLE_TEST_MCP_MATRIX=1)
        probe_tmpfs=1250m
        probe_memory=1900m
        runner_timeout=110s
        test_timeout=90s
    fi
fi
runner=(timeout "$runner_timeout" docker run --rm --pull=never --cidfile "$tmp/container.cid" --network="$probe_network" --read-only
    --device=/dev/kvm:/dev/kvm:rw --user="$uid:$gid" --group-add="$kvm_gid" --cap-drop=ALL
    --security-opt=no-new-privileges --memory="$probe_memory" --cpuset-cpus="$cpu"
    --tmpfs "/tmp:rw,exec,nosuid,nodev,size=$probe_tmpfs,mode=1777"
    --tmpfs /var/lib/postgresql/data:rw,noexec,nosuid,nodev,size=1m)
if [[ "$toolchains_mode" == 1 ]]; then
    "${runner[@]}" --name "$network_name-runner" --pids-limit=100 --env RUNISLE_NATIVE_SMOKE_ASSETS=/assets "${runner_env[@]}" \
        --mount "type=bind,source=$tmp/toolchain-assets,target=/assets,readonly" \
        --entrypoint /assets/native-test "$image" -test.v -test.run "$test_pattern" -test.timeout="$test_timeout"
else
    tar -cf - -C "$tmp" "${assets[@]}" | "${runner[@]}" --pids-limit=64 \
        --env RUNISLE_NATIVE_SMOKE_PAUSE --env RUNISLE_NATIVE_SMOKE_TEST_PATTERN="$test_pattern" \
        --env RUNISLE_NATIVE_SMOKE_TEST_TIMEOUT="$test_timeout" "${runner_env[@]}" \
        --entrypoint /bin/sh -i "$image" -ec '
            mkdir /tmp/assets
            tar -xf - -C /tmp/assets
            export RUNISLE_NATIVE_SMOKE_ASSETS=/tmp/assets
            exec /tmp/assets/native-test -test.v -test.run "$RUNISLE_NATIVE_SMOKE_TEST_PATTERN" -test.timeout="$RUNISLE_NATIVE_SMOKE_TEST_TIMEOUT"
        '
fi
