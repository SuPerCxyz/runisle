"""Run as the offline builder. Uses disposable files, never system paths."""
import importlib.util
import json
import os
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location("node", Path(__file__).with_name("node.py"))
node = importlib.util.module_from_spec(spec)
spec.loader.exec_module(node)


class PlatformTest(unittest.TestCase):
    def test_supported_release(self):
        for release in ("Rocky Linux release 10.2 (Red Quartz)\n", "Rocky Linux release 10.3 (Blue Onyx)\n"):
            self.assertTrue(node.supported_release(release))
        for release in ("Rocky Linux release 9.8 (Blue Onyx)\n", "Rocky Linux release 10.1 (Red Quartz)\n",
                        "Rocky Linux release 10.4 (Red Quartz)\n"):
            self.assertFalse(node.supported_release(release))

    def test_supported_disk(self):
        self.assertTrue(node.supported_disk(Path("/sys/devices/pci0000:00/0000:00:1f.2/ata1/host0/target0:0:0/0:0:0:0/block/sda")))
        self.assertTrue(node.supported_disk(Path("/sys/devices/pci0000:00/0000:00:04.0/virtio0/block/vda")))
        self.assertFalse(node.supported_disk(Path("/sys/devices/virtual/block/loop0")))
        self.assertFalse(node.supported_disk(Path("/sys/devices/pci0000:00/0000:00:04.0/block/sda1")))
        self.assertFalse(node.supported_disk(Path("/sys/devices/pci0000:00/0000:00:04.0/block/nvme0n1")))


@unittest.skipIf(os.getuid() == 0, "Use the unprivileged build account.")
class BundleTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.base = Path(tmp.name)
        self.bundle = self.base / "offline"
        self.bundle.mkdir(mode=0o700)
        (self.bundle / "web").mkdir(mode=0o700)
        (self.bundle / "web/assets").mkdir(mode=0o700)
        for name in node.CONTENTS | {"web/assets/entry-ss.js"}:
            file = self.bundle / name
            file.write_bytes(name.encode())
            file.chmod(0o600)
        paths = {"firecracker": "firecracker", "jailer": "jailer", "guest_kernel": "vmlinux"}
        data = {"native_runtime": {key + "_sha256": node.digest(self.bundle / name) for key, name in paths.items()}}
        for path in (self.base, self.bundle):
            (path / node.LOCK).write_text(json.dumps(data))
        original = patch.object(node, "ROOT", self.base)
        original.start()
        self.addCleanup(original.stop)
        node.check_bundle(self.bundle)
        (self.bundle / "SHA256SUMS").chmod(0o600)
        self.pin = node.digest(self.bundle / "SHA256SUMS")

    def test_complete(self):
        node.check_bundle(self.bundle, self.pin)

    def test_pin_and_content(self):
        with self.assertRaises(ValueError):
            node.check_bundle(self.bundle, "0" * 64)
        asset = self.bundle / "root.ext4"
        asset.write_bytes(b"x" * asset.stat().st_size)
        with self.assertRaises(ValueError):
            node.check_bundle(self.bundle, self.pin)

    def test_symlink(self):
        path = self.bundle / "guest-agent"
        path.rename(self.base / "alias")
        path.symlink_to(self.base / "alias")
        with self.assertRaises(ValueError):
            node.check_bundle(self.bundle, self.pin)

    def test_hardlink(self):
        os.link(self.bundle / "runisle", self.base / "alias")
        with self.assertRaises(ValueError):
            node.check_bundle(self.bundle, self.pin)

    def test_extra_file(self):
        (self.bundle / "web/settings.env").write_text("unapproved")
        with self.assertRaises(ValueError):
            node.check_bundle(self.bundle, self.pin)

    def test_missing_asset(self):
        (self.bundle / "vmlinux").unlink()
        with self.assertRaises(ValueError):
            node.check_bundle(self.bundle, self.pin)

    def test_rocky_formatter_names(self):
        binary = self.base / 'mke2fs'
        binary.write_bytes(b'not executed')
        binary.chmod(0o755)
        node.check_formatter(binary, os.getuid())
        for num in (2, 3, 4):
            os.link(binary, self.base / f'mkfs.ext{num}')
        node.check_formatter(binary, os.getuid())
        outside = self.base / 'extra'
        os.link(binary, outside)
        with self.assertRaises(ValueError):
            node.check_formatter(binary, os.getuid())
        (self.base / 'mkfs.ext4').unlink()
        (self.base / 'mkfs.ext4').symlink_to(binary)
        with self.assertRaises(ValueError):
            node.check_formatter(binary, os.getuid())

    def test_service_asset_mismatch(self):
        (self.base / node.LOCK).write_text("{}")
        with self.assertRaises(ValueError):
            node.check_bundle(self.bundle, self.pin)

    def test_unsafe_mode(self):
        (self.bundle / "firecracker").chmod(0o666)
        with self.assertRaises(ValueError):
            node.check_bundle(self.bundle, self.pin)


if __name__ == "__main__":
    unittest.main()
