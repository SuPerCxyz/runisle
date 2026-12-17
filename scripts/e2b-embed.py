#!/usr/bin/env python3
import argparse
import hashlib
import http.client
import ipaddress
import json
import os
import re
import shutil
import stat
import subprocess
import sys
from importlib.metadata import PackageNotFoundError, version
from pathlib import Path
from tempfile import TemporaryDirectory
from time import time
from urllib.parse import urlencode, urlsplit
from urllib.request import urlopen


LOCK_FILE = Path(__file__).resolve().parents[1] / "versions.lock.json"
OVERRIDE = "runisle.pins.json"
GIB_KIB = 1 << 20
MANIFEST_MAX = 1 << 20
DOCKER = ["docker", "--host", "unix:///var/run/docker.sock"]
COMMAND_ENV = {
    "PATH": os.environ.get("PATH", os.defpath) + ":/usr/sbin:/sbin",
    "LC_ALL": "C",
}
if "HOME" in os.environ:
    COMMAND_ENV["HOME"] = os.environ["HOME"]


def run(args, *, capture=False, input=None, timeout=45):
    return subprocess.run(
        args, check=True, env=COMMAND_ENV, input=input, timeout=timeout,
        stdout=subprocess.PIPE if capture else None,
    ).stdout


def private_file(path, maximum):
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    with os.fdopen(fd, "rb") as source:
        meta = os.fstat(source.fileno())
        if (not stat.S_ISREG(meta.st_mode) or meta.st_uid != os.geteuid()
                or meta.st_mode & 0o077 or not 0 < meta.st_size <= maximum):
            raise ValueError(f"{path.name} must be a bounded private regular file owned by the current user")
        data = source.read(maximum + 1)
        if len(data) != meta.st_size:
            raise ValueError(f"{path.name} changed while being read")
        return data


def write_new(path, data):
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
    with os.fdopen(fd, "wb") as destination:
        destination.write(data)


def checksum(data, name, digest):
    if hashlib.sha256(data).hexdigest() != digest:
        raise ValueError(f"SHA-256 mismatch for {name}")
    return data


def compose(directory, *, pinned=True):
    cmd = DOCKER + ["compose", "--project-directory", str(directory),
                    "--env-file", str(directory / ".env"), "-f", str(directory / "compose.yaml")]
    if pinned:
        cmd.extend(["-f", str(directory / OVERRIDE)])
    return cmd


def pin_override(directory, lock):
    model = json.loads(run(compose(directory, pinned=False) + ["--profile", "*", "config", "--format", "json"], capture=True))
    images = lock["oci_images"]
    services = model["services"]
    if {service.get("image") for service in services.values()} != set(images):
        raise ValueError("Compose images differ from the OCI lock")
    pinned = {}
    for name, service in services.items():
        image = service["image"]
        digest = images[image]
        if not re.fullmatch(r"sha256:[a-f0-9]{64}", digest):
            raise ValueError(f"Invalid OCI digest for {image}")
        pinned[name] = {"image": f"{image}@{digest}"}
    # Upstream ready prints the team API key. Keep those credentials in the volume.
    pinned["ready"]["logging"] = {"driver": "none"}
    return json.dumps({"services": pinned}, indent=2, sort_keys=True).encode() + b"\n"


def check(directory, lock):
    meta = directory.lstat()
    if not stat.S_ISDIR(meta.st_mode) or meta.st_uid != os.geteuid() or meta.st_mode & 0o077:
        raise ValueError("The Embed directory must be private and owned by the current user")
    contents = {
        name: checksum(private_file(directory / name, MANIFEST_MAX), name, digest)
        for name, digest in lock["embed_files_sha256"].items()
    }
    if private_file(directory / OVERRIDE, MANIFEST_MAX) != pin_override(directory, lock):
        raise ValueError("The staged Compose override differs from the OCI lock")
    run(compose(directory) + ["--profile", "*", "config", "--quiet"])
    return contents["scripts/preflight.sh"]


def stage(directory, lock):
    directory.mkdir(mode=0o700)
    try:
        base = f"https://raw.githubusercontent.com/e2b-dev/runtime/{lock['source_commit']}/embed/compose/"
        for name, digest in lock["embed_files_sha256"].items():
            with urlopen(base + name, timeout=30) as response:
                data = checksum(response.read(MANIFEST_MAX + 1), name, digest)
            path = directory / name
            path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
            write_new(path, data)
        write_new(directory / OVERRIDE, pin_override(directory, lock))
        run(compose(directory) + ["--profile", "*", "config", "--quiet"])
    except BaseException:
        shutil.rmtree(directory)
        raise
    print(f"Staged E2B Embed {lock['embed_version']} in {directory.resolve()}")


