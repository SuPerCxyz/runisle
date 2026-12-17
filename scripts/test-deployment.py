#!/usr/bin/env python3
"""Exercise a new Compose deployment and restore it into fresh volumes."""

import argparse
import base64
import hashlib
import io
import json
import os
from pathlib import Path
import re
import shutil
import socket
import ssl
import subprocess
import tarfile
import tempfile
import time
from urllib.error import HTTPError
from urllib.parse import urlsplit
from urllib.request import Request, urlopen
from uuid import uuid4


ROOT = Path(__file__).resolve().parent.parent
PAYLOAD = "RunIsle backup and restore verification\n".encode()
PROXY_ORIGIN = "https://runisle.example.internal"


def control(action: str, state: Path, *args: str | Path, capture: bool = False, source_root: Path = ROOT) -> str:
    command = ["bash", "scripts/control-plane.sh", action, str(state), *map(str, args)]
    result = subprocess.run(command, cwd=source_root, check=True, text=True,
                            stdout=subprocess.PIPE if capture else None, timeout=360)
    return result.stdout.strip() if result.stdout else ""


def url(state: Path) -> str:
    return "http://" + control("compose", state, "port", "api", "8080", capture=True)


def request(base: str, path: str, status: int = 200, *, token: str = "", method: str = "GET",
            payload=None, version: int | None = None, headers: dict | None = None,
            tls: ssl.SSLContext | None = None):
    options = dict(headers or {})
    if token:
        options["Authorization"] = "Bearer " + token
    if method in ("POST", "PATCH", "DELETE"):
        options["Idempotency-Key"] = uuid4().hex
    if version is not None:
        options["If-Match"] = f'"{version}"'
    if payload is not None and not isinstance(payload, bytes):
        options["Content-Type"] = "application/json"
        payload = json.dumps(payload).encode()
    with_response = Request(base + path, method=method, data=payload, headers=options)
    try:
        response = urlopen(with_response, timeout=10, context=tls)
    except HTTPError as error:
        response = error
    with response:
        if response.status != status:
            raise AssertionError(f"{method} {path} expected HTTP {status}, got {response.status}.")
        return response.headers, response.read()


def api(base: str, path: str, token: str, status: int = 200, **kwargs):
    _, body = request(base, "/api/v1" + path, status, token=token, **kwargs)
    return json.loads(body) if body else None


def wait_ready(base: str, tls: ssl.SSLContext | None = None) -> None:
    last_error = None
    for _ in range(80):
        try:
            request(base, "/readyz", status=204, tls=tls)
            return
        except (OSError, AssertionError) as error:
            last_error = error
            time.sleep(0.25)
    raise AssertionError("Compose API did not become ready.") from last_error


def read_operation_metrics(base: str, token: str) -> dict[str, int]:
    headers, body = request(base, "/metrics", token=token)
    assert headers["Content-Type"].startswith("text/plain")
    first, *lines = body.decode("ascii").splitlines()
    assert first == "# TYPE runisle_operations gauge"
    counts = {}
    for line in lines:
        sample = re.fullmatch(r'runisle_operations\{state="([a-z_]+)"\} ([0-9]+)', line)
        assert sample and sample[1] not in counts, "Invalid or duplicate operation metric."
        counts[sample[1]] = int(sample[2])
    return counts


