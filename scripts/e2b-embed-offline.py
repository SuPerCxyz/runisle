#!/usr/bin/env python3
"""Recheck and start an existing, dedicated Embed v0.32.0 installation offline."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import runpy
import stat
import subprocess
import sys
import tempfile


ROOT = Path(__file__).resolve().parents[1]
# For the amd64 tools image pinned by versions.lock.json. Most checksums
# are embedded in its fetch-artifacts.sh. The orchestrator uses the official
# release manifest at storage.googleapis.com/e2b-artifact-binaries/
# orchestrator/v0.32.0/orchestrator.sha256, even on an installed host.
ORCHESTRATOR = "b5c385741a29dc552a10b41b21521269df8e0c1957537a58ab52a31afd3146b5"
ARTIFACTS = {
    "/var/lib/e2b/bin/orchestrator": ORCHESTRATOR,
    "/fc-envd/envd": "b24c1b4b715a6bb3a5c77fa02fc5955c154c580f0e2e312aca8be8c026e804b2",
    "/fc-versions/v1.17-0.5.0/amd64/firecracker": "9a01b655098120ab4b22a0f6152e5b3799b75ca2e1b22fb91215b3265b081276",
    "/fc-kernels/vmlinux-6.1.177_5008931/amd64/vmlinux.bin": "9191ced12d24e6e381753a7ab12ec850877524d453eae75c20aeb176f3b5ad05",
    "/fc-busybox/1.36.1/amd64/busybox": "d7cce939adb09a41a22a5f846d22ba8d576b38dbb2b46a5c77a3a3e27ec52520",
}


def require(condition):
    if not condition:
        raise ValueError("unverified offline installation")


def assets():
    for location, digest in ARTIFACTS.items():
        path = Path(location)
        require(path.resolve(strict=True) == path)
        info = path.lstat()
        require(stat.S_ISREG(info.st_mode) and info.st_uid == 0 and info.st_nlink == 1
                and not info.st_mode & 0o022)
        with path.open("rb") as handle:
            require(hashlib.file_digest(handle, "sha256").hexdigest() == digest)


def restart(directory):
    os.umask(0o077)
    require(os.geteuid() == 0 and os.uname().machine == "x86_64")
    require(directory.resolve(strict=True) == directory)
    embed = runpy.run_path(str(ROOT / "scripts/e2b-embed.py"))
    lock = json.loads((ROOT / "versions.lock.json").read_bytes())["e2b_runtime"]
    require(lock["embed_version"] == "v0.32.0" and lock["envd_version"] == "v0.10.0")
    embed["preflight"](directory, lock)

    def docker(*args):
        return embed["run"](embed["DOCKER"] + list(args), capture=True).decode().strip()

    labels = docker("ps", "-a", "--filter", "label=com.docker.compose.project=e2b", "--format",
                    '{{.Label "com.docker.compose.project.working_dir"}}')
    require(all(owner == str(directory) for owner in labels.splitlines()))
    for name in ("api", "client-proxy", "orchestrator"):
        require(not docker("ps", "-q", "--filter", "label=com.docker.compose.project=e2b",
                           "--filter", "label=com.docker.compose.service=" + name))
    for volume in ("postgres", "redis", "clickhouse", "seed-state"):
        data = json.loads(docker("volume", "inspect", "e2b_" + volume))[0]
        require(data["Driver"] == "local" and not data["Options"] and
                data["Labels"]["com.docker.compose.project"] == "e2b" and
                data["Labels"]["com.docker.compose.volume"] == volume)
    assets()
    # The upstream verifier still checks each binary. A missing binary cannot
    # be downloaded from this local, checksum-only root. Never pull any image.
    with tempfile.TemporaryDirectory(dir="/run", prefix="embed-sha-") as private:
        info = Path(private)
        sidecar = info / "orchestrator.sha256"
        sidecar.write_text(ORCHESTRATOR + "  orchestrator\n")
        sidecar.chmod(0o444)
        override = info / "offline.json"
        target = "/checks/orchestrator/v0.32.0/orchestrator.sha256"
        override.write_text(json.dumps({"services": {"fetch-artifacts": {
            "environment": {"BUCKET": "file:///checks"},
            "volumes": [{"type": "bind", "source": str(sidecar), "target": target, "read_only": True,
                         "bind": {"create_host_path": False}}],
        }}}))
        cmd = embed["compose"](directory) + ["-f", str(override)]
        embed["run"](cmd + ["config", "--quiet"], capture=True)
        embed["run"](cmd + ["up", "--pull", "never", "-d", "--wait", "--wait-timeout", "300"],
                     capture=True, timeout=330)
        verified = docker("ps", "-a", "-q", "--filter", "label=com.docker.compose.project=e2b",
                          "--filter", "label=com.docker.compose.service=fetch-artifacts")
        require(docker("inspect", "--format", "{{.State.Status}} {{.State.ExitCode}}", verified) == "exited 0")
    assets()
    print("Local Embed restarted with all five cached artifact checksums verified.")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--isolated-host", action="store_true", required=True)
    parser.add_argument("directory", type=Path)
    args = parser.parse_args()
    try:
        restart(args.directory)
    except (ValueError, OSError, subprocess.SubprocessError, KeyError, TypeError, IndexError) as error:
        tb = error.__traceback__
        locations = []
        while tb:
            if tb.tb_frame.f_code.co_filename == __file__:
                locations.append(str(tb.tb_lineno))
            tb = tb.tb_next
        sys.exit("Local restart refused. Check pinned installation and service health. Lines " + ", ".join(locations))
