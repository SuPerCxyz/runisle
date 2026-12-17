#!/usr/bin/env python3
"""Exercise one disposable alias on the same isolated host as E2B Embed."""
import argparse
import hashlib
import http.client
import json
import os
from pathlib import Path
import re
import secrets
import stat
import subprocess
import sys
from urllib.parse import urlencode


BUILDER = Path(__file__).resolve().with_name("e2b-embed.py")
ORIGIN = "http://127.0.0.1:3000"
ALIAS = re.compile(r"runisle-test-[0-9a-f]{20}")
TEMPLATE = re.compile(r"[a-z0-9]{4,63}")
UUID = re.compile(r"[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}")
SHA = re.compile(r"[a-f0-9]{64}")


def require(ok):
    if not ok:
        raise ValueError("unexpected test resource identity, response or state")


def pinned(ref):
    template, build = ref.split(":")
    require(TEMPLATE.fullmatch(template) and UUID.fullmatch(build))
    return template, build


def read_bytes(path, maximum, private=True):
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    with os.fdopen(fd, "rb") as source:
        meta = os.fstat(fd)
        require(stat.S_ISREG(meta.st_mode) and 0 < meta.st_size <= maximum)
        if private:
            require(meta.st_nlink == 1 and meta.st_uid == os.geteuid() and not meta.st_mode & 0o077)
        raw = source.read(maximum + 1)
        require(len(raw) == meta.st_size)
        return raw


