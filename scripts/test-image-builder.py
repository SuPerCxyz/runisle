#!/usr/bin/env python3
"""Offline regression tests for the isolated builder journal and cancellation."""
import importlib.util
import json
import os
from pathlib import Path
import socket
import subprocess
import sys
import tempfile
import time
import unittest

spec = importlib.util.spec_from_file_location("builder", Path(__file__).with_name("image-builder.py"))
builder = importlib.util.module_from_spec(spec)
spec.loader.exec_module(builder)

JOB = "build_" + "a" * 26
OTHER = "build_" + "b" * 26
DIGEST = "c" * 64


class BuilderTests(unittest.TestCase):
    def setUp(self):
        cwd = Path.cwd()
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.addCleanup(os.chdir, cwd)
        os.chdir(self.temp.name)
        Path("private").mkdir()
        Path("rpc").mkdir()
        self.settings = {"digest": DIGEST, "recipe": {"provider_kind": builder.E2B}}
        self.service = builder.Builder(self.settings, None)
        self.addCleanup(self.service.close)

    def request(self, job=JOB, action="build", **extra):
        return self.service.dispatch({"action": action, "image_build_id": job, "recipe_sha256": DIGEST, **extra})

    def running(self, job=JOB):
        self.service.persist(job, "building")
        self.service.running = job
        self.service.started = time.monotonic()
        self.service.compiler = subprocess.Popen([sys.executable, "-I", "-c", "import time; time.sleep(30)"],
                                                  start_new_session=True)
        return self.service.compiler

    def test_host_starting_does_not_lose_receipt(self):
        self.service.native = True
        self.service.bundle.parent.mkdir()
        builder.write_json(self.service.bundle, {"rootfs_sha256": "a" * 64})
        self.service.persist(JOB, "complete")
        self.service.host = subprocess.Popen([sys.executable, "-I", "-c", "import time; time.sleep(30)"])
        self.service.host_started = time.monotonic()
        self.assertEqual(self.request()["state"], "building")
        self.assertEqual(json.loads(self.service.state.read_text())["state"], "complete")
        with socket.socket(socket.AF_UNIX) as host:
            host.bind("rpc/native.sock")
            self.assertEqual(self.request()["state"], "complete")
            self.assertEqual(self.request()["rootfs_sha256"], "a" * 64)
            self.assertEqual(self.request(OTHER)["state"], "complete")

    def test_cancel_targets_only_its_own_compiler(self):
        self.service.persist(JOB, "building")
        child = self.running(OTHER)
        self.assertEqual(self.request(action="cancel")["state"], "unknown")
        self.assertIsNone(child.poll())
        self.assertEqual(self.request(OTHER, "cancel")["state"], "cancelled")
        self.assertIsNotNone(child.poll())
        self.assertEqual(self.request(OTHER)["state"], "cancelled")

    def test_preemptive_cancel_and_busy(self):
        self.assertEqual(self.request(action="cancel")["state"], "cancelled")
        self.assertEqual(self.request()["state"], "cancelled")
        self.running(OTHER)
        self.assertEqual(self.request("build_" + "c" * 26)["state"], "busy")

    def test_local_timeout(self):
        child = self.running()
        self.service.started -= 730
        self.service.poll()
        self.assertIsNotNone(child.poll())
        self.assertEqual(self.request()["state"], "timed_out")

    def test_recovery_after_crash_between_journal_writes(self):
        self.service.persist(JOB, "building")
        builder.write_json(self.service.state, self.service.reply(JOB, "failed"))
        self.service = builder.Builder(self.settings, None)
        self.assertEqual(self.request()["state"], "failed")
        self.service.persist(OTHER, "building")
        self.service = builder.Builder(self.settings, None)
        self.assertEqual(self.request(OTHER)["state"], "interrupted")

    def test_unknown_provider_outcome_is_fenced_across_restart(self):
        self.running()
        builder.write_json(self.service.dispatch_record, {"image_build_id": JOB})
        self.assertEqual(self.request(action="cancel")["state"], "unknown")
        self.service = builder.Builder(self.settings, None)
        self.assertEqual(self.request()["state"], "unknown")
        self.assertEqual(self.request(OTHER)["state"], "unknown")
        self.assertEqual(self.request("", "check")["state"], "unknown")
        self.assertIsNone(self.service.compiler)

    def test_unknown_fields_paths_and_digest_are_rejected(self):
        for bad in ({"command": ""}, {"url": ""}, {"image_build_id": "../escape"}, {"recipe_sha256": "1"*64}):
            with self.assertRaises(ValueError):
                self.request(**bad)
        self.assertFalse(self.service.state.exists())


if __name__ == "__main__":
    unittest.main()
