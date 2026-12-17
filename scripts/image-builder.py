#!/usr/bin/env python3
"""One private builder socket, one fixed recipe, one deployment slot."""
import argparse
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import signal
import socket
import stat
import struct
import subprocess
import sys
from tempfile import TemporaryDirectory
import time

SCRIPT = Path(__file__).resolve()
LOCK = SCRIPT.parents[1] / "versions.lock.json"
EMBED = SCRIPT.with_name("e2b-embed.py")
KVM = "native_firecracker"
E2B = "e2b_runtime"
FIELDS = ("recipe_artifact_id", "tenant_id", "runtime_instance_id", "provider_kind", "license",
          "builder_sha256", "guest_binary_sha256", "base_template_revision_id",
          "base_build_ref", "kernel_sha256", "busybox_sha256", "native_host_sha256")
BUILD_ID = re.compile(r"build_[a-z2-7]{26}")
CONTROLLED_ENV = {"PATH": "/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL": "C"}


def require(condition):
    if not condition:
        raise ValueError("slot validation failed")


def asset_digest(path):
    digest = hashlib.sha256()
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    with os.fdopen(fd, "rb") as stream:
        info = os.fstat(stream.fileno())
        require(stat.S_ISREG(info.st_mode) and info.st_uid == os.getuid()
                and info.st_mode & 0o022 == 0 and 0 < info.st_size <= 512 << 20)
        for block in iter(lambda: stream.read(1 << 20), b""):
            digest.update(block)
    return digest.hexdigest()


