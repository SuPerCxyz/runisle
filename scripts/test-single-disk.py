#!/usr/bin/env python3
"""Disposable single-disk Compose smoke and failure tests. Use a trusted local Docker engine."""
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile

HERE = Path(__file__).resolve().parent
SPEC = importlib.util.spec_from_file_location("deployment", HERE / "test-deployment.py")
d = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(d)
CONTROL = ["bash", str(HERE / "control-plane.sh")]


def expect_failure(*args, reason=None, **values):
    reply = subprocess.run([*CONTROL, *args], capture_output=True, env={**os.environ, **values},
                           timeout=40, text=True, cwd=HERE.parent)
    assert reply.returncode != 0, f"Expected refusal for {args[0]}."
    if reason:
        assert reason in reply.stderr, reply.stderr[-256:]


def docker(*args):
    return subprocess.run(["docker", *args], check=True, capture_output=True, text=True, timeout=20).stdout.strip()


def bound(state):
    info = json.loads(d.control("check-disk", state, capture=True))
    assert info["scope"] == "bound" and info["status"] == "verified"
    project = (state / "settings").read_text().splitlines()[0]
    pg = json.loads((state / "local-storage.json").read_bytes())
    assert "disk_sha256" in pg and pg["volume"] in info["locations"]
    devices = {v["device"] for v in info["filesystems"].values()}
    print("Bound", project, "disk", info["parent_disk"], "devices", sorted(devices),
          "objects", info["locations"]["objects"]["mount"], "database", info["locations"][pg["volume"]]["mount"],
          "offline", "RUNISLE_OFFLINE_IMAGES_FILE" in os.environ, flush=True)
    return pg


def remove(state, *, missing=False):
    if not (state / "settings").is_file():
        return
    project = (state / "settings").read_text().splitlines()[0]
    assert re.fullmatch("runisle-[0-9a-f]{16}", project)
    d.control("compose", state, "down")
    assert not docker("ps", "-aq", "--filter", "label=com.docker.compose.project=" + project)
    name = project + "_database"
    if name in docker("volume", "ls", "--format", "{{.Name}}").splitlines():
        detail = json.loads(docker("volume", "inspect", name))[0]
        assert detail["Name"] == name and detail["Driver"] == "local" and not detail["Options"]
        assert detail["Labels"]["io.runisle.state-sha256"] == hashlib.sha256(str(state).encode()).hexdigest()
        assert detail["Labels"]["com.docker.compose.project"] == project
        docker("volume", "rm", name)
    if missing:
        expect_failure("up", state)
        assert name not in docker("volume", "ls", "--format", "{{.Name}}").splitlines()
    if project + ":local" in docker("image", "ls", "--format", "{{.Repository}}:{{.Tag}}").splitlines():
        docker("image", "rm", project + ":local")


