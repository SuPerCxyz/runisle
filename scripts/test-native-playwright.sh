#!/usr/bin/env bash
set -euo pipefail
umask 077

cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.."

mode=${1:-image}
if [[ $# -gt 1 || ( "$mode" != image && "$mode" != product && "$mode" != captures && "$mode" != git && "$mode" != dag && "$mode" != dag-engines && "$mode" != dag-shards ) ]]; then
    printf '%s\n' 'usage: scripts/test-native-playwright.sh [image|product|captures|git|dag|dag-engines|dag-shards]' >&2
    exit 2
fi
[[ $(uname -m) == x86_64 && -c /dev/kvm && $(id -u) != 0 ]] ||
    { printf '%s\n' 'Playwright Guest verification needs a non-root x86_64 Linux Docker host with KVM.' >&2; exit 1; }

stage=$(mktemp -d -- "${TMPDIR:-/tmp}/runisle-playwright-guest.XXXXXXXX")
exporter=
matrix_pg=
matrix_network=
cleanup() {
    local result=$?
    if [[ -n "$exporter" ]]; then
        docker container rm "$exporter" >/dev/null || result=1
    fi
    if [[ -s "$stage/probe.cid" ]]; then
        local probe
        probe=$(cat "$stage/probe.cid")
        if [[ -n $(docker container ls -aq --no-trunc --filter "id=$probe") ]]; then
            docker stop --time 3 "$probe" >/dev/null || result=1
        fi
        if [[ -n $(docker container ls -aq --no-trunc --filter "id=$probe") ]]; then
            printf '%s\n' 'The Playwright KVM fixture container could not be confirmed cleaned up.' >&2
            return 1
        fi
        printf 'auto_removed_container=%s\n' "$probe"
    fi
    if [[ -n "$matrix_pg" ]]; then
        docker stop --time 3 "$matrix_pg" >/dev/null || result=1
    fi
    if [[ -n "$matrix_network" ]]; then
        docker network rm "$matrix_network" >/dev/null || result=1
    fi
    python3 -c 'import shutil, sys; shutil.rmtree(sys.argv[1])' "$stage" || result=1
    return "$result"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

lock() {
    python3 -c 'import json,sys; out=json.load(open("versions.lock.json")); print(out[sys.argv[1]][sys.argv[2]])' "$1" "$2"
}

version=$(lock native_runtime firecracker)
kernel=$(lock native_runtime guest_kernel_source)
playwright=$(lock native_playwright_fixture version)
browser_image=$(lock native_playwright_fixture oci_image)
runner_image=$(lock control_plane postgres_image)
assets="$stage/assets"
root="$stage/root"
mkdir -- "$assets" "$stage/vm"
mkdir -m 0755 -- "$root"
if [[ -n ${RUNISLE_NATIVE_SMOKE_CACHE:-} ]]; then
    cp -- "$RUNISLE_NATIVE_SMOKE_CACHE/firecracker.tgz" "$RUNISLE_NATIVE_SMOKE_CACHE/vmlinux" "$RUNISLE_NATIVE_SMOKE_CACHE/kernel.config" "$stage/"
else
    curl --fail --silent --show-error --location --max-time 90 \
        "https://github.com/firecracker-microvm/firecracker/releases/download/$version/firecracker-$version-x86_64.tgz" -o "$stage/firecracker.tgz"
    curl --fail --silent --show-error --location --max-time 90 "$kernel" -o "$stage/vmlinux"
    curl --fail --silent --show-error --location --max-time 90 "$kernel.config" -o "$stage/kernel.config"
fi
printf '%s  %s\n' "$(lock native_runtime release_sha256)" "$stage/firecracker.tgz" \
    "$(lock native_runtime guest_kernel_sha256)" "$stage/vmlinux" \
    "$(lock native_runtime guest_kernel_config_sha256)" "$stage/kernel.config" | sha256sum -c
tar -xzf "$stage/firecracker.tgz" -O "release-$version-x86_64/firecracker-$version-x86_64" > "$assets/firecracker"
chmod 0500 "$assets/firecracker"
printf '%s  %s\n' "$(lock native_runtime firecracker_sha256)" "$assets/firecracker" | sha256sum -c
mv -- "$stage/vmlinux" "$assets/vmlinux"

if ! docker image inspect "$browser_image" >/dev/null 2>&1; then
    timeout 300s docker pull --platform=linux/amd64 "$browser_image"
fi
image_id=$(docker image inspect "$browser_image" --format '{{.Os}}/{{.Architecture}} {{.Id}}')
[[ "$image_id" == "linux/amd64 sha256:$(lock native_playwright_fixture oci_linux_amd64_config_sha256)" ]]
exporter=$(docker create --network=none --read-only "$browser_image")
docker export "$exporter" | tar --no-same-owner --same-permissions --anchored \
    --exclude=dev --exclude=proc --exclude=sys --exclude=etc/resolv.conf --exclude=etc/hosts --exclude=etc/hostname \
    --exclude=./dev --exclude=./proc --exclude=./sys --exclude=./etc/resolv.conf --exclude=./etc/hosts --exclude=./etc/hostname \
    -xf - -C "$root"
docker container rm "$exporter" >/dev/null
exporter=
if [[ "$mode" == git ]]; then
    test -x "$root/usr/bin/git"
    fixture_git() {
        GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null git -C "$stage/git-repo" \
            -c user.name=Fixture -c user.email=fixture@example.invalid -c commit.gpgsign=false \
            -c core.hooksPath=/dev/null "$@"
    }
    mkdir -- "$stage/git-repo"
    fixture_git init --object-format=sha256 --initial-branch=fixture
    printf 'committed version\n' > "$stage/git-repo/example.txt"
    printf 'remove during Guest save\n' > "$stage/git-repo/remove-me"
    fixture_git add -- example.txt remove-me
    fixture_git commit -m fixture
    printf 'staged version\n' > "$stage/git-repo/example.txt"
    fixture_git add -- example.txt
    printf 'working version\n' > "$stage/git-repo/example.txt"
    CGO_ENABLED=0 go build -buildvcs=false -trimpath -o "$stage/connector" ./cmd/runisle-connector
    "$stage/connector" git-archive --root "$stage/git-repo" --output "$assets/git-fixture"
else
    test -r "$root/ms-playwright/webkit-2336/minibrowser-wpe/sys/lib/libjxl.so.0.8"
    for package in playwright playwright-core; do
        curl --fail --silent --show-error --location --max-time 90 \
            "https://registry.npmjs.org/$package/-/$package-$playwright.tgz" -o "$stage/$package.tgz"
    done
    python3 - "$stage" <<'PY'
import base64, hashlib, json, pathlib, sys
lock = json.load(open("versions.lock.json"))["native_playwright_fixture"]
for package, expected in lock["package_integrity"].items():
    with (pathlib.Path(sys.argv[1]) / (package + ".tgz")).open("rb") as archive:
        actual = "sha512-" + base64.b64encode(hashlib.file_digest(archive, "sha512").digest()).decode()
    if actual != expected:
        sys.exit(f"SHA-512 mismatch for {package}")
PY
    install -d -m 0755 -- "$root/opt/runisle-browser" "$root/opt/runisle-browser/node_modules"
    for package in playwright playwright-core; do
        destination="$root/opt/runisle-browser/node_modules/$package"
        install -d -m 0755 -- "$destination"
        tar -xzf "$stage/$package.tgz" --no-same-owner --same-permissions --strip-components=1 -C "$destination"
    done
    install -m 0444 -- scripts/native-playwright-fixture.cjs "$root/opt/runisle-browser/fixture.cjs"
    install -m 0444 -- scripts/native-playwright-run.cjs "$root/opt/runisle-browser/run.cjs"
    install -m 0444 -- scripts/native-playwright-artifacts.cjs "$root/opt/runisle-browser/artifacts.cjs"
fi
install -d -m 0755 -- "$root"/{proc,sys,sys/fs,sys/fs/cgroup,dev,tmp,workspace,usr/local/share}
CGO_ENABLED=0 go build -tags runisle_browser_fixture -buildvcs=false -trimpath -o "$assets/guest-agent" ./cmd/runisle-guest
test_package=./internal/runtime
test_pattern='^TestNativePlaywrightFixture$'
test_timeout=155s
runner_timeout=175s
runner_memory=1536m
runner_pids=64
runner_cpus=1
if [[ "$mode" == product ]]; then
    test_package=./internal/httpapi
    test_pattern='^TestNativeMatrixKVM$'
    test_timeout=325s
    runner_timeout=340s
elif [[ "$mode" == captures ]]; then
    test_package=./internal/httpapi
    test_pattern='^TestNativeBrowserCapturesKVM$'
    test_timeout=430s
    runner_timeout=445s
    runner_memory=1800m
    runner_pids=100
    runner_cpus=2
elif [[ "$mode" == dag* ]]; then
    test_package=./internal/httpapi
    test_pattern='^TestNativeServiceDAGKVM$'
    test_timeout=310s
    runner_timeout=325s
    runner_memory=3072m
    runner_pids=100
    if [[ "$mode" == dag-engines ]]; then
        test_pattern='^TestNativeServiceDAGThreeBrowsersKVM$'
        test_timeout=365s
        runner_timeout=380s
    elif [[ "$mode" == dag-shards ]]; then
        test_pattern='^TestNativeServiceDAGShardsKVM$'
        test_timeout=500s
        runner_timeout=515s
        runner_memory=6144m
        runner_pids=150
        runner_cpus=2
    fi
elif [[ "$mode" == git ]]; then
    test_package=./internal/httpapi
    test_pattern='^TestNativeGitWorkspaceKVM$'
    test_timeout=105s
    runner_timeout=120s
fi
CGO_ENABLED=0 go test -c -tags runisle_browser_fixture -trimpath -o "$assets/native-playwright-test" "$test_package"
install -m 0555 -- "$assets/guest-agent" "$root/usr/sbin/runisle-guest"
if [[ "$mode" == git ]]; then
    printf 'RunIsle Native Git fixture / Firecracker %s\n' "$version" > "$assets/marker"
else
    printf 'RunIsle Native browser fixture / Playwright %s / Firecracker %s\n' "$playwright" "$version" > "$assets/marker"
fi
cp -- "$assets/marker" "$root/usr/local/share/runisle-build"
truncate -s 3328M "$assets/root.ext4"
truncate -s 64M "$assets/work.ext4"
mkfs.ext4 -q -F -m 0 -d "$root" "$assets/root.ext4"
mkfs.ext4 -q -F -m 0 "$assets/work.ext4"
sha256sum "$assets/"{guest-agent,marker,root.ext4,work.ext4}
if [[ "$mode" == dag* ]]; then
    mv -- "$root/ms-playwright" "$root/opt/runisle-browser" "$stage/"
    printf '%s\n' 'RunIsle Native service fixture' > "$assets/service-marker"
    cp -- "$assets/service-marker" "$root/usr/local/share/runisle-build"
    truncate -s 2048M "$assets/service.ext4"
    mkfs.ext4 -q -F -m 0 -d "$root" "$assets/service.ext4"
    sha256sum "$assets/"{service-marker,service.ext4}
fi
printf 'Playwright OCI=%s config=%s\n' "$browser_image" "$image_id"
if ! docker image inspect "$runner_image" >/dev/null 2>&1; then
    timeout 300s docker pull --platform=linux/amd64 "$runner_image"
fi
runner_network=none
matrix_env=()
if [[ "$mode" != image ]]; then
    matrix_network="$(basename -- "$stage")"
    docker network create --internal "$matrix_network" >/dev/null
    runner_network=$matrix_network
    POSTGRES_PASSWORD=$(python3 -c 'import secrets; print(secrets.token_hex(24))')
    export POSTGRES_PASSWORD
    matrix_pg=$(docker run --detach --rm --pull=never --network "$matrix_network" --network-alias matrix-postgres \
        --env POSTGRES_PASSWORD --env POSTGRES_DB=runisle_matrix --memory=512m --pids-limit=120 "$runner_image")
    for attempt in {1..30}; do
        if docker exec "$matrix_pg" pg_isready -q -h 127.0.0.1 -d runisle_matrix -U postgres; then break; fi
        if [[ "$attempt" == 30 ]]; then
            printf '%s\n' 'The isolated matrix PostgreSQL instance did not become ready.' >&2
            exit 1
        fi
        sleep 0.4
    done
    export RUNISLE_TEST_DATABASE_URL="postgres://postgres:${POSTGRES_PASSWORD}@matrix-postgres:5432/runisle_matrix?sslmode=disable"
    unset POSTGRES_PASSWORD
    matrix_env=(--env RUNISLE_TEST_DATABASE_URL)
    if [[ "$mode" == product && ${RUNISLE_TEST_MCP_MATRIX:-0} == 1 ]]; then
        matrix_env+=(--env RUNISLE_TEST_MCP_MATRIX=1)
        runner_cpus=2
        runner_memory=1800m
        runner_pids=100
    fi
    if [[ "$mode" == git ]]; then
        matrix_env+=(--env RUNISLE_NATIVE_GIT_FIXTURE=1)
    fi
fi
cpu=${RUNISLE_NATIVE_TEST_CPU:-$(python3 -c 'import os, sys; print(",".join(map(str, sorted(os.sched_getaffinity(0))[:int(sys.argv[1])])))' "$runner_cpus")}
timeout "$runner_timeout" docker run --rm --pull=never --cidfile "$stage/probe.cid" --network="$runner_network" --read-only \
    --device=/dev/kvm:/dev/kvm:rw --user="$(id -u):$(id -g)" --group-add="$(stat -c %g /dev/kvm)" \
    --cap-drop=ALL --security-opt=no-new-privileges --memory="$runner_memory" --cpuset-cpus="$cpu" --pids-limit="$runner_pids" \
    --tmpfs /tmp:rw,noexec,nosuid,nodev,size=64m,mode=1777 \
    --tmpfs /var/lib/postgresql/data:rw,noexec,nosuid,nodev,size=1m \
    --mount "type=bind,source=$assets,target=/assets,readonly" \
    --mount "type=bind,source=$stage/vm,target=/vm" \
    --env RUNISLE_NATIVE_PLAYWRIGHT_ASSETS=/assets --env RUNISLE_NATIVE_PLAYWRIGHT_STATE=/vm "${matrix_env[@]}" \
    --entrypoint /assets/native-playwright-test "$runner_image" -test.v -test.run "$test_pattern" -test.timeout="$test_timeout"
