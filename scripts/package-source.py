#!/usr/bin/env python3
"""Create a source and evidence archive with an internal SHA-256 manifest."""

import argparse
import hashlib
import re
import stat
import subprocess
import sys
from datetime import datetime, timedelta
from pathlib import Path
from zipfile import ZIP_DEFLATED, ZipFile, ZipInfo


ROOT = Path(__file__).resolve().parent.parent
ROOT_FILES = (
    "scripts/single-node/mcp-debug-control",
    ".agents/skills/.openspec-target", ".dockerignore", "AGENTS.md", "CHANGELOG.md", "CHECKSUMS.sha256", "Dockerfile",
    "ENVIRONMENT_REPORT.md", "MASTER_PROMPT.md", "PACKAGE_VALIDATION.md", "README.md",
    "compose.yaml", "go.mod", "go.sum", "versions.lock.json",
    "frontend/.gitignore", "frontend/LICENSE.shadcn.md", "frontend/LICENSE.xterm.txt",
    "frontend/LICENSE.xterm-addon-fit.txt", "frontend/NOTICE.md",
    "frontend/LICENSE.shadcn-admin.txt", "frontend/LICENSE.inter.txt", "frontend/LICENSE.manrope.txt",
    "frontend/index.html", "frontend/package.json", "frontend/playwright.config.ts",
    "frontend/pnpm-lock.yaml", "frontend/tsconfig.json", "frontend/vite.config.ts",
)
DIRECTORIES = (
    ".agents/skills", "checklists", "cmd", "contracts", "deploy", "docs", "examples",
    "frontend/src", "frontend/tests", "internal", "openspec", "reports", "scripts",
)
FILE_TYPES = {
    ".cjs", ".css", ".csv", ".example", ".gitkeep", ".go", ".json", ".md", ".png", ".py",
    ".service", ".sh", ".sql", ".svg", ".ts", ".tsx", ".txt", ".yaml", ".yml",
}
MANIFEST = "DELIVERY_SHA256SUMS"
SECRET = re.compile(
    rb"-----BEGIN (?:[A-Z0-9]+ )?PRIVATE KEY-----"
    rb"|(?<![a-z0-9_])e2b_[a-zA-Z0-9]{30,}"
    rb"|(?<![a-z0-9_])runisle_[a-zA-Z2-7]{52}(?![a-zA-Z2-7])"
    rb"|(?<![a-z0-9_])(?:ghp|gho|ghs|ghu)_[a-zA-Z0-9]{36}(?![a-zA-Z0-9])"
)


# These three reviewed sources contain only an OpenSSH format delimiter in
# validators or a synthetic marker test. Changed files require fresh review.
FORMAT_ONLY = {
    "frontend/src/pages/settings/repository-dialog.tsx": "b9afc3c3ca0b26f3284a86b751ffcaf7e460aba664709cd5f53d966b9abf617b",
    "frontend/tests/repository-access-local.cjs": "d76978cfef5503f4db88756ce39d3e333c1a8e7473af1e9cdce1f16cb96241b0",
    "internal/repobroker/target.go": "972244ea9e6b2dd73d693df13888475a084fae647c1c1937ac2a87bd36cf5dee",
}


def contains_secret(name, data):
    if not SECRET.search(data):
        return False
    if FORMAT_ONLY.get(name) != hashlib.sha256(data).hexdigest():
        return True
    return SECRET.findall(data) != [b"-" * 5 + b"BEGIN OPENSSH PRIVATE KEY-----"]