def check_version(args, name, minimum):
    result = run(args, capture=True).decode().strip()
    version = re.match(r"^v?(\d+)\.(\d+)", result)
    if version is None or tuple(int(part) for part in version.groups()) < minimum:
        raise ValueError(f"{name} {minimum[0]}.{minimum[1]} or later is required")


def preflight(directory, lock):
    script = check(directory, lock)
    run(["bash", "--noprofile", "--norc", "-s"], input=script)
    check_version(DOCKER + ["version", "--format", "{{.Server.Version}}"], "Docker Engine", (27, 0))
    check_version(DOCKER + ["compose", "version", "--short"], "Docker Compose", (2, 24))
    memory = dict(line.split(":", maxsplit=1) for line in Path("/proc/meminfo").read_text().splitlines())
    page_kib = int(memory["Hugepagesize"].split()[0])
    reserved = int(memory["HugePages_Total"].split()[0]) * page_kib if page_kib == 2048 else 0
    if int(memory["MemAvailable"].split()[0]) + reserved < 4 * GIB_KIB:
        raise ValueError("The pinned Compose defaults need a 4 GiB pool of 2 MiB hugepages")


def start(directory, lock):
    preflight(directory, lock)
    directory = directory.resolve()
    existing = run(DOCKER + ["ps", "-a", "--filter", "label=com.docker.compose.project=e2b",
                             "--format", '{{.Label "com.docker.compose.project.working_dir"}}'], capture=True)
    if any(name != str(directory) for name in existing.decode().splitlines()):
        raise ValueError("An E2B Compose project already belongs to another directory")
    run(compose(directory) + ["up", "-d", "--wait", "--wait-timeout", "900"], timeout=960)


def probe(origin, team, key_path):
    address = urlsplit(origin)
    if (address.scheme not in ("https", "http") or address.hostname is None or address.username is not None
            or address.path not in ("", "/") or address.query or address.fragment):
        raise ValueError("A plain E2B API origin is required")
    if address.scheme == "http" and address.hostname != "localhost":
        try:
            loopback = ipaddress.ip_address(address.hostname).is_loopback
        except ValueError:
            loopback = False
        if not loopback:
            raise ValueError("The credential probe requires HTTPS or a loopback HTTP origin")
    if not re.fullmatch(r"[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}", team):
        raise ValueError("The E2B team must be a lowercase UUID")
    key = private_file(key_path, 4096).strip()
    if not re.fullmatch(rb"[\x21-\x7e]+", key):
        raise ValueError("The API key file contains an invalid value")
    now = int(time())
    query = urlencode({"start": now - 60, "end": now})
    connection_type = http.client.HTTPSConnection if address.scheme == "https" else http.client.HTTPConnection
    connection = connection_type(address.hostname, address.port, timeout=10)
    try:
        connection.request("GET", f"/teams/{team}/metrics?{query}", headers={"X-API-Key": key})
        response = connection.getresponse()
        if response.status != 200:
            raise ValueError(f"E2B team scope probe returned HTTP {response.status}")
        body = response.read(2 * MANIFEST_MAX + 1)
        if len(body) > 2 * MANIFEST_MAX or not isinstance(json.loads(body), list):
            raise ValueError("The E2B team metrics response is invalid")
    finally:
        connection.close()
    print("E2B API team scope verified")


