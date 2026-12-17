#!/usr/bin/env python3
"""Create a synthetic backup on one node and verify it on a new deployment."""

import argparse
import hashlib
from importlib import import_module
import json
import os
from pathlib import Path
from uuid import uuid4


deployment = import_module("test-deployment")
ARCHIVE_FILES = ("backup.json", "database.dump", "objects.tar")


def backup_hashes(directory: Path) -> dict[str, str]:
    hashes = {}
    for name in ARCHIVE_FILES:
        with (directory / name).open("rb") as file:
            hashes[name] = hashlib.file_digest(file, "sha256").hexdigest()
    return hashes


def prepare(directory: Path) -> None:
    directory.mkdir(mode=0o700)
    state = directory / "source-state"
    backup = directory / "backup"
    try:
        deployment.control("up", state, "0")
        base = deployment.url(state)
        keys = []
        for tenant in ("cross-node-source", "cross-node-outside"):
            path = Path(deployment.control("init-admin", state, tenant, tenant, "Acceptance fixture", capture=True))
            keys.append(json.loads(path.read_text())["token"])
        token, outsider = keys
        project, workspace, checkpoint = deployment.create_saved_workspace(base, token)
        project_path = "/projects/" + project["project_id"]
        digests = deployment.verify_archive(base, workspace, checkpoint, token)
        deployment.api(base, project_path, outsider, 404)
        deployment.api(base, workspace, outsider, 404)
        versions = deployment.migration_versions(state)
        deployment.control("backup", state, backup)
        base = deployment.url(state)
        deployment.wait_ready(base)
        late = deployment.api(base, "/projects", token, 201, method="POST", payload={"name": "Created after recovery point"})
        fixture = {"admin": token, "outsider": outsider, "project": project_path, "name": project["name"],
                   "revision": project["project_revision_manifest_id"], "workspace": workspace, "checkpoint": checkpoint,
                   "digests": digests, "late_project": "/projects/" + late["project_id"], "migrations": versions,
                   "transport_hashes": backup_hashes(backup)}
        with (directory / "fixture.json").open("x", encoding="utf-8") as destination:
            json.dump(fixture, destination)
        print(f"Backup and fixture prepared. Checkpoint manifest SHA-256 {digests[0]}.", flush=True)
    finally:
        deployment.cleanup(state)


def verify(directory: Path, state: Path, port: int) -> None:
    if state.exists() or state.is_symlink():
        raise ValueError("Choose a new destination state directory.")
    fixture_path = directory / "fixture.json"
    if not fixture_path.is_file() or fixture_path.is_symlink() or fixture_path.stat().st_mode & 0o077:
        raise ValueError("The fixture containing synthetic credentials must be a private regular file.")
    fixture = json.loads(fixture_path.read_text(encoding="utf-8"))
    backup = directory / "backup"
    assert backup_hashes(backup) == fixture["transport_hashes"], "Backup differs from the source node."
    try:
        deployment.control("restore", state, backup, str(port))
        base = deployment.url(state)
        deployment.wait_ready(base)
        token, outsider = fixture["admin"], fixture["outsider"]
        assert deployment.api(base, "/me", token)["tenant_id"] == "cross-node-source"
        assert deployment.api(base, "/me", outsider)["tenant_id"] == "cross-node-outside"
        project = deployment.api(base, fixture["project"], token)
        assert project["name"] == fixture["name"] and project["project_revision_manifest_id"] == fixture["revision"]
        workspace = deployment.api(base, fixture["workspace"], token)
        assert workspace["checkpoint_generation"] == 1 and workspace["last_checkpoint_id"] == fixture["checkpoint"]
        assert deployment.verify_archive(base, fixture["workspace"], fixture["checkpoint"], token) == tuple(fixture["digests"])
        deployment.api(base, fixture["project"], outsider, 404)
        deployment.api(base, fixture["workspace"], outsider, 404)
        deployment.api(base, fixture["late_project"], token, 404)
        assert deployment.migration_versions(state) == fixture["migrations"]
        deployment.verify_console(base, token)
        new = deployment.api(base, "/projects", token, 201, method="POST", payload={"name": "Created on restored node " + uuid4().hex})
        assert deployment.api(base, "/projects/" + new["project_id"], token)["project_id"] == new["project_id"]
        print("REST, MCP, ACL, checkpoint bytes, migration ledger and fresh writes verified.", flush=True)
    finally:
        deployment.cleanup(state)


if __name__ == "__main__":
    if not __debug__:
        raise SystemExit("Run this test without Python optimization.")
    os.umask(0o077)
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)
    commands.add_parser("prepare").add_argument("directory", type=Path)
    verify_command = commands.add_parser("verify")
    verify_command.add_argument("directory", type=Path)
    verify_command.add_argument("state", type=Path)
    verify_command.add_argument("--port", type=int, default=0)
    args = parser.parse_args()
    if args.command == "prepare":
        prepare(args.directory.absolute())
    else:
        verify(args.directory.absolute(), args.state.absolute(), args.port)