def source_files():
    files = {ROOT / name for name in ROOT_FILES}
    for directory in DIRECTORIES:
        files.update(
            path for path in (ROOT / directory).rglob("*")
            if (path.name == ".gitkeep" or path.suffix in FILE_TYPES) and (path.is_file() or path.is_symlink())
            and not any(part in {"__pycache__", "node_modules", "dist", "test-results", "playwright-report", ".git"}
                        for part in path.relative_to(ROOT).parts)
        )
    # OpenAPI is generated from the routes in this exact source tree.
    files.discard(ROOT / "contracts/openapi.json")
    # Only include reviewed fixture screenshots linked by the current and baseline reports.
    return sorted(path for path in files if path.suffix != ".png" or
                  not path.is_relative_to(ROOT / "reports") or
                  (path.parent == ROOT / "reports/assets/v4-0065" and
                   path.name in {"login.png", "login-mobile.png", "overview.png"}) or
                  (path.parent == ROOT / "reports/assets/v4-0065.1" and
                   path.name in {"login.png", "login-mobile.png", "overview.png", "projects.png",
                                 "project-detail.png", "member-dialog.png", "navigation-mobile.png"}) or
                  (path.parent == ROOT / "reports/assets/v4-0073" and
                   path.name in {"snapshots-1440.png", "snapshots-390.png", "lifecycle-1440.png",
                                 "lifecycle-390.png", "policy-1440.png", "policy-390.png"}) or
                  (path.parent == ROOT / "reports/assets/v4-0074" and
                   path.name in {"reclaim-confirm.png", "mock-reclaim-1440.png", "mock-reclaim-390.png",
                                 "mock-reclaimed-1440.png", "mock-reclaimed-390.png",
                                 "mock-sandboxes-zh-1440.png", "mock-sandboxes-zh-390.png",
                                 "mock-snapshots-1440.png", "mock-snapshots-390.png"}) or
                  (path.parent == ROOT / "reports/assets/v4-0071" and
                   path.name in {"settings-profile-saved.png", "settings-create-defaults.png", "settings-plan-mobile.png"}) or
                  (path.parent == ROOT / "reports/assets/v4-0070" and
                   path.name in {"settings-plan-mobile.png", "settings-removefile-applied.png"}) or
                  (path.parent == ROOT / "reports/assets/v4-0069" and
                   path.name in {"idle-defaults.png", "idle-running.png", "idle-edit-mobile.png", "idle-stopped-mobile.png", "idle-deleted.png"}) or
                  (path.parent == ROOT / "reports/assets/v4-0068" and
                   path.name in {"artifacts-desktop.png", "artifacts-mobile.png", "artifacts-detail.png", "artifacts-empty.png"}) or
                  (path.parent == ROOT / "reports/assets/v4-0067" and
                   path.name in {"catalog.png", "delete-blocked.png", "delete-mobile.png", "delete-complete.png"}) or
                  (path.parent == ROOT / "reports/assets/v4-0066" and
                   path.name in {"vm-import.png", "vm-attributes-dark-mobile.png",
                                 "vm-match.png", "vm-rollback.png"}) or
                  (path.parent == ROOT / "reports/assets/v4-0066.2" and
                   path.name in {"import-desktop.png", "import-mobile.png", "import-sources.png",
                                 "import-example.png", "vm-declarations.png", "vm-match.png"}) or
                  (path.parent == ROOT / "reports/assets/v4-0066.1" and
                   path.name in {"kernel-full-selection.png", "kernel-full-paused.png",
                                 "kernel-clean-verified.png", "kernel-dirty-failed.png",
                                 "kernel-identity-failed.png", "kernel-platform-verified.png",
                                 "kernel-derive-published.png", "kernel-small-selection.png",
                                 "kernel-small-paused.png", "kernel-small-failed.png"}))


def entry_time(data):
    # An identical ZIP epoch can make BuildKit reuse an older, same-size
    # source file. Use deterministic, two-second DOS times in 1982–2023.
    start = datetime(1982, 1, 1)
    slots = (datetime(2024, 1, 1) - start) // timedelta(seconds=2)
    offset = int.from_bytes(hashlib.sha256(data).digest()[:8], "big") % slots
    return (start + timedelta(seconds=2 * offset)).timetuple()[:6]


def write_entry(archive, name, data, executable=False):
    info = ZipInfo(f"{ROOT.name}/{name}", date_time=entry_time(data))
    info.create_system = 3
    info.external_attr = (stat.S_IFREG | (0o755 if executable else 0o644)) << 16
    info.compress_type = ZIP_DEFLATED
    archive.writestr(info, data, compresslevel=9)


def write_package(destination):
    paths = source_files()
    api = subprocess.run(
        ["go", "run", "-buildvcs=false", "./cmd/runisle", "openapi"],
        cwd=ROOT, check=True, stdout=subprocess.PIPE,
    ).stdout
    with destination.open("x+b") as target:
        try:
            with ZipFile(target, "w") as archive:
                checksums = []
                for path in paths:
                    name = path.relative_to(ROOT).as_posix()
                    if any(char in name for char in ("\r", "\n", "\\")) or path.is_symlink() or not path.is_file() or path.resolve() != path:
                        raise ValueError(f"A source file must be a regular file inside the project: {name}")
                    if path.stat().st_size > 16 << 20:
                        raise ValueError(f"A source file exceeds the archive limit: {name}")
                    data = path.read_bytes()
                    if path.suffix not in {".png"} and contains_secret(name, data):
                        raise ValueError(f"The archive contains a credential pattern in {name}")
                    checksums.append(f"{hashlib.sha256(data).hexdigest()}  {name}\n")
                    write_entry(archive, name, data, bool(path.stat().st_mode & 0o111))
                write_entry(archive, "contracts/openapi.json", api)
                checksums.append(f"{hashlib.sha256(api).hexdigest()}  contracts/openapi.json\n")
                write_entry(archive, MANIFEST, "".join(checksums).encode())
            target.seek(0)
            with ZipFile(target) as archive:
                if archive.testzip() is not None:
                    raise ValueError("The generated archive failed its ZIP integrity check")
                for line in archive.read(f"{ROOT.name}/{MANIFEST}").decode().splitlines():
                    expected, name = line.split("  ", 1)
                    if hashlib.sha256(archive.read(f"{ROOT.name}/{name}")).hexdigest() != expected:
                        raise ValueError(f"The generated archive checksum differs for {name}")
        except BaseException:
            destination.unlink()
            raise
    return len(paths) + 1


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("archive", type=Path)
    args = parser.parse_args()
    destination = args.archive.absolute()
    if destination.suffix != ".zip":
        parser.error("the output path must have a .zip extension")
    if destination.resolve().is_relative_to(ROOT):
        parser.error("put the archive outside the project source directory")
    archive_count = write_package(destination)
    with destination.open("rb") as package:
        digest = hashlib.file_digest(package, "sha256").hexdigest()
    print(f"{digest}  {destination.name}")
    print(f"{archive_count} source and evidence files verified", file=sys.stderr)


if __name__ == "__main__":
    try:
        main()
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        sys.exit(f"package-source: {error}")
