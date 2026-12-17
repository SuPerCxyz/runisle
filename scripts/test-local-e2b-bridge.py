#!/usr/bin/env python3
"""Authorization and transport contract checks. No Docker daemon or live team."""

import importlib.util
import json
import os
import socket
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

SPEC = importlib.util.spec_from_file_location("bridge", Path(__file__).with_name("local-e2b-bridge.py"))
bridge = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(bridge)


class OfflineImage(unittest.TestCase):
    def test_classic_oci_and_refusal(self):
        expected = bridge.IMAGE_MANIFEST
        with patch.object(bridge, "docker", return_value=bridge.IMAGE_ID + " linux/amd64"):
            self.assertEqual(bridge.nginx_image(), bridge.IMAGE_ID)
        for digest, kind, accept in ((expected, "manifest", True), (expected, "index", False),
                                      (bridge.IMAGE_ID, "manifest", False)):
            desc = json.dumps({"digest": digest, "mediaType": f"application/vnd.oci.image.{kind}.v1+json"})
            replies = [RuntimeError(), expected + " linux/amd64", desc]
            with patch.object(bridge, "docker", side_effect=replies):
                if accept:
                    self.assertEqual(bridge.nginx_image(), expected)
                else:
                    with self.assertRaises(RuntimeError):
                        bridge.nginx_image()
        with patch.object(bridge, "docker", side_effect=[RuntimeError(), expected + " linux/arm64"]):
            with self.assertRaises(RuntimeError):
                bridge.nginx_image()


