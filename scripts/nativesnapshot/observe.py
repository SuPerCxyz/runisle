"""Observe only one fresh test Host. Never modify the live snapshot."""
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import stat
import sys
import time


def require(test, message):
    if not test:
        raise ValueError(message)


def digest(file):
    with file.open("rb") as stream:
        checksum = hashlib.sha256()
        for chunk in iter(lambda: stream.read(1 << 20), b""):
            checksum.update(chunk)
        return checksum.hexdigest()


def receive(stage, step, driver):
    marker = stage / "objects" / step
    deadline = time.monotonic() + 135
    while time.monotonic() < deadline:
        os.kill(driver, 0)
        require('State:\tZ' not in (Path('/proc') / str(driver) / 'status').read_text(), 'Driver exited')
        if marker.exists():
            return
        time.sleep(0.12)
    raise ValueError("Missing test observation " + step)


def inspect_process(stage, name):
    root = stage / "state/j/firecracker" / name / "root"
    group = Path("/sys/fs/cgroup") / stage.name / name
    candidates = set((group / "cgroup.procs").read_text().split())
    vmms = [item for item in candidates if (Path("/proc") / item / "comm").read_text().strip() == "firecracker"]
    require(len(vmms) == 1, "Expected one firecracker in this cgroup")
    pid = vmms[0]
    proc = Path("/proc") / pid
    require(os.path.samefile(proc / "root", root), "VMM root changed")
    current = int((group / "memory.current").read_text())
    status = (proc / "status").read_text()
    rss = int(re.search(r"^VmRSS:\s+(\d+) kB", status, re.M)[1]) * 1024
    require(rss > 0 and current > 0, "No memory residency evidence")
    return pid, rss, current


def missing(stage, name):
    require(not (stage / "state/j/firecracker" / name / "root").exists(), "Jailer still present")
    require(not (Path("/sys/fs/cgroup") / stage.name / name).exists(), "VMM cgroup still present")


def make_copies(directory):
    source = directory / "power-hibernate"
    manifest = source / "manifest.json"
    original = digest(manifest)
    data = json.loads(manifest.read_bytes())
    require(data["ID"] == source.name and data["Source"]["ID"] == "power-source", "Unexpected snapshot")
    for key in ("Release", "Format"):
        name = "wrong-" + key.lower()
        dst = directory / name
        dst.mkdir(mode=0o700)
        for filename in ("memory", "vmstate", "work.ext4"):
            src = source / filename
            require(stat.S_ISREG(src.lstat().st_mode), "Unexpected test file")
            shutil.copyfile(src, dst / filename)
            require(digest(src) == digest(dst / filename), "Mismatched artifact copy")
        changed = {**data, "ID": name, key: "invalid-version"}
        with (dst / "manifest.json").open("x") as out:
            json.dump(changed, out)
    require(digest(manifest) == original, "Original manifest changed")
    return original


def monitor(stage, driver):
    require(stage.parent == Path("/opt") and re.fullmatch("rnj-[A-Za-z0-9]+", stage.name)
            and stage.resolve(strict=True) == stage and os.geteuid() == 0, "Unexpected stage")
    config = json.loads((stage / "config.json").read_bytes())
    receive(stage, "live",driver)
    proc = Path("/proc") / str(driver)
    require(os.path.samefile(proc / "exe", stage / "native-test") and
            proc.stat().st_uid == config["ClientUID"] and
            config["Host"]["Root"] == str(stage / "state") and
            config["Host"]["ParentCgroup"] == stage.name, "Unexpected isolated driver")
    paused_pid = None
    snapshots = stage / "state/snapshots"
    for step in ("live", "paused", "resumed", "hibernated", "rejected", "restored", "released"):
        receive(stage, step, driver)
        if step in ("live", "paused", "resumed", "restored"):
            name = "power-restore" if step == "restored" else "power-source"
            pid, rss, current = inspect_process(stage, name)
            if step == "live":
                paused_pid = pid
            elif step == "restored":
                require(pid != paused_pid, "VMM identity reused")
            else:
                require(pid == paused_pid, "Resident VMM changed")
            print(f"step={step} pid={pid} rss_bytes={rss} cgroup_memory_current={current}", flush=True)
        elif step == "hibernated":
            missing(stage, "power-source")
            require(not (Path("/proc") / paused_pid).exists(), "Source VMM survived hibernation")
            original = make_copies(snapshots)
            print("source_exited=true snapshot_clones=2", flush=True)
        elif step == "rejected":
            for part in ("release", "format"):
                missing(stage, "power-denied-" + part)
            require(digest(snapshots / "power-hibernate/manifest.json") == original,
                    "Source manifest changed after rejection")
        elif step == "released":
            for name in ("power-source", "power-fork", "power-restore"):
                missing(stage, name)
        (stage / ("ack-" + step)).touch(exist_ok=False)


if __name__ == "__main__":
    try:
        monitor(Path(sys.argv[1]), int(sys.argv[2]))
    except (ValueError, OSError, KeyError, TypeError) as exc:
        sys.exit("Native power observation failed. " + (str(exc) if type(exc) is ValueError else type(exc).__name__))