def verify_console(base: str, token: str, tls: ssl.SSLContext | None = None, origin: str | None = None) -> None:
    for route in ("/", "/projects/isolated-deployment"):
        headers, html = request(base, route, tls=tls)
        assert headers["Content-Type"].startswith("text/html")
        assert headers["Cache-Control"] == "no-cache"
        match = re.search(rb'<script[^>]+src="(/assets/[^"]+\.js)"', html)
        assert match, "The production page did not link to an application asset."
        headers, asset = request(base, match[1].decode(), tls=tls)
        assert "javascript" in headers["Content-Type"] and len(asset) > 1024
    request(base, "/api/v1/unknown", status=404, tls=tls)
    request(base, "/assets/missing.js", status=404, tls=tls)
    request(base, "/api/v1/me", status=401, tls=tls)
    request(base, "/metrics", status=401, tls=tls)
    request(base, "/mcp", status=401, tls=tls)
    request(base, "/mcp", status=403, token=token, headers={"Origin": "https://untrusted.invalid"}, tls=tls)
    mcp_headers = {"Accept": "application/json, text/event-stream"}
    if origin:
        mcp_headers["Origin"] = origin
    _, reply = request(base, "/mcp", token=token, method="POST", tls=tls, headers=mcp_headers,
                       payload={"jsonrpc": "2.0", "id": 1, "method": "initialize",
                                "params": {"protocolVersion": "2025-11-25", "capabilities": {},
                                           "clientInfo": {"name": "deployment-smoke", "version": "1"}}})
    if reply.startswith(b"event:"):
        reply = next(line.removeprefix(b"data: ") for line in reply.splitlines() if line.startswith(b"data: "))
    assert json.loads(reply)["result"]["protocolVersion"] == "2025-11-25"


def verify_tls_proxy(directory: Path, backend: str, token: str, outsider: str) -> None:
    directory.mkdir(mode=0o700)
    proxy_key, proxy_cert, config = (directory / name for name in ("runisle.key", "runisle.crt", "nginx.conf"))
    subprocess.run(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-keyout", str(proxy_key),
                    "-out", str(proxy_cert), "-days", "1", "-subj", "/CN=runisle.example.internal",
                    "-addext", "subjectAltName=DNS:runisle.example.internal,IP:127.0.0.1"],
                   stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, check=True, timeout=30)
    with socket.socket() as listener:
        listener.bind(("127.0.0.1", 0))
        port = listener.getsockname()[1]
    server = (ROOT / "deploy/runisle.nginx.conf.example").read_text()
    server = server.replace("listen 443 ssl;", f"listen 127.0.0.1:{port} ssl;").replace("http://127.0.0.1:8080", backend)
    config.write_text(
        "pid /tmp/nginx.pid; error_log stderr; events { worker_connections 128; }\n"
        "http { access_log off; client_body_temp_path /tmp/body; proxy_temp_path /tmp/proxy; "
        "fastcgi_temp_path /tmp/fastcgi; uwsgi_temp_path /tmp/uwsgi; scgi_temp_path /tmp/scgi;\n"
        + server + "}\n"
    )
    image = json.loads((ROOT / "versions.lock.json").read_text())["deployment_tests"]["nginx_image"]
    proxy = "runisle-tls-" + uuid4().hex
    subprocess.run(["docker", "pull", image], check=True, timeout=120)
    try:
        subprocess.run(["docker", "run", "--rm", "-d", "--name", proxy, "--network", "host", "--read-only",
                        "--tmpfs", "/tmp", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
                        "--user", f"{os.getuid()}:{os.getgid()}",
                        "-v", f"{config}:/etc/nginx/nginx.conf:ro",
                        "-v", f"{proxy_cert}:/etc/nginx/tls/runisle.crt:ro",
                        "-v", f"{proxy_key}:/etc/nginx/tls/runisle.key:ro",
                        "--entrypoint", "nginx", image, "-g", "daemon off;"],
                       check=True, timeout=30)
        proxy_url = f"https://127.0.0.1:{port}"
        tls = ssl.create_default_context(cafile=str(proxy_cert))
        wait_ready(proxy_url, tls)
        verify_console(proxy_url, token, tls, PROXY_ORIGIN)
        project = api(proxy_url, "/projects", token, 201, method="POST", payload={"name": "TLS fixture"}, tls=tls)
        api(proxy_url, "/projects/" + project["project_id"], outsider, 404, tls=tls)
        print("Trusted TLS certificate, REST tenant isolation, SPA and MCP Origin checks passed.", flush=True)
    finally:
        subprocess.run(["docker", "stop", proxy], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=25)


