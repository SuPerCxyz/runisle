#!/usr/bin/env python3
"""Serve only the two local Embed endpoints to a verified single-disk deployment."""

import argparse
import contextlib
import fcntl
from http.server import BaseHTTPRequestHandler
import json
import os
from pathlib import Path
import re
import signal
import secrets
import struct
import socket
import socketserver
import stat
import subprocess
import sys
import tempfile
import threading
import time


ROOT = Path(__file__).resolve().parents[1]
# docker load can drop RepoDigests. Pin the Linux amd64 config as well as
# the immutable release reference. Re-verify both when updating the lock.
IMAGE_REF = "nginx:1.30.9-alpine@sha256:e34b30a4e3653605a212b827a52133b54fb40b187547e5899ecd5f0cbe5f9e90"
IMAGE_MANIFEST = "sha256:d2b48dc4b4b9d87aad169e43a80ea394a9fa20cd90734e62fc39fc0751090b83"
IMAGE_ID = "sha256:4e1344beeb5325f610d40944e24a9cdfda2854969343779710cd8bfab9b5b09b"
ENDPOINTS = (("api", 31000, 3000), ("proxy", 31002, 3002))
ENV = {"PATH": "/usr/sbin:/usr/bin:/sbin:/bin", "HOME": "/root"}


def execute(*args):
    task = subprocess.run(args, cwd=ROOT, env=ENV, capture_output=True, timeout=60)
    if task.returncode:
        raise RuntimeError("local check or container operation failed")
    return task.stdout.decode().strip()


def docker(*args):
    return execute("docker", "--host", "unix:///var/run/docker.sock", *args)


def require(ok):
    if not ok:
        raise RuntimeError("unknown local state or unverified service")


def nginx_image():
    # A classic daemon exposes the config digest, the containerd store the
    # linux/amd64 OCI manifest of that exact offline archive. No mutable tags.
    for image_id in (IMAGE_ID, IMAGE_MANIFEST):
        try:
            info = docker("image", "inspect", "--format", "{{.Id}} {{.Os}}/{{.Architecture}}", image_id)
        except RuntimeError:
            continue
        require(info == image_id + " linux/amd64")
        if image_id == IMAGE_MANIFEST:
            descriptor = json.loads(docker("image", "inspect", "--format", "{{json .Descriptor}}", image_id))
            require(descriptor["digest"] == image_id
                    and descriptor["mediaType"] == "application/vnd.oci.image.manifest.v1+json")
        return image_id
    raise RuntimeError("missing trusted relay image")


def accepting_socket(port):
    # Only a single wildcard/loopback TCP listener backed by the pinned
    # container process may receive a byte. Reject competing SO_REUSEPORT FDs.
    sockets = []
    for proto in ("tcp", "tcp6"):
        source = Path("/proc/net") / proto
        if not source.is_file() and proto == "tcp6":
            continue
        for line in source.read_text().splitlines()[1:]:
            parts = line.split()
            address, value = parts[1].split(":")
            if parts[3] == "0A" and int(value, 16) == port:
                require(address in ("00000000", "0100007F", "0" * 32, "0000000000000000FFFF00000100007F"))
                sockets.append(parts[9])
    require(len(sockets) == 1 and sockets[0] != "0")
    return "socket:[" + sockets[0] + "]"


def holds_socket(pid, handle):
    for fd in (Path("/proc") / str(pid) / "fd").iterdir():
        try:
            if os.readlink(fd) == handle:
                return True
        except FileNotFoundError:
            continue
    return False


def process_identity(pid):
    data = (Path("/proc") / str(pid) / "stat").read_text()
    return data.rsplit(") ", 1)[1].split()[19]


class PinnedListener:
    def __init__(self, service, port, embed):
        self.port = port
        self.handle = accepting_socket(port)
        cid = docker("ps", "-q", "--no-trunc", "--filter", "label=com.docker.compose.project=e2b",
                     "--filter", "label=com.docker.compose.service=" + service)
        require(re.fullmatch("[a-f0-9]{64}", cid))
        labels = json.loads(docker("inspect", "--format", "{{json .Config.Labels}}", cid))
        require(labels["com.docker.compose.project.working_dir"] == str(embed))
        require(docker("inspect", "--format", "{{.HostConfig.NetworkMode}} {{.State.Health.Status}}", cid)
                == "host healthy")
        images = json.loads((embed / "runisle.pins.json").read_bytes())["services"]
        require(docker("inspect", "--format", "{{.Config.Image}}", cid) == images[service]["image"])
        # Identify the actual serving PID even if the image uses a tiny init.
        pids = [int(line.strip()) for line in docker("top", cid, "-eo", "pid").splitlines()[1:]]
        holders = [pid for pid in pids if holds_socket(pid, self.handle)]
        require(len(holders) == 1)
        self.pid = holders[0]
        self.birth = process_identity(self.pid)
        self.check()

    def check(self):
        require(process_identity(self.pid) == self.birth and accepting_socket(self.port) == self.handle
                and holds_socket(self.pid, self.handle))


