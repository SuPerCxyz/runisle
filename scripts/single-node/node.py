#!/usr/bin/python3 -IB
"""Strict first install and boot identity checks for one local Rocky node."""
import hashlib
import json
import os
import re
import secrets
import stat
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
LOCK = "versions.lock.json"
DB = Path("/opt/runisle-postgres")
DATA = DB / "var/lib/postgresql/data"
STORAGE = Path("/var/lib/runisle")
NATIVE = Path("/var/lib/runisle-native")
ETC = Path("/etc/runisle")
ASSETS = Path("/opt/runisle")
WEB = Path("/opt/runisle-web")
FORM = Path("/usr/sbin/mke2fs")
BIND = ETC / "single-node.json"
HOST = ETC / "native-host.json"
CONTROL = Path("/usr/local/bin/runisle")
CONTENTS = {"runisle", "runisle-native-host", "guest-agent", "output-guest-agent", "image-init", "firecracker", "jailer", "vmlinux",
            "marker", "root.ext4", "work.ext4", "web/index.html", "pg-root.tar.gz", LOCK}


def require(test, reason):
    if not test:
        raise ValueError(reason)


def out(*args):
    return subprocess.check_output(args, text=True, timeout=20, stderr=subprocess.DEVNULL).strip()


def supported_release(release):
    return bool(re.match(r"Rocky Linux release 10\.[23](?: |$)", release))


def supported_disk(parent):
    return "/virtual/" not in str(parent) and bool(re.fullmatch(r"(?:vd|sd)[a-z]+", parent.name))


def digest(path):
    with path.open("rb") as src:
        return hashlib.file_digest(src, "sha256").hexdigest()


def checked(path, owner, mode=None, directory=False):
    meta = path.lstat()
    require((stat.S_ISDIR(meta.st_mode) if directory else stat.S_ISREG(meta.st_mode) and meta.st_nlink == 1)
            and meta.st_uid == owner and (mode is None or stat.S_IMODE(meta.st_mode) == mode)
            and not meta.st_mode & 0o7022, f"Unsafe owner, permissions, link or type for {path}.")
    return meta


def secure_location(path):
    for name in [*reversed(path.parents), path]:
        checked(name, 0, directory=True)


def check_bundle(folder, pin=None):
    require(folder.is_absolute() and folder.resolve(strict=True) == folder, "Expected real absolute asset directory.")
    owner = os.getuid()
    checked(folder, owner, 0o700, directory=True)
    if owner == 0:
        secure_location(folder)
    checksums = folder / "SHA256SUMS"
    if pin is not None:
        checked(checksums, owner)
        require(re.fullmatch("[0-9a-f]{64}", pin) and digest(checksums) == pin, "Wrong bundle digest.")
    actual = {}
    for item in sorted(folder.rglob("*")):
        name = item.relative_to(folder).as_posix()
        if name in ("web", "web/assets"):
            checked(item, owner, directory=True)
        elif name != "SHA256SUMS":
            require(name in CONTENTS or re.fullmatch(r"web/assets/[A-Za-z0-9_.-]+\.(css|js)", name),
                    "Unexpected asset.")
            require(checked(item, owner).st_size > 0, "Empty asset.")
            actual[name] = digest(item)
    require(CONTENTS <= actual.keys() and any(k.endswith(".js") for k in actual), "Missing asset.")
    require(actual[LOCK] == digest(ROOT / LOCK), "Bundle and source versions differ.")
    locked = json.loads((ROOT / LOCK).read_bytes())["native_runtime"]
    for name in ("firecracker", "jailer", "vmlinux"):
        ref = "guest_kernel" if name == "vmlinux" else name
        require(actual[name] == locked[ref + "_sha256"], "Wrong Native asset.")
    body = "".join(f"{checksum}  {name}\n" for name, checksum in sorted(actual.items()))
    if pin is None:
        with checksums.open("x") as file:
            file.write(body)
    else:
        require(checksums.read_bytes() == body.encode(), "Files differ from the approved manifest.")
    print("bundle_sha256=" + digest(checksums))


