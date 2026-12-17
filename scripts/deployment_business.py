"""Opt-in --business-data exercise for a fresh disposable Compose stack."""

from datetime import datetime, timedelta, timezone
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import time


def digest(data):
    return hashlib.sha256(data).hexdigest()


def command(arguments, env):
    return subprocess.run(arguments, env=env, timeout=90, check=True, stdout=subprocess.PIPE).stdout


def build(root, dest):
    env = {**os.environ, "CGO_ENABLED": "0"}
    for action, package, name in [(["build"], "./cmd/runisle-connector", "connector"),
                                  (["test", "-c"], "./internal/httpapi", "matrix.test")]:
        subprocess.run(["go", *action, "-trimpath", "-buildvcs=false", "-o", str(dest / name), package],
                       cwd=root, env=env, check=True, timeout=300)


def prepare_matrix(d, source, root, admin):
    # Compose inherits the production UID, database role, objects and private
    # network. Mount only a read-only test binary and an empty scratch dir.
    d.control("compose", source, "stop", "worker")
    scratch = root / "scratch"
    scratch.mkdir(0o700)
    proc = subprocess.run(["bash", "scripts/control-plane.sh", "compose", str(source), "run",
        "--rm", "-T", "--no-deps", "--entrypoint", "/fixture/matrix.test",
        "-v", f"{root}/matrix.test:/fixture/matrix.test:ro",
        "-v", f"{admin}:/fixture/admin:ro", "-v", f"{scratch}:/tmp",
        "-e", "RUNISLE_TEST_BUSINESS_MATRIX=isolated-compose", "api",
        "-test.run=^TestDeploymentBusinessMatrix$", "-test.v", "-test.timeout=80s"],
        cwd=d.ROOT, capture_output=True, timeout=110, text=True)
    result = re.search(r"recovery-receipt=(\{.*\})", proc.stdout)
    if proc.returncode or not result:
        # Do not forward raw fixture responses, connection data or auth headers.
        hints = re.findall(r"[A-Za-z0-9_]+_test\.go:\d+|--- FAIL: [A-Za-z0-9_]+|\b(?:[A-Z]+_){1,5}[A-Z]+\b",
                           proc.stdout + proc.stderr)
        raise AssertionError(f"matrix receipt unavailable (exit {proc.returncode}, {hints[-12:]})")
    d.control("compose", source, "start", "worker")
    return json.loads(result[1])


def seed_git(d, root, base, owner):
    # No remote, existing worktree or host git configuration is used.
    repo = root / "test-repository"
    repo.mkdir(0o700)
    env = {k: v for k, v in os.environ.items() if not k.startswith(("GIT_", "RUNISLE_"))}
    env.update({"HOME": str(root), "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.devnull,
                "GIT_TERMINAL_PROMPT": "0", "GIT_AUTHOR_DATE": "2025-01-01T00:00:00Z",
                "GIT_COMMITTER_DATE": "2025-01-01T00:00:00Z"})

    def git(where, *args):
        return command(["git", "-C", str(where), "-c", "core.hooksPath=/dev/null", "-c",
                        "user.name=Backup fixture", "-c", "user.email=test@example.invalid", *args], env)

    git(repo, "init", "-q", "-b", "main")
    f = repo / "history.txt"
    f.write_bytes(b"committed\n")
    git(repo, "add", "history.txt")
    git(repo, "commit", "-qm", "test recovery")
    head = git(repo, "rev-parse", "HEAD").strip()
    f.write_bytes(b"staged\n")
    git(repo, "add", "history.txt")
    f.write_bytes(b"worktree\n")
    (repo / "extra.txt").write_bytes(b"untracked\n")
    (repo / ".env").write_bytes(b"excluded test marker\n")
    project = d.api(base, "/projects", owner, 201, method="POST",
                    payload={"name": "Member only", "project_kind": "git"})
    pid = project["project_id"]
    p = "/projects/" + pid
    cli = [str(root / "connector")]
    auth = {**env, "RUNISLE_CONNECTOR_API_KEY": owner, "RUNISLE_CONNECTOR_API_URL": base}
    command(cli + ["git-archive", "--root", str(repo), "--output", str(root / "archive")], env)
    staged = json.loads(command(cli + ["git-stage", "--root", str(root / "archive"), "--project", pid,
                    "--connector", "restore-connector", "--repository", "restore-source"], auth))
    task = d.api(base, p + "/import", owner, 201, method="POST", version=staged["expected_version"],
                 payload={"local_connector_id": staged["local_connector_id"], "manifest_id": staged["manifest_id"],
                          "source_type": "local_connector"})
    published = task["result_source_import"]
    revision = published["project_revision_manifest_id"]
    repository = published["source_id"]
    ws = d.api(base, "/workspaces", owner, 201, method="POST",
               payload={"project_id": pid, "base_revision": revision, "name": "Member restore"})
    w = "/workspaces/" + ws["workspace_id"]
    saved = d.api(base, w + "/checkpoints", owner, 201, method="POST", version=ws["version"],
                  payload={"target_durability": "host_local"})
    cp = saved["checkpoint_id"]
    export = d.api(base, w + "/exports", owner, method="POST",
                   payload={"format": "git_bundle", "repository_id": repository, "checkpoint_id": cp})
    download = w + "/exports/" + export["artifact_id"]

    def read(url, label, token):
        owner = token
        record = d.api(url, w + "/storage?checkpoint_id=" + cp, owner)
        assert record["recovery_state"] == "verified"
        _, bundle = d.request(url, "/api/v1" + download, token=owner)
        assert digest(bundle) == export["sha256"] and len(bundle) == export["size_bytes"]
        bundle_path = root / (label + ".bundle")
        bundle_path.write_bytes(bundle)
        dest = root / label
        command(cli + ["git-fetch", "--project", pid, "--base", revision, "--repository", repository,
                       "--output", str(dest)], {**auth, "RUNISLE_CONNECTOR_API_URL": url, "RUNISLE_CONNECTOR_API_KEY": token})
        assert git(dest, "rev-parse", "HEAD").strip() == head
        assert git(dest, "show", "HEAD:history.txt") == b"committed\n"
        assert git(dest, "show", ":history.txt") == b"staged\n"
        assert (dest / "history.txt").read_bytes() == b"worktree\n"
        assert (dest / "extra.txt").read_bytes() == b"untracked\n"
        assert not (dest / ".env").exists() and not git(dest, "remote")
        git(dest, "bundle", "verify", str(bundle_path))
        git(dest, "fsck", "--strict", "--full")
        print(label, "git", head.decode(), "bundle", len(bundle), digest(bundle), "checkpoint", cp, flush=True)
        return record["storage_ref"], record["verified_manifest_digest"], bundle

    return p, w, download, read