class Relay(socketserver.BaseRequestHandler):
    def handle(self):
        # Upstream and port are fixed by the accepting AF_UNIX listener.
        self.server.check()
        with socket.create_connection(("127.0.0.1", self.server.port), timeout=8) as upstream:
            self.server.check()
            upstream.settimeout(105)
            self.request.settimeout(105)

            def copy(src, dst):
                try:
                    while chunk := src.recv(65536):
                        dst.sendall(chunk)
                except OSError:
                    pass
                with contextlib.suppress(OSError):
                    dst.shutdown(socket.SHUT_WR)

            threading.Thread(target=copy, args=(self.request, upstream), daemon=True).start()
            copy(upstream, self.request)


class LocalServer(socketserver.ThreadingUnixStreamServer):
    daemon_threads = True

    def __init__(self, *args):
        self.slots = threading.BoundedSemaphore(32)
        super().__init__(*args)

    def verify_request(self, request, address):
        peer = request.getsockopt(socket.SOL_SOCKET, socket.SO_PEERCRED, 12)
        request.settimeout(12)
        return struct.unpack("3i", peer)[1:] == (10001, 10001) and self.slots.acquire(False)

    def process_request_thread(self, *args):
        try:
            super().process_request_thread(*args)
        finally:
            self.slots.release()

    def handle_error(self, *unused):
        # Broken connections never echo data or trigger an upstream retry.
        pass


class Authorize(BaseHTTPRequestHandler):
    def log_message(self, *unused):
        pass

    def do_GET(self):
        allowed = False
        try:
            if self.path == "/allow":
                allowed = self.server.authorize(self.headers.get("X-Node-Peer"), self.headers.get("X-Node-Probe") == "1")
        except Exception:
            pass
        self.send_response(204 if allowed else 403)
        self.send_header("Content-Length", "0")
        self.end_headers()


@contextlib.contextmanager
def relay(path, port=None, authorize=None, check=None):
    with LocalServer(str(path), Authorize if authorize else Relay) as server:
        server.port = port
        server.check = check
        server.authorize = authorize
        threading.Thread(target=server.serve_forever, daemon=True).start()
        try:
            yield
        finally:
            server.shutdown()


def endpoint(name, listen, port):
    # Only the existing, read-only VerifyScope request may wait before
    # authorization. Never pass its team identifier, URI or query to the check.
    probe = r'''if ($request ~ "^GET /teams/[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}/metrics[?]end=[0-9]{1,12}&start=[0-9]{1,12} HTTP/1[.]1$") { set $scope_probe 1; }''' if name == "api" else ""
    return f"""
    server {{
        listen {listen};
        client_max_body_size {32769 if name == "proxy" else 16}m;
        location = /allow {{
            internal;
            proxy_pass http://unix:/bridge/access.sock:/allow;
            proxy_method GET;
            proxy_pass_request_body off;
            proxy_pass_request_headers off;
            proxy_set_header Content-Length "";
            proxy_set_header X-Node-Peer $remote_addr;
            proxy_set_header X-Node-Probe $scope_probe;
        }}
        location / {{
            if ($http_host != "embed-test:{listen}") {{ return 403; }}
            if ($http_upgrade != "") {{ return 403; }}
            if ($request !~ "^(GET|HEAD|POST|PUT|PATCH|DELETE|OPTIONS) /") {{ return 403; }}
            set $scope_probe 0;
            {probe}
            auth_request /allow;
            proxy_pass http://unix:/bridge/{name}.sock;
            proxy_set_header Host 127.0.0.1:{port};
            proxy_http_version 1.1;
            proxy_set_header Connection "";
            proxy_set_header Proxy-Authorization "";
            proxy_set_header X-Node-Probe "";
            proxy_ignore_headers X-Accel-Redirect;
            proxy_next_upstream off;
            proxy_read_timeout 100s;
            proxy_send_timeout 100s;
            proxy_buffering off;
            proxy_request_buffering off;
        }}
    }}
    """


