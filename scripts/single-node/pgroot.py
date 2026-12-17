"""Extract the pinned PostgreSQL root from a verified local Docker OCI archive."""
import copy
import hashlib
import importlib.util
import json
import re
import sys
import tarfile
from pathlib import Path, PurePosixPath

SPEC = importlib.util.spec_from_file_location("offline", Path(__file__).resolve().parents[1] / "offline-images.py")
offline = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(offline)
require = offline.require


def build(source, digest, target):
    require(re.fullmatch("[0-9a-f]{64}", digest) and source.is_file() and not source.is_symlink(),
            "Specify the trusted SHA-256 and regular archive.")
    pinned = offline.POSTGRES[offline.pinned()[0]]
    with source.open("rb") as archive:
        require(hashlib.file_digest(archive, "sha256").hexdigest() == digest, "Offline archive SHA-256 mismatch.")
        archive.seek(0)
        with tarfile.open(fileobj=archive, mode="r:") as bundle:
            files = {item.name: item for item in bundle}
            require(len(files) == len(bundle.getmembers()) and all(x.isfile() or x.isdir() for x in files.values()),
                    "Ambiguous Docker save archive.")
            records = json.load(bundle.extractfile("manifest.json"))
            [pg] = [row for row in records if row["Config"] == offline.blob_name(pinned)]
            body = bundle.extractfile(pg["Config"]).read(2 << 20)
            require("sha256:" + hashlib.sha256(body).hexdigest() == pinned, "Incorrect PostgreSQL config.")
            meta = json.loads(body)
            require(meta["os"] == "linux" and meta["architecture"] == "amd64" and meta["rootfs"]["type"] == "layers",
                    "PostgreSQL must be the locked Linux amd64 image.")
            ids = meta["rootfs"]["diff_ids"]
            require(ids and [offline.blob_name(d) for d in ids] == pg["Layers"], "Unexpected PostgreSQL layer order.")
            entries = {}
            for name, expected in zip(pg["Layers"], ids, strict=True):
                with bundle.extractfile(name) as stream:
                    require("sha256:" + hashlib.file_digest(stream, "sha256").hexdigest() == expected,
                            "Invalid PostgreSQL layer digest.")
                # Keep each layer open until hard links are resolved.
                layer = tarfile.open(fileobj=bundle.extractfile(name), mode="r:")
                for item in layer:
                    path = PurePosixPath(item.name)
                    require(not path.is_absolute() and ".." not in path.parts and not path.name.startswith(".wh."),
                            "Unsafe path or unsupported whiteout.")
                    if not path.parts or path.parts[0] not in (
                            "usr", "lib", "bin", "sbin", "etc", "var", "opt", "tmp", "dev", "proc", "sys", "run"):
                        continue
                    require(item.isfile() or item.isdir() or item.issym() or item.islnk(), "Unexpected special file.")
                    entries[str(path)] = (item, layer)
            write_root(entries, target)


def write_root(entries, target):
    required = ["etc/passwd"] + ["usr/local/bin/" + s for s in (
        "postgres", "initdb", "psql", "pg_controldata", "pg_isready")]
    require(all(entries[path][0].isfile() for path in required), "Missing PostgreSQL tool.")
    item, layer = entries["etc/passwd"]
    accounts = layer.extractfile(item).read().decode().splitlines()
    require([x.split(":")[2:4] for x in accounts if x.startswith("postgres:")] == [["70", "70"]],
            "Incorrect database user.")
    with tarfile.open(target, "x:gz", compresslevel=2) as out:
        for name, (record, layer) in entries.items():
            require(all(entries[str(p)][0].isdir() for p in PurePosixPath(name).parents if str(p) in entries),
                    "Non-directory archive ancestor.")
            item = copy.copy(record)
            item.uid = item.gid = 0
            item.uname = item.gname = ""
            item.mode &= 0o755
            item.pax_headers = {}
            item.name = name
            if item.islnk():
                data, layer = entries[item.linkname]
                require(data.isfile(), "Invalid archive link.")
                item.type, item.size, item.linkname = tarfile.REGTYPE, data.size, ""
            else:
                data = record
            out.addfile(item, layer.extractfile(data) if item.isfile() else None)


if __name__ == "__main__":
    build(Path(sys.argv[1]), sys.argv[2], Path(sys.argv[3]))
