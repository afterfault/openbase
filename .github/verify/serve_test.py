#!/usr/bin/env python3
# SPDX-FileCopyrightText: 2026 Afterfault
# SPDX-License-Identifier: AGPL-3.0-only

"""Tests for serve.py's client allow list: python3 .github/verify/serve_test.py"""

import ipaddress
import pathlib
import subprocess
import sys
import unittest

sys.path.insert(0, str(pathlib.Path(__file__).parent))
import serve  # noqa: E402


class Docker:
    """A fake docker CLI: networks by id, each with its subnet, and the ids
    that vanish between ls and inspect, as a session's network does when the
    session ends."""

    def __init__(self, nets, vanish=()):
        self.nets, self.vanish = dict(nets), set(vanish)
        self.calls = 0

    def __call__(self, args, **kw):
        self.calls += 1
        if args[:3] == ["docker", "network", "ls"]:
            return subprocess.CompletedProcess(args, 0, "\n".join(self.nets) + "\n", "")
        ids = args[5:]
        out = " ".join(self.nets[i] for i in ids if i not in self.vanish)
        code = 1 if any(i in self.vanish for i in ids) else 0
        if code and kw.get("check"):
            raise subprocess.CalledProcessError(code, args, out, "Error: No such network")
        return subprocess.CompletedProcess(args, code, out + "\n", "Error: No such network" if code else "")


class Clock:
    def __init__(self):
        self.t = 100.0

    def __call__(self):
        return self.t

    def sleep(self, s):
        self.t += s


def allowed(docker, clock=None):
    clock = clock or Clock()
    return serve.Allowed(ipaddress.ip_network("172.19.0.0/16"), "openbase.network=openbase-sessions-x",
                         run=docker, clock=clock, sleep=clock.sleep)


class AllowedTest(unittest.TestCase):
    def test_subnet_and_strangers(self):
        a = allowed(Docker({"n1": "172.30.0.0/24"}))
        self.assertTrue(a("172.19.0.5"))
        self.assertFalse(a("10.0.0.1"))

    def test_network_removed_while_reading(self):
        # A session ending as another starts: its network goes between ls and
        # inspect, and the new session is still answered.
        a = allowed(Docker({"old": "172.31.0.0/24", "new": "172.30.0.0/24"}, vanish={"old"}))
        self.assertTrue(a("172.30.0.2"))

    def test_network_created_just_after_a_read(self):
        # The second session's network did not exist at the first one's read,
        # a moment earlier: it waits out the second and reads again.
        docker, clock = Docker({"a": "172.30.0.0/24"}), Clock()
        a = allowed(docker, clock)
        self.assertTrue(a("172.30.0.2"))
        clock.t += 0.2
        docker.nets["b"] = "172.31.0.0/24"
        self.assertTrue(a("172.31.0.2"))
        self.assertGreaterEqual(clock.t, 101.0)

    def test_reads_at_most_once_a_second(self):
        docker, clock = Docker({"a": "172.30.0.0/24"}), Clock()
        a = allowed(docker, clock)
        start = clock.t
        for _ in range(3):
            self.assertFalse(a("10.0.0.1"))
        self.assertEqual(docker.calls, 6)
        self.assertGreaterEqual(clock.t - start, 2.0)

    def test_docker_down(self):
        def broken(args, **kw):
            raise OSError("docker: not found")
        self.assertFalse(allowed(broken)("172.30.0.2"))


if __name__ == "__main__":
    unittest.main()