def create_saved_workspace(base: str, token: str):
    project = api(base, "/projects", token, 201, method="POST", payload={"name": "Deployment fixture"})
    project_id = project["project_id"]
    workspace = api(base, "/workspaces", token, 201, method="POST", payload={
        "name": "Backup exercise",
        "project_id": project_id,
        "base_revision": project["project_revision_manifest_id"],
    })
    path = "/workspaces/" + workspace["workspace_id"]
    ref = {"sha256": hashlib.sha256(PAYLOAD).hexdigest(), "size": len(PAYLOAD)}
    upload = api(base, "/uploads", token, 201, method="POST", payload={"project_id": project_id, "chunks": [ref]})
    api(base, f"/uploads/{upload['upload_id']}/chunks/0", token, 204, method="PUT", payload=PAYLOAD)
    lease = api(base, path + "/lease", token, method="POST", payload={"ttl_seconds": 90})
    fence = {"lease_id": lease["lease_id"], "fencing_epoch": lease["fencing_epoch"]}
    api(base, path + "/files", token, method="PATCH", payload={
        **fence,
        "expected_generation": 0,
        "changes": [{"path": "fixture.txt", "file": {**ref, "mode": 0o644, "chunks": [ref]}}],
    })
    released = api(base, path + "/lease", token, method="DELETE", payload=fence)
    saved = api(base, path + "/checkpoints", token, 201, method="POST", version=released["version"],
                payload={"target_durability": "host_local"})
    assert saved["checkpoint_generation"] == 1 and saved["durability_scope"] == "host_local"
    return project, path, saved["checkpoint_id"]


def verify_archive(base: str, path: str, checkpoint: str, token: str) -> tuple[str, str]:
    assert api(base, path, token)["last_checkpoint_id"] == checkpoint
    headers, body = request(base, "/api/v1" + path + "/exports", token=token, method="POST",
                            payload={"checkpoint_id": checkpoint, "format": "tar"})
    with tarfile.open(fileobj=io.BytesIO(body), mode="r:") as archive:
        with archive.extractfile("fixture.txt") as fixture:
            assert fixture.read() == PAYLOAD
    digest = hashlib.sha256(body).digest()
    assert headers["Content-Digest"] == "sha-256=:" + base64.b64encode(digest).decode() + ":"
    return headers["X-Workspace-Manifest-Digest"], digest.hex()


def verify_local_recovery(base: str, path: str, checkpoint: str, token: str, digest: str) -> str:
    status = api(base, path + "/storage", token)
    assert status["available"] and status["durability_scope"] == "host_local"
    assert status["recovery_state"] == "unchecked" and status["verified_bytes"] is None
    verified = api(base, path + "/storage?checkpoint_id=" + checkpoint, token)
    assert verified["recovery_state"] == "verified" and verified["verified_bytes"] == len(PAYLOAD)
    assert verified["verified_manifest_digest"] == digest and verified["checkpoint_id"] == checkpoint
    assert verified["storage_ref"] == status["storage_ref"]
    return verified["storage_ref"]