def record(path, data):
    # Dispatch markers remain even after a timeout. Never resend an ambiguous
    # build or deletion on a repeated invocation.
    raw = (json.dumps(data, sort_keys=True, separators=(",", ":")) + "\n").encode()
    with path.open("xb") as f:
        f.write(raw)
        f.flush()
        os.fsync(f.fileno())
    fd = os.open(path.parent, os.O_RDONLY | os.O_DIRECTORY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def digest(value):
    return hashlib.sha256(json.dumps(value, sort_keys=True, separators=(",", ":")).encode()).hexdigest()


class Embed:
    def __init__(self, credential):
        self.key = read_bytes(credential, 4096).strip()
        require(re.fullmatch(rb"[\x21-\x7e]+", self.key))

    def request(self, path, method="GET", expected=200):
        # No environment proxy or redirects. The team key stays in memory.
        conn = http.client.HTTPConnection("127.0.0.1", 3000, timeout=15)
        try:
            conn.request(method, path, headers={"X-API-Key": self.key})
            response = conn.getresponse()
            require(response.status == expected)
            if expected != 200:
                return None
            body = response.read(4 * 1024 * 1024 + 1)
            require(len(body) <= 4 * 1024 * 1024)
            return json.loads(body), response.getheader("x-next-token")
        finally:
            conn.close()

    def verify_alias(self, alias, expected=None):
        require(ALIAS.fullmatch(alias))
        result = self.request("/templates/aliases/" + alias, expected=200 if expected else 404)
        if expected:
            require(result[0]["templateID"] == expected and result[0]["public"] is False)

    def empty(self):
        sandboxes, more = self.request("/v2/sandboxes?limit=100")
        require(sandboxes == [] and not more)

    def inventory(self):
        records, cursor = {}, None
        for _ in range(8):
            path = "/v2/templates?limit=100"
            if cursor:
                path += "&" + urlencode({"nextToken": cursor})
            rows, cursor = self.request(path)
            require(isinstance(rows, list) and len(rows) <= 100)
            for row in rows:
                names = set(row.get("aliases") or [])
                names.update(name.rsplit("/", 1)[-1] for name in (row.get("names") or []))
                template = row["templateID"]
                require(template not in records)
                records[template] = [sorted(names), row["buildID"], row["buildStatus"], row["public"], row["buildCount"]]
            if not cursor:
                require(len(rows) < 100)
                return records
        raise ValueError("incomplete template inventory")

    def verify_owned(self, state, receipt, generation):
        alias = state["alias"]
        template, build = pinned(receipt["build_ref"])
        require(receipt["alias"] == alias and receipt["workspace_helper_sha256"] == state["helper_sha256"])
        self.verify_alias(alias, template)
        records = self.inventory()
        require(records.pop(template) == [[alias], build, "ready", False, generation])
        require(digest(records) == state["prior_sha256"])


def embed_command(*args):
    env = {"PATH": os.defpath, "LC_ALL": "C", "HOME": str(Path.home())}
    result = subprocess.run([sys.executable, "-I", str(BUILDER), *args], stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                            stderr=subprocess.DEVNULL, env=env, timeout=210)
    require(result.returncode == 0 and len(result.stdout) <= 4096)
    return result.stdout


def verified_receipt(directory, state, step, base):
    dispatched = json.loads(read_bytes(directory / (step + ".started"), 2048))
    require(dispatched == {"base": base, "alias": state["alias"]})
    receipt = json.loads(read_bytes(directory / (step + ".json"), 2048))
    require(receipt["guest_user"] == "runisle" and receipt["alias"] == state["alias"]
            and receipt["workspace_helper_sha256"] == state["helper_sha256"])
    marker = {"base_build": base, "workspace_helper_sha256": state["helper_sha256"]}
    raw = (json.dumps(marker, sort_keys=True, separators=(",", ":")) + "\n").encode()
    require(receipt["marker_sha256"] == hashlib.sha256(raw).hexdigest())
    return receipt


def build(args, client, state, step, prior):
    base = prior["build_ref"] if prior else state["base"]
    helper = read_bytes(args.helper, 64 << 20, private=False)
    require(hashlib.sha256(helper).hexdigest() == state["helper_sha256"])
    client.empty()
    record(args.state / (step + ".started"), {"base": base, "alias": state["alias"]})
    raw = embed_command("build-template", base, state["alias"], args.helper, args.key_file)
    response = json.loads(raw)
    require(set(response) == {"build_ref", "marker_sha256", "workspace_helper_sha256", "guest_user"})
    template, _ = pinned(response["build_ref"])
    require(response["workspace_helper_sha256"] == state["helper_sha256"] and response["guest_user"] == "runisle")
    marker = {"base_build": base, "workspace_helper_sha256": state["helper_sha256"]}
    expected = (json.dumps(marker, sort_keys=True, separators=(",", ":")) + "\n").encode()
    require(response["marker_sha256"] == hashlib.sha256(expected).hexdigest())
    if prior:
        require(template == pinned(base)[0] and response["build_ref"] != base)
    else:
        require(template != pinned(base)[0])
    receipt = {**response, "alias": state["alias"]}
    client.verify_owned(state, receipt, 2 if prior else 1)
    record(args.state / (step + ".json"), receipt)
    print("Verified private build", step.upper(), "marker_sha256", response["marker_sha256"])


def run(args):
    os.umask(0o077)
    require(UUID.fullmatch(args.team))
    require(all(path.absolute() == path.resolve() for path in (args.state, args.key_file)))
    if args.action == "create":
        require(SHA.fullmatch(args.helper_sha256))
        base, build_id = pinned(args.base_build)
        args.state.mkdir(mode=0o700)
    info = args.state.lstat()
    require(stat.S_ISDIR(info.st_mode) and info.st_uid == os.geteuid() and stat.S_IMODE(info.st_mode) == 0o700)
    client = Embed(args.key_file)
    embed_command("probe", ORIGIN, args.team, args.key_file)
    client.empty()
    if args.action == "create":
        alias = "runisle-test-" + secrets.token_hex(10)
        client.verify_alias(alias)
        records = client.inventory()
        require(all(alias not in row[0] for row in records.values()))
        require(records[base][1:3] == [build_id, "ready"])
        state = {"team": args.team, "alias": alias, "base": args.base_build, "helper_sha256": args.helper_sha256,
                 "prior_sha256": digest(records)}
        record(args.state / "trial.json", state)
        build(args, client, state, "a", None)
        return
    state = json.loads(read_bytes(args.state / "trial.json", 2048))
    require(state["team"] == args.team and ALIAS.fullmatch(state["alias"]) and SHA.fullmatch(state["prior_sha256"]))
    require(not os.path.lexists(args.state / "retire.started") and SHA.fullmatch(state["helper_sha256"]))
    first = verified_receipt(args.state, state, "a", state["base"])
    if args.action == "advance":
        client.verify_owned(state, first, 1)
        build(args, client, state, "b", first)
        return
    last = verified_receipt(args.state, state, "b", first["build_ref"])
    target, build_id = pinned(last["build_ref"])
    require(pinned(first["build_ref"])[0] == target and pinned(first["build_ref"])[1] != build_id)
    require(first["alias"] == state["alias"] and target != pinned(state["base"])[0])
    client.verify_owned(state, last, 2)
    client.empty()
    record(args.state / "retire.started", {"template_id": target, "build_count": 2})
    client.request("/templates/" + target, method="DELETE", expected=204)
    client.verify_alias(state["alias"])
    require(digest(client.inventory()) == state["prior_sha256"])
    client.empty()
    record(args.state / "retire.confirmed", {"template_id": target, "restored": True, "sandboxes": 0})
    print("Temporary template removed, prior inventory unchanged, zero active sandboxes.")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=("create", "advance", "retire"))
    parser.add_argument("state", type=Path, help="dedicated private receipt directory, absent before create")
    parser.add_argument("--team", required=True, help="dedicated team UUID")
    parser.add_argument("--key-file", required=True, type=Path, help="private team key on this host")
    parser.add_argument("--isolated-team", action="store_true", required=True, help="confirm exclusive use of this test team")
    parser.add_argument("--base-build", help="template ID and exact build UUID, for create")
    parser.add_argument("--helper", type=Path, help="trusted helper binary for create and advance")
    parser.add_argument("--helper-sha256", help="trusted digest for create")
    args = parser.parse_args()
    if args.action == "create" and not (args.base_build and args.helper_sha256 and args.helper):
        parser.error("create requires --base-build, --helper and --helper-sha256")
    if args.action == "advance" and not args.helper:
        parser.error("advance requires --helper")
    try:
        run(args)
    except Exception as exc:
        sys.exit(f"Alias trial stopped ({type(exc).__name__}). Keep private receipts, inspect the dedicated team and do not replay a dispatched mutation.")


if __name__ == "__main__":
    main()
