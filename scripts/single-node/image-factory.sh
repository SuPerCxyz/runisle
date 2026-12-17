#!/bin/bash
# Run on the single node only with an already verified, private release bundle.
# The preparation disk contains only trusted platform binaries, no user input.
set -euo pipefail
umask 077
[[ $EUID = 0 && ( $# = 2 || ( $# = 3 && $3 = verify ) ) && $1 = /* && $2 = /opt/runisle/image-factory-0074 ]]
bundle=$1
out=$2
if [[ $# = 2 ]];then
    [[ ! -e "$out" && ! -L "$out" ]]
    mkdir -m0700 "$out"
    stage=$(mktemp -d "$out/stage.XXXXXXXX")
    trap 'python3 -IB -c "import shutil,sys; shutil.rmtree(sys.argv[1])" "$stage"' EXIT
    mkdir -m0755 "$stage"/{sbin,dev,target}
    install -m0555 "$bundle/image-init" "$stage/sbin/image-init"
    install -m0555 "$bundle/output-guest-agent" "$stage/sbin/runisle-guest"
    truncate -s 48M "$out/helper.ext4"
    mkfs.ext4 -q -F -m 0 -d "$stage" "$out/helper.ext4"
    chmod 0400 "$out/helper.ext4"
fi
[[ -d $out && ! -L $out && $(stat -c %u:%g:%a "$out") = 0:0:700 ]]
[[ -f $out/helper.ext4 && ! -L $out/helper.ext4 && $(stat -c %u:%g:%a:%h "$out/helper.ext4") = 0:0:400:1 ]]
for name in image-init runisle-guest; do
    ref=image-init
    if [[ $name = runisle-guest ]];then ref=output-guest-agent;fi
    debugfs -R "cat /sbin/$name" "$out/helper.ext4" 2>/dev/null | cmp -s - "$bundle/$ref"
done
python3 -IB - "$bundle" "$out" "${3:-create}" <<'PY'
import hashlib, json, sys
from pathlib import Path
src, out = map(Path, sys.argv[1:3])
def digest(path):
    with path.open("rb") as f:
        return hashlib.file_digest(f, "sha256").hexdigest()
config = dict(Store="/var/lib/runisle/image-store", TenantID="studio", RuntimeInstanceID="rocky-local",
                   UploadUID=1477, GuestAgentSHA256=digest(src / "guest-agent"),
                   Helper=dict(Path=str(out / "helper.ext4"), SHA256=digest(out / "helper.ext4")))
path = out / "image-factory.json"
if sys.argv[3] == "create":
    with path.open("x") as file:
        json.dump(config, file)
elif path.is_symlink() or not path.is_file() or path.read_text() != json.dumps(config):
    raise SystemExit("Unexpected factory policy.")
PY
