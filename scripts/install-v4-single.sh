#!/usr/bin/env bash
# Offline preparation on the builder and explicit first install inside one dedicated VM.
set +x
set -euo pipefail
umask 077
ulimit -c 0
cd -- "$(dirname -- "$0")/.."
root=$PWD
case "${1:-}" in
    prepare)
        [[ $# = 4 && $(id -u) != 0 && $3 =~ ^[0-9a-f]{64}$ ]]
        exec bash scripts/single-node/prepare.sh "$2" "$3" "$4"
        ;;
    verify)
        [[ $# = 3 ]]
        exec python3 -IB scripts/single-node/node.py verify "$2" "$3"
        ;;
    preflight|install)
        [[ $1 != preflight || $# = 3 ]]
        [[ $1 != install || ( $# = 4 && $4 = --new-rocky-vm ) ]]
        [[ $(id -u) = 0 ]]
        export PATH=/usr/sbin:/usr/bin:/sbin:/bin
        exec env -i PATH="$PATH" HOME=/root LC_ALL=C bash "$root/scripts/single-node/install.sh" "$1" "$2" "$3"
        ;;
    status)
        [[ $# = 1 && $(id -u) = 0 ]]
        /usr/local/sbin/runisle-node-check
        for service in postgres cgroup native-host worker api; do
            systemctl is-active --quiet "runisle-$service.service"
        done
        for port in 5432 8080; do
            ss -H -ltn "sport = :$port" | awk -v port="$port" '$4!="127.0.0.1:"port {exit 1} END {if(NR!=1) exit 1}'
        done
        curl --noproxy '*' --max-time 5 -fsS http://127.0.0.1:8080/readyz >/dev/null
        printf '%s\n' 'Local database, Host, worker and API ready on loopback.'
        ;;
    *)
        echo 'Usage: install-v4-single.sh prepare CACHE PG_ARCHIVE_SHA256 NEW_BUNDLE
       install-v4-single.sh verify|preflight BUNDLE MANIFEST_SHA256
       install-v4-single.sh install BUNDLE MANIFEST_SHA256 --new-rocky-vm
       install-v4-single.sh status' >&2
        exit 2
        ;;
esac