def write_json(path, value):
    temporary = path.with_suffix(".new")
    fd = os.open(temporary, os.O_RDWR | os.O_TRUNC | os.O_CREAT | os.O_NOFOLLOW, 0o600)
    with os.fdopen(fd, "w") as output:
        json.dump(value, output, separators=(",", ":"))
        output.flush()
        os.fsync(fd)
    os.replace(temporary, path)
    fd = os.open(path.parent, os.O_DIRECTORY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def recipe_digest(recipe):
    values = ["runisle/image-builder/1"] + [recipe.get(name, "") for name in FIELDS]
    return hashlib.sha256(json.dumps(values, separators=(",", ":")).encode()).hexdigest()


def pinned_assets(recipe, key_file=""):
    # Only a deployment operator can set this path. It never leaves this process.
    kind = recipe["provider_kind"]
    require(kind in (KVM, E2B))
    sources = [SCRIPT, LOCK] + ([EMBED] if kind == E2B else [])
    for path in sources:
        asset_digest(path)
    builder = hashlib.sha256(b"".join(path.read_bytes() for path in sources)).hexdigest()
    if kind == E2B:
        key = Path(key_file)
        require(not key.is_symlink() and key.is_file() and key.stat().st_uid == os.geteuid()
                and key.stat().st_mode & 0o077 == 0 and 0 < key.stat().st_size <= 4096)
        return {"builder_sha256": builder, "guest_binary_sha256": asset_digest("assets/runisle-workspace")}
    lock = json.loads(LOCK.read_text())["native_runtime"]
    for name, field in (("firecracker", "firecracker_sha256"), ("jailer", "jailer_sha256"),
                        ("vmlinux", "guest_kernel_sha256")):
        require(asset_digest(Path("assets") / name) == lock[field])
    return {"builder_sha256": builder, "guest_binary_sha256": asset_digest("assets/runisle-guest"),
            "kernel_sha256": lock["guest_kernel_sha256"], "busybox_sha256": asset_digest("assets/busybox"),
            "native_host_sha256": asset_digest("assets/runisle-native-host")}


def configure(args):
    require(not Path("private").exists() and not Path("rpc").exists())
    recipe = {"provider_kind": args.kind, "recipe_artifact_id": args.recipe, "license": args.license,
              "tenant_id": args.tenant, "runtime_instance_id": args.instance}
    for value in recipe.values():
        require(re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9._:-]{0,127}", value))
    require(0 < args.client_uid < 2**31 and 0 < args.client_gid < 2**31)
    if args.kind == E2B:
        require(args.base_template and args.base_build and not args.jailer_uid and os.getuid() != 0)
        require(args.key_file and Path(args.key_file).is_absolute())
        require(re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9._:-]{0,127}", args.base_template))
        require(re.fullmatch(r"(?:[a-z0-9][a-z0-9_-]*/)?[a-z0-9][a-z0-9_-]*:[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}", args.base_build))
        recipe.update(base_template_revision_id=args.base_template, base_build_ref=args.base_build)
    else:
        require(os.getuid() == 0 and not args.base_template and not args.base_build and not args.key_file and
                65536 <= args.jailer_uid <= 2147483600 and args.jailer_uid not in (args.client_uid, args.client_gid))
        require(len(str(Path.cwd())) <= 20 and re.fullmatch(r"[a-zA-Z0-9-]+", Path.cwd().name))
    recipe.update(pinned_assets(recipe, args.key_file))
    Path("rpc").mkdir()
    Path("rpc").chmod(0o711)
    Path("private").mkdir()
    settings = {"uid": args.client_uid, "gid": args.client_gid, "jailer_uid": args.jailer_uid,
                "recipe": recipe, "digest": recipe_digest(recipe), "key_file": args.key_file}
    write_json(Path("private/settings.json"), settings)
    deployment = {"recipe": recipe, "builder_socket": str(Path("rpc/build.sock").absolute())}
    if args.kind == KVM:
        deployment["native_socket"] = str(Path("rpc/native.sock").absolute())
    write_json(Path("deployment.json"), [deployment])
    print("recipe_sha256=" + settings["digest"])


def compile_native(settings, temp):
    guest = temp / "root"
    for name in ("bin", "sbin", "usr/local/share", "proc", "sys/fs/cgroup", "tmp", "workspace", "dev", "etc"):
        (guest / name).mkdir(parents=True)
    for folder, subdirs, _ in os.walk(guest):
        Path(folder).chmod(0o755)
    for src, dest in (("busybox", "bin/busybox"), ("runisle-guest", "sbin/runisle-guest")):
        shutil.copyfile(Path("assets") / src, guest / dest)
        (guest / dest).chmod(0o555)
    passwd = guest / "etc/passwd"
    passwd.write_text("root:x:0:0::/:/bin/false\nrunisle:x:1000:1000::/workspace:/bin/false\n")
    passwd.chmod(0o444)
    marker = guest / "usr/local/share/runisle-build"
    marker.write_text("runisle/native-build/1 " + settings["digest"] + "\n")
    marker.chmod(0o444)
    marker_sha = asset_digest(marker)
    for disk in ("root.ext4", "work.ext4"):
        path = temp / disk
        with path.open("xb") as output:
            output.truncate(32 << 20)
        inputs = ["-d", str(guest)] if disk == "root.ext4" else []
        subprocess.run(["/usr/sbin/mkfs.ext4", "-q", "-F", "-m", "0", *inputs, str(path)],
                       check=True, timeout=45, env=CONTROLLED_ENV)
    def asset(path):
        return {"Path": str(path.absolute()), "SHA256": asset_digest(path)}
    host = {"Root": str(Path("state").absolute()), "ParentCgroup": Path.cwd().name,
            "FirstUID": settings["jailer_uid"], "FirstGID": settings["jailer_uid"],
            "MaxVMs": 1, "MaxCPUCount": 1, "MaxMemoryMB": 192,
            "MarkerSHA256": marker_sha, "Firecracker": asset(Path("assets/firecracker")),
            "Jailer": asset(Path("assets/jailer")), "Kernel": asset(Path("assets/vmlinux"))}
    for field, name in (("RootFS", "root.ext4"), ("Scratch", "work.ext4")):
        host[field] = asset(temp / name)
        host[field]["Path"] = str(Path("private/bundle", name).absolute())
    write_json(temp / "host.json", {"Socket": str(Path("rpc/native.sock").absolute()),
                                    "ClientUID": settings["uid"], "ClientGID": settings["gid"], "Host": host})
    shutil.rmtree(guest)
    return {"rootfs_sha256": host["RootFS"]["SHA256"], "marker_sha256": marker_sha}


def compile_e2b(settings, temp):
    recipe = settings["recipe"]
    # Persist the unique alias before invoking a provider with non-idempotent
    # build semantics. A lost reply must never cause another remote dispatch.
    job = json.loads(Path("private/active.json").read_text())["image_build_id"]
    require(BUILD_ID.fullmatch(job))
    alias = "runisle-" + settings["digest"][:16] + "-" + job
    fence = Path("private/dispatched.json")
    require(not fence.exists())
    write_json(fence, {"image_build_id": job, "alias": alias})
    result = subprocess.run([sys.executable, "-I", str(EMBED), "build-template", recipe["base_build_ref"],
                             alias, "assets/runisle-workspace", settings["key_file"]], check=True,
                            timeout=660, env={**CONTROLLED_ENV, "HOME": str(temp.absolute())}, stdout=subprocess.PIPE)
    value = json.loads(result.stdout.splitlines()[-1])
    require(value["workspace_helper_sha256"] == recipe["guest_binary_sha256"] and value["guest_user"] == "runisle")
    return {"build_ref": value["build_ref"], "marker_sha256": value["marker_sha256"]}


def compile_recipe(settings):
    # The per-slot file lock is inherited from the supervisor. A killed supervisor
    # cannot dispatch another build until its fixed compiler has exited.
    recipe = settings["recipe"]
    require(all(recipe[key] == value for key, value in pinned_assets(recipe, settings["key_file"]).items()))
    require(not Path("private/bundle").exists())
    with TemporaryDirectory(dir="private", prefix="assemble-") as folder:
        temp = Path(folder)
        if recipe["provider_kind"] == KVM:
            result = compile_native(settings, temp)
        else:
            with TemporaryDirectory(dir=temp) as home:
                result = compile_e2b(settings, Path(home))
        write_json(temp / "receipt.json", result)
        temp.rename("private/bundle")
        fd = os.open("private", os.O_DIRECTORY)
        try:
            os.fsync(fd)
        finally:
            os.close(fd)


class Builder:
    def __init__(self, settings, lock):
        self.settings, self.lock = settings, lock
        self.compiler = self.host = None
        self.native = settings["recipe"]["provider_kind"] == KVM
        self.started = self.host_started = 0
        self.state = Path("private/active.json")
        self.bundle = Path("private/bundle/receipt.json")
        self.dispatch_record = Path("private/dispatched.json")
        self.running = None
        if self.state.exists():
            active = json.loads(self.state.read_text())
            require(active["recipe_sha256"] == settings["digest"] and BUILD_ID.fullmatch(active["image_build_id"]))
            state = active["state"]
            if state == "building":
                state = "complete" if self.bundle.exists() else "interrupted"
            self.persist(active["image_build_id"], state)
        self.clean_staging()
        if self.native and self.bundle.exists():
            self.start_host()

    def reply(self, job, state):
        return {"image_build_id": job, "recipe_sha256": self.settings["digest"], "state": state}

    def unresolved(self):
        return self.dispatch_record.exists() and not self.bundle.exists()

    def persist(self, job, state):
        if self.unresolved() and state != "building":
            state = "unknown"
        value = self.reply(job, state)
        # The active journal is authoritative if power fails between renames.
        write_json(self.state, value)
        write_json(Path("private") / (job + ".json"), value)
        return value

    def start_host(self):
        require(asset_digest("assets/runisle-native-host") == self.settings["recipe"]["native_host_sha256"])
        Path("rpc/native.sock").unlink(missing_ok=True)
        self.host = subprocess.Popen(["assets/runisle-native-host", "private/bundle/host.json"],
                                     pass_fds=[self.lock], env=CONTROLLED_ENV,
                                     stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL)
        self.host_started = time.monotonic()

    def poll(self):
        if self.compiler is None:
            return
        result = self.compiler.poll()
        if result is None and time.monotonic() - self.started < 720:
            return
        if result is None:
            self.cancel("timed_out")
            return
        job, self.running, self.compiler = self.running, None, None
        success = self.bundle.exists()
        self.persist(job, "complete" if success else "failed")
        self.clean_staging()
        if success and self.native:
            self.start_host()

    def cancel(self, state):
        if self.compiler is not None:
            if self.compiler.poll() is None:
                try:
                    os.killpg(self.compiler.pid, signal.SIGKILL)
                except ProcessLookupError:
                    pass
                self.compiler.wait(timeout=5)
            job, self.running, self.compiler = self.running, None, None
            self.persist(job, state)
            if self.bundle.exists() and self.native and self.host is None:
                self.start_host()
        self.clean_staging()

    def clean_staging(self):
        for folder in Path("private").glob("assemble-*"):
            if folder.is_dir() and not folder.is_symlink():
                shutil.rmtree(folder)

    def dispatch(self, params):
        require(set(params) == {"image_build_id", "recipe_sha256", "action"})
        job, digest, action = params["image_build_id"], params["recipe_sha256"], params["action"]
        require(digest == self.settings["digest"])
        if action == "check":
            require(job == "")
            return self.reply(job, "unknown" if self.unresolved() and not self.compiler else "ready")
        require(action in ("build", "cancel") and BUILD_ID.fullmatch(job))
        key = Path("private") / (job + ".json")
        if key.exists():
            prior = json.loads(key.read_text())
            require(prior["recipe_sha256"] == digest and prior["image_build_id"] == job)
            if prior["state"] == "building":
                if self.compiler is None or self.running != job:
                    return self.reply(job, "unknown")
                if action == "cancel":
                    self.cancel("cancelled")
                    return json.loads(key.read_text())
            if prior["state"] != "complete" or action == "cancel":
                return prior
        elif action == "cancel":
            # Delayed dispatch after a cancellation is fenced by this tombstone.
            value = {"state": "cancelled", "image_build_id": job, "recipe_sha256": digest}
            write_json(key, value)
            return value
        elif self.compiler is not None:
            return {"state": "busy", "image_build_id": job, "recipe_sha256": digest}
        elif self.unresolved():
            return self.reply(job, "unknown")
        elif not self.bundle.exists():
            self.persist(job, "building")
            self.started = time.monotonic()
            try:
                self.compiler = subprocess.Popen([sys.executable, "-I", str(SCRIPT), "compile", "."],
                    pass_fds=[self.lock], start_new_session=True, env=CONTROLLED_ENV,
                    stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            except OSError:
                return self.persist(job, "failed")
            self.running = job
            return self.reply(job, "building")
        if not self.bundle.exists():
            return self.reply(job, "unknown")
        if self.native:
            if self.host is None or self.host.poll() is not None:
                # A crashed Host can own in-flight VMs. Restart only after the
                # operator has inspected this dedicated slot and restarted serve.
                return self.reply(job, "failed")
            if not Path("rpc/native.sock").is_socket():
                # Host readiness is transient. Never overwrite the durable compiler receipt.
                if time.monotonic() - self.host_started < 45:
                    return self.reply(job, "building")
                return self.persist(job, "failed")
        result = self.reply(job, "complete") if key.exists() else self.persist(job, "complete")
        return {**result, **json.loads(self.bundle.read_text())}

    def close(self):
        self.cancel("interrupted")
        if self.host is not None and self.host.poll() is None:
            self.host.terminate()
            self.host.wait(timeout=30)


def serve(settings, lock):
    def stop(*_):
        nonlocal stopping
        stopping = True
    stopping = False
    signal.signal(signal.SIGINT, stop)
    signal.signal(signal.SIGTERM, stop)
    builder = Builder(settings, lock)
    path = Path("rpc/build.sock")
    path.unlink(missing_ok=True)
    try:
        with socket.socket(socket.AF_UNIX) as listener:
            listener.bind(str(path))
            os.chown(path, -1, settings["gid"])
            path.chmod(0o660)
            listener.settimeout(0.25)
            listener.listen(8)
            while not stopping:
                builder.poll()
                try:
                    conn, _ = listener.accept()
                except socket.timeout:
                    continue
                with conn:
                    conn.settimeout(1)
                    try:
                        _, uid, _ = struct.unpack("3i", conn.getsockopt(socket.SOL_SOCKET, socket.SO_PEERCRED, 12))
                        require(uid == settings["uid"])
                        with conn.makefile("rb") as source:
                            line = source.readline(1025)
                        require(len(line) <= 1024 and line.endswith(b"\n"))
                        result = builder.dispatch(json.loads(line))
                        conn.sendall(json.dumps(result).encode())
                    except (ValueError, TypeError, KeyError, OSError):
                        pass
    finally:
        path.unlink(missing_ok=True)
        builder.close()


def main():
    os.umask(0o077)
    parser = argparse.ArgumentParser()
    commands = parser.add_subparsers(dest="action", required=True)
    setup = commands.add_parser("configure")
    setup.add_argument("--kind", required=True, choices=[KVM, E2B])
    for option in ("tenant", "instance", "recipe", "license"):
        setup.add_argument("--" + option, required=True)
    for option in ("client-uid", "client-gid"):
        setup.add_argument("--" + option, required=True, type=int)
    setup.add_argument("--jailer-uid", type=int, default=0)
    setup.add_argument("--key-file")
    setup.add_argument("--base-template")
    setup.add_argument("--base-build")
    for cmd in (setup, commands.add_parser("serve"), commands.add_parser("compile")):
        cmd.add_argument("slot", type=Path)
    args = parser.parse_args()
    os.chdir(args.slot)
    for directory in (Path.cwd(), Path("assets")):
        info = directory.lstat()
        require(stat.S_ISDIR(info.st_mode) and info.st_uid == os.getuid() and info.st_mode & 0o022 == 0)
    if args.action == "configure":
        return configure(args)
    for directory, permissions in (("private", 0o077), ("rpc", 0o022)):
        info = Path(directory).lstat()
        require(stat.S_ISDIR(info.st_mode) and info.st_uid == os.getuid() and not info.st_mode & permissions)
    settings = json.loads(Path("private/settings.json").read_text())
    recipe = settings["recipe"]
    require(recipe_digest(recipe) == settings["digest"])
    if args.action == "compile":
        return compile_recipe(settings)
    require(all(recipe[key] == value for key, value in pinned_assets(recipe, settings["key_file"]).items()))
    with Path("private/owner.lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        serve(settings, lock.fileno())


if __name__ == "__main__":
    try:
        main()
    except Exception as error:
        sys.exit("image-builder: isolated slot error (" + type(error).__name__ + ")")