def seed_dirty(d, base, owner):
    project, path, checkpoint = d.create_saved_workspace(base, owner)
    draft = b"control-plane draft after the confirmed checkpoint\n"
    ref = {"sha256": digest(draft), "size": len(draft)}
    upload = d.api(base, "/uploads", owner, 201, method="POST",
                   payload={"project_id": project["project_id"], "chunks": [ref]})
    d.api(base, "/uploads/" + upload["upload_id"] + "/chunks/0", owner, 204, method="PUT", payload=draft)
    lease = d.api(base, path + "/lease", owner, method="POST", payload={"ttl_seconds": 90})
    fence = {field: lease[field] for field in ("lease_id", "fencing_epoch")}
    d.api(base, path + "/files", owner, method="PATCH", payload={
        **fence, "expected_generation": 1,
        "changes": [{"path": "fixture.txt", "file": {**ref, "mode": 0o644, "chunks": [ref]}}],
    })
    d.api(base, path + "/lease", owner, method="DELETE", payload=fence)

    def verify(origin, state, token):
        view = d.api(origin, path, token)
        assert view["dirty_state"] == "dirty" and view["current_generation"] == 2
        assert view["checkpoint_generation"] == 1 and view["last_checkpoint_id"] == checkpoint
        assert view["durability"] == "saved_local" and view["durability_scope"] == "host_local"
        assert not view.get("last_durable_checkpoint_id") and not view.get("last_durable_checkpoint_at")
        files = d.api(origin, path + "/files", token)["files"]
        assert len(files) == 1 and files[0]["sha256"] == digest(draft)
        tenant = d.api(origin, "/me", token)["tenant_id"]
        assert (state / "objects" / tenant / digest(draft)).read_bytes() == draft
        return d.verify_archive(origin, path, checkpoint, token)

    return project["project_id"], checkpoint, draft, verify