def config():
    return (
        "worker_processes 1; pid /tmp/nginx.pid; error_log /dev/null crit;\n"
        "events { worker_connections 128; } http { access_log off; client_body_temp_path /tmp/body; "
        "proxy_temp_path /tmp/proxy; fastcgi_temp_path /tmp/fastcgi; uwsgi_temp_path /tmp/uwsgi; "
        "scgi_temp_path /tmp/scgi;\n" + "".join(endpoint(*entry) for entry in ENDPOINTS) + "}\n"
    )


def active(state):
    return state.is_dir() and not state.is_symlink() and all(
        not os.path.lexists(state / name) for name in ("recovery-isolated", "restore-pending")
    )


def network_info(network, project, relay_id=None, pinned=None):
    info = json.loads(docker("network", "inspect", network))[0]
    require(info["Driver"] == "bridge" and info["Labels"]["com.docker.compose.project"] == project)
    require(info["Id"] and isinstance(info["Containers"], dict))
    if relay_id:
        require(relay_id in info["Containers"])
    if pinned:
        require(info["Id"] == pinned["network"] and pinned["db"] in info["Containers"])
    return info


def network_members(network, project, relay_id=None, partial=False, pinned=None, previous=None):
    info = network_info(network, project, relay_id, pinned)
    members = {"network": info["Id"], "peers": {}}
    allowed = set()
    roles = set()
    for cid, endpoint in info["Containers"].items():
        require(re.fullmatch(r"[a-f0-9]{64}", cid))
        if cid == relay_id:
            continue
        fmt = "{{.Name}} {{.Image}} {{.State.Running}} {{json .Config.Labels}}"
        try:
            response = docker("inspect", "--format", fmt, cid)
        except RuntimeError:
            # Only the background monitor may tolerate a known, removed
            # application container. Never retry a failed request or DB probe.
            if previous and cid in previous and cid not in network_info(network, project, relay_id, pinned)["Containers"]:
                continue
            raise
        name, image, running, raw = response.split(" ", 3)
        labels = json.loads(raw)
        require(labels["com.docker.compose.project"] == project)
        require(labels.get("com.docker.compose.oneoff", "").lower() == "false")
        service = labels["com.docker.compose.service"]
        require(service in ("api", "worker", "db") and service not in roles)
        roles.add(service)
        require(re.fullmatch("sha256:[0-9a-f]{64}", image))
        canonical = "/" + project + "-" + service + "-1"
        if service == "db":
            require(name == canonical and running == "true")
            members["db"] = cid
        else:
            require(image == members.setdefault("image", image))
            if pinned:
                require(image == pinned["image"])
            if previous and name == canonical and running == "false":
                # New Compose endpoints may be attached just before Docker
                # reports them running. They are never eligible request peers.
                continue
            if previous and cid in previous and name != canonical:
                # A retiring member can be renamed before it disappears.
                # Never accept a changed name while it remains attached.
                require(cid not in network_info(network, project, relay_id, pinned)["Containers"])
                continue
            require(name == canonical and running == "true")
            members[service] = cid
            ip = endpoint["IPv4Address"].split("/")[0]
            require(re.fullmatch(r"[0-9]+(?:\.[0-9]+){3}", ip) and ip not in allowed)
            allowed.add(ip)
            members["peers"][ip] = (service, cid)
    require("db" in members and (partial or len(allowed) == 2))
    if relay_id:
        nets = json.loads(docker("inspect", "--format", "{{json .NetworkSettings.Networks}}", relay_id))
        require(set(nets) == {network} and nets[network]["NetworkID"] == info["Id"])
    if not partial:
        # An address can be recycled between the two inspect operations.
        stable = network_info(network, project, relay_id, pinned)
        require(stable["Id"] == info["Id"] and stable["Containers"] == info["Containers"])
    return members, allowed


