#!/usr/bin/env python3
"""Exercise one offline Compose + E2B Embed node, including an isolated restore."""

import argparse
import base64
from contextlib import contextmanager
from datetime import datetime, timedelta, timezone
import hashlib
import http.client
import importlib.util
import io
import json
import os
from pathlib import Path
import re
import selectors
import shutil
import stat
import subprocess
import sys
import tarfile
import tempfile
import time
import urllib.request
from uuid import uuid4


def stamp(event, **fields):
    print(json.dumps({"step": event, **fields}, sort_keys=True), flush=True)


def module(script):
    spec = importlib.util.spec_from_file_location(script.stem, script)
    value = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(value)
    return value


def sha(data):
    return hashlib.sha256(data).hexdigest()


def await_ready(predicate, seconds=35):
    until = time.monotonic() + seconds
    while time.monotonic() < until:
        try:
            if predicate():
                return
        except (OSError, http.client.HTTPException):
            pass
        time.sleep(0.2)
    raise RuntimeError("bounded wait expired")


def until(seconds):
    return (datetime.now(timezone.utc) + timedelta(seconds=seconds)).isoformat()


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *unused):
        return None


def private_key(path):
    # Never duplicate a reusable provider secret into state or the source bundle.
    with os.fdopen(os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK), "rb") as stream:
        info = os.fstat(stream.fileno())
        assert stat.S_ISREG(info.st_mode) and info.st_nlink == 1
        assert info.st_uid in (0, int(os.environ.get("SUDO_UID", "0")))
        assert info.st_mode & 0o777 == 0o600
        key = stream.read(4097).strip()
        assert 20 <= len(key) <= 4096 and all(32 < c < 127 for c in key)
        return key


