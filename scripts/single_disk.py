"""Read-only proofs for the opt-in, local, single-disk deployment."""
import hashlib
import json
import os
from pathlib import Path
import re
import socket
import stat
import struct
import subprocess
import sys

ENV = os.environ
ROOT = Path(__file__).resolve().parents[1]
DOCKER = ["docker", "--host", "unix:///var/run/docker.sock"]
MIB = 1 << 20


def require(condition, message):
    if not condition:
        raise ValueError(message)


def output(*args):
    return subprocess.run(args, check=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                          timeout=30, text=True).stdout.strip()


def docker(*args):
    return output(*DOCKER, *args)


def stable_path(value):
    path = Path(value)
    require(path.is_absolute() and path.resolve(strict=True) == path, "Use an existing absolute path without symlinks.")
    return path


def sha256(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def read_private(path):
    info = path.lstat()
    require(stat.S_ISREG(info.st_mode) and info.st_nlink == 1 and info.st_uid == os.getuid() and
            info.st_mode & 0o7777 == 0o600 and info.st_size <= (1 << 20), "Invalid private configuration file.")
    return json.loads(path.read_bytes())


def block_device(node, depth=0):
    """Return the current kernel disk. Device numbers are never long-term identities."""
    require(depth < 12, "Unexpected block topology.")
    node = node.resolve(strict=True)
    if (node / "partition").is_file():
        node = node.parent
    require((node / "dev").is_file() and (node / "ro").read_text().strip() == "0", "Read-only or unknown disk.")
    slaves = list((node / "slaves").iterdir())
    if slaves:
        require(len(slaves) == 1 and (node / "dm/uuid").read_text().strip().startswith("LVM-"),
                "Only directly attached disks or verifiable single-PV LVM are supported.")
        return block_device(slaves[0], depth + 1)
    require("/virtual/" not in str(node) and not re.match(r"(loop|nbd|rbd|zram|ram|fd)[0-9]", node.name),
            "No verifiable local disk for this filesystem.")
    return node.name


def devno(st):
    return f"{os.major(st.st_dev)}:{os.minor(st.st_dev)}"


def mounts(pid):
    result = {}
    for line in Path(f"/proc/{pid}/mountinfo").read_text().splitlines():
        fields = line.split()
        path = Path(re.sub(r"\\([0-7]{3})", lambda m: chr(int(m[1], 8)), fields[4]))
        result[path] = (fields[2], fields[3], fields[fields.index("-") + 1], fields[5].split(","))
    return result


def enclosing(mapping, path):
    return next(p for p in (path, *path.parents) if p in mapping)


def docker_host():
    # A TCP context, SSH forwarding or a privileged socket proxy is not the local engine.
    require(not ENV.get("DOCKER_CONTEXT") and ENV.get("DOCKER_HOST", "") in ("", "unix:///var/run/docker.sock", "unix:///run/docker.sock")
            and not ENV.get("DOCKER_TLS_VERIFY") and not ENV.get("DOCKER_CERT_PATH"),
            "Use the local Docker daemon with no remote endpoint or context override.")
    require(output("docker", "context", "inspect", "--format", "{{.Endpoints.docker.Host}}") in
            ("unix:///var/run/docker.sock", "unix:///run/docker.sock"), "Expected the default local Docker socket.")
    pid_path = Path("/run/docker.pid")
    sock = Path("/run/docker.sock")
    require(Path("/var/run/docker.sock").resolve(strict=True) == sock and sock.is_socket() and sock.lstat().st_uid == 0 and
            pid_path.is_file() and pid_path.lstat().st_uid == 0 and not pid_path.is_symlink(), "Unknown local Docker identity.")
    pid = int(pid_path.read_text())
    require(pid > 1 and Path(f"/proc/{pid}/comm").read_text().strip() == "dockerd", "Missing local Docker engine.")
    with socket.socket(socket.AF_UNIX) as client:
        client.settimeout(3)
        client.connect(str(sock))
        peer, uid, _ = struct.unpack("iii", client.getsockopt(socket.SOL_SOCKET, socket.SO_PEERCRED, 12))
    # With docker.socket, PID 1 owns the listening socket and hands the fd to dockerd.
    require(uid == 0 and (peer == pid or (peer == 1 and Path("/proc/1/comm").read_text().strip() == "systemd")),
            "Local Docker socket peer could not be verified.")
    info = json.loads(docker("info", "--format", "{{json .}}"))
    require(info["Name"] == socket.gethostname() and info["KernelVersion"] == os.uname().release and
            info["OSType"] == "linux" and info["Driver"] in ("overlay2", "overlayfs") and info["ID"],
            "Docker identity or storage driver is not supported for single-disk mode.")
    return info, mounts(pid)


def threshold(key, default):
    value = ENV.get(key, str(default))
    require(re.fullmatch("[1-9][0-9]{0,14}", value), f"{key} must be a positive integer.")
    return max(default, int(value))


class Disk:
    def __init__(self, policy):
        self.policy = policy
        self.current = mounts("self")
        self.parent = None
        self.fs = {}
        self.paths = {}
        self.capacity = {}
        self.min_free = threshold("RUNISLE_DISK_MIN_FREE_MIB", policy["min_free_mib"]) * MIB
        self.min_inodes = threshold("RUNISLE_DISK_MIN_INODES", policy["min_inodes"])
        anchor = stable_path(policy["anchor"])
        require(anchor in self.current, "RUNISLE_DISK_ANCHOR must be a mounted filesystem root.")
        self.check("anchor", anchor)
        info, self.engine = docker_host()
        self.paths["docker_id"] = info["ID"]
        self.docker = self.check("docker", info["DockerRootDir"], engine=True)
        for sub in ("volumes", "containers", "image", info["Driver"]):
            self.engine_path("docker_" + sub, self.docker / sub)
        if info["Driver"] == "overlayfs" or any("containerd.snapshotter" in str(row) for row in info.get("DriverStatus") or []):
            # A separate containerd service owns these image layers.
            processes = []
            for entry in Path("/proc").glob("[0-9]*/comm"):
                try:
                    if entry.read_text().strip() == "containerd":
                        processes.append((entry.parent / "cmdline").read_bytes().rstrip(b"\0").split(b"\0"))
                except (FileNotFoundError, ProcessLookupError):
                    pass
            require(len(processes) == 1 and len(processes[0]) == 1 and info.get("Containerd", {}).get("Address") in
                    ("/run/containerd/containerd.sock", "/var/run/containerd/containerd.sock"),
                    "Cannot identify the local containerd instance or its configuration.")
            containerd = Path("/var/lib/containerd")
            config = Path("/etc/containerd/config.toml")
            if config.is_file():
                import tomllib
                data = tomllib.loads(config.read_text())
                require(not data.get("imports"), "Cannot prove the local containerd root with imported configuration.")
                containerd = Path(data.get("root", containerd))
                require(not data.get("proxy_plugins") and not any("root_path" in str(v) for v in data.get("plugins", {}).values()),
                        "Containerd plugin data roots are not verifiable.")
            self.check("containerd", containerd, engine=True)

    def check(self, key, path, *, engine=False, tree=False, file=False):
        path = stable_path(path)
        require(path.is_file() if file else path.is_dir(), f"Missing local {key}.")
        point = enclosing(self.current, path)
        device, root, kind, flags = self.current[point]
        require(kind in ("ext4", "xfs") and root == "/" and "rw" in flags and device == devno(path.stat()),
                f"Expected writable local ext4/XFS for {key}.")
        if engine:
            require(enclosing(self.engine, path) == point and self.engine[point] == self.current[point],
                    f"Docker and client mount views differ for {key}.")
        if tree:
            for table in (self.current, self.engine):
                require(not any(p != path and p.is_relative_to(path) for p in table), f"Unexpected nested mount below {key}.")
        if str(point) not in self.fs:
            parent = block_device(Path("/sys/dev/block") / device)
            require(self.parent in (None, parent), f"{key} is on a different physical disk.")
            self.parent = parent
            uuid = output("findmnt", "--noheadings", "--target", str(point), "--output", "UUID")
            require(re.fullmatch(r"[a-fA-F0-9-]{32,36}", uuid), f"Cannot identify the filesystem for {key}.")
            space = os.statvfs(point)
            free = space.f_frsize * space.f_bavail
            require(free >= self.min_free and space.f_favail >= self.min_inodes,
                    f"Low space or inode reserve for {key}. Available {free} bytes and {space.f_favail} inodes.")
            self.capacity[str(point)] = dict(device=device, available_bytes=free, available_inodes=space.f_favail)
            self.fs[str(point)] = dict(uuid=uuid, filesystem=kind, mount_inode=point.stat().st_ino)
        self.paths[key] = dict(path=str(path), mount=str(point), inode=path.stat().st_ino)
        return path

    def engine_path(self, key, path, *, tree=False):
        # Docker's private 0710 data root often cannot be traversed by a docker-group user.
        # Resolve the effective mount in the daemon's own mount table, including any submounts.
        point = enclosing(self.engine, path)
        self.check(key, point, engine=True)
        if tree:
            require(not any(p != path and p.is_relative_to(path) for p in self.engine),
                    f"Unexpected mount inside {key}.")
        if os.geteuid() == 0 and (path.exists() or path.is_symlink()):
            require(stable_path(path).is_dir() and devno(path.stat()) == self.engine[point][0],
                    f"Invalid Docker directory or device for {key}.")
        self.paths[key]["path"] = str(path)
        return self.engine[point][0]

    def volume(self, project, name):
        volume = project + "_" + name
        data = json.loads(docker("volume", "inspect", volume))[0]
        labels = data["Labels"] or {}
        path = self.docker / "volumes" / volume / "_data"
        require(data["Name"] == volume and data["Driver"] == "local" and not data.get("Options") and
                data["Mountpoint"] == str(path) and labels.get("com.docker.compose.project") == project and
                labels.get("com.docker.compose.volume") == name, f"Unexpected Docker volume {volume}.")
        dev = self.engine_path(volume, path, tree=True)
        self.paths[volume]["created_at"] = data["CreatedAt"]
        if os.geteuid() == 0:
            status = stable_path(path).stat()
            require(stat.S_ISDIR(status.st_mode) and devno(status) == dev, f"Wrong device for {volume}.")
            self.paths[volume]["inode"] = status.st_ino
        return dev

    def native(self, config):
        cfg = self.check("native_config", config, file=True)
        data = read_private(cfg)
        host = data["Host"]
        require(not ENV.get("RUNISLE_NATIVE_SOCKET") or ENV["RUNISLE_NATIVE_SOCKET"] == data["Socket"],
                "The requested Native socket does not match the local configuration.")
        root = self.check("native", host["Root"], tree=True)
        require(root.stat().st_uid == 0 and stat.S_IMODE(root.stat().st_mode) == 0o700,
                "Use the initialized private Native host root.")
        identity = root / "host.id"
        status = identity.lstat()
        require(stat.S_ISREG(status.st_mode) and status.st_uid == 0 and stat.S_IMODE(status.st_mode) == 0o600 and
                status.st_nlink == 1 and 1 <= status.st_size <= 52, "Missing or unsafe Native Host identity.")
        host_id = identity.read_bytes()
        require(re.fullmatch(rb"[A-Za-z0-9][A-Za-z0-9-]{0,51}", host_id), "Invalid Native Host identity.")
        self.paths["native"]["host_sha256"] = hashlib.sha256(host_id).hexdigest()
        for child in ("j", "claims", "vms", "recovery", "volumes", "snapshots"):
            item = root / child
            if child in ("volumes", "snapshots") and not item.exists() and not item.is_symlink():
                require(child != "volumes" or not host.get("Volumes"), "Native volume storage is missing.")
                continue
            require(item.is_dir() and not item.is_symlink() and item.stat().st_dev == root.stat().st_dev,
                    f"Missing Native {child} or a separate mount.")
        for name in ("Kernel", "RootFS", "Scratch", "Jailer", "Firecracker"):
            entry = host[name]
            asset = self.check("native_" + name, entry["Path"], file=True)
            require(asset.stat().st_nlink == 1 and sha256(asset) == entry["SHA256"], f"Changed Native {name} input.")
            self.paths["native_" + name]["digest"] = entry["SHA256"]

    def embed(self, config):
        staged = self.check("embed", config, tree=True)
        output(sys.executable, "-B", str(ROOT / "scripts/e2b-embed.py"), "check", str(staged))
        for name in ("var/lib/e2b", "orchestrator", "fc-vm", "fc-envd", "fc-kernels", "fc-busybox", "fc-versions"):
            self.check("embed_" + Path(name).name, "/" + name, tree=True, engine=True)
        for name in ("storage/templates", "storage/build-cache", "bin"):
            stable_path(Path("/var/lib/e2b") / name)
        for name in ("postgres", "redis", "clickhouse", "seed-state"):
            self.volume("e2b", name)
        prefix = "com.docker.compose."
        ids = docker("ps", "-q", "--filter", "label=" + prefix + "project=e2b").splitlines()
        require(ids, "Start the locked local Embed stack before inspection.")
        # Never request Config.Env or inspect a secret payload.
        pins = json.loads((staged / "runisle.pins.json").read_bytes())["services"]
        required = {"postgres", "redis", "clickhouse", "api", "client-proxy", "orchestrator"}
        expected = {"postgres": ("postgres", "/var/lib/postgresql"), "redis": ("redis", "/data"),
                    "clickhouse": ("clickhouse", "/var/lib/clickhouse"), "api": ("seed-state", "/run/e2b")}
        for identity in ids:
            fields = docker("inspect", "--format", '{{index .Config.Labels "com.docker.compose.service"}} {{.Config.Image}} {{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}} {{json .Mounts}}', identity)
            name, image, health, actual = fields.split(" ", 3)
            require(name in pins and image == pins[name]["image"] and (name not in required or health == "healthy"),
                    "Unexpected Embed image or unhealthy service.")
            if name in expected:
                volume, destination = expected[name]
                source = self.paths["e2b_" + volume]["path"]
                verify_mount(json.loads(actual), destination, "volume", source, "e2b_" + volume, name != "api")
            if name == "orchestrator":
                # The locked launcher enters PID 1's host mount namespace.
                protected = ("/var/lib/e2b", "/orchestrator", "/fc-vm", "/fc-envd", "/fc-kernels", "/fc-busybox", "/fc-versions")
                require(not any(overlap(m["Destination"], target) for target in protected for m in json.loads(actual)),
                        "Unexpected orchestrator storage override.")
        template = '{{.State.Running}} {{index .Config.Labels "com.docker.compose.service"}} {{index .Config.Labels "com.docker.compose.project.working_dir"}}'
        services = set()
        for item in docker("inspect", "--format", template, *ids).splitlines():
            running, service, owner = item.split(" ", 2)
            require(running == "true" and owner == str(staged) and service not in services,
                    "Another Embed project or duplicate service is active.")
            services.add(service)
        require(required <= services,
                "The pinned local Embed services must be online.")

    def inspect(self, state, *, existing):
        self.check("state_parent", state.parent, engine=True)
        if state.exists():
            self.check("state", state, tree=True, engine=True)
            self.check("objects", state / "objects", tree=True, engine=True)
            self.check("secrets", state / "secrets", tree=True, engine=True)
        if existing:
            self.volume(ENV["RUNISLE_PROJECT_NAME"], "database")
        if self.policy["native_config"]:
            self.native(self.policy["native_config"])
        if self.policy["embed_dir"]:
            self.embed(self.policy["embed_dir"])
        if ENV.get("RUNISLE_E2B_API_ORIGIN") or ENV.get("RUNISLE_E2B_PROXY_ORIGIN"):
            require(self.policy["embed_dir"] and ENV.get("RUNISLE_E2B_API_ORIGIN") == "http://embed-test:31000"
                    and ENV.get("RUNISLE_E2B_PROXY_ORIGIN") == "http://embed-test:31002",
                    "Cannot attest a remote runtime. Use the verified local Embed bridge.")
        require(not ENV.get("RUNISLE_NATIVE_SOCKET") or self.policy["native_config"],
                "Include the Native configuration in the disk check.")
        return dict(filesystems=self.fs, locations=self.paths, policy=self.policy)

    def report(self, state):
        return dict(status="verified", scope=state, parent_disk=self.parent, filesystems={
            p: {**d, **self.capacity[p]} for p, d in self.fs.items()},
            locations=self.paths, min_free_bytes=self.min_free, min_free_inodes=self.min_inodes,
            embed_checked=bool(self.policy["embed_dir"]), native_checked=bool(self.policy["native_config"]))


def overlap(a, b):
    left, right = Path(a), Path(b)
    return left.is_relative_to(right) or right.is_relative_to(left)


def verify_mount(mounts, target, kind, source, volume, writable):
    selected = [m for m in mounts if overlap(m["Destination"], target)]
    require(len(selected) == 1, "Storage is missing or shadowed by another mount.")
    one = selected[0]
    require(one["Destination"] == target and one["Type"] == kind and one["Source"] == source and
            one.get("RW") is writable and (kind != "volume" or one.get("Name") == volume),
            "Storage origin, access mode or target changed.")


def service_mounts(state, service, identity):
    project = ENV["RUNISLE_PROJECT_NAME"]
    require(re.fullmatch("[a-f0-9]{12,64}", identity), "Expected a unique service container.")
    fmt = '{{index .Config.Labels "com.docker.compose.project"}} {{index .Config.Labels "com.docker.compose.service"}} {{.HostConfig.RestartPolicy.Name}} {{.Image}} {{json .Mounts}}'
    actual, role, restart, image, raw = docker("inspect", "--format", fmt, identity).split(" ", 4)
    require((actual, role, restart) == (project, service, "no"), "Wrong container or unverified automatic restart.")
    mounts = json.loads(raw)
    expected_image = "RUNISLE_OFFLINE_API_ID"
    if service != "db":
        key_mount = any(m.get("Destination") == "/run/secrets/e2b_api_key" for m in mounts)
        require(key_mount == bool(ENV.get("RUNISLE_E2B_API_ORIGIN")),
                "Runtime configuration changed. Use up with the verified local bridge or disable the provider first.")
    if service == "db":
        name = project + "_database"
        pin = read_private(state / "single-disk.json")
        verify_mount(mounts, "/var/lib/postgresql/data", "volume", pin["locations"][name]["path"], name, True)
        expected_image = "RUNISLE_OFFLINE_PG_ID"
    else:
        require(service in ("api", "worker"), "Unknown service.")
        verify_mount(mounts, "/var/lib/runisle/objects", "bind", str(state / "objects"), None, True)
    require(ENV.get(expected_image, image) == image, "The running container does not match the offline image.")


def fresh():
    return {"offline_required": bool(ENV.get("RUNISLE_OFFLINE_IMAGES_FILE")), "anchor": ENV.get("RUNISLE_DISK_ANCHOR", ""),
            "native_config": ENV.get("RUNISLE_DISK_NATIVE_CONFIG", ""),
            "embed_dir": ENV.get("RUNISLE_DISK_EMBED_DIR", ""),
            "min_free_mib": threshold("RUNISLE_DISK_MIN_FREE_MIB", 2048),
            "min_inodes": threshold("RUNISLE_DISK_MIN_INODES", 16384)}


def write_private(path, data):
    with path.open("x") as stream:
        stream.write(data)
        stream.flush()
        os.fsync(stream.fileno())


def bind(state, result, enroll):
    target = state / "single-disk.json"
    settings = state / "settings"
    values = settings.read_text().splitlines()
    require((enroll and len(values) in (4, 5)) or (not enroll and values[5] == "single-disk-v1"),
            "Refusing to replace a disk policy.")
    if enroll:
        project = ENV["RUNISLE_PROJECT_NAME"]
        require(not docker("ps", "-aq", "--filter", "label=com.docker.compose.project=" + project),
                "Take the project down without removing data before enrollment.")
        before = read_private(state / "local-storage.json")
        require(before.get("volume_path_locked"), "Unlabelled 4-line legacy volume. Restore its verified backup to a new single-disk state.")
        require("disk_sha256" not in before, "Existing disk binding must not be overwritten.")
    write_private(target, json.dumps(result, sort_keys=True) + "\n")
    if enroll:
        write_private(state / ".enrolling-settings", "\n".join([*values, "single-disk-v1", ""]))
        write_private(state / ".enrolling-storage", json.dumps({**before, "disk_sha256": sha256(target)}, sort_keys=True))
        os.replace(state / ".enrolling-settings", settings)
        os.replace(state / ".enrolling-storage", state / "local-storage.json")
    fd = os.open(state, os.O_DIRECTORY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def main(command, state):
    os.umask(0o077)
    if command == "engine":
        docker_host()
        return
    if command == "service":
        service_mounts(state, *sys.argv[3:])
        return
    existing = command in ("verify", "enroll", "audit", "volume", "pin")
    recorded = command in ("verify", "volume")
    if recorded:
        expected = read_private(state / "single-disk.json")
        policy = expected["policy"]
        require(not policy["offline_required"] or ENV.get("RUNISLE_OFFLINE_IMAGES_FILE"),
                "This installation requires the private offline images manifest.")
        for name, var in (("anchor", "ANCHOR"), ("embed_dir", "EMBED_DIR"), ("native_config", "NATIVE_CONFIG")):
            require(ENV.get("RUNISLE_DISK_" + var, policy[name]) == policy[name], "The original disk policy is mandatory.")
    else:
        policy = fresh()
    disk = Disk(policy)
    result = disk.inspect(state, existing=existing)
    if recorded:
        require(expected == result, "The original disk, volume or directory binding changed. Recover before starting.")
    if command == "preflight":
        digest = hashlib.sha256(str(state).encode()).hexdigest()
        require(not docker("volume", "ls", "--filter", "label=io.runisle.state-sha256=" + digest, "--format", "{{.Name}}"),
                "An earlier deployment still owns a volume at this location.")
    if command in ("pin", "enroll"):
        bind(state, result, command == "enroll")
    elif command in ("verify", "audit", "preflight"):
        scope = {"verify": "bound", "audit": "existing-unbound", "preflight": "before-install"}[command]
        print(json.dumps(disk.report(scope), sort_keys=True))
    elif command == "volume":
        name = ENV["RUNISLE_PROJECT_NAME"] + "_database"
        print(result["locations"][name]["mount"])
    else:
        raise ValueError("Unknown disk check.")


if __name__ == "__main__":
    try:
        main(sys.argv[1], Path(sys.argv[2]))
    except (ValueError, OSError, KeyError, IndexError, TypeError, subprocess.SubprocessError) as problem:
        reason = str(problem) if type(problem) is ValueError else type(problem).__name__
        sys.exit("Single-disk check failed. " + reason)
