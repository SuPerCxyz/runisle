#!/usr/bin/env python3
"""Inert tests for OCI import. No container engine, network or privileges are needed."""

import hashlib
import importlib.util
import io
import json
from pathlib import Path
import subprocess
import tarfile
import tempfile
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location("offline", Path(__file__).with_name("offline-images.py"))
offline = importlib.util.module_from_spec(spec)
spec.loader.exec_module(offline)


def encode(value):
    return json.dumps(value, sort_keys=True).encode()


def sha(value):
    return hashlib.sha256(value).hexdigest()


class OfflineArchive(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.path = Path(temp.name) / "images.tar"
        self.data = {"source_sha256": "a" * 64}
        self.entries = {}
        self.descriptors = {}
        records = []

        def blob(data, kind):
            body = data if isinstance(data, bytes) else encode(data)
            key = "sha256:" + sha(body)
            self.entries[offline.blob_name(key)] = body
            return {"digest": key, "size": len(body), "mediaType": offline.OCI + kind}

        for role in ("control_plane_id", "postgres_id"):
            layer = blob(role.encode(), "layer.v1.tar")
            labels = {offline.LABEL: self.data["source_sha256"]} if role == "control_plane_id" else {}
            config = blob({"config": {"Labels": labels}, "architecture": "amd64", "os": "linux",
                           "rootfs": {"type": "layers", "diff_ids": [layer["digest"]]}}, "config.v1+json")
            self.data[role] = config["digest"]
            manifest = blob({"schemaVersion": 2, "mediaType": offline.OCI + "manifest.v1+json",
                             "config": config, "layers": [layer]}, "manifest.v1+json")
            self.descriptors[config["digest"]] = manifest
            records.append({"Config": offline.blob_name(config["digest"]),
                            "Layers": [offline.blob_name(layer["digest"])], "RepoTags": None})
        self.entries["manifest.json"] = encode(records)
        self.index = {"schemaVersion": 2, "mediaType": offline.OCI + "index.v1+json",
                      "manifests": list(self.descriptors.values())[:1]}
        self.entries["index.json"] = encode(self.index)
        self.write()

    def write(self):
        with tarfile.open(self.path, "w:") as tar:
            for name, body in self.entries.items():
                item = tarfile.TarInfo(name)
                item.size = len(body)
                tar.addfile(item, io.BytesIO(body))
        self.path.chmod(0o600)
        self.data["archive_sha256"] = offline.digest(self.path)

    def test_immutable_import_and_missing_index(self):
        def load(command, *, stdin, **kwargs):
            self.assertEqual(command, ["docker", "image", "load"])
            self.assertEqual(0, stdin.tell())
            self.path.write_bytes(b"changed after verification")
            loaded = {**self.data, "archive_sha256": sha(stdin.read())}
            self.assertEqual(offline.verified_images(stdin, loaded), (self.descriptors, False))

        for entries in (1, 2):
            self.index["manifests"] = list(self.descriptors.values())[:entries]
            self.entries["index.json"] = encode(self.index)
            self.write()
            with patch.object(offline.subprocess, "run", side_effect=load) as process:
                self.assertEqual(offline.load_archive(self.path, self.data), self.descriptors)
                process.assert_called_once()

    def test_bad_layer_with_correct_outer_digest(self):
        layer = json.loads(self.entries["manifest.json"])[0]["Layers"][0]
        self.entries[layer] = b"x" * len(self.entries[layer])
        self.write()
        with patch.object(offline.subprocess, "run") as process:
            with self.assertRaisesRegex(ValueError, "layer digest"):
                offline.load_archive(self.path, self.data)
            process.assert_not_called()

    def test_reject_foreign_tag_or_index(self):
        original = self.entries.copy()
        for record, replacement in (
                ("manifest.json", [{**r, "RepoTags": ["unexpected:latest"]} for r in json.loads(original["manifest.json"])]),
                ("index.json", {**self.index, "manifests": self.index["manifests"] * 2}),
                ("index.json", {**self.index, "manifests": [{"digest": "sha256:" + "0" * 64}]})):
            self.entries = {**original, record: encode(replacement)}
            self.write()
            with self.assertRaises(ValueError):
                offline.archive_images(self.path, self.data)

    def test_wrong_source_config_or_external_digest(self):
        for name in ("archive_sha256", "source_sha256", "postgres_id", "control_plane_id"):
            with self.assertRaises(ValueError):
                offline.archive_images(self.path, {**self.data, name: "0" * 64})

    def test_untrusted_path(self):
        self.path.chmod(0o640)
        with self.assertRaises(ValueError):
            offline.load_archive(self.path, self.data)
        self.path.chmod(0o600)
        link = self.path.with_suffix(".link")
        link.symlink_to(self.path)
        with self.assertRaises(OSError):
            offline.load_archive(link, self.data)
        link.unlink()
        link.hardlink_to(self.path)
        with self.assertRaises(ValueError):
            offline.load_archive(link, self.data)

    def test_manifest_pin_before_parsing_or_import(self):
        path = self.path.with_name("images.json")
        path.write_bytes(b"not-json")
        path.chmod(0o600)
        with self.assertRaisesRegex(ValueError, "trusted digest"):
            offline.metadata(path, "f" * 64)

    def test_classic_config_and_containerd_manifest(self):
        wanted = (self.data["control_plane_id"], self.data["postgres_id"])
        for kind in ("config", "manifest", "bad_descriptor"):
            def inspect(name):
                if kind != "config" and name in self.descriptors:
                    raise subprocess.CalledProcessError(1, "docker")
                desc = next((v for v in self.descriptors.values() if v["digest"] == name), {})
                return {"Id": name, "Config": {"Labels": {offline.LABEL: self.data["source_sha256"]}},
                        "Descriptor": desc if kind != "bad_descriptor" else {**desc, "size": 0}}

            with patch.object(offline, "image", side_effect=inspect):
                if kind == "bad_descriptor":
                    with self.assertRaisesRegex(ValueError, "trusted archive"):
                        offline.verify(self.data, self.path)
                else:
                    expected = [key if kind == "config" else self.descriptors[key]["digest"] for key in wanted]
                    self.assertEqual(offline.verify(self.data, self.path), expected)


if __name__ == "__main__":
    unittest.main()