def build_template(base_build, name, helper, key_path, lock):
    sdk_version = lock["python_sdk"]
    if version("e2b") != sdk_version:
        raise ValueError(f"E2B SDK {sdk_version} is required")
    from e2b import E2B

    alias = r"[a-z0-9][a-z0-9_-]{0,62}"
    build_uuid = r"[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}"
    if not re.fullmatch(rf"(?:{alias}/)?{alias}:{build_uuid}", base_build):
        raise ValueError("A pinned base template and build UUID are required")
    if not re.fullmatch(alias, name):
        raise ValueError("The template name is invalid")
    key = private_file(key_path, 4096).strip()
    if not re.fullmatch(rb"[\x21-\x7e]+", key):
        raise ValueError("The API key file contains an invalid value")
    key = key.decode("ascii")
    client = E2B(api_key=key, api_url="http://127.0.0.1:3000", sandbox_url="http://127.0.0.1:3002")
    guest_user = "runisle"
    guest_helper = "/opt/runisle/bin/runisle-workspace"
    guest_marker = "/opt/runisle/share/build"
    with TemporaryDirectory(prefix="runisle-template-") as directory:
        root = Path(directory)
        fd = os.open(helper, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
        with os.fdopen(fd, "rb") as source:
            info = os.fstat(source.fileno())
            if not stat.S_ISREG(info.st_mode) or not 0 < info.st_size <= 64 * MANIFEST_MAX:
                raise ValueError("The Workspace helper must be a bounded regular file")
            payload = source.read(info.st_size + 1)
            if len(payload) != info.st_size or not payload.startswith(b"\x7fELF"):
                raise ValueError("The Workspace helper must be a Linux ELF binary")
        write_new(root / "runisle-workspace", payload)
        helper_sha = hashlib.sha256(payload).hexdigest()
        marker = (json.dumps({"base_build": base_build, "workspace_helper_sha256": helper_sha},
                             separators=(",", ":"), sort_keys=True) + "\n").encode()
        write_new(root / "build", marker)
        template = client.Template(file_context_path=root).from_template(base_build).run_cmd([
            "id runisle >/dev/null 2>&1 || useradd --create-home --shell /bin/bash runisle",
            "install -d -m 0755 -o root -g root /opt/runisle /opt/runisle/bin /opt/runisle/share",
            "install -d -m 0755 -o runisle -g runisle /workspace",
        ], user="root").copy("runisle-workspace", guest_helper, user="root", mode=0o755).copy(
            "build", guest_marker, user="root", mode=0o444,
        )
        try:
            build = client.Template.build(template, alias=name, cpu_count=2, memory_mb=512,
                                          on_build_logs=lambda entry: print(str(entry).replace(key, "[redacted]"), file=sys.stderr))
            build_ref = f"{build.template_id}:{build.build_id}"
            sandbox = client.Sandbox.create(build_ref, timeout=120, secure=True, allow_internet_access=False,
                                            network={"allow_public_traffic": False})
            try:
                checks = sandbox.commands.run(
                    "test $(id -u) -ne 0 && test -w /workspace && "
                    "test ! -w /opt && test ! -w /opt/runisle && "
                    "test ! -w /opt/runisle/bin && test ! -w /opt/runisle/share && "
                    "test -x /opt/runisle/bin/runisle-workspace && "
                    "test ! -w /opt/runisle/bin/runisle-workspace && test ! -w /opt/runisle/share/build && "
                    "sha256sum /opt/runisle/bin/runisle-workspace",
                    user=guest_user, cwd="/workspace", timeout=10,
                )
                if (checks.exit_code != 0 or checks.stdout.split()[:1] != [helper_sha]
                        or bytes(sandbox.files.read(guest_marker, format="bytes", user=guest_user)) != marker):
                    raise ValueError("Guest build marker, permissions or helper hash mismatch")
            finally:
                if not sandbox.kill():
                    raise ValueError("The template verification Sandbox could not be terminated")
        except Exception as error:
            raise ValueError(f"{type(error).__name__}: {str(error).replace(key, '[redacted]')}") from None
    print(json.dumps({"build_ref": build_ref, "marker_sha256": hashlib.sha256(marker).hexdigest(),
                      "workspace_helper_sha256": helper_sha, "guest_user": guest_user}))


def main():
    parser = argparse.ArgumentParser(description="Stage the pinned E2B Embed release and check its deployment")
    commands = parser.add_subparsers(dest="command", required=True)
    for name in ("stage", "check", "preflight", "start"):
        command = commands.add_parser(name)
        command.add_argument("directory", type=Path)
        if name == "start":
            command.add_argument("--isolated-host", action="store_true", required=True,
                                 help="confirm this is an authorized dedicated host with private Embed ports")
    command = commands.add_parser("probe")
    command.add_argument("api_origin")
    command.add_argument("team_id")
    command.add_argument("key_file", type=Path)
    command = commands.add_parser("build-template")
    command.add_argument("base_build")
    command.add_argument("name")
    command.add_argument("workspace_helper", type=Path)
    command.add_argument("key_file", type=Path)
    args = parser.parse_args()
    if args.command == "probe":
        probe(args.api_origin, args.team_id, args.key_file)
        return
    lock = json.loads(LOCK_FILE.read_text())["e2b_runtime"]
    if args.command == "build-template":
        build_template(args.base_build, args.name, args.workspace_helper, args.key_file, lock)
        return
    directory = args.directory.absolute()
    if args.command == "stage":
        stage(directory, lock)
    elif args.command == "check":
        check(directory, lock)
        print("Pinned E2B Embed Compose configuration verified")
    elif args.command == "preflight":
        preflight(directory, lock)
        print("E2B Embed host preflight passed")
    else:
        start(directory, lock)


if __name__ == "__main__":
    try:
        main()
    except PackageNotFoundError:
        sys.exit("e2b-embed: install the Python E2B SDK version in versions.lock.json")
    except (OSError, ValueError, http.client.HTTPException, subprocess.SubprocessError) as error:
        sys.exit(f"e2b-embed: {error}")
