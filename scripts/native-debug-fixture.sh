#!/usr/bin/env bash
set -euo pipefail
umask 077

if [[ $# -ne 1 ]]; then
    printf '%s\n' 'Usage: bash scripts/native-debug-fixture.sh NEW_FIXTURE_DIR' >&2
    exit 2
fi
fixture=$(realpath -m -- "$1")
mkdir -- "$fixture"
cat >"$fixture/main.go" <<'EOF'
package main

func main() {
	answer := 27
	println(answer)
	println(answer + 1)
}
EOF
cat >"$fixture/program.py" <<'EOF'
def main():
    answer = 27
    print(answer)
    print(answer + 1)

main()
EOF
(
    cd -- "$fixture"
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
        go build -buildvcs=false -gcflags="all=-N -l -trimpath=$fixture=>/workspace" -o test-bin main.go
)
