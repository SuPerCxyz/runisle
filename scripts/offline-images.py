#!/usr/bin/env python3
"""Transfer a trusted single-host build without relying on registry tags."""

import argparse
import hashlib
import importlib.util
import io
import json
import os
from pathlib import Path
import re
import shutil
import stat
import subprocess
import sys
import tarfile
import tempfile

ROOT = Path(__file__).resolve().parents[1]
FORMAT = "runisle-offline-v1"
LABEL = "io.runisle.build-input-sha256"
# Linux/amd64 config identity measured under the exact locked PG manifest.
# Reject a different lock until verified and recorded in a new release.
POSTGRES = {
    "postgres:17.12-alpine@sha256:cc4e2396139bef278ab10859a6c70354cdf388d845381a01ca0aadce12f104c0":
        "sha256:7ca836c067afa3803fd1bdfe759372265d0b1918a1cae475a16f4490034b3408",
}


def require(condition, message):
    if not condition:
        raise ValueError(message)


def pinned():
    lock = json.loads((ROOT / "versions.lock.json").read_bytes())
    pg = lock["control_plane"]["postgres_image"]
    require(pg in POSTGRES, "This PostgreSQL manifest has no verified offline config ID.")
    return pg, lock["build_environment"]


def digest(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def source_hash(context=None):
    # Mirror the source packager. Never send local state or generated files to Docker.
    spec = importlib.util.spec_from_file_location("package_source", ROOT / "scripts/package-source.py")
    pack = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(pack)
    signature = hashlib.sha256()
    for path in pack.source_files():
        rel = path.relative_to(ROOT)
        if rel.parts[0] not in {"cmd", "contracts", "frontend", "internal", "Dockerfile", ".dockerignore",
                               "versions.lock.json", "go.mod", "go.sum"}:
            continue
        require(path.resolve() == path and path.is_file() and path.stat().st_size <= 16 << 20, "Unsafe build input.")
        data = path.read_bytes()
        require(path.suffix == ".png" or not pack.SECRET.search(data), "Credential-like input. Stop before building.")
        mode = 0o755 if path.stat().st_mode & 0o111 else 0o644
        signature.update(f"{rel.as_posix()}\0{mode}\0{hashlib.sha256(data).hexdigest()}\n".encode())
        if context:
            target = context / rel
            target.parent.mkdir(mode=0o755, parents=True, exist_ok=True)
            target.write_bytes(data)
            target.chmod(mode)
    return signature.hexdigest()


def image(name):
    result = subprocess.run(["docker", "image", "inspect", name], timeout=20, check=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    metadata = json.loads(result.stdout)[0]
    require(metadata["Os"] == "linux" and metadata["Architecture"] == "amd64", "Expected Linux/amd64 images.")
    return metadata


def private_file(path):
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    stream = os.fdopen(fd, "rb")
    statinfo = os.fstat(fd)
    if not (stat.S_ISREG(statinfo.st_mode) and statinfo.st_nlink == 1 and statinfo.st_uid == os.getuid()
            and statinfo.st_mode & 0o077 == 0):
        stream.close()
        raise ValueError("Offline files must be private and unlinked.")
    return stream


def metadata(path, trusted=None):
    require(path.is_absolute() and path.resolve(strict=True) == path and path.name == "images.json",
            "Use an absolute unlinked images.json path.")
    for location in (path.parent, path):
        info = location.lstat()
        require(info.st_uid == os.getuid() and info.st_mode & 0o077 == 0, "The offline bundle must be private.")
    require(stat.S_ISREG(info.st_mode) and info.st_nlink == 1 and info.st_size < 8192, "Invalid offline metadata.")
    with private_file(path) as stream:
        raw = stream.read(8192)
    require(len(raw) < 8192 and (trusted is None or trusted == hashlib.sha256(raw).hexdigest()),
            "Verify images.json using the trusted digest from the build host.")
    data = json.loads(raw)
    pg, _ = pinned()
    require(data["format"] == FORMAT and data["source_sha256"] == source_hash() and
            data["postgres_ref"] == pg and data["postgres_id"] == POSTGRES[pg] and
            re.fullmatch(r"sha256:[0-9a-f]{64}", data["control_plane_id"]) and
            re.fullmatch(r"[0-9a-f]{64}", data["archive_sha256"]), "Wrong offline release, source or image pin.")
    return data


OCI = "application/vnd.oci.image."
HEX = r"sha256:[0-9a-f]{64}"


def blob_name(sha):
    require(re.fullmatch(HEX, sha), "Expected an immutable OCI blob.")
    return "blobs/sha256/" + sha[7:]


def archive_images(path, data):
    with private_file(path) as archive:
        return verified_images(archive, data)


def verified_images(archive, data):
    # Classic Docker saves by image ID can omit an untagged manifest from index.json.
    # Accept only a full one-to-one match against the two trusted config IDs,
    # the Docker manifest and every uncompressed layer in the saved archive.
    archive.seek(0)
    require(hashlib.file_digest(archive, "sha256").hexdigest() == data["archive_sha256"],
            "Offline archive digest mismatch.")
    archive.seek(0)
    with tarfile.open(fileobj=archive, mode="r:") as source:
        entries = {item.name: item for item in source}
        require(len(entries) == len(source.getmembers()) and all(
            (item.isfile() or item.isdir()) and not name.startswith("/") and ".." not in Path(name).parts
            for name, item in entries.items()), "Duplicate or invalid image archive entry.")

        def read(name):
            info = entries[name]
            require(info.isfile() and 0 < info.size <= 2 << 20, "Invalid image metadata.")
            return source.extractfile(info).read()

        def read_blob(descriptor):
            raw = read(blob_name(descriptor["digest"]))
            require(len(raw) == descriptor["size"] and "sha256:" + hashlib.sha256(raw).hexdigest() == descriptor["digest"],
                    "Wrong image metadata digest.")
            return json.loads(raw)

        configs = [data["control_plane_id"], data["postgres_id"]]
        require(len(set(configs)) == 2, "Duplicate image configuration.")
        records = json.loads(read("manifest.json"))
        require(len(records) == 2 and {r["Config"] for r in records} == {blob_name(key) for key in configs}
                and all(not r.get("RepoTags") for r in records), "Unexpected images in archive.")
        index = json.loads(read("index.json"))
        require(index["schemaVersion"] == 2 and index["mediaType"] == OCI + "index.v1+json" and
                len(index["manifests"]) in (1, 2), "Unexpected image index.")
        found = {}
        for name, info in entries.items():
            if not re.fullmatch("blobs/sha256/[0-9a-f]{64}", name) or not info.isfile() or info.size > 2 << 20:
                continue
            raw = read(name)
            if not raw.startswith(b"{") or b'"schemaVersion"' not in raw:
                continue
            manifest = json.loads(raw)
            if manifest.get("mediaType") != OCI + "manifest.v1+json":
                continue
            sha = "sha256:" + hashlib.sha256(raw).hexdigest()
            config = manifest["config"]
            require(manifest["schemaVersion"] == 2 and name == blob_name(sha) and
                    config["mediaType"] == OCI + "config.v1+json" and config["digest"] in configs and
                    config["digest"] not in found, "Ambiguous or invalid manifest.")
            payload = read_blob(config)
            require((payload["os"], payload["architecture"]) == ("linux", "amd64"), "Unsupported image platform.")
            if config["digest"] == configs[0]:
                require(payload["config"]["Labels"][LABEL] == data["source_sha256"], "Untrusted API build.")
            record = next(r for r in records if r["Config"] == blob_name(config["digest"]))
            layers = manifest["layers"]
            require(layers and payload["rootfs"]["type"] == "layers" and
                    [blob_name(layer["digest"]) for layer in layers] == record["Layers"] and
                    [layer["digest"] for layer in layers] == payload["rootfs"]["diff_ids"], "Image layers disagree.")
            for layer in layers:
                item = entries[blob_name(layer["digest"])]
                require(item.isfile() and item.size == layer["size"] and layer["mediaType"] == OCI + "layer.v1.tar",
                        "Invalid image layer descriptor.")
                with source.extractfile(item) as stream:
                    require("sha256:" + hashlib.file_digest(stream, "sha256").hexdigest() == layer["digest"],
                            "Wrong image layer digest.")
            found[config["digest"]] = dict(mediaType=manifest["mediaType"], digest=sha, size=len(raw))
        require(set(found) == set(configs) and all(item in found.values() for item in index["manifests"]) and
                len({d["digest"] for d in index["manifests"]}) == len(index["manifests"]),
                "Incomplete or ambiguous image archive.")
        return found, len(index["manifests"]) != len(found)


def verify(data, archive=None, aliases=None):
    selected = []
    for config in (data["control_plane_id"], data["postgres_id"]):
        expected = config
        try:
            actual = image(config)
        except subprocess.CalledProcessError:
            require(archive is not None, "Missing local image.")
            if aliases is None:
                aliases, _ = archive_images(archive, data)
            descriptor = aliases[config]
            expected = descriptor["digest"]
            actual = image(expected)
            require(all(actual["Descriptor"].get(k) == v for k, v in descriptor.items()),
                    "Loaded image manifest does not match its trusted archive.")
        require(actual["Id"] == expected, "Local image identity does not match.")
        if config == data["control_plane_id"]:
            require((actual["Config"].get("Labels") or {}).get(LABEL) == data["source_sha256"],
                    "Local image was built from different source.")
        selected.append(expected)
    return selected


def load_archive(archive, data):
    # Never reopen an untrusted path between verification and import. Docker consumes
    # the private, unlinked file that was checked, including any repaired OCI index.
    with tempfile.TemporaryFile(dir=archive.parent) as source, tempfile.TemporaryFile(dir=archive.parent) as fixed:
        with private_file(archive) as stream:
            shutil.copyfileobj(stream, source, length=1 << 20)
        images, missing = verified_images(source, data)
        if missing:
            index = json.dumps(dict(schemaVersion=2, mediaType=OCI + "index.v1+json",
                                    manifests=list(images.values())), separators=(",", ":")).encode()
            source.seek(0)
            with tarfile.open(fileobj=source, mode="r:") as old, tarfile.open(fileobj=fixed, mode="w:") as new:
                for item in old:
                    if item.name == "index.json":
                        item.size = len(index)
                        new.addfile(item, io.BytesIO(index))
                    else:
                        new.addfile(item, old.extractfile(item) if item.isfile() else None)
            fixed.seek(0)
            normalized = {**data, "archive_sha256": hashlib.file_digest(fixed, "sha256").hexdigest()}
            require(verified_images(fixed, normalized) == (images, False), "Image index repair failed.")
        checked = fixed if missing else source
        checked.seek(0)
        subprocess.run(["docker", "image", "load"], stdin=checked, check=True, timeout=300)
        return images


def prepare(directory):
    pg, build = pinned()
    require(image(pg)["Id"] == POSTGRES[pg], "Unexpected PostgreSQL image under the release pin.")
    directory.mkdir(mode=0o700)
    with tempfile.TemporaryDirectory(dir=directory) as temporary:
        context = Path(temporary) / "source"
        context.mkdir()
        source = source_hash(context)
        identity = Path(temporary) / "iid"
        args = ["docker", "build", "--iidfile", str(identity), "--label", LABEL+"="+source]
        for key, item in (("GO_IMAGE", "go_image"), ("NODE_IMAGE", "node_image"), ("BASE_IMAGE", "base_image"), ("PNPM_VERSION", "pnpm")):
            args += ["--build-arg", "RUNISLE_"+key+"="+build[item]]
        subprocess.run(args + [str(context)], check=True, timeout=1800)
        api = identity.read_text().strip()
    archive = directory / "images.tar"
    data = dict(format=FORMAT, source_sha256=source, control_plane_id=api, postgres_ref=pg, postgres_id=POSTGRES[pg])
    verify(data)
    subprocess.run(["docker", "image", "save", "--output", str(archive), api, POSTGRES[pg]], check=True, timeout=300)
    data["archive_sha256"] = digest(archive)
    archive_images(archive, data)
    path = directory / "images.json"
    path.write_text(json.dumps(data, sort_keys=True, indent=2) + "\n")
    (directory / "SHA256SUMS").write_text("".join(f"{digest(p)}  {p.name}\n" for p in (path, archive)))
    print("Trusted manifest SHA256", digest(path))


def main():
    os.umask(0o077)
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=("prepare", "load", "verify"))
    parser.add_argument("path", type=Path)
    parser.add_argument("--manifest-sha256")
    args = parser.parse_args()
    if args.action == "prepare":
        prepare(args.path.resolve())
        return
    if args.action == "load":
        path = args.path.absolute() / "images.json"
        require(args.manifest_sha256, "Provide the trusted manifest SHA-256.")
        data = metadata(path, args.manifest_sha256)
        archive = path.parent / "images.tar"
        print(*verify(data, archive, load_archive(archive, data)))
    else:
        print(*verify(metadata(args.path), args.path.parent / "images.tar"))


if __name__ == "__main__":
    try:
        main()
    except (OSError, ValueError, KeyError, TypeError, IndexError, AttributeError, tarfile.TarError, subprocess.SubprocessError) as err:
        sys.exit("Offline image verification failed. " + (str(err) if isinstance(err, ValueError) and not isinstance(err, json.JSONDecodeError) else "Check the source, private bundle and local Docker images."))