def verify_deployment(directory: Path, browser: bool, tls: bool) -> None:
    source, target, backup = (directory / name for name in ("source", "restored", "backup"))
    control("up", source, "0")
    base = url(source)
    service_uid = control("compose", source, "exec", "-T", "api", "id", "-u", capture=True)
    assert int(service_uid) > 0
    assert control("compose", source, "exec", "-T", "worker", "id", "-u", capture=True) == service_uid
    postgres_uid = control("compose", source, "exec", "-T", "db", "awk", "/^Uid:/ {print $3}", "/proc/1/status", capture=True)
    assert int(postgres_uid) > 0
    database_role = control("compose", source, "exec", "-T", "--user", "postgres", "db", "psql", "-Atc",
                            "SELECT rolsuper OR rolcreatedb OR rolcreaterole FROM pg_roles WHERE rolname='runisle'",
                            capture=True)
    assert database_role == "f"
    admin = Path(control("init-admin", source, "deployment-test", "Deployment test", "Administrator", capture=True))
    outsider = Path(control("init-admin", source, "outside", "Other tenant", "Administrator", capture=True))
    assert admin.stat().st_mode & 0o777 == 0o600
    token = json.loads(admin.read_text())["token"]
    outside_token = json.loads(outsider.read_text())["token"]
    verify_console(base, token)
    if tls:
        verify_tls_proxy(directory / "tls-proxy", base, token, outside_token)
    if browser:
        subprocess.run(["pnpm", "test:ui"], cwd=ROOT / "frontend",
                       env={**os.environ, "RUNISLE_UI_TEST_URL": base, "RUNISLE_UI_TEST_ADMIN_FILE": str(admin),
                            "RUNISLE_UI_TEST_OUTSIDER_FILE": str(outsider)}, check=True, timeout=120)

    project, path, checkpoint = create_saved_workspace(base, token)
    project_path = "/projects/" + project["project_id"]
    original_digests = verify_archive(base, path, checkpoint, token)
    storage_ref = verify_local_recovery(base, path, checkpoint, token, original_digests[0])
    control("up", source)
    base = url(source)
    assert verify_archive(base, path, checkpoint, token) == original_digests
    control("compose", source, "stop", "worker")
    before = read_operation_metrics(base, token)
    operation = api(base, project_path + "/archive", token, 202, method="POST", version=project["version"])
    operation_path = "/operations/" + operation["operation_id"]
    assert api(base, operation_path, token)["state"] == "pending"
    assert read_operation_metrics(base, token).get("pending", 0) == before.get("pending", 0) + 1
    assert read_operation_metrics(base, outside_token) == {}, "Operation metrics leaked across tenants."
    control("compose", source, "restart", "api")
    base = url(source)
    wait_ready(base)
    assert api(base, operation_path, token)["state"] == "pending"
    control("compose", source, "start", "worker")
    for _ in range(80):
        if api(base, operation_path, token)["state"] == "succeeded":
            break
        time.sleep(0.25)
    else:
        raise AssertionError("An operation queued before restart did not complete.")
    assert api(base, project_path, token)["state"] == "archived"
    assert verify_archive(base, path, checkpoint, token) == original_digests
    assert verify_local_recovery(base, path, checkpoint, token, original_digests[0]) == storage_ref
    after = read_operation_metrics(base, token)
    assert after.get("succeeded", 0) >= before.get("succeeded", 0) + 1
    assert after.get("pending", 0) <= before.get("pending", 0)
    print("API restart and worker restart preserved the operation and checkpoint.", flush=True)
    print("Authenticated, tenant-scoped operation metrics tracked the worker restart.", flush=True)

    control("compose", source, "down")
    assert not control("compose", source, "ps", "-a", "-q", capture=True)
    verify_storage_guard(source)
    control("up", source)
    base = url(source)
    assert api(base, operation_path, token)["state"] == "succeeded"
    assert verify_archive(base, path, checkpoint, token) == original_digests
    print("Compose removal and reinstallation retained the database and exact checkpoint bytes.", flush=True)

    control("backup", source, backup)
    base = url(source)
    wait_ready(base)
    later = api(base, "/projects", token, 201, method="POST", payload={"name": "Created after backup"})
    control("restore", target, backup, "0")
    restored = url(target)
    assert restored != base
    assert api(restored, "/me", token)["tenant_id"] == "deployment-test"
    assert api(restored, project_path, token)["state"] == "archived"
    assert api(restored, operation_path, token)["state"] == "succeeded"
    api(restored, path, outside_token, 404)
    api(restored, "/projects/" + later["project_id"], token, 404)
    assert verify_archive(restored, path, checkpoint, token) == original_digests
    assert verify_local_recovery(restored, path, checkpoint, token, original_digests[0]) == storage_ref
    api(restored, path + "/storage?checkpoint_id=" + checkpoint, outside_token, 404)
    print("Local recovery verified the checkpoint manifest, object bytes and stable storage reference.", flush=True)
    verify_console(restored, token)
    print("New Compose deployment restored the database, access policy and exact checkpoint bytes.", flush=True)
    verify_failed_restores(directory, backup, base, path, checkpoint, token, original_digests)
    verify_missing_database(target)


def rejected_start(state: Path):
    result = subprocess.run(["bash", "scripts/control-plane.sh", "up", str(state)], cwd=ROOT, timeout=50,
                            text=True, capture_output=True)
    assert result.returncode != 0, "Unverified local storage was started."
    assert "storage" in result.stderr.lower() or "previous database volume" in result.stderr.lower()