def disk():
    require(os.geteuid() == 0 and os.uname().machine == "x86_64", "Requires root on the dedicated x86_64 node.")
    release = Path("/etc/rocky-release").read_text()
    require(supported_release(release), "Requires Rocky Linux 10.2 or 10.3.")
    root_device = Path("/").stat().st_dev
    fields = out("findmnt", "-n", "-o", "FSTYPE,UUID,MAJ:MIN,FSROOT", "--target", "/").split()
    require(len(fields) == 4 and fields[0] in ("xfs", "ext4") and fields[3] == "/"
            and re.fullmatch(r"[0-9a-fA-F-]{36}", fields[1])
            and fields[2] == f"{os.major(root_device)}:{os.minor(root_device)}", "Expected one local root filesystem.")
    dev = (Path("/sys/dev/block") / fields[2]).resolve(strict=True)
    parent = dev.parent if (dev / "partition").is_file() else dev
    require(supported_disk(parent)
            and (parent / "ro").read_text().strip() == "0" and not any((parent / "slaves").iterdir()),
            "Expected a writable direct virtio or SATA system disk.")
    # Do not allow a second data mount, even a bind mount of the same device.
    points = [Path(line.split()[4]) for line in Path("/proc/self/mountinfo").read_text().splitlines()]
    for path in (DB, STORAGE, NATIVE, ASSETS, ETC, WEB):
        require(not any(p != Path("/") and (p == path or p in path.parents or path in p.parents) for p in points),
                f"Nested mount at {path}.")
        secure_location(path.parent)
        require(path.parent.stat().st_dev == root_device, "Multiple devices.")
    space = os.statvfs('/')
    require(space.f_favail >= 4096 and space.f_bavail * space.f_frsize >= 512 << 20,
            'Insufficient disk or inode headroom to start this deployment.')
    return fields[1]


def check_formatter(path=FORM, owner=0):
    # The Rocky e2fsprogs RPM installs exactly four names for this inode.
    st = path.lstat()
    require(stat.S_ISREG(st.st_mode) and st.st_uid == owner and st.st_gid == os.getegid()
            and not st.st_mode & 0o7022 and os.access(path, os.X_OK), 'Invalid ext4 formatter.')
    if st.st_nlink != 1:
        aliases = [path.with_name(f'mkfs.ext{n}') for n in (2, 3, 4)]
        require(st.st_nlink == 4 and all(os.path.samestat(st, alias.lstat()) for alias in aliases),
                'Unexpected ext4 formatter link.')


