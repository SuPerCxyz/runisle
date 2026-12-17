"""Test only. Rehearse the actual API with isolated metadata, never run a VM or worker."""

import os, sys, tempfile, subprocess
from pathlib import Path


def run():
    script = Path(__file__).resolve().with_suffix(".sh")
    with tempfile.TemporaryDirectory(prefix="ri-console-", dir="/tmp") as root:
        return subprocess.call(
            ["bash", str(script), "--disposable", *sys.argv[2:]],
            env=dict(os.environ, CONSOLE_TEST_ROOT=root),
        )


def provider():
    import http.server, secrets, hmac
    from urllib.parse import urlsplit

    key = secrets.token_hex(32)
    with open("mock-key", "x") as f:
        f.write(key)
    class Handler(http.server.BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass

        def do_GET(self):
            if urlsplit(
                self.path
            ).path != "/teams/73b410aa-d03f-4490-9c68-a194843abfc8/metrics" or not hmac.compare_digest(
                self.headers.get("X-API-Key", ""), key
            ):
                return self.send_error(403)
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", "2")
            self.end_headers()
            self.wfile.write(b"[]")

    with http.server.HTTPServer(("127.0.0.1", 0), Handler) as httpd:
        with open("metrics", "x") as f:
            f.write("http://127.0.0.1:" + str(httpd.server_port))
        httpd.serve_forever()


def seed():
    import json, http.client, secrets

    def api(path, body=None, expected=200, version=None):
        headers = {"Authorization": "Bearer " + key}
        if body is not None:
            headers.update(
                {
                    "Idempotency-Key": secrets.token_hex(18),
                    "Content-Type": "application/json",
                }
            )
        if version:
            headers["If-Match"] = '"' + str(version) + '"'
        c = http.client.HTTPConnection("127.0.0.1", 18970, timeout=8)
        c.request(
            "GET" if body is None else "POST",
            "/api/v1" + path,
            None if body is None else json.dumps(body),
            headers,
        )
        r = c.getresponse()
        result = json.loads(r.read())
        c.close()
        if r.status != expected:
            print(
                "unexpected response", path.split("/")[1], r.status, result.get("code")
            )
            raise SystemExit(1)
        return result

    with open("key.json") as f:
        key = json.load(f)["token"]
    p = api("/projects", dict(name="Release validation"), 201)
    pid = p["project_id"]
    ws = api(
        "/workspaces",
        dict(
            name="Source",
            project_id=pid,
            base_revision=p["project_revision_manifest_id"],
        ),
        201,
    )
    wi = ws["workspace_id"]
    cp = api(
        "/workspaces/" + wi + "/checkpoints",
        dict(target_durability="host_local"),
        201,
        1,
    )
    assert (
        api("/workspaces/" + wi + "/storage?checkpoint_id=" + cp["checkpoint_id"])[
            "recovery_state"
        ]
        == "verified"
    )
    spec = dict(
        selection=dict(mode="pinned_template", template_revision_id="template-1"),
        runtime_instance_ids=["fixture-studio"],
        platform=dict(os="linux", architecture="amd64"),
        tool_requirements=[],
        required_capabilities=[],
        secret_refs=[],
        resource_limits=dict(vcpu=1, memory_mb=512),
        package_install_policy="allow_declared",
        fallback_policy="none",
        working_directory=".",
    )
    profile = api("/environment-profiles", dict(name="Release profile", spec=spec), 201)
    image = api("/image-catalog/template-1")
    queued = api(
        "/sandboxes",
        dict(name="Pending example", project_id=pid, template_id="template-1"),
        202,
    )
    ids = dict(
        project=pid,
        profile=profile["profile_id"],
        image="template-1",
        sandbox=queued["resource_id"],
        operation=queued["operation_id"],
    )
    for path, k in [
        ("/sandboxes", "sandbox"),
        ("/operations", "operation"),
        ("/environment-profiles", "profile"),
    ]:
        api(path + "/" + ids[k])
    with open("ids.json", "x") as f:
        json.dump(ids, f)
    print(
        "verified real project, workspace, checkpoint, image and profile; isolated provider, queued sandbox only"
    )


if __name__ == "__main__":
    os.umask(0o077)
    mode = sys.argv[1] if len(sys.argv) > 1 else ""
    if mode == "run" and len(sys.argv) == 4:
        sys.exit(run())
    if (
        mode not in ("provider", "seed")
        or Path.cwd() != Path(os.environ["CONSOLE_TEST_ROOT"]) / "fixture"
    ):
        raise SystemExit(
            "Use console-fixture.sh --disposable with a local test binary and static directory."
        )
    provider() if mode == "provider" else seed()
