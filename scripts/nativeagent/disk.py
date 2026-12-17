"""Preflight proof for one dedicated Native test host, using the real disk checker."""
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys


def require(condition, message):
    if not condition:
        raise ValueError(message)


def proof(stage, phase):
    require(sys.version_info >= (3, 11), "Python 3.11 or later required for the production single-disk check.")
    checker = Path(__file__).resolve().parent / "single_disk.py"
    require(phase in ("before", "after") and stage.parent == Path("/opt") and
            bool(re.fullmatch("rnj-[A-Za-z0-9]+", stage.name)), "Unknown test stage.")
    cfg = stage / "config.json"
    source = json.loads(cfg.read_bytes())
    root = stage / "state"
    require(source["Host"]["Root"] == str(root) and root.is_dir() and
            source["Socket"] == str(stage / "rpc/control.sock"), "Incorrect test root.")

    def run(path):
        env = dict(os.environ, RUNISLE_DISK_ANCHOR="/", RUNISLE_DISK_NATIVE_CONFIG=str(path),
                   RUNISLE_NATIVE_SOCKET=source["Socket"])
        return subprocess.run([sys.executable, "-I", "-B", "-S", str(checker), "preflight", str(stage / "unused-state")],
                              text=True, capture_output=True, env=env, timeout=50)

    good = run(cfg)
    if good.returncode:
        # The checker may include host-specific values in other messages.
        message = good.stderr.strip()
        known = ("Expected writable local", "Use the local Docker", "Unknown local Docker",
                 "Docker identity", "Missing local", "Cannot identify", "Low space",
                 "Unexpected nested mount", "Cannot prove", "Unsupported", "Local Docker socket",
                 "Wrong device", "Invalid private", "Unexpected block", "Expected the default",
                 "is on a different physical disk", "Missing or unsafe Native Host identity",
                 "Invalid Native Host identity", "Changed Native", "No verifiable local disk",
                 "Read-only or unknown disk", "Missing Native", "Unsupported Docker")
        reason = next((value for value in known if value in message), "unverified prerequisites")
        raise ValueError("Native preflight failed. " + reason)
    report = json.loads(good.stdout)
    found = report["locations"]["native"]
    identity = hashlib.sha256((root / "host.id").read_bytes()).hexdigest()
    require(report["status"] == "verified" and report["scope"] == "before-install" and
            report["native_checked"] is True and report["embed_checked"] is False and
            found["path"] == str(root) and found["inode"] == root.stat().st_ino and
            found["host_sha256"] == identity and
            report["locations"]["native_RootFS"]["digest"] == source["Host"]["RootFS"]["SHA256"],
            "Unverified Native identity or root digest.")
    recorded = stage / "native-proof.json"
    binding = {"locations": report["locations"], "parent_disk": report["parent_disk"]}
    if phase == "before":
        with recorded.open("x") as out:
            json.dump(binding, out)
    else:
        require(json.loads(recorded.read_bytes()) == binding, "Native disk changed across the run.")

    # Corrupt only a synthetic copy of the manifest. Never touch an actual asset or Host config.
    false_cfg = stage / ("wrong-" + phase + ".json")
    source["Host"]["Kernel"]["SHA256"] = "0" * 64
    with false_cfg.open("x") as out:
        json.dump(source, out)
    bad = run(false_cfg)
    require(bad.returncode and "Changed Native Kernel input" in bad.stderr, "Wrong digest was not rejected.")
    print(f"native_disk_preflight={phase} actual_root=verified same_parent=true invalid_kernel=rejected")


if __name__ == "__main__":
    try:
        proof(Path(sys.argv[1]), sys.argv[2])
    except (ValueError, OSError, KeyError, TypeError, subprocess.SubprocessError) as exc:
        sys.exit("Native disk preflight incomplete. " + (str(exc) if type(exc) is ValueError else type(exc).__name__))