class Exercise:
    def __init__(self, args):
        self.args = args
        self.root = args.source_root.resolve(strict=True)
        self.work = args.work_dir
        self.env = {"PATH": "/usr/sbin:/usr/bin:/sbin:/bin", "HOME": "/root",
                    "RUNISLE_DISK_ANCHOR": "/",
                    "RUNISLE_DISK_EMBED_DIR": str(args.embed.resolve(strict=True)),
                    "RUNISLE_OFFLINE_IMAGES_FILE": str(args.images.resolve(strict=True))}
        self.d = module(self.root / "scripts/test-deployment.py")
        self.tenant = "node-" + uuid4().hex
        self.key = private_key(args.key_file)
        self.pin = json.loads(args.build.read_bytes())
        self.states = []
        self.projects = set()
        self.previous_provider_id = None
        self.current_sandbox = None
        self.images = None

    def command(self, *cmd, data=None, timeout=240):
        task = subprocess.run(cmd, cwd=self.root, env=self.env, input=data, capture_output=True, timeout=timeout)
        if task.returncode:
            # Never echo subprocess output, arguments, HTTP bodies, or inherited environment.
            action = cmd[2] if cmd[0] == "bash" else cmd[1]
            categories = ("Single-disk check failed", "unknown local state", "Local bridge unavailable",
                          "No such container", "not healthy", "unhealthy", "no space", "failed to verify",
                          "Offline image verification failed", "Permission denied", "Invalid deployment settings",
                          "Recovery is isolated", "No verifiable", "No such file", "Missing local", "Mount",
                          "Failed to start", "invalid mount", "Disposable", "Unresolved operations")
            stamp("subprocess-error", action=action, result=task.returncode,
                  diagnostics=[c for c in categories if c.lower().encode() in task.stderr.lower()],
                  diagnostic_sha256=sha(task.stderr))
            raise RuntimeError("command failed")
        return task.stdout

    def ctl(self, action, state, *argv, data=None):
        return self.command("bash", "scripts/control-plane.sh", action, state, *map(str, argv), data=data).decode().strip()

    def inspect(self, cid, field):
        return json.loads(self.command("docker", "inspect", "--format", "{{json ." + field + "}}", cid))

    def assert_team(self, expected=None):
        pin = self.bridge.PinnedListener("api", 3000, self.args.embed)
        conn = http.client.HTTPConnection("127.0.0.1", 3000, timeout=8)
        try:
            conn.connect()
            pin.check()
            conn.auto_open = 0
            conn.request("GET", "/v2/sandboxes?limit=100", headers={"X-API-Key": self.key})
            reply = conn.getresponse()
            assert reply.status == 200
            rows = json.loads(reply.read(256 << 10))
            assert isinstance(rows, list)
            if expected is None:
                assert not rows
            else:
                assert len(rows) == 1 and rows[0]["sandboxID"] == expected
        finally:
            conn.close()

    def placement(self, stage, *states):
        root = self.work.stat().st_dev
        device = f"{os.major(root)}:{os.minor(root)}"
        assert Path("/").stat().st_dev == root
        block = (Path("/sys/dev/block") / device).resolve(strict=True)
        parent = block.parent.name if (block / "partition").is_file() else block.name
        assert (Path("/sys/block") / parent).is_dir() and not (block / "dm").exists()
        docker_root = Path(self.command("docker", "info", "--format", "{{.DockerRootDir}}").decode().strip())
        paths = [self.work, self.args.embed, docker_root, Path("/var/lib/e2b"), Path("/orchestrator")]
        paths.extend(Path("/") / name for name in ("fc-vm", "fc-envd", "fc-kernels", "fc-busybox", "fc-versions"))
        for volume in ("postgres", "redis", "clickhouse", "seed-state"):
            info = json.loads(self.command("docker", "volume", "inspect", "e2b_" + volume))[0]
            assert info["Driver"] == "local" and not info["Options"]
            assert info["Labels"]["com.docker.compose.project"] == "e2b"
            paths.append(Path(info["Mountpoint"]))
        clusters = set()
        for state in states:
            proof = json.loads(self.ctl("check-disk", state))
            assert proof["scope"] == "bound" and proof["embed_checked"] and proof["status"] == "verified"
            assert proof["parent_disk"] == parent and proof["filesystems"]["/"]["device"] == device
            assert proof["locations"]["embed"]["path"] == str(self.args.embed)
            pin = json.loads((state / "local-storage.json").read_bytes())
            assert pin["volume_path_locked"] and pin["volume"] == self.project(state) + "_database"
            assert pin["disk_sha256"] == sha((state / "single-disk.json").read_bytes())
            volume = json.loads(self.command("docker", "volume", "inspect", pin["volume"]))[0]
            paths.extend([state, state / "objects", Path(volume["Mountpoint"])])
            clusters.add(str(pin["system_identifier"]))
        assert len(clusters) == len(states)
        if (self.work / "backup").is_dir():
            paths.extend([self.work / "backup", *(self.work / "backup").iterdir()])
        assert all(p.stat().st_dev == root for p in paths)
        total, used, free = shutil.disk_usage(self.work)
        stamp(stage, system_disk=parent, partition=device, storage_paths=len(paths), pg_clusters=len(clusters),
              total_bytes=total, used_bytes=used, free_bytes=free,
              docker_driver=self.command("docker", "info", "--format", "{{.Driver}}").decode().strip())

    @staticmethod
    def project(state):
        project = (state / "settings").read_text().splitlines()[0]
        assert re.fullmatch("runisle-[a-f0-9]{16}", project)
        return project

    def url(self, state):
        endpoint = self.ctl("compose", state, "port", "api", "8080")
        assert re.fullmatch(r"127\.0\.0\.1:[1-9][0-9]{0,4}", endpoint)
        base = "http://" + endpoint
        self.d.wait_ready(base)
        return base

    def reject_host(self, project):
        name = project + "-embed-link"
        bound = self.inspect(name, "NetworkSettings.Networks")
        assert set(bound) == {project + "_default"}
        ip = bound[project + "_default"]["IPAddress"]
        assert re.fullmatch(r"[0-9.]+", ip) and ip != "127.0.0.1"
        for port in (31000, 31002):
            def check():
                node = http.client.HTTPConnection(ip, port, timeout=6)
                try:
                    node.request("GET", "/v2/sandboxes", headers={"Host": f"embed-test:{port}",
                                                                  "X-Node-Peer": "127.0.0.1"})
                    assert node.getresponse().status == 403
                except ConnectionRefusedError:
                    return False
                finally:
                    node.close()
                return True
            await_ready(check, 10)
        stamp("bridge-host-denied", fixed_ports=2, status=403)

    def runtime(self, state, held=False, provider=True):
        services = self.ctl("compose", state, "ps", "--services", "--status", "running").splitlines()
        assert set(services) == ({"db", "api"} if held else {"db", "api", "worker"})
        images = {}
        project = self.project(state)
        network = project + ("_recovery" if held else "_default")
        if held:
            assert self.command("docker", "network", "inspect", "--format", "{{.Internal}}", network).strip() == b"true"
        for service in services:
            cid = self.ctl("compose", state, "ps", "-q", service)
            assert re.fullmatch("[a-f0-9]{64}", cid)
            assert set(self.inspect(cid, "NetworkSettings.Networks")) == {network}
            assert self.inspect(cid, "HostConfig.RestartPolicy")["Name"] in ("", "no")
            if held or service != "api":
                assert not self.inspect(cid, "HostConfig.PortBindings")
            mounts = {m["Destination"]: m["Source"] for m in self.inspect(cid, "Mounts")}
            assert "/var/run/docker.sock" not in mounts and "/run/docker.sock" not in mounts
            if service != "db":
                assert Path(mounts["/var/lib/runisle/objects"]).samefile(state / "objects")
                assert ("/run/secrets/e2b_api_key" in mounts) == (not held and provider)
            else:
                info = json.loads(self.command("docker", "volume", "inspect", project + "_database"))[0]
                assert info["Mountpoint"] in mounts.values()
            images[service] = self.inspect(cid, "Image")
        if not held:
            assert images["api"] == images["worker"]
            sql = "SELECT system_identifier FROM pg_control_system()"
            live = self.ctl("compose", state, "exec", "-T", "--user", "postgres", "db", "psql",
                            "-XqAt", "-U", "postgres", "-d", "postgres", "-c", sql)
            assert live == str(json.loads((state / "local-storage.json").read_bytes())["system_identifier"])
        if self.images is None:
            assert not held
            offline = self.command("python3", "-B", "scripts/offline-images.py", "verify",
                                   self.env["RUNISLE_OFFLINE_IMAGES_FILE"]).decode().split()
            assert [images["api"], images["db"]] == offline
            self.images = images
            stamp("deployment-images", api=images["api"], database=images["db"], relay=self.args.relay_image_id)
        else:
            assert all(self.images[k] == v for k, v in images.items())

    @contextmanager
    def runtime_enabled(self, state):
        assert self.project(state) in self.projects
        with tempfile.TemporaryDirectory(dir="/run", prefix="node-") as directory:
            assert self.command("findmnt", "-n", "-o", "FSTYPE", "-T", directory).strip() == b"tmpfs"
            key_file = Path(directory) / "team-key"
            key_file.write_bytes(self.key + b"\n")
            os.chown(key_file, 10001, 10001)
            old = self.env.copy()
            proc = subprocess.Popen([sys.executable, "-B", Path(__file__).with_name("local-e2b-bridge.py"),
                                     "--state", state, "--embed", self.args.embed, "--source-root", self.root], cwd=self.root,
                                    env=self.env, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
            try:
                with selectors.DefaultSelector() as watch:
                    watch.register(proc.stdout, selectors.EVENT_READ)
                    assert watch.select(75) and proc.stdout.readline() == b"local-embed-ready\n"
                self.reject_host(self.project(state))
                self.env.update(
                    RUNISLE_E2B_API_ORIGIN="http://embed-test:31000",
                    RUNISLE_E2B_PROXY_ORIGIN="http://embed-test:31002",
                    RUNISLE_E2B_API_KEY_FILE=str(key_file),
                    RUNISLE_E2B_GUEST_USER=self.pin["guest_user"],
                    RUNISLE_E2B_TENANT=self.tenant,
                    RUNISLE_E2B_TEAM_ID=self.args.team_id,
                    RUNISLE_E2B_INSTANCE="single-embed",
                    RUNISLE_E2B_TEMPLATE_REVISION="node-pin",
                    RUNISLE_E2B_BUILD_REF=self.pin["build_ref"],
                    RUNISLE_E2B_BUILD_MARKER_SHA256=self.pin["marker_sha256"],
                    RUNISLE_E2B_WORKSPACE_HELPER_SHA256=self.pin["workspace_helper_sha256"],
                )
                self.ctl("up", state)
                root = self.url(state)
                self.runtime(state)
                assert proc.poll() is None
                try:
                    yield root
                    self.ctl("compose", state, "stop", "api", "worker")
                except Exception:
                    self.cleanup_sandbox()
                    raise
            finally:
                self.env = old
                if proc.poll() is None:
                    proc.terminate()
                assert proc.wait(timeout=30) == 0
                name = "^/" + self.project(state) + "-embed-link$"
                assert not self.command("docker", "ps", "-aq", "--filter", "name=" + name)
                check = subprocess.run([sys.executable, "-B", Path(__file__).with_name("local-e2b-bridge.py"),
                                        "--verify", "--state", state, "--embed", self.args.embed,
                                        "--source-root", self.root], env=self.env, capture_output=True, timeout=15)
                assert check.returncode and b"Local bridge unavailable" in check.stderr

    def admin(self, state, tenant):
        path = Path(self.ctl("init-admin", state, tenant, "Node Test", "Owner"))
        assert path == state / "secrets" / ("admin-" + tenant + ".json")
        return json.loads(path.read_bytes())["token"]

    def call(self, path, status=200, **kwargs):
        return self.d.api(self.base, path, self.owner, status, **kwargs)

    def wait(self, op):
        def done():
            item = self.call("/operations/" + op["operation_id"])
            if item["state"] in ("pending", "running", "cancel_requested"):
                return False
            if item["state"] != "succeeded":
                code = str(item.get("error_code", ""))
                stamp("operation-error", code=code if re.fullmatch("[A-Z_]{1,80}", code) else "UNKNOWN")
                raise AssertionError("operation rejected")
            return True
        await_ready(done, 100)

    def boot(self, expected, change=None):
        self.assert_team()
        ident = self.workspace.split("/")[-1]
        op = self.call("/sandboxes", 202, method="POST", payload={
            "project_id": self.pid, "template_id": "node-pin", "workspace_ids": [ident],
            "lifecycle_policy": {"hard_expires_at": until(260)},
        })
        box = "/sandboxes/" + op["resource_id"]
        self.current_sandbox = box
        self.wait(op)
        running = self.call(box)
        ready = self.call(box + "/readiness")
        assert all(ready[k] is True for k in ("build_verified", "guest_agent_ready", "workspace_ready"))
        assert running["state"] == "RUNNING"
        provider_id = running["provider_sandbox_id"]
        assert provider_id and provider_id != self.previous_provider_id
        self.assert_team(provider_id)
        self.previous_provider_id = provider_id
        route = box + "/files?path=fixture.txt"
        self.d.api(self.base, route, self.stranger, 404)
        def verify_bytes(content):
            saved = self.call(route)
            assert saved["encoding"] == "base64" and not saved["truncated"] and saved["sha256"] == sha(content)
            assert base64.b64decode(saved["content"], validate=True) == content
        verify_bytes(expected)
        if change is not None:
            self.call(box + "/files", method="PUT", headers={"Idempotency-Key": uuid4().hex},
                      payload={"path": "fixture.txt", "encoding": "utf8", "content": change.decode(),
                               "expected_sha256": sha(expected)})
            verify_bytes(change)
        self.wait(self.call(box + "/stop", 202, method="POST", payload={"save_workspace": True}))
        assert self.call(box)["state"] == "STOPPED"
        action = self.call(box + "/readiness")["workspace_attachment_action"]
        assert action == "detach"
        checkpoint = self.call(self.workspace)["last_checkpoint_id"]
        result = self.call(self.workspace + "/attachments/" + op["resource_id"], method="DELETE", payload={})
        assert result["observed_mount_state"] == "detached"
        self.wait(self.call(box, 202, method="DELETE", payload={}))
        assert self.call(box)["state"] == "DELETED"
        self.current_sandbox = None
        self.assert_team()
        stamp("live-guest", previous=sha(expected), updated=sha(change or expected),
              verified_build=True, cross_tenant=404, stopped=True, detached=True, deleted=True)
        return checkpoint

    def cleanup_sandbox(self):
        if self.current_sandbox:
            # Only a returned ID from this execution. Never adopt from team inventory.
            try:
                current = self.call(self.current_sandbox)
                if (current.get("project_id") == self.pid and current.get("state") in ("RUNNING", "STOPPED")
                        and not current.get("active_operation_id")):
                    self.wait(self.call(self.current_sandbox, 202, method="DELETE", payload={}))
                    self.assert_team()
                    stamp("owned-guest-cleaned")
            except Exception:
                stamp("verify-guest-cleanup-before-retry")

    def export(self, checkpoint, payload):
        headers, body = self.d.request(
            self.base, "/api/v1" + self.workspace + "/exports", method="POST", token=self.owner,
            payload={"checkpoint_id": checkpoint, "format": "tar"})
        with tarfile.open(fileobj=io.BytesIO(body), mode="r:") as archive:
            with archive.extractfile("fixture.txt") as fixture:
                assert fixture.read() == payload
        verified = self.call(self.workspace + "/storage?checkpoint_id=" + checkpoint)
        assert verified["available"] and verified["durability_scope"] == "host_local"
        assert verified["checkpoint_id"] == checkpoint and verified["verified_bytes"] == len(payload)
        assert verified["recovery_state"] == "verified"
        assert verified["verified_manifest_digest"] == headers["X-Workspace-Manifest-Digest"]
        assert headers["Content-Digest"] == "sha-256=:" + base64.b64encode(hashlib.sha256(body).digest()).decode() + ":"
        return sha(body)

    def register(self, state):
        project = self.project(state)
        assert project not in self.projects and state.parent == self.work
        self.projects.add(project)
        self.states.append(state)

    def prepare(self, state):
        self.d.verify_console(self.base, self.owner)
        user = self.call("/users", 201, method="POST", payload={"name": "Viewer", "role": "member"})
        self.uid = user["user_id"]
        self.viewer = self.call("/api-keys", 201, method="POST", payload={
            "name": "Node viewer", "user_id": self.uid, "expires_at": until(3600)
        })["token"]
        project, self.workspace, first = self.d.create_saved_workspace(self.base, self.owner)
        self.pid = project["project_id"]
        self.route = "/projects/" + self.pid
        self.membership = self.route + "/members/" + self.uid
        self.grant = self.call(self.membership, method="PATCH", version=self.call(self.route)["version"],
                               payload={"role": "viewer"})["version"]
        assert not self.d.api(self.base, self.route + "/access", self.viewer)["can_write"]
        self.d.api(self.base, self.route, self.stranger, 404)
        self.payload = ("RunIsle on one local system disk " + uuid4().hex + "\n").encode()
        self.first = first
        initial = self.export(first, self.d.PAYLOAD)
        self.current = self.boot(self.d.PAYLOAD, self.payload)
        assert self.current and self.current != first
        self.digests = {first: initial, self.current: self.export(self.current, self.payload)}
        self.verify_saved(state)
        self.check_private(self.ctl("compose", state, "logs", "--no-color", "api", "worker").encode())

    def verify_saved(self, state):
        assert self.call(self.workspace)["last_checkpoint_id"] == self.current
        for checkpoint, content in ((self.first, self.d.PAYLOAD), (self.current, self.payload)):
            assert self.export(checkpoint, content) == self.digests[checkpoint]
            durable = state / "objects" / self.tenant / sha(content)
            assert stat.S_ISREG(durable.lstat().st_mode) and durable.stat().st_nlink == 1
            assert durable.read_bytes() == content

    def check_private(self, *streams):
        for secret in (self.key, self.owner.encode(), self.viewer.encode(), self.stranger.encode()):
            assert all(secret not in stream for stream in streams)

    def backup(self, state, folder):
        stamp("creating-backup")
        self.runtime(state, provider=False)
        self.ctl("compose", state, "stop", "worker")
        self.base = self.url(state)
        project = self.call("/projects", 201, method="POST", payload={"name": "Held request"})
        self.pending = "/projects/" + project["project_id"]
        self.queue = self.call(self.pending + "/archive", 202, method="POST", version=project["version"])
        self.operation = "/operations/" + self.queue["operation_id"]
        assert self.call(self.operation)["state"] == "pending"
        self.d.api(self.base, self.operation + "/cancel", self.stranger, 404, method="POST", payload={})
        assert self.call(self.operation)["state"] == "pending"
        self.ctl("backup", state, folder)
        self.base = self.url(state)
        self.verify_saved(state)
        raw = (folder / "checkpoint-inventory.jsonl").read_bytes()
        rows = [json.loads(line) for line in raw.splitlines()]
        assert {row["checkpoint_id"] for row in rows if row.get("checkpoint_id")} == set(self.digests)
        with tarfile.open(folder / "objects.tar", "r:") as archive:
            for data in (self.d.PAYLOAD, self.payload):
                with archive.extractfile(f"objects/{self.tenant}/{sha(data)}") as item:
                    assert item.read() == data
        plain = self.command("bash", "scripts/control-plane.sh", "compose", state,
                             "exec", "-T", "db", "pg_restore", "--file=-",
                             data=(folder / "database.dump").read_bytes())
        assert self.pid.encode() in plain
        self.check_private(plain, *(file.read_bytes() for file in folder.iterdir()),
                           self.ctl("compose", state, "logs", "--no-color", "api", "worker").encode())
        self.call(self.membership, method="DELETE", version=self.grant)
        self.d.api(self.base, self.route, self.viewer, 404)
        stamp("backup", checkpoints=len(self.digests), inventory_sha256=sha(raw), secret_scan="no-match",
              revoked_after_backup=True, durability="host_local")

    def restore(self, state, folder):
        stamp("starting-private-recovery")
        self.ctl("restore", state, folder, 0, "--isolated")
        self.register(state)
        self.runtime(state, held=True)
        self.assert_team()
        assert (state / "recovery-isolated").is_file()
        refused = subprocess.run([sys.executable, "-B", Path(__file__).with_name("local-e2b-bridge.py"),
                                  "--state", state, "--embed", self.args.embed, "--source-root", self.root],
                                 cwd=self.root, env=self.env, capture_output=True, timeout=10)
        assert refused.returncode != 0 and b"Local bridge unavailable" in refused.stderr

        def review(allowed):
            lines = self.ctl("review", state).splitlines()
            digest = lines[-1].removeprefix("review_sha256=")
            assert re.fullmatch("[a-f0-9]{64}", digest)
            entries = [json.loads(line) for line in lines[:-1]]
            assert entries and not any(entry["blocked"] for entry in entries)
            assert any(entry["kind"] == "project_member" and entry["id"] == self.pid
                       and entry["detail"][0] == self.uid for entry in entries) is allowed
            return digest

        blocked = subprocess.run(["bash", "scripts/control-plane.sh", "review", state], cwd=self.root,
                                 env=self.env, capture_output=True, timeout=90)
        assert blocked.returncode and b"Unresolved operations" in blocked.stderr
        assert self.queue["operation_id"].encode() in blocked.stdout and b'"blocked": true' in blocked.stdout
        attempt = ["bash", "scripts/control-plane.sh", "reconcile", state, "cancel",
                   self.queue["operation_id"], str(self.queue["version"])]
        denied = subprocess.run(attempt, cwd=self.root, env=self.env, capture_output=True, timeout=90,
                                input=json.dumps({"token": self.viewer}).encode())
        assert denied.returncode and b"administrator" in denied.stderr
        self.ctl("reconcile", state, *attempt[4:], data=json.dumps({"token": self.owner}).encode())
        old = review(True)
        self.ctl("reconcile", state, "revoke-project-member", self.pid, self.uid, self.grant,
                 data=json.dumps({"token": self.owner}).encode())
        current = review(False)
        assert old != current
        self.runtime(state, held=True)
        self.ctl("release", state, "--confirm-reconciled", current)
        assert not (state / "recovery-isolated").exists()
        assert current in (state / "recovery-review.log").read_text()
        assert not self.ctl("compose", state, "ps", "-a", "-q")
        stamp("restore", worker_disabled=True, ports=0, rechecked_revocation=True, private_release=True,
              pending_blocked=True, cancellation="admin-only")

    def remove(self, state):
        project = self.project(state)
        assert project in self.projects and state.parent == self.work
        self.ctl("compose", state, "down")
        assert not self.command("docker", "ps", "-aq", "--filter", "label=com.docker.compose.project=" + project)
        # Never bulk-prune Docker. Only a fresh volume bound to this exact test
        # directory and its captured database identity can be disposed of.
        pin = json.loads((state / "local-storage.json").read_bytes())
        name = project + "_database"
        volume = json.loads(self.command("docker", "volume", "inspect", name))[0]
        assert pin["volume"] == volume["Name"] == name and volume["Driver"] == "local" and not volume["Options"]
        assert pin["volume_created_at"] == volume["CreatedAt"]
        assert volume["Labels"]["com.docker.compose.project"] == project
        assert volume["Labels"]["com.docker.compose.volume"] == "database"
        assert pin["path_hash"] == volume["Labels"]["io.runisle.state-sha256"] == sha(str(state).encode())
        self.command("docker", "volume", "rm", name)
        assert not self.command("docker", "volume", "ls", "-q", "--filter", f"name=^{name}$")

    def exercise(self):
        assert self.work.is_absolute() and self.work == self.work.resolve()
        self.work.mkdir(mode=0o700)
        self.owns_work = True
        first = self.work / "source"
        target = self.work / "recovered"
        backup = self.work / "backup"
        proof = json.loads(self.ctl("check-disk", first))
        assert proof["scope"] == "before-install" and proof["embed_checked"] and proof["status"] == "verified"
        assert not first.exists()
        stamp("disk-policy", minimum_free_bytes=proof["min_free_bytes"],
              minimum_inodes=proof["min_free_inodes"], free_inodes=proof["filesystems"]["/"]["available_inodes"])
        self.placement("preflight")
        self.assert_team()
        stamp("source-install")
        self.ctl("up", first, 0)
        self.register(first)
        self.owner = self.admin(first, self.tenant)
        self.stranger = self.admin(first, "foreign-" + uuid4().hex)
        stamp("source-ready")
        with self.runtime_enabled(first) as self.base:
            self.prepare(first)
            self.placement("live-source", first)
        self.ctl("compose", first, "down")
        self.ctl("up", first)
        self.backup(first, backup)
        self.placement("backup", first)
        self.ctl("compose", first, "down")
        self.assert_team()
        self.restore(target, backup)
        self.ctl("up", target)
        with self.runtime_enabled(target) as self.base:
            assert self.call(self.operation)["state"] == "cancelled"
            assert self.call(self.pending)["state"] == "active"
            self.verify_saved(target)
            self.d.api(self.base, self.route, self.viewer, 404)
            self.d.api(self.base, self.route, self.stranger, 404)
            self.placement("restored", first, target)
            self.boot(self.payload)
            self.check_private(self.ctl("compose", target, "logs", "--no-color", "api", "worker").encode())
        self.assert_team()
        for state in reversed(self.states):
            self.remove(state)
        stamp("complete", guests=0, test_volumes_removed=len(self.states), checkpoint_digests_verified=2)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--source-root", type=Path, default=Path(__file__).resolve().parents[1])
    for name in ("embed", "build", "key-file", "work-dir", "images"):
        parser.add_argument("--" + name, type=Path, required=True)
    parser.add_argument("--team-id", required=True)
    parser.add_argument("--isolated-host", action="store_true", required=True)
    parser.add_argument("--isolated-team", action="store_true", required=True)
    args = parser.parse_args()
    if not __debug__ or os.geteuid() != 0:
        sys.exit("Run as local root using Python without optimization on a disposable node.")
    os.umask(0o077)
    urllib.request.install_opener(urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect()))
    bridge = module(Path(__file__).with_name("local-e2b-bridge.py"))
    bridge.ROOT = args.source_root.resolve(strict=True)
    args.relay_image_id = bridge.nginx_image()
    item = Exercise(args)
    item.bridge = bridge
    try:
        item.exercise()
    except Exception:
        if getattr(item, "owns_work", False):
            for scope in ("source", "recovered"):
                state = item.work / scope
                if os.path.lexists(state) and state not in item.states:
                    stamp("check-unregistered-state-manually", scope=scope)
        for state in reversed(item.states):
            try:
                if item.project(state) in item.projects:
                    item.ctl("compose", state, "down")
                    stamp("registered-services-down-volume-retained", scope=state.name)
            except Exception:
                stamp("check-owned-state-manually")
        raise


if __name__ == "__main__":
    try:
        main()
    except Exception as error:
        trace = error.__traceback__
        lines = []
        while trace:
            if trace.tb_frame.f_code.co_filename == __file__:
                lines.append(trace.tb_lineno)
            trace = trace.tb_next
        stamp("failed", kind=type(error).__name__, lines=lines)
        sys.exit(1)
