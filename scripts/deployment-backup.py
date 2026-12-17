"""Create and validate an offline RunIsle control plane backup manifest."""

from datetime import datetime, timezone
from hashlib import file_digest
from itertools import chain
import json
import os
from pathlib import Path, PurePosixPath
from shutil import copyfileobj
from stat import S_ISREG
import sys
import tarfile
from tempfile import TemporaryDirectory


FORMAT = "runisle-control-plane-v1"
PAYLOADS = ("database.dump", "objects.tar")
INVENTORY = "checkpoint-inventory.jsonl"


def checksums(backup: Path) -> dict[str, str]:
    result = {}
    for name in (*PAYLOADS, INVENTORY):
        if name == INVENTORY and not (backup / name).exists():
            continue
        payload = backup / name
        if payload.is_symlink() or not payload.is_file() or payload.stat().st_size == 0:
            raise ValueError(f"Missing or invalid backup file: {name}")
        with payload.open("rb") as source:
            result[name] = file_digest(source, "sha256").hexdigest()
    return result


def manifest(backup: Path, postgres_image: str) -> None:
    record = {
        "format": FORMAT,
        "created_at": datetime.now(timezone.utc).isoformat(),
        "postgres_image": postgres_image,
        "sha256": checksums(backup),
    }
    stamp = backup / ".point"
    if stamp.is_file():
        record["database_snapshot_at"] = datetime.fromisoformat(stamp.read_text()).isoformat()
        stamp.unlink()
    (backup / "backup.json").write_text(json.dumps(record, indent=2) + "\n", encoding="utf-8")


def verify(backup: Path, postgres_image: str) -> None:
    record = backup / "backup.json"
    if record.is_symlink() or not record.is_file() or record.stat().st_size > 8192:
        raise ValueError("Invalid backup manifest file.")
    metadata = json.loads(record.read_text(encoding="utf-8"))
    if not isinstance(metadata, dict) or metadata.get("format") != FORMAT or metadata.get("postgres_image") != postgres_image:
        raise ValueError("The backup format or locked PostgreSQL image differs from this deployment.")
    if metadata.get("sha256") != checksums(backup):
        raise ValueError("The database or object archive checksum differs from the backup manifest.")


def stage_restore(backup: Path, stage: Path, postgres_image: str) -> None:
    directory = os.open(backup, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        for name in ("backup.json", *PAYLOADS, INVENTORY):
            if name == INVENTORY and not (backup / name).exists():
                continue
            fd = os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=directory)
            with os.fdopen(fd, "rb") as source:
                info = os.fstat(source.fileno())
                if not S_ISREG(info.st_mode) or info.st_size == 0:
                    raise ValueError(f"Missing or invalid backup file: {name}")
                with (stage / name).open("xb") as target:
                    if name == "backup.json":
                        data = source.read(8193)
                        if len(data) > 8192:
                            raise ValueError("Invalid backup manifest file.")
                        target.write(data)
                    else:
                        copyfileobj(source, target, length=1024 * 1024)
    finally:
        os.close(directory)
    verify(stage, postgres_image)


def unpack(backup: Path, state: Path, uid: int, gid: int) -> None:
    destination = state / "objects"
    if destination.is_symlink() or not destination.is_dir() or any(destination.iterdir()):
        raise ValueError("Restore requires an empty object directory.")
    with TemporaryDirectory(dir=state, prefix=".restoring-") as staging, tarfile.open(backup / "objects.tar", "r:") as archive:
        seen: set[PurePosixPath] = set()
        for item in archive:
            name = PurePosixPath(item.name)
            if (
                not name.parts or name.parts[0] != "objects" or ".." in name.parts
                or name in seen or not (item.isdir() or item.isreg())
            ):
                raise ValueError("The object archive contains an invalid entry.")
            if name == PurePosixPath("objects") and not item.isdir():
                raise ValueError("The object archive root must be a directory.")
            seen.add(name)
            archive.extract(item, staging, set_attrs=False, filter="data")
        if PurePosixPath("objects") not in seen:
            raise ValueError("The object archive is missing its root.")
        root = Path(staging) / "objects"
        for item in chain([root], root.rglob("*")):
            item.chmod(0o700 if item.is_dir() else 0o600)
            if os.geteuid() == 0:
                os.chown(item, uid, gid)
        root.rename(destination)


def main() -> None:
    command, directory, *args = sys.argv[1:]
    backup = Path(directory)
    if command == "manifest" and len(args) == 1:
        manifest(backup, args[0])
    elif command == "verify" and len(args) == 1:
        verify(backup, args[0])
    elif command == "stage-restore" and len(args) == 2:
        stage_restore(backup, Path(args[0]), args[1])
    elif command == "unpack" and len(args) == 3:
        unpack(backup, Path(args[0]), int(args[1]), int(args[2]))
    else:
        raise ValueError("Invalid backup command.")


if __name__ == "__main__":
    try:
        main()
    except (OSError, ValueError, tarfile.TarError) as error:
        sys.exit(str(error))