def verify_storage_guard(state: Path):
    parked = state.with_name("original-source")
    state.rename(parked)
    try:
        rejected_start(state)
        assert not state.exists()
    finally:
        parked.rename(state)
    objects = state / "objects"
    original = state / "original-objects"
    objects.rename(original)
    try:
        rejected_start(state)
        assert not objects.exists()
        objects.mkdir(mode=0o700)
        try:
            rejected_start(state)
        finally:
            objects.rmdir()
        objects.symlink_to(original, target_is_directory=True)
        try:
            rejected_start(state)
        finally:
            objects.unlink()
    finally:
        original.rename(objects)
    perm = objects.stat().st_mode & 0o7777
    if objects.stat().st_uid == os.geteuid():
        objects.chmod(0o755)
        try:
            rejected_start(state)
        finally:
            objects.chmod(perm)
    assert not control("compose", state, "ps", "-a", "-q", capture=True)
    print("Missing state, private object root replacement, permissions and symlink guards verified.", flush=True)


def verify_missing_database(state: Path):
    # Only act on the temporary restored test copy after all positive checks.
    label = (state / "settings").read_text().splitlines()[0]
    assert re.fullmatch(r"runisle-[a-f0-9]{16}", label) and state.name == "restored"
    volume = label + "_database"
    control("compose", state, "down", "--volumes")
    rejected_start(state)
    assert subprocess.run(["docker", "volume", "inspect", volume], timeout=10, capture_output=True).returncode != 0
    assert not control("compose", state, "ps", "-aq", capture=True)
    print("Missing PostgreSQL volume was refused without initializing a replacement.", flush=True)


def verify_failed_restores(directory: Path, backup: Path, source_url: str, workspace: str, checkpoint: str,
                           token: str, original_digests: tuple[str, str]) -> None:
    manifest = (backup / "backup.json").read_bytes()
    postgres_image = json.loads(manifest)["postgres_image"]
    snapshot = {}
    for name in ("objects.tar", "database.dump"):
        with (backup / name).open("rb") as payload:
            snapshot[name] = hashlib.file_digest(payload, "sha256").hexdigest()
    damaged_backup = directory / "damaged-input"
    shutil.copytree(backup, damaged_backup)
    stage = directory / "verified-snapshot"
    stage.mkdir(mode=0o700)
    checker = ["python3", "scripts/deployment-backup.py"]
    subprocess.run([*checker, "stage-restore", damaged_backup, stage, postgres_image], cwd=ROOT, check=True, timeout=30)
    with (damaged_backup / "objects.tar").open("ab") as archive:
        archive.write(b"corrupted")
    subprocess.run([*checker, "verify", stage, postgres_image], cwd=ROOT, check=True, timeout=30)
    rejected = directory / "corrupt-restore"
    try:
        control("restore", rejected, damaged_backup, "0")
    except subprocess.CalledProcessError:
        assert not rejected.exists(), "Checksum rejection left a partially initialized deployment."
    else:
        raise AssertionError("Restore accepted a corrupted object archive.")
    print("Checksum verification used a private copy and rejected corrupted input before creating a target.", flush=True)

    failed_input = directory / "database-error-input"
    shutil.copytree(backup, failed_input)
    (failed_input / "database.dump").write_bytes(b"invalid PostgreSQL archive with a valid checksum\n")
    subprocess.run([*checker, "manifest", failed_input, postgres_image], cwd=ROOT, check=True, timeout=30)
    failed = directory / "database-error-restore"
    try:
        control("restore", failed, failed_input, "0")
    except subprocess.CalledProcessError:
        assert (failed / "restore-pending").is_file()
    else:
        raise AssertionError("Restore accepted an invalid database archive.")
    for action, args in (("up", ("0",)), ("compose", ("up", "-d", "api"))):
        try:
            control(action, failed, *args)
        except subprocess.CalledProcessError:
            assert control("compose", failed, "ps", "--status", "running", "--services", capture=True) == "db"
        else:
            raise AssertionError("The incomplete restore was allowed to start services.")
    assert (backup / "backup.json").read_bytes() == manifest
    for name, expected in snapshot.items():
        with (backup / name).open("rb") as payload:
            assert hashlib.file_digest(payload, "sha256").hexdigest() == expected
    assert verify_archive(source_url, workspace, checkpoint, token) == original_digests
    print("Database restore failure blocked API/worker startup. The original backup and source checkpoint retained their digests.", flush=True)


