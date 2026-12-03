"""Checks what compose.yml really asks Docker for. Starts nothing.

    python3 -I scripts/test_compose.py
"""
import json
import os
import pathlib
import subprocess
import tempfile
import unittest

REPO = pathlib.Path(__file__).resolve().parent.parent

# The commands from docs/INSTALL.md for people with one storage folder.
ONE_FOLDER = [
    line.removeprefix("sudo ")
    for line in (REPO / "docs/INSTALL.md").read_text().splitlines()
    if line.startswith("sudo sed -i") and "TIM_MUSIC" in line
]


def load(folder=REPO, **env):
    with tempfile.NamedTemporaryFile("w", suffix=".env") as f:
        f.write((REPO / ".env.example").read_text())
        f.writelines(f"\n{k}={v}" for k, v in env.items())
        f.flush()
        out = subprocess.run(
            ["docker", "compose", "--env-file", f.name, "-f", str(pathlib.Path(folder) / "compose.yml"), "config", "--format", "json"],
            check=True, capture_output=True, text=True,
            env={k: os.environ[k] for k in ("PATH", "HOME") if k in os.environ},
        ).stdout
    return json.loads(out)


def mounts(service):
    return {v["target"]: v for v in service.get("volumes", [])}


class Compose(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.c = load()
        cls.s = cls.c["services"]

    def test_only_the_helper_has_docker(self):
        for name, s in self.s.items():
            self.assertEqual("/var/run/docker.sock" in mounts(s), name == "helper", name)
        self.assertEqual(self.s["helper"]["network_mode"], "none")

    def test_prowlarr_has_no_internet(self):
        self.assertEqual(list(self.s["prowlarr"]["networks"]), ["tim-core"])
        core = self.c["networks"]["tim-core"]
        self.assertTrue(core["internal"])
        self.assertEqual(core["driver_opts"]["com.docker.network.bridge.gateway_mode_ipv4"], "isolated")
        self.assertNotIn("ports", self.s["prowlarr"])

    def test_prowlarr_sends_no_statistics(self):
        self.assertEqual(self.s["prowlarr"]["environment"]["PROWLARR__LOG__ANALYTICSENABLED"], "false")

    def test_prowlarr_comes_from_one_place(self):
        self.assertRegex(self.s["prowlarr"]["image"], r"^ghcr\.io/linuxserver/prowlarr:[0-9.]+-ls[0-9]+$")

    def test_controller_can_only_read_prowlarrs_folder(self):
        m = mounts(self.s["controller"])["/prowlarr"]
        self.assertEqual(m["source"], "/opt/tim/prowlarr")
        self.assertTrue(m["read_only"])
        # Without this a wrong path would silently make an empty folder.
        self.assertFalse(m["bind"].get("create_host_path"))
        e = self.s["controller"]["environment"]
        self.assertEqual(e["TIM_PROWLARR_DIR"], "/prowlarr")
        self.assertEqual(e["TIM_PROWLARR_URL"], "http://prowlarr:9696")

    def test_the_page_asks_no_name_server(self):
        page = self.s["prowlarr-page"]
        self.assertEqual(page["dns"], ["127.0.0.1"])
        self.assertEqual(page["dns_search"], ["."])
        self.assertEqual(self.s["controller"]["dns_opt"], ["ndots:1"])
        for n in ("controller", "prowlarr"):
            self.assertEqual(self.s[n]["dns_search"], ["."])

    def test_address_sites_reach_the_right_program(self):
        c = load(TIM_ECHO_HOST="a.example.org", TIM_HOME_ECHO_HOST="b.example.org")["services"]
        self.assertEqual(c["helper"]["environment"]["TIM_ECHO_HOST"], "a.example.org")
        self.assertEqual(c["controller"]["environment"]["TIM_HOME_ECHO_HOST"], "b.example.org")
        # Swapped, one site would see both the home address and the silos'.
        self.assertNotIn("TIM_HOME_ECHO_HOST", c["helper"]["environment"])
        self.assertNotIn("TIM_ECHO_HOST", c["controller"]["environment"])
        # Left out, both must be empty, which means the built-in ones.
        self.assertEqual(self.s["helper"]["environment"]["TIM_ECHO_HOST"], "")
        self.assertEqual(self.s["controller"]["environment"]["TIM_HOME_ECHO_HOST"], "")

    def test_ports_stay_on_this_computer(self):
        for name, s in self.s.items():
            for p in s.get("ports", []):
                self.assertEqual(p["host_ip"], "127.0.0.1", name)

    def test_one_storage_folder(self):
        self.assertEqual(len(ONE_FOLDER), 1, "the command in docs/INSTALL.md was not found")
        with tempfile.TemporaryDirectory() as d:
            (pathlib.Path(d) / "compose.yml").write_text((REPO / "compose.yml").read_text())
            subprocess.run(["sh", "-c", ONE_FOLDER[0]], cwd=d, check=True)
            one = load(d)["services"]
        before, after = mounts(self.s["helper"]), mounts(one["helper"])
        self.assertEqual(set(before) - set(after), {"/music"})
        self.assertEqual(one["helper"]["environment"]["TIM_STORAGE"], "tank=/tank")
        self.assertEqual({k: v for k, v in one.items() if k != "helper"}, {k: v for k, v in self.s.items() if k != "helper"})


if __name__ == "__main__":
    unittest.main()
