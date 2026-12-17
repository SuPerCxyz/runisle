#!/usr/bin/env bash
# Test-only entry point. The caller supplies a dedicated Native Host Agent
# and an empty, disposable PostgreSQL database on the same machine.
set -euo pipefail
umask 077
if [[ $# != 2 || ( $1 != --prepare && $1 != --run ) ]]; then
    printf '%s\n' 'Usage: bash scripts/test-remote-import.sh --prepare NEW_BINARY' \
        '       bash scripts/test-remote-import.sh --run TRUSTED_TEST_BINARY' >&2
    exit 2
fi
if [[ $1 == --prepare ]]; then
    [[ ! -e $2 && ! -L $2 ]] || { echo 'Choose a new test binary path.' >&2; exit 2; }
    output=$(realpath -m -- "$2")
    cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.."
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go test -trimpath -buildvcs=false -c -o "$output" ./internal/platform
    sha256sum -- "$output"
    exit 0
fi

[[ $(id -u) != 0 && $(uname -m) == x86_64 && -f $2 && -x $2 && ! -L $2 ]] ||
    { echo 'Use an authorized non-root x86_64 Host client and the verified test binary.' >&2; exit 2; }
# Disposable databases only. Keep authority and options closed: PostgreSQL
# accepts host, hostaddr and service overrides in the query string and environment.
unset PGHOST PGHOSTADDR PGPORT PGSERVICE PGSERVICEFILE PGSYSCONFDIR
loopback='^postgres(ql)?://[A-Za-z0-9_.~-]+:[A-Za-z0-9_.~-]+@127[.]0[.]0[.]1:([1-9][0-9]{0,4})/[A-Za-z0-9_-]+([?]sslmode=disable)?$'
[[ ${RUNISLE_GIT_IMPORT_KVM:-} == 1 && -S ${RUNISLE_NATIVE_SOCKET:-} &&
   ${RUNISLE_NATIVE_GUEST_AGENT_SHA256:-} =~ ^[0-9a-f]{64}$ &&
   ${RUNISLE_TEST_DATABASE_URL:-} =~ $loopback && ${BASH_REMATCH[2]} -le 65535 &&
   ${RUNISLE_TEST_PG_DEVICE:-} =~ ^[0-9]+$ && -d ${TMPDIR:-} && -w $TMPDIR ]] ||
    { echo 'Missing disposable local database, Guest, storage or socket prerequisites.' >&2; exit 2; }
command -v git >/dev/null
for path in "$TMPDIR" "$RUNISLE_NATIVE_SOCKET"; do
    [[ $(stat -Lc %d -- "$path") == "$RUNISLE_TEST_PG_DEVICE" ]] ||
        { echo 'Host and test data must share the PostgreSQL volume device.' >&2; exit 2; }
done
binary=$(realpath -e -- "$2")
"$binary" -test.list '^TestPostgresRemoteImportNativeKVM$' | grep -Fxq TestPostgresRemoteImportNativeKVM
"$binary" -test.v -test.run '^TestPostgresRemoteImportNativeKVM$' -test.timeout 125s

