"""Use pg_dump and the read-only object verifier on one exported snapshot."""
from datetime import datetime
from pathlib import Path
import re
import subprocess
import sys


def backup(destination, compose):
    inventory = destination / "checkpoint-inventory.jsonl"
    with subprocess.Popen([*compose, "run", "--rm", "--no-deps", "-T", "--pull", "never",
                           "api", "snapshot-internal"], stdin=subprocess.PIPE, stdout=subprocess.PIPE) as writer:
        try:
            first = writer.stdout.readline(180).decode("ascii").strip().split()
            if len(first) != 2 or not re.fullmatch(r"[0-9A-F]{8}-[0-9A-F]{8}-[0-9]+", first[0]):
                raise SystemExit("Cannot establish a database snapshot.")
            point = datetime.fromisoformat(first[1])
            with inventory.open("xb") as output:
                for line in writer.stdout:
                    if line == b"inventory-ready\n":
                        break
                    if not line.startswith(b"{") or len(line) > 8192:
                        raise SystemExit("Unexpected inventory data.")
                    output.write(line)
                else:
                    raise SystemExit("Offline checkpoint verification failed.")
            with (destination / "database.dump").open("xb") as dump:
                subprocess.run([*compose, "exec", "-T", "--user", "postgres", "db", "pg_dump",
                                "--username=runisle", "--dbname=runisle", "--format=custom",
                                "--snapshot=" + first[0]], check=True, timeout=1800, stdout=dump)
            writer.stdin.write(b"1")
            writer.stdin.close()
            if writer.wait(timeout=30) != 0:
                raise SystemExit("Database snapshot could not be finalized.")
            (destination / ".point").write_text(point.isoformat(), encoding="ascii")
        finally:
            if not writer.stdin.closed:
                writer.stdin.close()


if __name__ == "__main__":
    backup(Path(sys.argv[1]), sys.argv[2:])
