#!/usr/bin/env python3
"""Read-only guard tests. No E2B endpoint or user credentials required."""
import hashlib
import importlib.util
import json
import os
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import Mock

spec = importlib.util.spec_from_file_location("trial", Path(__file__).with_name("test-e2b-alias.py"))
trial = importlib.util.module_from_spec(spec)
spec.loader.exec_module(trial)


class AliasGuardTests(unittest.TestCase):
    def setUp(self):
        root = TemporaryDirectory()
        self.addCleanup(root.cleanup)
        self.root = Path(root.name)
        self.key = self.root / "unused"
        self.key.write_bytes(b"synthetic")
        self.key.chmod(0o600)
        self.client = trial.Embed(self.key)
        self.alias = "runisle-test-" + "a" * 20
        self.state = {"alias": self.alias, "helper_sha256": "a" * 64, "prior_sha256": trial.digest({})}
        self.receipt = {"alias": self.alias, "workspace_helper_sha256": "a" * 64,
                        "build_ref": "testid:fe2257fc-84fd-4041-83bf-af34ec11e531"}
        self.current = ["fe2257fc-84fd-4041-83bf-af34ec11e531", "ready", False, 2]
        self.client.request = Mock(return_value=({"templateID": "testid", "public": False}, None))
        self.client.inventory = Mock(return_value={"testid": [[self.alias], *self.current]})

    def validate(self):
        self.client.verify_owned(self.state, self.receipt, 2)

    def test_exact_identity(self):
        self.validate()
        self.client.request.assert_called_once_with("/templates/aliases/" + self.alias, expected=200)

    def test_nonexclusive_or_changed_target(self):
        for names, latest, public, builds in [
                ([self.alias, "another"], self.current[0], False, 2),
                ([self.alias], "changed", False, 2), ([self.alias], self.current[0], True, 2),
                ([self.alias], self.current[0], False, 3)]:
            self.client.inventory.return_value = {"testid": [names, latest, "ready", public, builds]}
            with self.assertRaises(ValueError):
                self.validate()

    def test_inventory_change_and_alias_rebinding(self):
        self.client.inventory.return_value["prior"] = []
        with self.assertRaises(ValueError):
            self.validate()
        self.client.request.return_value = ({"templateID": "different", "public": False}, None)
        with self.assertRaises(ValueError):
            self.validate()

    def test_unrelated_guest(self):
        self.client.request.return_value = ([{}], None)
        with self.assertRaises(ValueError):
            self.client.empty()

    def test_dispatch_is_not_replayed(self):
        path = self.root / "retire.started"
        trial.record(path, {"template_id": "testid"})
        with self.assertRaises(FileExistsError):
            trial.record(path, {})

    def test_mismatched_base_and_tampered_receipt(self):
        base = "base00:" + self.current[0]
        marker = json.dumps({"base_build": base, "workspace_helper_sha256": self.state["helper_sha256"]},
                            sort_keys=True, separators=(",", ":")) + "\n"
        reply = {**self.receipt, "marker_sha256": hashlib.sha256(marker.encode()).hexdigest(), "guest_user": "runisle"}
        dispatched, receipt = self.root / "a.started", self.root / "a.json"
        dispatched.write_text(json.dumps({"base": base, "alias": self.alias}))
        receipt.write_text(json.dumps(reply))
        dispatched.chmod(0o600)
        receipt.chmod(0o600)
        self.assertEqual(trial.verified_receipt(self.root, self.state, "a", base), reply)
        with self.assertRaises(ValueError):
            trial.verified_receipt(self.root, self.state, "a", "other1:" + self.current[0])
        receipt.write_text(json.dumps({**reply, "marker_sha256": "f" * 64}))
        with self.assertRaises(ValueError):
            trial.verified_receipt(self.root, self.state, "a", base)

    def test_credentials_are_private_and_single_link(self):
        self.key.chmod(0o640)
        with self.assertRaises(ValueError):
            trial.Embed(self.key)
        self.key.chmod(0o600)
        os.link(self.key, self.root / "second")
        with self.assertRaises(ValueError):
            trial.Embed(self.key)
        link = self.root / "link"
        link.symlink_to(self.key)
        with self.assertRaises(OSError):
            trial.Embed(link)


if __name__ == "__main__":
    unittest.main()