def migration_versions(state: Path, source_root: Path = ROOT) -> list[str]:
    output = control("compose", state, "exec", "-T", "--user", "postgres", "db", "psql",
                     "--no-psqlrc", "-At", "-d", "runisle", "-c",
                     "SELECT version FROM schema_migrations ORDER BY version",
                     source_root=source_root, capture=True)
    return output.splitlines()


def restore_unlabelled_volume(source: Path, workspace: str, checkpoint: str, token: str,
                              before: tuple[str, str], original: dict) -> None:
    # A four-line state has no path label. Only restore from a fresh post-upgrade backup.
    copy = source.parent / "new-single-disk"
    backup = source.parent / "post-upgrade"
    control("backup", source, backup)
    inventory = (backup / "checkpoint-inventory.jsonl").read_bytes()
    entries = [json.loads(line) for line in inventory.splitlines()]
    saved, = [entry for entry in entries if entry.get("checkpoint_id") == checkpoint]
    current, = [entry for entry in entries if entry.get("last_checkpoint_id") == checkpoint]
    assert current["generation"] == current["checkpoint_generation"] == saved["generation"] == 1
    assert current["manifest_digest"] == saved["manifest_digest"] == before[0]
    assert saved["verified_bytes"] == len(PAYLOAD) and not current["writer_recorded"]
    control("compose", source, "down")
    try:
        subprocess.run(["bash", "scripts/control-plane.sh", "restore", copy, backup, "--isolated"],
                       env={**os.environ, "RUNISLE_DISK_ANCHOR": "/"}, cwd=ROOT, timeout=360, check=True)
        assert (copy / "restored-inventory.jsonl").read_bytes() == inventory
        assert json.loads(control("check-disk", copy, capture=True))["scope"] == "bound"
        new = json.loads((copy / "local-storage.json").read_bytes())
        assert new["volume_path_locked"] and all(
            original[f] != new[f] for f in ("volume", "system_identifier", "objects"))
        assert set(control("compose", copy, "ps", "--services", "--status", "running",
                           capture=True).splitlines()) == {"api", "db"}
        status = control("review", copy, capture=True).splitlines()
        digest = status[-1].removeprefix("review_sha256=")
        assert re.fullmatch("[a-f0-9]{64}", digest)
        records = [json.loads(line) for line in status[:-1]]
        assert {"member", "api_key", "project"} <= {item["kind"] for item in records}
        assert all(not item["blocked"] and item["tenant_id"] == "before-upgrade" for item in records)
        control("release", copy, "--confirm-reconciled", digest)
        control("up", copy)
        assert verify_archive(url(copy), workspace, checkpoint, token) == before
        verify_local_recovery(url(copy), workspace, checkpoint, token, before[0])
        control("compose", copy, "down")
        control("up", source)
        assert json.loads((source / "local-storage.json").read_bytes()) == original
        assert verify_archive(url(source), workspace, checkpoint, token) == before
        print("Post-upgrade unlabelled source retained. Independent isolated single-disk recovery verified.",
              "inventory_sha256", hashlib.sha256(inventory).hexdigest(), "archive_sha256", before[1], flush=True)
    finally:
        cleanup(copy)