class ServiceNetwork:
    """Never cache authorization across requests or send the request twice."""

    def __init__(self, network, project, relay_id):
        self.args = network, project, relay_id
        self.pinned, _ = network_members(*self.args)
        self.last = {self.pinned["api"], self.pinned["worker"]}
        self.gaps = 0

    def application_states(self):
        # During attachment, Docker can temporarily advertise an endpoint
        # without a container ID. Query the fixed service names for readiness
        # only. Never use this result alone to authorize forwarding.
        network, project, _ = self.args
        names = [project + "-" + role + "-1" for role in ("api", "worker")]
        fmt = ("{{.Id}} {{.Name}} {{.Image}} {{.State.Running}} "
               "{{json .NetworkSettings.Networks}} {{json .Config.Labels}}")
        rows = docker("inspect", "--format", fmt, *names).splitlines()
        require(len(rows) == 2)
        peers = {}
        for role, name, row in zip(("api", "worker"), names, rows):
            cid, actual, image, running, raw, labels = row.split(" ", 5)
            tags = json.loads(labels)
            require(re.fullmatch("[a-f0-9]{64}", cid) and actual == "/" + name)
            require(image == self.pinned["image"] and tags["com.docker.compose.project"] == project)
            require(tags["com.docker.compose.service"] == role and tags["com.docker.compose.oneoff"].lower() == "false")
            nets = json.loads(raw)
            require(set(nets) == {network})
            attached = nets[network]
            if running == "false":
                require(attached["NetworkID"] in ("", self.pinned["network"]))
                continue
            require(running == "true" and attached["NetworkID"] == self.pinned["network"])
            ip = attached["IPAddress"]
            require(re.fullmatch(r"[0-9]+(?:\.[0-9]+){3}", ip) and ip not in peers)
            peers[ip] = (role, cid)
        return peers

    def allows(self, peer, probe=False, active=lambda: True):
        if not probe:
            _, current = network_members(*self.args, pinned=self.pinned)
            return peer in current and active()

        # Compose may start only one application before the first /metrics
        # check. No data has left the auth_request phase yet. Wait only when
        # the source is positively identified and the other app is missing.
        end = time.monotonic() + 3.5
        original = None
        while active() and time.monotonic() < end:
            current = self.application_states()
            source = current.get(peer)
            if not source or (original and source != original):
                return False
            if len(current) == 2:
                members, _ = network_members(*self.args, pinned=self.pinned)
                return members["peers"] == current and active() and time.monotonic() < end
            original = source
            time.sleep(0.1)
        return False

    def check(self):
        members, allowed = network_members(*self.args, partial=True, pinned=self.pinned, previous=self.last)
        if len(allowed) == 2:
            self.last = {members["api"], members["worker"]}
            self.gaps = 0
        else:
            self.gaps += 1
            require(self.gaps <= 3)


def validate(state, embed, running=False):
    require(os.geteuid() == 0 and state.is_absolute() and embed.is_absolute())
    require(state.resolve(strict=True) == state and embed.resolve(strict=True) == embed)
    info = state.stat()
    require(info.st_uid == 0 and stat.S_IMODE(info.st_mode) == 0o700)
    require(active(state))
    require(execute("findmnt", "-n", "-o", "FSTYPE", "-T", "/run") == "tmpfs")
    require(json.loads((ROOT / "versions.lock.json").read_bytes())["deployment_tests"]["nginx_image"] == IMAGE_REF)
    nginx_image()
    ENV["RUNISLE_DISK_EMBED_DIR"] = str(embed)
    if "RUNISLE_OFFLINE_IMAGES_FILE" in os.environ:
        ENV["RUNISLE_OFFLINE_IMAGES_FILE"] = os.environ["RUNISLE_OFFLINE_IMAGES_FILE"]
    if not running:
        proof = json.loads(execute("bash", "scripts/control-plane.sh", "check-disk", state))
        require(proof["scope"] == "bound" and proof["status"] == "verified" and proof["embed_checked"]
                and proof["locations"]["embed"]["path"] == str(embed))
    else:
        bound = json.loads((state / "single-disk.json").read_bytes())
        require(bound["locations"]["embed"]["path"] == str(embed))
    lines = (state / "settings").read_text().splitlines()
    project = lines[0]
    require(re.fullmatch("runisle-[0-9a-f]{16}", project) and lines[2:4] == ["10001", "10001"])
    network = project + "_default"
    if not running:
        network_members(network, project)
    return project, network


def locked_file(fd):
    locked = os.fstat(fd)
    require(stat.S_ISREG(locked.st_mode) and locked.st_uid == 0 and locked.st_nlink == 1
            and stat.S_IMODE(locked.st_mode) == 0o600)


def verify(state, embed):
    # control-plane.sh has just checked the on-disk policy. Never recurse.
    project, network = validate(state, embed, running=True)
    flags = os.O_NOFOLLOW | os.O_CLOEXEC | os.O_NONBLOCK | os.O_RDONLY
    with os.fdopen(os.open(state / ".bridge.lock", flags), "rb") as lock:
        locked_file(lock.fileno())
        try:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            pass
        else:
            raise RuntimeError("bridge is offline")
        identity = lock.read(34)
        require(re.fullmatch(rb"[a-f0-9]{32}\n", identity))
        tag = "io.runisle.embed-link=" + identity.strip().decode()
        ident = docker("ps", "-q", "--no-trunc", "--filter", "label=" + tag,
                       "--filter", "name=^/" + project + "-embed-link$")
        require(re.fullmatch("[a-f0-9]{64}", ident))
        network_members(network, project, ident, partial=True)
        require(docker("inspect", "--format", "{{.Image}}", ident) == nginx_image())
        require(not json.loads(docker("inspect", "--format", "{{json .HostConfig.PortBindings}}", ident)))
        for name, _, port in ENDPOINTS:
            listener = PinnedListener("api" if name == "api" else "client-proxy", port, embed)
            listener.check()
        require(active(state))