def test_controls(directory):
    anchor = os.environ.get("RUNISLE_DISK_ANCHOR", "/")
    os.environ["RUNISLE_DISK_ANCHOR"] = anchor
    source, backup, restored = (directory / name for name in ("source", "backup", "restored"))
    checks = [
        ({"RUNISLE_DISK_MIN_FREE_MIB": "999999999999"}, "inode reserve"),
        ({"RUNISLE_DISK_MIN_INODES": "999999999999"}, "inode reserve"),
        ({"RUNISLE_DISK_ANCHOR": str(directory)}, "mounted filesystem root"),
        ({"DOCKER_HOST": "tcp://example.invalid:2376"}, "remote"),
        ({"RUNISLE_E2B_API_ORIGIN": "http://example.invalid"}, "remote runtime"),
    ]
    for values, reason in checks:
        expect_failure("up", source, reason=reason, **values)
        assert not source.exists()
    if Path("/dev/shm").is_dir() and Path("/dev/shm").stat().st_dev != directory.stat().st_dev:
        with tempfile.TemporaryDirectory(dir="/dev/shm", prefix="runisle-volume-check-") as ram:
            wrong = Path(ram) / "state"
            expect_failure("up", wrong, reason="ext4/XFS")
            assert not wrong.exists()
    before = json.loads(d.control("check-disk", source, capture=True))
    assert before["scope"] == "before-install" and not source.exists()
    print("First install refused unmounted anchor, low capacity, low inodes and unverified Docker and runtime.", flush=True)
    try:
        d.control("up", source, "0")
        del os.environ["RUNISLE_DISK_ANCHOR"]
        pin = bound(source)
        initial = d.url(source)
        creds = d.control("init-admin", source, "disk-test", "Single disk", "Owner", capture=True)
        token = json.loads(Path(creds).read_bytes())["token"]
        _, path, checkpoint = d.create_saved_workspace(initial, token)
        saved = d.verify_archive(initial, path, checkpoint, token)
        assert all(docker("inspect", "--format", "{{.HostConfig.RestartPolicy.Name}}", cid) == "no"
                   for cid in d.control("compose", source, "ps", "-q", capture=True).splitlines())
        expect_failure("compose", source, "restart", "db", reason="verified database")
        expect_failure("compose", source, "restart", reason="verified database")
        d.control("compose", source, "restart", "api")
        d.wait_ready(d.url(source))
        d.control("compose", source, "down")
        assert json.loads(docker("volume", "inspect", pin["volume"]))[0]["CreatedAt"] == pin["volume_created_at"]
        expect_failure("compose", source, "down", "--volumes", reason="retains its database")
        expect_failure("up", source, RUNISLE_DISK_MIN_FREE_MIB="999999999999", reason="inode reserve")
        expect_failure("up", source, RUNISLE_DISK_MIN_INODES="999999999999", reason="inode reserve")
        if "RUNISLE_OFFLINE_IMAGES_FILE" in os.environ:
            expect_failure("up", source, RUNISLE_OFFLINE_IMAGES_FILE="", reason="private offline")
        owned = source / "single-disk.json"
        raw = owned.read_bytes()
        try:
            data = json.loads(raw)
            next(iter(data["filesystems"].values()))["uuid"] = "0" * 32
            owned.write_text(json.dumps(data))
            expect_failure("up", source, reason="binding changed")
        finally:
            owned.write_bytes(raw)
        old = source / "old"
        (source / "objects").rename(old)
        try:
            expect_failure("up", source)
            (source / "objects").mkdir(mode=0o700)
            expect_failure("up", source)
            (source / "objects").rmdir()
            (source / "objects").symlink_to(old)
            expect_failure("up", source)
            (source / "objects").unlink()
        finally:
            old.rename(source / "objects")
        assert not d.control("compose", source, "ps", "-aq", capture=True)
        d.control("up", source)
        assert d.verify_archive(d.url(source), path, checkpoint, token) == saved and bound(source) == pin
        print("Verified retained database, restart without policy environment, UUID and private root replacement refusal.", flush=True)
        d.control("backup", source, backup)
        d.control("compose", source, "down")
        os.environ["RUNISLE_DISK_ANCHOR"] = anchor
        d.control("restore", restored, backup, "--isolated")
        del os.environ["RUNISLE_DISK_ANCHOR"]
        restored_pin = bound(restored)
        assert restored_pin["system_identifier"] != pin["system_identifier"]
        assert set(d.control("compose", restored, "ps", "--services", "--status", "running", capture=True).splitlines()) == {"api", "db"}
        expect_failure("compose", restored, "start", "worker")
        review = d.control("review", restored, capture=True).split("review_sha256=")[-1].strip()
        d.control("release", restored, "--confirm-reconciled", review)
        d.control("up", restored)
        assert d.verify_archive(d.url(restored), path, checkpoint, token) == saved
        assert restored_pin == bound(restored)
        remove(restored, missing=True)
        print("Independent restore, isolated review, retained bytes and refusal to recreate a missing PG volume verified.",
              "manifest_sha256", saved[0], "archive_sha256", saved[1], flush=True)
    finally:
        os.environ.pop("RUNISLE_DISK_ANCHOR", None)
        remove(restored)
        remove(source)


def enroll(directory):
    state = directory / "earlier"
    try:
        d.control("up", state, "0")
        admin = d.control("init-admin", state, "enroll", "Legacy deployment", "Owner", capture=True)
        token = json.loads(Path(admin).read_bytes())["token"]
        _, path, checkpoint = d.create_saved_workspace(d.url(state), token)
        payload = d.verify_archive(d.url(state), path, checkpoint, token)
        old = json.loads((state / "local-storage.json").read_bytes())
        os.environ["RUNISLE_DISK_ANCHOR"] = "/"
        assert json.loads(d.control("check-disk", state, capture=True))["scope"] == "existing-unbound"
        expect_failure("enroll-disk", state, reason="Take the project down")
        os.environ.pop("RUNISLE_DISK_ANCHOR")
        d.control("compose", state, "down")
        os.environ["RUNISLE_DISK_ANCHOR"] = "/"
        d.control("enroll-disk", state)
        del os.environ["RUNISLE_DISK_ANCHOR"]
        d.control("up", state)
        assert bound(state)["system_identifier"] == old["system_identifier"]
        assert d.verify_archive(d.url(state), path, checkpoint, token) == payload
        print("Explicit offline enrollment preserved original PostgreSQL identity, workspace and checkpoint.", flush=True)
    finally:
        os.environ.pop("RUNISLE_DISK_ANCHOR", None)
        remove(state)


if __name__ == "__main__":
    if not __debug__ or sys.argv[1:] != ["--isolated-host"]:
        sys.exit("Use python3 -B scripts/test-single-disk.py --isolated-host on the authorized local Docker test host.")
    os.umask(0o077)
    with tempfile.TemporaryDirectory(prefix="runisle-disk-") as folder:
        test_controls(Path(folder))
        enroll(Path(folder))