def check_disk_upgrade(source: Path, previous: Path, workspace: str, checkpoint: str, token: str, before) -> None:
    # Only the dedicated test stack generated by verify_upgrade may be modified.
    settings = (source / "settings").read_bytes()
    length = len(settings.splitlines())
    assert length in (4, 5)
    control("compose", source, "down", source_root=previous)
    control("up", source)
    assert verify_archive(url(source), workspace, checkpoint, token) == before
    binding = json.loads((source / "local-storage.json").read_bytes())
    assert binding["volume_path_locked"] == (length == 5)
    control("compose", source, "down")
    opts = {**os.environ, "RUNISLE_DISK_ANCHOR": "/"}
    run = subprocess.run(["bash", "scripts/control-plane.sh", "enroll-disk", source],
                         cwd=ROOT, env=opts, capture_output=True, timeout=90)
    if length == 4:
        assert run.returncode != 0 and b"Unlabelled 4-line legacy volume" in run.stderr
        assert not (source / "single-disk.json").exists()
        assert (source / "settings").read_bytes() == settings
        assert json.loads((source / "local-storage.json").read_bytes()) == binding
    else:
        assert run.returncode == 0
        assert (source / "settings").read_bytes() == settings + b"single-disk-v1\n"
        assert json.loads(control("check-disk", source, capture=True))["scope"] == "bound"
    control("up", source)
    assert migration_versions(source) == sorted(p.name for p in (ROOT / "internal/platform/migrations").glob("*.sql"))
    current = json.loads((source / "local-storage.json").read_bytes())
    assert current["system_identifier"] == binding["system_identifier"]
    assert current["volume_created_at"] == binding["volume_created_at"]
    assert verify_archive(url(source), workspace, checkpoint, token) == before
    print(f"Upgraded {length}-line installation, enrollment {'refused' if length == 4 else 'accepted'}, "
          "same cluster and checkpoint after restart.", flush=True)
    if length == 4:
        restore_unlabelled_volume(source, workspace, checkpoint, token, before, binding)


def verify_upgrade(directory: Path, previous: Path, *, disk: bool = False) -> None:
    source, upgraded, rolled_back, backup = (directory / name for name in ("source", "upgraded", "rolled-back", "backup"))
    control("up", source, "0", source_root=previous)
    old_url = "http://" + control("compose", source, "port", "api", "8080", source_root=previous, capture=True)
    old_versions = migration_versions(source, previous)
    current_versions = sorted(path.name for path in (ROOT / "internal/platform/migrations").glob("*.sql"))
    assert old_versions and set(old_versions) < set(current_versions), (
        "Use an earlier RunIsle v3 source whose migrations are a subset of the current version."
    )
    admin = Path(control("init-admin", source, "before-upgrade", "Upgrade fixture", "Administrator",
                         capture=True, source_root=previous))
    token = json.loads(admin.read_text())["token"]
    project, workspace, checkpoint = create_saved_workspace(old_url, token)
    before = verify_archive(old_url, workspace, checkpoint, token)
    control("backup", source, backup, source_root=previous)

    control("restore", upgraded, backup, "0")
    new_url = url(upgraded)
    assert migration_versions(upgraded) == current_versions
    assert migration_versions(source, previous) == old_versions
    assert api(new_url, "/projects/" + project["project_id"], token)["project_id"] == project["project_id"]
    assert verify_archive(new_url, workspace, checkpoint, token) == before
    verify_local_recovery(new_url, workspace, checkpoint, token, before[0])
    verify_console(new_url, token)
    control("restore", rolled_back, backup, "0", source_root=previous)
    rollback_url = "http://" + control("compose", rolled_back, "port", "api", "8080", source_root=previous, capture=True)
    assert migration_versions(rolled_back, previous) == old_versions
    assert api(rollback_url, "/me", token)["tenant_id"] == "before-upgrade"
    assert verify_archive(rollback_url, workspace, checkpoint, token) == before
    verify_console(rollback_url, token)
    if disk:
        check_disk_upgrade(source, previous, workspace, checkpoint, token, before)
    elif any(ver.startswith("0052_") for ver in old_versions) and len((source / "settings").read_text().splitlines()) == 4:
        control("compose", source, "down", source_root=previous)
        control("up", source)
        assert migration_versions(source) == current_versions and (source / "local-storage.json").is_file()
        assert verify_archive(url(source), workspace, checkpoint, token) == before
        control("compose", source, "down")
        control("up", source)
        assert verify_archive(url(source), workspace, checkpoint, token) == before
        print("Bound the earlier v3 database and original object directory, then rechecked after restart.", flush=True)
    applied = ", ".join(sorted(set(current_versions) - set(old_versions)))
    print(f"Applied {applied} to an earlier v3 backup, checked legacy MCP, and restored the prior runtime and checkpoint bytes.", flush=True)


