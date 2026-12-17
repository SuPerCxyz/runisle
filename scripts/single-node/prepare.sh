#!/usr/bin/env bash
set -euo pipefail
umask 077
[[ $# = 3 && $1 = /* && $3 = /* && $2 =~ ^[a-f0-9]{64}$ ]]
cache=$(realpath -e -- "$1")
out=$3
[[ ! -L "$out" && ! -e "$out" && $(uname -m) = x86_64 ]]
export CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GOTOOLCHAIN=local GOPROXY=off GOFLAGS='' GOWORK=off GOENV=off
[[ $(go env GOVERSION) = "go$(python3 -IB -c 'import json;print(json.load(open("versions.lock.json"))["control_plane"]["go"])')" ]]
[[ -f frontend/dist/index.html && ! -L frontend/dist && -z $(find frontend/dist ! -type d ! -type f -print) ]]
export RUNISLE_NATIVE_SMOKE_CACHE="$cache/release"
export RUNISLE_NATIVE_SMOKE_BUSYBOX="$cache/busybox"
export RUNISLE_NATIVE_SMOKE_GO_CACHE="$cache/go"
export RUNISLE_NATIVE_SMOKE_GIT_ROOT="$cache/git"
printf '%s  %s\n' df12634c17fcdca839ae5dc47d7627b7558511f7645de7c99ccf097a0f28ed5b "$RUNISLE_NATIVE_SMOKE_BUSYBOX" | sha256sum -c -
mkdir -m0700 -- "$out"
temporary=$(mktemp -d)
trap 'python3 -IB -c "import shutil,sys;shutil.rmtree(sys.argv[1])" "$temporary"' EXIT
export TMPDIR="$temporary"
build="$temporary/build"
guest="$temporary/guest"
python3 -IB scripts/single-node/pgroot.py "$cache/images.tar" "$2" "$out/pg-root.tar.gz"
bash scripts/test-native-jailer.sh --prepare "$build"
go build -mod=readonly -buildvcs=false -trimpath -o "$build/image-init" ./cmd/runisle-image-init
go build -mod=readonly -buildvcs=false -trimpath -o "$build/guest-agent" ./cmd/runisle-guest
go build -mod=readonly -buildvcs=false -trimpath -o "$build/runisle" ./cmd/runisle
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
    mkdir -m0755 "$guest"/usr/local/bin "$guest/dev/pts"
    for applet in sh ash ls cd pwd id whoami uname uptime env printf echo cat grep fgrep egrep sed awk sort uniq wc base64 df free du ps find xargs head tail tr cut date realpath readlink sha256sum md5sum mkdir rm mv cp ln chmod stat touch mktemp sync vi sleep true false test yes seq tar gzip gunzip clear less more which dirname basename cmp diff od printenv tee timeout xxd hexdump; do
      if "$RUNISLE_NATIVE_SMOKE_BUSYBOX" --list |grep -Fx "$applet" >/dev/null;then
        ln -s busybox "$guest/bin/$applet"
      fi
    done
    test -L "$guest/bin/sh" && test -L "$guest/bin/ls"
    ln -s /opt/go-1.25.0/bin/gofmt "$guest/usr/bin/gofmt"
    printf '%s\n' 'RunIsle V4 local development / Go 1.25.0 + 1.24.0 / Git / BusyBox' >"$guest/usr/local/share/runisle-build"
    cp -- "$guest/usr/local/share/runisle-build" "$build/marker"
)
rm -- "$build/root.ext4" "$build/work.ext4"
truncate -s 768M "$build/root.ext4"
mkfs.ext4 -q -F -m 0 -d "$guest" "$build/root.ext4"
truncate -s 512M "$build/work.ext4"
mkfs.ext4 -q -F -m 0 "$build/work.ext4"
debugfs -R "dump /sbin/runisle-guest $temporary/actual" "$build/root.ext4" 2>/dev/null
cmp "$temporary/actual" "$build/guest-agent"
debugfs -R "dump /usr/local/share/runisle-build $temporary/current-marker" "$build/root.ext4" 2>/dev/null
cmp "$temporary/current-marker" "$build/marker"
cp "$build/guest-agent" "$build/output-guest-agent"
for asset in firecracker jailer vmlinux marker root.ext4 work.ext4 runisle-native-host runisle guest-agent output-guest-agent image-init; do
    mv -- "$build/$asset" "$out/"
done
cp -- versions.lock.json "$out/"
cp -R frontend/dist "$out/web"
chmod 0700 "$out/web" "$out/web/assets"
chmod 0600 "$out/web/index.html" "$out/web/assets/"*
python3 -IB scripts/single-node/node.py seal "$out"