def fresh():
    disk()
    for parent in (Path("/usr/local/bin"), Path("/usr/local/sbin"), Path("/etc/systemd/system")):
        secure_location(parent)
    for path in (DB, ASSETS, STORAGE, NATIVE, ETC, WEB, CONTROL, Path("/run/runisle-native"),
                 Path("/usr/local/bin/runisle-native-host"), Path("/sys/fs/cgroup/runisle-native"),
                 Path("/etc/systemd/system/runisle-native-host.service.d"),
                 *(Path("/usr/local/sbin") / f"runisle-{n}" for n in ("prepare", "identity", "node-check"))):
        require(not path.exists() and not path.is_symlink(), f"Refusing to replace {path}.")
    space = os.statvfs('/')
    require(space.f_bavail * space.f_frsize >= 10 << 30 and space.f_favail >= 65536,
            'Require 10 GiB available and 65536 free inodes.')
    require(os.cpu_count() >= 2 and os.sysconf("SC_PHYS_PAGES") * os.sysconf("SC_PAGE_SIZE") >= 3400 << 20,
            "Reserve two CPUs and 4 GiB of RAM.")
    for dev in ("/dev/kvm", "/dev/net/tun"):
        require(Path(dev).is_char_device(), f"Missing {dev}.")
    secure_location(FORM.parent)
    check_formatter()
    for name in ("pids", "memory", "cpu"):
        require(name in Path("/sys/fs/cgroup/cgroup.subtree_control").read_text().split(),
                f"Controller {name} is not delegated.")
    for port in (5432, 8080):
        require(not out("ss", "-H", "-ltn", "sport", "=", f":{port}"), "Installation port is occupied.")
    for name in ("cgroup", "api", "worker", "postgres", "native-host", "disk"):
        unit = f"runisle-{name}.service"
        require(out("systemctl", "show", "--property=LoadState", "--value", unit) == "not-found"
                and not any(os.path.lexists(base + unit + suffix) for base in ("/etc/systemd/system/", "/run/systemd/system/")
                            for suffix in ("", ".d")),
                f"Existing {unit}.")
    for key, number in (("ridb", 70), ("riapi", 1477)):
        for table in ("passwd", "group"):
            for who in (key, str(number)):
                ret = subprocess.run(["getent", table, who], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
                require(ret.returncode == 2, "Service identity is not available.")
    require(not occupied().intersection({70, 1477}), "Service identity is already in use.")


def occupied():
    used = set()
    for path in Path("/proc").glob("[0-9]*/status"):
        try:
            for line in path.read_text().splitlines():
                if line.startswith(("Uid:", "Gid:", "Groups:")):
                    used.update(map(int, line.split()[1:]))
        except (FileNotFoundError, ProcessLookupError):
            pass
    for name in ("/etc/passwd", "/etc/group"):
        used.update(int(row.split(":")[2]) for row in Path(name).read_text().splitlines())
    return used


def configure():
    def asset(name):
        return {"Path": str(ASSETS / name), "SHA256": digest(ASSETS / name)}

    used = occupied()
    uid = 1_000_000_000 + secrets.randbelow(950_000_000)
    require(not used.intersection({uid, uid + 1}), "Jailer identity collision.")
    for identity in (uid, uid + 1):
        for table in ('passwd', 'group'):
            result = subprocess.run(['getent', table, str(identity)], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            require(result.returncode == 2, 'Jailer slot belongs to a registered account.')
    cfg = dict(Root=str(NATIVE), Firecracker=asset("firecracker"), Jailer=asset("jailer"), Kernel=asset("vmlinux"),
               RootFS=asset("root.ext4"), Scratch=asset("work.ext4"), MarkerSHA256=asset("marker")["SHA256"],
               ParentCgroup="runisle-native", FirstUID=uid, FirstGID=uid, MaxVMs=100, MaxCPUCount=4, MaxMemoryMB=8192, MaxDiskMB=102400,
               GracefulStop=True, ResidentPause=True, FullSnapshot=True, Volumes=True)
    data = dict(Socket="/run/runisle-native/control.sock", ClientUID=1477, ClientGID=1477, Host=cfg)
    with HOST.open("x") as file:
        json.dump(data, file)


def facts():
    uuid = disk()
    for path, owner in ((DB, 0), (DATA, 70), (NATIVE, 0), (STORAGE, 1477), (STORAGE / "objects", 1477),
                        (ASSETS, 0), (WEB, 0), (ETC, 0)):
        checked(path, owner, directory=True)
        require(path.resolve(strict=True) == path and path.stat().st_dev == Path("/").stat().st_dev,
                "Invalid data root.")
    checked(HOST, 0, 0o600)
    checked(NATIVE / "host.id", 0, 0o600)
    checked(STORAGE / "db", 1477, 0o600)
    url = (STORAGE / 'db').read_bytes()
    require(re.fullmatch(rb'postgres://runisle:[a-f0-9]{66}@127\.0\.0\.1:5432/runisle\?sslmode=disable\n', url),
            'Expected one fixed local application database.')
    raw = out("chroot", "--userspec=70:70", str(DB), "/usr/local/bin/pg_controldata", "/var/lib/postgresql/data")
    ids = re.findall(r"^Database system identifier:\s*([0-9]+)$", raw, re.MULTILINE)
    require(len(ids) == 1, "Cannot verify database identity.")
    return dict(filesystem_uuid=uuid, connection=hashlib.sha256(url).hexdigest(), database=ids[0], host=digest(NATIVE / "host.id"), policy=digest(HOST),
                object_root=(STORAGE / "objects").stat().st_ino, native_root=NATIVE.stat().st_ino,
                database_root=DATA.stat().st_ino)


def bind():
    observed = facts()
    with BIND.open("x") as fh:
        json.dump(observed, fh)
        fh.flush()
        os.fsync(fh.fileno())


def check():
    checked(BIND, 0, 0o600)
    require(json.loads(BIND.read_bytes()) == facts(), "Storage binding changed. Stop and recover the original VM.")


if __name__ == "__main__":
    try:
        if Path(__file__).name == "runisle-node-check" and len(sys.argv) == 1:
            check()
        elif sys.argv[1] == "seal" and len(sys.argv) == 3:
            check_bundle(Path(sys.argv[2]))
        elif sys.argv[1] == "verify" and len(sys.argv) == 4:
            check_bundle(Path(sys.argv[2]), sys.argv[3])
        elif len(sys.argv) == 2:
            {"fresh": fresh, "bind": bind, "configure": configure, "check": check}[sys.argv[1]]()
        else:
            raise ValueError("Invalid invocation.")
    except (ValueError, OSError, KeyError, subprocess.SubprocessError) as error:
        sys.exit(str(error) if type(error) is ValueError else "Node verification failed: " + type(error).__name__)