def serve(state, embed):
    os.umask(0o077)
    project, network = validate(state, embed)
    stop = threading.Event()
    for signum in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
        signal.signal(signum, lambda *unused: stop.set())
    with contextlib.ExitStack() as scope:
        flags = os.O_CREAT | os.O_CLOEXEC | os.O_NOFOLLOW | os.O_NONBLOCK | os.O_RDWR
        fd = os.open(state / ".bridge.lock", flags, 0o600)
        scope.callback(os.close, fd)
        locked_file(fd)
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        require(active(state))
        folder = Path(scope.enter_context(tempfile.TemporaryDirectory(dir="/run", prefix="runisle-")))
        bridge = folder / "bridge"
        bridge.mkdir(mode=0o700)
        (bridge / "nginx.conf").write_text(config())
        listeners = []
        for name, _, port in ENDPOINTS:
            pin = PinnedListener("api" if name == "api" else "client-proxy", port, embed)
            listeners.append(pin)
            scope.enter_context(relay(bridge / (name + ".sock"), port, check=pin.check))
        identity = secrets.token_hex(16)
        os.ftruncate(fd, 0)
        require(os.write(fd, (identity + "\n").encode()) == len(identity) + 1)
        os.fsync(fd)
        ident = None
        access = None

        def allow(peer, probe):
            def available():
                return active(state) and not stop.is_set()
            return access and peer and available() and access.allows(peer, probe, available)

        scope.enter_context(relay(bridge / "access.sock", authorize=allow))
        for path in bridge.iterdir():
            os.chmod(path, 0o600)
            os.chown(path, 10001, 10001)
        os.chown(bridge, 10001, 10001)
        os.chmod(bridge, 0o500)
        name = project + "-embed-link"
        ownership = "io.runisle.embed-link=" + identity

        def retire():
            # On a lost create response, require both our private random label
            # and the exact project name before stopping the specific container.
            matches = docker("ps", "-aq", "--no-trunc", "--filter", "label=" + ownership,
                             "--filter", "name=^/" + name + "$").splitlines()
            if matches:
                require(len(matches) == 1 and (not ident or matches[0] == ident))
                docker("stop", "--time", "4", matches[0])
            os.ftruncate(fd, 0)
            os.fsync(fd)

        scope.callback(retire)
        require(active(state))
        network_members(network, project)
        ident = docker(
            "run", "--pull", "never", "--rm", "-d", "--network", network, "--network-alias", "embed-test",
            "--name", name, "--label", ownership, "--user", "10001:10001", "--read-only", "--tmpfs",
            "/tmp:rw,nosuid,nodev,noexec,size=16m", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
            "--pids-limit", "24", "--memory", "96m", "--log-driver", "none", "--stop-timeout", "4",
            "-v", str(bridge) + ":/bridge:ro", "--entrypoint", "nginx", nginx_image(),
            "-c", "/bridge/nginx.conf", "-g", "daemon off;"
        )
        require(re.fullmatch("[a-f0-9]{64}", ident))
        access = ServiceNetwork(network, project, ident)
        require(not json.loads(docker("inspect", "--format", "{{json .HostConfig.PortBindings}}", ident)))
        require(docker("inspect", "--format", "{{.State.Running}}", ident) == "true")
        print("local-embed-ready", flush=True)
        while not stop.wait(5):
            require(docker("inspect", "--format", "{{.State.Running}}", ident) == "true")
            require(active(state))
            access.check()
            for pin in listeners:
                pin.check()


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--source-root", type=Path, default=ROOT)
    parser.add_argument("--verify", action="store_true", help="check the bridge inside an attested deployment operation")
    parser.add_argument("--state", required=True, type=Path)
    parser.add_argument("--embed", required=True, type=Path)
    args = parser.parse_args()
    try:
        ROOT = args.source_root.resolve(strict=True)
        if args.verify:
            verify(args.state, args.embed)
        else:
            serve(args.state, args.embed)
    except Exception:
        sys.exit("Local bridge unavailable. Verify single-disk checks, pinned image, project and runtime state.")
