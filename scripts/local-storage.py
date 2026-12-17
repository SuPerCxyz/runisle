"""Pin one local deployment. Never create, adopt or repair a volume by name alone."""
import hashlib
import json
import os
from pathlib import Path
import re
from stat import S_ISDIR, S_ISREG
import subprocess
import sys


def require(ok):
    if not ok:
        raise SystemExit("Local storage identity or permissions changed. Stop and recover the original storage before starting.")


def private(path, directory, uid, gid=None):
    st = path.lstat()
    require((S_ISDIR(st.st_mode) if directory else S_ISREG(st.st_mode)) and
            st.st_uid == uid and (gid is None or st.st_gid == gid) and
            st.st_mode & 0o7777 == (0o700 if directory else 0o600) and
            (directory or st.st_nlink == 1))
    return [st.st_dev, st.st_ino]


def main(command):
    env = os.environ
    state = Path(env["RUNISLE_STATE_DIR"])
    owner = os.geteuid()
    uid, gid = int(env["RUNISLE_SERVICE_UID"]), int(env["RUNISLE_SERVICE_GID"])
    project = env["RUNISLE_PROJECT_NAME"]
    path = state / "local-storage.json"
    db = project + "_database"
    info = {"state": private(state, True, owner), "objects": private(state / "objects", True, uid, gid),
            "database_url": private(state / "secrets" / "database-url", False, uid),
            "project": project, "volume": db, "path_hash": env["RUNISLE_STATE_DIGEST"]}
    private(state / "settings", False, owner)
    private(state / "secrets", True, owner)
    private(state / "secrets" / "postgres-password", False, owner)
    settings = (state / "settings").read_text().splitlines()
    info["mode"] = settings[4] if len(settings) >= 5 else "legacy"
    if info["mode"] == "isolated-restore":
        held = state / "recovery-isolated"
        source = held if held.exists() else state / "recovery-released"
        private(source, False, owner)
        stamp = source.read_text()
        require(re.fullmatch(r"[a-f0-9]{64}\n", stamp))
        info["restore_sha256"] = stamp.strip()
        if source != held:
            released = state / "recovery-review.log"
            private(released, False, owner)
            require(re.fullmatch(r"[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z "
                                 + str(owner) + r" [a-f0-9]{64} " + stamp, released.read_text()))
    if command == "new":
        return
    if len(settings) == 6:
        disk = state / "single-disk.json"
        private(disk, False, owner)
        info["disk_sha256"] = hashlib.sha256(disk.read_bytes()).hexdigest()
    metadata = json.loads(subprocess.run(["docker", "volume", "inspect", db], capture_output=True,
                                         check=True, timeout=10).stdout)[0]
    labels = metadata["Labels"] or {}
    require(metadata["Name"] == db and metadata["Driver"] == "local" and not metadata.get("Options") and
            labels.get("com.docker.compose.project") == project and
            labels.get("com.docker.compose.volume") == "database")
    volume_path = labels.get("io.runisle.state-sha256")
    require(volume_path is None or volume_path == info["path_hash"])
    info["volume_created_at"] = metadata["CreatedAt"]
    info["volume_path_locked"] = volume_path is not None
    if command == "legacy":
        require(volume_path is None and len((state / "settings").read_text().splitlines()) == 4)
        return
    if command == "verify":
        private(path, False, owner)
        stored = json.loads(path.read_bytes())
        cluster = stored.pop("system_identifier")
        # A stable UUID + original inode was already checked for single-disk state.
        # The kernel may assign a new major:minor pair on the next boot.
        if len(settings) == 6:
            for name in ("state", "objects", "database_url"):
                require(stored[name][1] == info[name][1])
                stored[name][0] = info[name][0]
        require(stored == info and re.fullmatch(r"[1-9][0-9]{9,21}", cluster))
        print(cluster)
    elif command == "pin":
        cluster = sys.argv[2]
        require(re.fullmatch(r"[1-9][0-9]{9,21}", cluster))
        require(volume_path or env["RUNISLE_BOUND_CLUSTER"] == "legacy")
        with path.open("x") as output:
            json.dump({**info, "system_identifier": cluster}, output, sort_keys=True)
            output.flush()
            os.fsync(output.fileno())
    else:
        raise SystemExit(2)


if __name__ == "__main__":
    try:
        main(sys.argv[1])
    except (OSError, ValueError, AssertionError, KeyError, TypeError, IndexError, subprocess.SubprocessError):
        raise SystemExit("Missing or invalid local storage. Restore the original volume and private directories.") from None