def cleanup(state: Path, source_root: Path = ROOT) -> None:
    if not (state / "settings").is_file():
        return
    lines = (state / "settings").read_text().splitlines()
    if len(lines) == 6 and lines[5] == "single-disk-v1":
        import runpy
        runpy.run_path(str(ROOT / "scripts/test-single-disk.py"))["remove"](state)
        return
    project = lines[0]
    control("compose", state, "down", "--volumes", source_root=source_root)
    image = project + ":local"
    if subprocess.run(["docker", "image", "inspect", image], stdout=subprocess.DEVNULL,
                      stderr=subprocess.DEVNULL, timeout=10).returncode == 0:
        subprocess.run(["docker", "image", "rm", image], check=True, timeout=30)


if __name__ == "__main__":
    if not __debug__:
        raise SystemExit("Run the deployment test without Python optimization.")
    parser = argparse.ArgumentParser()
    parser.add_argument("--browser", action="store_true", help="Run the existing Chromium UI workflow against Compose.")
    parser.add_argument("--tls", action="store_true", help="Check the Nginx TLS example with a temporary test certificate.")
    parser.add_argument("--upgrade-from", type=Path, metavar="OLD_V3_SOURCE",
                        help="Verify a backup-based migration and rollback using an earlier trusted v3 source directory.")
    parser.add_argument("--business-data", action="store_true", help="Verify member Git, access and TestRun artifact recovery in a dedicated stack.")
    parser.add_argument("--check-disk-upgrade", action="store_true",
                        help="Also test an upgraded 4- or 5-line deployment on a dedicated local single-disk Docker host.")
    options = parser.parse_args()
    if options.check_disk_upgrade and not options.upgrade_from:
        parser.error("Use --check-disk-upgrade only with an earlier trusted --upgrade-from source.")
    if options.check_disk_upgrade:
        subprocess.run(["python3", "-B", str(ROOT / "scripts/single_disk.py"), "engine", "/"],
                       check=True, timeout=45)
    if options.business_data:
        if options.browser or options.tls or options.upgrade_from:
            parser.error("Run --business-data separately in an isolated test environment.")
        import sys
        import deployment_business
        with tempfile.TemporaryDirectory(prefix="runisle-business-") as directory:
            temporary = Path(directory)
            try:
                deployment_business.exercise(sys.modules[__name__], temporary)
            finally:
                cleanup(temporary / "restored")
                cleanup(temporary / "source")
        raise SystemExit(0)
    previous = options.upgrade_from
    if previous:
        previous = previous.resolve()
        if options.browser or options.tls or previous == ROOT or not (previous / "scripts/control-plane.sh").is_file():
            parser.error("Use --upgrade-from by itself and specify an earlier RunIsle v3 source directory.")
        with tempfile.TemporaryDirectory(prefix="runisle-upgrade-") as directory:
            temporary = Path(directory)
            try:
                verify_upgrade(temporary, previous, disk=options.check_disk_upgrade)
            finally:
                cleanup(temporary / "rolled-back", previous)
                cleanup(temporary / "upgraded")
                cleanup(temporary / "source", previous)
        raise SystemExit(0)
    if options.tls:
        os.environ["RUNISLE_MCP_ALLOWED_ORIGINS"] = PROXY_ORIGIN
    with tempfile.TemporaryDirectory(prefix="runisle-deployment-") as directory:
        temporary = Path(directory)
        try:
            verify_deployment(temporary, options.browser, options.tls)
        except Exception:
            for name in ("source", "restored"):
                state = temporary / name
                if (state / "settings").is_file():
                    control("compose", state, "logs", "--tail=10", "api", "worker", "db")
            raise
        finally:
            for name in ("database-error-restore", "corrupt-restore", "restored", "source"):
                cleanup(temporary / name)