def reject_bad_snapshots(d, state, tenant):
    # Only the private fixture created above may be changed. Restore its exact
    # bytes and original inode in a finally block before checking the next case.
    obj = state / "objects" / tenant / digest(d.PAYLOAD)
    parked = state.parent / "held-fixture"
    assert obj.read_bytes() == d.PAYLOAD and obj.stat().st_nlink == 1 and not parked.exists()
    for fault in ("missing", "damaged"):
        destination = state.parent / ("invalid-" + fault)
        obj.rename(parked)
        try:
            if fault == "damaged":
                with obj.open("xb") as output:
                    output.write(b"!" + d.PAYLOAD[1:])
            result = subprocess.run(["bash", "scripts/control-plane.sh", "backup", str(state), str(destination)],
                                    cwd=d.ROOT, capture_output=True, timeout=75)
            assert result.returncode != 0 and b"Offline checkpoint verification failed" in result.stderr
            assert not destination.exists()
        finally:
            if fault == "damaged":
                obj.unlink()
            parked.rename(obj)
        d.wait_ready(d.url(state))
    print("missing and same-size damaged objects blocked backup publication", flush=True)


def exercise(d, root: Path):
    if os.geteuid() == 0 or any(os.getenv(k) for k in ("RUNISLE_E2B_API_ORIGIN", "RUNISLE_PREVIEW_ORIGIN",
                                                     "RUNISLE_REPOSITORY_PROBE_ORIGINS")):
        raise SystemExit("Use a non-root account with no external providers or preview environment.")
    os.umask(0o077)
    build(d.ROOT, root)
    source, target, backup = (root / n for n in ("source", "restored", "backup"))
    d.control("up", source, "0")
    base = d.url(source)
    principal = Path(d.control("init-admin", source, "business-restore", "Private backup", "Owner", capture=True))
    outside = Path(d.control("init-admin", source, "business-other", "Other test", "Owner", capture=True))
    admin, outsider = (json.loads(f.read_bytes())["token"] for f in (principal, outside))
    matrix = prepare_matrix(d, source, root, principal)
    until = (datetime.now(timezone.utc) + timedelta(hours=1)).isoformat()
    def issue(uid):
        return d.api(base, "/api-keys", admin, 201, method="POST",
                     payload={"user_id": uid, "name": "Recovery fixture", "expires_at": until})
    def member(name):
        return d.api(base, "/users", admin, 201, method="POST", payload={"name": name, "role": "member"})["user_id"]
    uid = member("Private owner")
    key = issue(uid)
    owner = key["token"]
    withdrawn = issue(uid)
    another = issue(member("No access"))["token"]
    project, workspace, download, read = seed_git(d, root, base, owner)
    other_project, latest, draft, verify_dirty = seed_dirty(d, base, owner)
    subject = member("Project reader")
    limited = issue(subject)["token"]
    def member_route(path):
        return path + "/members/" + subject
    for path in (project, "/projects/" + other_project):
        receipt = d.api(base, member_route(path), owner, method="PATCH",
                        version=d.api(base, path, owner)["version"], payload={"role": "viewer"})
        if path == project:
            grant_version = receipt["version"]
        assert not d.api(base, path + "/access", limited)["can_write"]
    d.api(base, project, outsider, 404)
    d.api(base, project, withdrawn["token"])
    d.api(base, "/api-keys/" + withdrawn["api_key_id"], admin, method="DELETE")
    artifacts = "/test-runs/" + matrix["run"] + "/artifacts/"

    def check(url, label, owner):
        assert d.api(url, "/me", owner)["role"] == "member"
        d.api(url, project, withdrawn["token"], 401)
        for k in (another, outsider):
            for path in (project, workspace, download, artifacts + matrix["retained"][0]):
                d.api(url, path, k, 404)
        d.api(url, artifacts + matrix["expired"], admin, 404)
        payloads = []
        for aid in matrix["retained"]:
            headers, body = d.request(url, "/api/v1" + artifacts + aid, token=admin)
            assert body.startswith(b"\x89PNG\r\n\x1a\n") and headers["Content-Disposition"] == "attachment"
            print(label, "screenshot", aid, len(body), digest(body), flush=True)
            payloads.append(body)
        return read(url, label, owner), payloads

    reject_bad_snapshots(d, source, d.api(base, "/me", owner)["tenant_id"])
    base = d.url(source)
    before_dirty = verify_dirty(base, source, owner)
    before = check(base, "original", owner)
    expected_versions = d.migration_versions(source)
    d.control("compose", source, "stop", "worker")
    pending = d.api(base, "/projects", admin, 201, method="POST", payload={"name":"Unreviewed queue"})
    pending_path = "/projects/" + pending["project_id"]
    item = d.api(base, pending_path + "/archive", admin, 202, method="POST", version=pending["version"])
    op = "/operations/" + item["operation_id"]
    assert d.api(base, op, admin)["state"]=="pending"
    start = time.monotonic()
    print("backup started", datetime.now(timezone.utc).isoformat(), flush=True)
    d.control("backup", source, backup)
    print("backup completed", datetime.now(timezone.utc).isoformat(), flush=True)
    point = time.monotonic()
    base = d.url(source)
    d.wait_ready(base)
    later = d.api(base, "/projects", owner, 201, method="POST", payload={"name": "After the backup"})
    d.api(base, member_route(project), admin, method="DELETE", version=grant_version)
    d.api(base, project, limited, 404)
    d.api(base, "/projects/" + other_project, limited)
    d.api(base, "/api-keys/" + key["api_key_id"], admin, method="DELETE")
    d.api(base, project, owner, 401)
    snap = {f.name: digest(f.read_bytes()) for f in backup.iterdir()}
    assert set(snap) == {"objects.tar", "database.dump", "backup.json", "checkpoint-inventory.jsonl"}
    inventory = (backup / "checkpoint-inventory.jsonl").read_bytes()
    records = [json.loads(line) for line in inventory.splitlines()]
    checkpoint = next(row for row in records if row.get("workspace_id") == workspace.split("/")[-1] and "checkpoint_id" in row)
    status = next(row for row in records if row.get("last_checkpoint_id") == checkpoint["checkpoint_id"])
    assert status["generation"] == status["checkpoint_generation"] == checkpoint["generation"]
    assert checkpoint["manifest_digest"] == before[0][1]
    assert checkpoint["generation"] == 0
    point1 = next(row for row in records if row.get("checkpoint_id") == latest)
    current2 = next(row for row in records if row.get("last_checkpoint_id") == latest)
    assert current2["generation"] == 2 and current2["checkpoint_generation"] == point1["generation"] == 1
    assert point1["verified_bytes"] == len(d.PAYLOAD) and point1["manifest_digest"] == before_dirty[0]
    assert current2["verified_bytes"] == len(draft) and current2["manifest_digest"] != point1["manifest_digest"]
    assert current2["unconfirmed_generation"] is None and not current2["writer_recorded"]
    print("verified checkpoint entries", len(records)-2, "Git=0 checkpoint=1 draft=2",
          "bytes", len(d.PAYLOAD), len(draft), "sha256", digest(inventory), flush=True)
    logs = d.control("compose", source, "logs", "--no-color", "api", "worker", capture=True).encode()
    decoded = subprocess.run(["bash", "scripts/control-plane.sh", "compose", str(source), "exec", "-T",
                             "db", "pg_restore", "--file=-"], cwd=d.ROOT, check=True, timeout=45,
                             input=(backup / "database.dump").read_bytes(), stdout=subprocess.PIPE).stdout
    evidence = (decoded, logs, inventory, (backup / "objects.tar").read_bytes())
    for private in (admin, owner, outsider, another, withdrawn["token"], limited):
        if any(private.encode() in data for data in evidence):
            raise AssertionError("test credential present in archive or log")
    print("six test credentials absent from DB export, logs and object archive",flush=True)
    d.control("compose", source, "down")
    assert not d.control("compose", source, "ps", "-a", "-q", capture=True)
    print("source stopped, backup point", point-start, "seconds from start", flush=True)
    restore_start = time.monotonic()
    d.control("restore", target, backup, "0", "--isolated")
    assert (target / "restored-inventory.jsonl").read_bytes() == inventory
    marker = target / "recovery-isolated"
    assert marker.is_file()

    def reconcile(auth, *args, refusal=None):
        proc = subprocess.run(["bash", "scripts/control-plane.sh", "reconcile", str(target), *map(str, args)],
                              cwd=d.ROOT, capture_output=True, input=json.dumps({"token": auth}), text=True, timeout=40)
        if refusal:
            assert proc.returncode != 0 and refusal in proc.stderr
            return
        if proc.returncode:
            for detail in ("local API unavailable", "HTTP 401", "HTTP 500", "HTTP 400", "HTTP 404", "HTTP 403", "HTTP 409"):
                if detail in proc.stderr:
                    raise AssertionError("local reconciliation failed: " + detail)
            raise AssertionError("local reconciliation rejected")
        return json.loads(proc.stdout)

    def inspect():
        services = d.control("compose", target, "ps", "--services", "--status", "running", capture=True).splitlines()
        assert set(services) == {"db", "api"}
        label = (target / "settings").read_text().splitlines()[0]
        network = command(["docker", "network", "inspect", "--format", "{{.Internal}}", label+"_recovery"], os.environ)
        assert network.strip() == b"true"
        for svc in services:
            cid = d.control("compose", target, "ps", "-q", svc, capture=True)
            output = command(["docker", "inspect", "--format", "{{json .HostConfig.PortBindings}}", cid], os.environ)
            assert not json.loads(output)
        for attempt in range(40):
            cid = d.control("compose", target, "ps", "-q", "api", capture=True)
            health = command(["docker", "inspect", "--format", "{{.State.Health.Status}}", cid], os.environ)
            if health.strip() == b"healthy":
                break
            time.sleep(0.3)
        else:
            raise AssertionError("private admin API did not become healthy")
        assert reconcile(admin, "operation", item["operation_id"])["state"] == "pending"

    def reject(action, *args):
        proc = subprocess.run(["bash", "scripts/control-plane.sh", action, str(target), *args], cwd=d.ROOT,
                              capture_output=True, text=True, timeout=60)
        assert proc.returncode != 0 and marker.is_file()
        if action == "review" and "Unresolved operations" not in proc.stderr:
            code = re.search(r"(?m)^ERROR:  ([^\n]+)", proc.stderr)
            if code and re.fullmatch(r"[A-Za-z0-9_ .:()\-\"]{1,180}", code[1]):
                raise AssertionError(code[1])
            raise AssertionError("review execution failed")
        return proc.stdout

    def reviewed():
        return d.control("review", target, capture=True).split("review_sha256=")[-1].strip()

    inspect()
    d.control("compose", target, "restart", "api")
    inspect()
    d.control("up", target)
    inspect()
    reject("compose", "start", "worker")
    rejected = reject("review")
    assert item["operation_id"] in rejected and '"blocked": true' in rejected
    digest_before = rejected.split("review_sha256=")[-1].strip()
    reject("release", "--confirm-reconciled", digest_before)
    d.control("up", target)
    inspect()
    reconcile(owner, "cancel", item["operation_id"], item["version"], refusal="administrator")
    reconcile(admin, "cancel", item["operation_id"], item["version"])
    assert reconcile(admin, "operation", item["operation_id"])["state"] == "cancelled"
    old = reviewed()
    # A post-backup revocation is absent from the earlier point. Reapply it
    # before exposing the service. A stale review digest cannot unlock it.
    assert reconcile(owner, "whoami")["user_id"] == uid
    reconcile(withdrawn["token"], "whoami", refusal="HTTP 401")
    project_id = project.split("/")[-1]
    reconcile(owner, "revoke-project-member", project_id, subject, grant_version, refusal="administrator")
    reconcile(admin, "revoke-project-member", project_id, subject, grant_version + 1, refusal="HTTP 409")
    reconcile(admin, "revoke-project-member", project_id, subject, grant_version)
    assert reviewed() != old
    reconcile(admin, "revoke-key", key["api_key_id"])
    reconcile(owner, "whoami", refusal="HTTP 401")
    reject("release", "--confirm-reconciled", old)
    d.control("up", target)
    current = reviewed()
    assert current != old
    archived = marker.with_name("parked-marker")
    marker.rename(archived)
    try:
        denied = subprocess.run(["bash", "scripts/control-plane.sh", "up", str(target)], cwd=d.ROOT,
                                capture_output=True, text=True, timeout=50)
        assert denied.returncode != 0 and "Missing recovery status" in denied.stderr
    finally:
        archived.rename(marker)
    d.control("release", target, "--confirm-reconciled", current)
    assert not marker.exists() and current in (target / "recovery-review.log").read_text()
    assert not d.control("compose", target, "ps", "-a", "-q", capture=True)
    release = target / "recovery-review.log"
    receipt = release.read_bytes()
    try:
        release.write_text("damaged")
        d.rejected_start(target)
    finally:
        release.write_bytes(receipt)
    d.control("up", target)
    restored = d.url(target)
    d.wait_ready(restored)
    assert d.api(restored, op, admin)["state"] == "cancelled"
    assert d.api(restored, pending_path, admin)["state"] == "active"
    d.api(restored, project, owner, 401)
    base = restored
    fresh = issue(uid)["token"]
    d.api(restored, "/projects/" + later["project_id"], fresh, 404)
    d.api(restored, project, limited, 404)
    assert d.api(restored, "/projects/" + other_project + "/access", limited)["role"] == "viewer"
    assert verify_dirty(restored, target, fresh) == before_dirty
    assert check(restored, "recovered", fresh) == before
    assert d.migration_versions(target) == expected_versions == sorted(p.name for p in (d.ROOT / "internal/platform/migrations").glob("*.sql"))
    assert {f.name: digest(f.read_bytes()) for f in backup.iterdir()} == snap
    print(f"verified: backup={point-start:.2f}s restore_and_check={time.monotonic()-restore_start:.2f}s "
          "retained=2 expired_denied=1 cross_tenant_denied=1 post_backup_revocation_reconciled=1 project_revocation_reconciled=1",flush=True)