class LocalBridge(unittest.TestCase):
    def setUp(self):
        self.project = "runisle-" + "1" * 16
        self.network = self.project + "_default"
        self.link = "4" * 64
        self.nets = {self.network: {"NetworkID": "owned"}}
        self.info = {"Driver": "bridge", "Id": "owned", "Labels": {"com.docker.compose.project": self.project},
                     "Containers": {str(i) * 64: {"IPv4Address": f"172.31.2.{i}/24"} for i in range(1, 5)}}
        self.labels = {str(i) * 64: {"com.docker.compose.project": self.project,
                                     "com.docker.compose.service": service,
                                     "com.docker.compose.oneoff": "False"}
                       for i, service in enumerate(("db", "api", "worker"), 1)}
        fake = patch.object(bridge, "docker", side_effect=self.read)
        fake.start()
        self.addCleanup(fake.stop)

    def read(self, *args):
        if args == ("network", "inspect", self.network):
            return json.dumps([self.info])
        if args[-1] == self.link:
            return json.dumps(self.nets)
        if args[-1] == self.project + "-worker-1":
            lines = []
            for index, role in ((2, "api"), (3, "worker")):
                items = self.info["Containers"]
                candidates = [k for k, value in self.labels.items()
                              if value["com.docker.compose.service"] == role and k in items]
                cid = candidates[0] if candidates else str(index) * 64
                ip = items.get(cid, {}).get("IPv4Address", "/").split("/")[0]
                bound = {self.network: {"NetworkID": self.info["Id"], "IPAddress": ip}}
                lines.append(" ".join([cid, "/" + self.project + "-" + role + "-1", "sha256:" + "a" * 64,
                                       "true" if ip else "false", json.dumps(bound, separators=(",", ":")),
                                       json.dumps(self.labels[cid])]))
            return "\n".join(lines)
        labels = self.labels[args[-1]]
        role = labels["com.docker.compose.service"]
        return "/" + self.project + "-" + role + "-1 sha256:" + "a" * 64 + " true " + json.dumps(labels)

    def peers(self, partial=False):
        return bridge.network_members(self.network, self.project, self.link, partial=partial)[1]

    def test_authorizes_only_running_service_ips(self):
        self.assertEqual(self.peers(), {"172.31.2.2", "172.31.2.3"})
        del self.info["Containers"]["2" * 64]
        with self.assertRaises(RuntimeError):
            self.peers()
        self.assertEqual(self.peers(True), {"172.31.2.3"})
        del self.info["Containers"]["3" * 64]
        self.assertFalse(self.peers(True))

    def test_replacement_requires_both_services(self):
        health = bridge.ServiceNetwork(self.network, self.project, self.link)
        old = "2" * 64
        del self.info["Containers"][old]
        health.check()
        with self.assertRaises(RuntimeError):
            health.allows("172.31.2.3")
        replacement = "6" * 64
        self.info["Containers"][replacement] = {"IPv4Address": "172.31.2.6/24"}
        self.labels[replacement] = self.labels[old]
        health.check()
        self.assertTrue(health.allows("172.31.2.6"))
        self.assertFalse(health.allows("172.31.2.2"))
        del self.info["Containers"][replacement]
        for _ in range(3):
            health.check()
        with self.assertRaises(RuntimeError):
            health.check()

    def test_lost_inspect_is_only_transient_for_confirmed_departure(self):
        health = bridge.ServiceNetwork(self.network, self.project, self.link)
        old = "2" * 64
        def inspect(*args):
            if args[-1] == old:
                if departing:
                    del self.info["Containers"][old]
                raise RuntimeError("gone")
            return self.read(*args)
        with patch.object(bridge, "docker", side_effect=inspect):
            departing = False
            with self.assertRaises(RuntimeError):
                health.check()
            departing = True
            health.check()
            with self.assertRaises(RuntimeError):
                health.allows("172.31.2.3")

    def test_retiring_member_requires_actual_detachment(self):
        health = bridge.ServiceNetwork(self.network, self.project, self.link)
        cid = "2" * 64
        def inspect(*args):
            reply = self.read(*args)
            if args[-1] == cid:
                if departing:
                    del self.info["Containers"][cid]
                return "/temporary-name " + reply.split(" ", 1)[1]
            return reply
        with patch.object(bridge, "docker", side_effect=inspect):
            departing = False
            with self.assertRaises(RuntimeError):
                health.check()
            with self.assertRaises(RuntimeError):
                health.allows("172.31.2.2")
            departing = True
            health.check()
            with self.assertRaises(RuntimeError):
                health.allows("172.31.2.3")

    def test_attached_not_running_is_never_authorized(self):
        health = bridge.ServiceNetwork(self.network, self.project, self.link)
        del self.info["Containers"]["2" * 64]
        incoming = "8" * 64
        self.labels[incoming] = self.labels["2" * 64]
        self.info["Containers"][incoming] = {"IPv4Address": "172.31.2.8/24"}
        def inspect(*args):
            reply = self.read(*args)
            return reply.replace(" true ", " false ") if args[-1] == incoming else reply
        with patch.object(bridge, "docker", side_effect=inspect):
            health.check()
            with self.assertRaises(RuntimeError):
                health.allows("172.31.2.8")
        self.assertTrue(health.allows("172.31.2.8"))

    def test_scope_probe_waits_once_before_authorization(self):
        health = bridge.ServiceNetwork(self.network, self.project, self.link)
        endpoint = self.info["Containers"].pop("2" * 64)
        accepted = []
        def join(delay):
            self.assertEqual(accepted, [])
            self.info["Containers"]["2" * 64] = endpoint
        with patch.object(bridge.time, "sleep", side_effect=join) as wait:
            with self.assertRaises(RuntimeError):
                health.allows("172.31.2.3")
            self.assertFalse(health.allows("172.31.2.99", True))
            wait.assert_not_called()
            if health.allows("172.31.2.3", True):
                accepted.append(True)
            wait.assert_called_once()
            self.assertEqual(accepted, [True])

    def test_scope_probe_timeout_and_identity_loss(self):
        health = bridge.ServiceNetwork(self.network, self.project, self.link)
        endpoint = self.info["Containers"].pop("2" * 64)
        peer = "172.31.2.3"
        with patch.object(bridge.time, "monotonic", side_effect=(1, 1.1, 5)), patch.object(bridge.time, "sleep"):
            self.assertFalse(health.allows(peer, True))
        admission = iter((True, False))
        with patch.object(bridge.time, "sleep"):
            self.assertFalse(health.allows(peer, True, lambda: next(admission)))
        def change(_):
            self.info["Containers"]["2" * 64] = endpoint
            self.info["Containers"]["7" * 64] = self.info["Containers"].pop("3" * 64)
            self.labels["7" * 64] = self.labels["3" * 64]
        with patch.object(bridge.time, "sleep", side_effect=change):
            self.assertFalse(health.allows(peer, True))
        self.labels["7" * 64]["com.docker.compose.oneoff"] = "True"
        with patch.object(bridge.time, "sleep") as wait:
            with self.assertRaises(RuntimeError):
                health.allows(peer, True)
            wait.assert_not_called()

    def test_half_attached_endpoint_never_becomes_an_authority(self):
        health = bridge.ServiceNetwork(self.network, self.project, self.link)
        members = self.info["Containers"]
        old = members.pop("2" * 64)
        members["ep-transient"] = old
        with self.assertRaises(RuntimeError):
            health.allows("172.31.2.3")
        def finish(_):
            members["2" * 64] = old
        with patch.object(bridge.time, "sleep", side_effect=finish):
            with self.assertRaises(RuntimeError):
                health.allows("172.31.2.3", True)
        members.pop("2" * 64)
        def attach(_):
            members["2" * 64] = members.pop("ep-transient")
        with patch.object(bridge.time, "sleep", side_effect=attach):
            self.assertTrue(health.allows("172.31.2.3", True))

    def test_invalid_endpoint_exits_immediately(self):
        health = bridge.ServiceNetwork(self.network, self.project, self.link)
        self.info["Containers"]["6" * 64] = {"IPv4Address": "172.31.2.6/24"}
        self.labels["6" * 64] = {**self.labels["2" * 64], "com.docker.compose.project": "foreign"}
        with self.assertRaises(RuntimeError):
            health.check()
        del self.info["Containers"]["6" * 64]
        del self.info["Containers"]["1" * 64]
        with self.assertRaises(RuntimeError):
            health.check()

    def test_foreign_project(self):
        self.labels["2" * 64]["com.docker.compose.project"] = "another"
        with self.assertRaises(RuntimeError):
            self.peers(True)

    def test_other_services(self):
        for name in ("other", "db", "worker"):
            self.labels["2" * 64]["com.docker.compose.service"] = name
            with self.assertRaises(RuntimeError):
                self.peers(True)

    def test_oneoff_is_not_worker(self):
        self.labels["3" * 64]["com.docker.compose.oneoff"] = "True"
        with self.assertRaises(RuntimeError):
            self.peers(True)

    def test_alias_or_network_replaced(self):
        self.nets["other"] = {"NetworkID": "other"}
        with self.assertRaises(RuntimeError):
            self.peers(True)
        self.nets = {self.network: {"NetworkID": "replacement"}}
        with self.assertRaises(RuntimeError):
            self.peers()

    def test_unresolved_marker_blocks_service(self):
        with tempfile.TemporaryDirectory() as temporary:
            for name in ("restore-pending", "recovery-isolated"):
                folder = Path(temporary)
                marker = folder / name
                self.assertTrue(bridge.active(folder))
                marker.symlink_to("does-not-exist")
                self.assertFalse(bridge.active(folder))
                marker.unlink()

    def test_listener_cannot_be_adopted_after_close(self):
        with socket.socket() as listener:
            listener.bind(("127.0.0.1", 0))
            listener.listen()
            port = listener.getsockname()[1]
            original = bridge.accepting_socket(port)
            self.assertTrue(bridge.holds_socket(os.getpid(), original))
            self.assertTrue(bridge.process_identity(os.getpid()))
        self.assertFalse(bridge.holds_socket(os.getpid(), original))
        with socket.socket() as new:
            new.bind(("127.0.0.1", port))
            new.listen()
            self.assertNotEqual(bridge.accepting_socket(port), original)
            pin = object.__new__(bridge.PinnedListener)
            pin.pid = os.getpid()
            pin.birth = bridge.process_identity(pin.pid)
            pin.port, pin.handle = port, original
            with self.assertRaises(RuntimeError):
                pin.check()

    def test_only_fixed_egress(self):
        cfg = bridge.config()
        self.assertEqual(bridge.ENDPOINTS, (("api", 31000, 3000), ("proxy", 31002, 3002)))
        self.assertEqual(cfg.count("auth_request /allow;"), 2)
        self.assertEqual(cfg.count("proxy_set_header X-Node-Peer $remote_addr;"), 2)
        self.assertNotIn("proxy_pass http://$", cfg)
        self.assertEqual(cfg.count("proxy_pass http://unix:/bridge/"), 4)
        self.assertEqual(cfg.count("proxy_next_upstream off;"), 2)
        self.assertEqual(cfg.count("set $scope_probe 1;"), 1)
        self.assertEqual(cfg.count("proxy_set_header X-Node-Probe $scope_probe;"), 2)
        self.assertIn("^GET /teams/", cfg)
        self.assertIn("/metrics[?]end=", cfg)
        self.assertIn("client_max_body_size 32769m;", cfg)


if __name__ == "__main__":
    unittest.main()
