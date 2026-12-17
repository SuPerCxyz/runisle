#!/usr/bin/env python3
"""Single-disk policy checks without Docker, block devices or elevated privileges."""

from pathlib import Path
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

import single_disk as disk


class Topology(unittest.TestCase):
    def setUp(self):
        temp = TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.device = self.make_device("vda")

    def make_device(self, name):
        path = self.root / name
        path.mkdir()
        (path / "slaves").mkdir()
        (path / "ro").write_text("0\n")
        (path / "dev").write_text("253:0\n")
        return path

    def partition(self, device, number):
        path = device / (device.name + str(number))
        path.mkdir()
        (path / "partition").write_text(str(number))
        return path

    def test_partitions_and_single_pv(self):
        partitions = [self.partition(self.device, n) for n in (1, 2)]
        self.assertEqual({"vda"}, {disk.block_device(p) for p in partitions})
        mapping = self.make_device("dm-0")
        (mapping / "dm").mkdir()
        (mapping / "dm/uuid").write_text("LVM-single\n")
        (mapping / "slaves/vda1").symlink_to(partitions[0])
        self.assertEqual("vda", disk.block_device(mapping))
        (mapping / "slaves/vdb").symlink_to(self.make_device("vdb"))
        with self.assertRaisesRegex(ValueError, "single-PV"):
            disk.block_device(mapping)

    def test_unsupported_paths(self):
        for name in ("loop0", "nbd0", "rbd0", "zram1", "ram2"):
            with self.assertRaisesRegex(ValueError, "verifiable local disk"):
                disk.block_device(self.make_device(name))
        (self.device / "ro").write_text("1\n")
        with self.assertRaisesRegex(ValueError, "Read-only"):
            disk.block_device(self.device)
        link = self.root / "alias"
        link.symlink_to(self.device)
        with self.assertRaisesRegex(ValueError, "without symlinks"):
            disk.stable_path(link)

    def test_multiple_disks_or_nested_mount(self):
        node = object.__new__(disk.Disk)
        node.fs = {}
        node.parent = "vda"
        node.current = {self.root: (disk.devno(self.root.stat()), "/", "xfs", ["rw"])}
        node.engine = dict(node.current)
        with patch.object(disk, "block_device", return_value="vdb"):
            with self.assertRaisesRegex(ValueError, "different physical disk"):
                node.check("objects", self.root, engine=True, tree=True)
        node.engine[self.device] = node.current[self.root]
        with self.assertRaisesRegex(ValueError, "nested mount"):
            node.check("objects", self.root, engine=True, tree=True)

    def test_incompatible_mount_view(self):
        node = object.__new__(disk.Disk)
        node.current = {self.root: (disk.devno(self.root.stat()), "/", "ext4", ["rw"])}
        node.engine = {self.root: ("8:9999", "/", "ext4", ["rw"])}
        with self.assertRaisesRegex(ValueError, "mount views"):
            node.check("docker", self.root, engine=True)

    def test_no_threshold_reduction(self):
        with patch.object(disk, "ENV", {"CAPACITY": "2"}):
            self.assertEqual(2048, disk.threshold("CAPACITY", 2048))
        for value in ("0", "-10", "1.5", "50M", ""):
            with patch.object(disk, "ENV", {"CAPACITY": value}):
                with self.assertRaises(ValueError):
                    disk.threshold("CAPACITY", 2048)

    def test_reject_mount_shadowing_and_source_changes(self):
        mount = dict(Type="volume", Name="example_db", Destination="/var/lib/postgresql",
                     Source="/source", RW=True)
        args = (mount["Destination"], mount["Type"], mount["Source"], mount["Name"], True)
        disk.verify_mount([mount, dict(Destination="/var/lib/pg")], *args)
        for path in ("/var/lib", "/var/lib/postgresql", "/var/lib/postgresql/data/pg_wal"):
            with self.assertRaisesRegex(ValueError, "shadowed"):
                disk.verify_mount([mount, dict(Destination=path)], *args)
        for change in ({"Type": "bind"}, {"Name": "unknown"}, {"Source": "/alias"}, {"RW": False}):
            with self.assertRaisesRegex(ValueError, "changed"):
                disk.verify_mount([{**mount, **change}], *args)

    def test_missing_path_lock_does_not_modify_legacy_state(self):
        state = self.root
        settings = state / "settings"
        settings.write_text("runisle-123456789abcdef0\n0\n1000\n1000\n")
        pin = state / "local-storage.json"
        pin.write_text('{"volume_path_locked": false}')
        pin.chmod(0o600)
        before = {p: p.read_bytes() for p in (settings, pin)}
        with patch.object(disk, "ENV", {"RUNISLE_PROJECT_NAME": "runisle-123456789abcdef0"}), \
                patch.object(disk, "docker", return_value=""):
            with self.assertRaisesRegex(ValueError, "Unlabelled 4-line"):
                disk.bind(state, {}, True)
        self.assertFalse((state / "single-disk.json").exists())
        self.assertEqual(before, {p: p.read_bytes() for p in (settings, pin)})


if __name__ == "__main__":
    unittest.main()
