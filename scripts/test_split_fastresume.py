"""Tests for split_fastresume.py. Run: python3 -I -B scripts/test_split_fastresume.py"""
import hashlib
import importlib.util
import os
import shutil
import subprocess
import sys
import tempfile
import time
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
TOOL = os.path.join(HERE, "split_fastresume.py")
spec = importlib.util.spec_from_file_location("split_fastresume", TOOL)
sf = importlib.util.module_from_spec(spec)
spec.loader.exec_module(sf)
PL = 16384
A = b"https://tracker.alpha.example/announce?passkey=SECRETSECRETSECRET1"
B = b"https://beta.example/SECRETSECRETSECRET2/announce"


def srt(d):
    return {k: srt(v) if isinstance(v, dict) else v for k, v in sorted(d.items())}


class T(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, self.d, True)
        self.bt, self.old, self.to, self.out = (os.path.join(self.d, x) for x in ("bt", "old", "silo", "out"))
        for x in (self.bt, self.old, self.to):
            os.mkdir(x)

    def make(self, name, files=None, trackers=(A,), data=b"x" * 100, save=None, info=None, resume=None, write=True, torrent=None):
        """files: {(b"path",): bytes} for a folder torrent, None for one file."""
        save = os.fsencode(save or self.old)
        i = {b"name": name, b"piece length": PL, b"private": 1}
        blob = data
        if files is not None:
            blob = b"".join(files.values())
            i[b"files"] = [{b"length": len(v), b"path": list(k)} for k, v in files.items()]
        else:
            i[b"length"] = len(data)
        i[b"pieces"] = b"".join(hashlib.sha1(blob[n:n + PL]).digest() for n in range(0, len(blob), PL))
        i.update(info or {})
        i = srt(i)
        if write:
            for rel, v in ({(name,) + k: v for k, v in files.items()} if files is not None else {(name,): data}).items():
                p = os.path.join(save, *rel)
                os.makedirs(os.path.dirname(p), exist_ok=True)
                with open(p, "wb") as f:
                    f.write(v)
        h = hashlib.sha1(sf.bencode(i)).hexdigest()
        r = {b"auto_managed": 1, b"paused": 1, b"pieces": b"\1" * (len(i.get(b"pieces", b"")) // 20), b"qBt-savePath": save,
             b"save_path": save, b"seeding_time": 7200, b"trackers": [[x] for x in trackers]}
        r.update(resume or {})
        t = {b"info": i}
        t.update(torrent or {})
        base = os.path.join(self.bt, h)
        with open(base + ".torrent", "wb") as f:
            f.write(sf.bencode(srt(t)))
        with open(base + ".fastresume", "wb") as f:
            f.write(sf.bencode(srt(r)))
        return h

    def run_(self, *args, code=None):
        p = subprocess.run([sys.executable, "-I", "-B", TOOL, *args], capture_output=True, env={"LC_ALL": "C", "PATH": os.environ["PATH"]})
        text = (p.stdout + p.stderr).decode("utf-8", "backslashreplace")
        self.assertNotIn("SECRET", text)
        self.assertNotIn("Traceback", text)
        self.assertNotIn("\x1b", text)
        if code is not None:
            self.assertEqual(p.returncode, code, text)
        return text

    def split(self, *more, host="alpha.example", code=None, apply=True):
        a = ["split", self.bt, "--host", host, "--to", self.to, "--out", self.out, *more]
        if apply:
            a.append("--apply")
            if os.geteuid() == 0:
                a += ["--owner", "911:911"]
        return self.run_(*a, code=code)

    def silo(self):
        return sorted(os.path.relpath(os.path.join(d, f), self.to) for d, _, fs in os.walk(self.to) for f in fs)

    def outs(self):
        return sorted(os.listdir(self.out)) if os.path.isdir(self.out) else []

    # --- the normal case ---

    def test_move(self):
        h = self.make(b"A.mkv")
        m = self.make(b"Dir", {(b"a",): b"1" * 20000, (b"s", b"b"): b"2", (b"empty",): b""})
        self.make(b"B.mkv", trackers=(B,))
        raw = {f: open(os.path.join(self.bt, f), "rb").read() for f in os.listdir(self.bt)}
        self.assertIn("Nothing was changed", self.split(apply=False, code=0))
        self.assertEqual((self.silo(), self.outs()), ([], []))
        self.split(code=0)
        self.assertEqual(self.silo(), ["A.mkv", "Dir/a", "Dir/empty", "Dir/s/b"])
        self.assertEqual(len(self.outs()), 4)
        for f in self.silo():
            self.assertTrue(os.path.samefile(os.path.join(self.to, f), os.path.join(self.old, f)))
        r = sf.bdecode(open(os.path.join(self.out, h + ".fastresume"), "rb").read())
        self.assertEqual((r[b"save_path"], r[b"qBt-savePath"], r[b"paused"], r[b"auto_managed"]), (self.to.encode(),) * 2 + (1, 0))
        self.assertEqual(list(r), sorted(r))
        self.assertEqual(r[b"trackers"], [[A]])
        self.assertEqual(open(os.path.join(self.out, m + ".torrent"), "rb").read(), raw[m + ".torrent"])
        self.assertEqual(raw, {f: open(os.path.join(self.bt, f), "rb").read() for f in os.listdir(self.bt)})
        self.assertEqual(os.stat(os.path.join(self.out, h + ".fastresume")).st_mode & 0o777, 0o600)
        self.split(code=0)  # a second run changes nothing
        self.assertEqual(len(self.outs()), 4)

    def test_map_and_from(self):
        self.make(b"A.mkv", resume={b"save_path": b"/downloads", b"qBt-savePath": b""})
        self.assertIn("NOT FOUND", self.run_("list", self.bt))
        self.assertIn("file not found", self.split())
        self.split("--map", "/downloads=" + self.old, code=0)
        self.assertEqual(self.silo(), ["A.mkv"])
        self.assertIn("no torrents", self.split("--map", "/downloads=" + self.old, "--from", "/other", code=2))
        self.assertIn("WOULD move: 1", self.split("--map", "/downloads=" + self.old, "--from", "/downloads", apply=False))

    def test_map_whole_words(self):
        self.assertEqual(sf.to_host(b"/down/x", sf.parse_maps(["/down=/a", "/down/x=/b"])), b"/b")
        self.assertEqual(sf.to_host(b"/downloads/x", sf.parse_maps(["/down=/a"])), b"/downloads/x")
        self.assertEqual(sf.to_host(b"/x/y", sf.parse_maps(["/=/a"])), b"/a/x/y")

    def test_names(self):
        odd = ["Žluť – 日本 🎵.mkv", "$(touch pwn) `id` 'q' \"d\" ; & |", "-rf", "a\nb", "\x1b[31mred", "x" * 200, " lead ", "#!", "*", "\\"]
        for n in odd:
            self.make(n.encode(), data=n.encode())
        self.make(b"latin \xe9.mkv")
        text = self.split("--commands", apply=False)
        self.split(code=0)
        self.assertEqual(len(self.silo()), len(odd) + 1)
        # The printed commands must do the same thing in a real shell.
        shutil.rmtree(self.to)
        os.mkdir(self.to)
        p = subprocess.run([sys.executable, "-I", "-B", TOOL, "split", self.bt, "--host", "alpha.example", "--to", self.to, "--out", self.out, "--commands"],
                           capture_output=True, env={"LC_ALL": "C.UTF-8", "PATH": os.environ["PATH"]})
        cmds = p.stdout.split(b"never overwrites here.\n")[1].split(b"\n\nNothing")[0].split(b"\n\nLeft")[0]
        self.assertEqual(cmds.count(b"# left out"), 3)  # a newline, a control code, bad letters
        subprocess.run(["sh", "-e"], input=cmds, check=True, cwd=self.d)
        self.assertEqual(len(self.silo()), len(odd) + 1 - 3)
        self.assertFalse(os.path.exists(os.path.join(self.d, "pwn")))
        self.assertIn("WOULD", text)

    def test_renamed_files(self):
        self.make(b"Dir", {(b"a",): b"1", (b"b",): b"2"}, write=False, resume={b"mapped_files": [b"New/x", b""]})
        os.makedirs(self.old + "/New")
        os.makedirs(self.old + "/Dir")
        open(self.old + "/New/x", "wb").write(b"1")
        open(self.old + "/Dir/b", "wb").write(b"2")
        self.split(code=0)
        self.assertEqual(self.silo(), ["Dir/b", "New/x"])

    def test_padding_is_skipped(self):
        self.make(b"Dir", {(b"a",): b"1"}, info={b"files": [{b"length": 1, b"path": [b"a"]}, {b"attr": b"p", b"length": 9, b"path": [b".pad", b"9"]}]})
        self.split(code=0)
        self.assertEqual(self.silo(), ["Dir/a"])

    # --- what must be refused ---

    def refused(self, why, **kw):
        text = self.split(**kw)
        self.assertIn(why, text)
        self.assertEqual(self.outs(), [])
        return text

    def test_two_trackers(self):
        self.make(b"A.mkv", trackers=(A, B))
        self.refused("another tracker")
        self.make(b"B.mkv", torrent={b"announce": B})  # only in the .torrent file
        self.assertEqual(self.refused("another tracker").count("another tracker"), 2)
        self.assertEqual(self.silo(), [])

    def test_lookalike_host(self):
        self.make(b"A.mkv", trackers=(b"https://evilalpha.example/a",))
        self.make(b"B.mkv", trackers=(b"https://alpha.example.evil.org/a",))
        self.make(b"C.mkv", trackers=(b"https://alpha.example@evil.org/a",))
        self.assertIn("no torrents", self.split(code=2))

    def test_path_tricks(self):
        for n, p in enumerate([[b"..", b"x"], [b"a/b"], [b""], [b"."], [b"a\0b"]]):
            self.make(b"D%d" % n, {(b"ok",): b"1"}, info={b"files": [{b"length": 1, b"path": p}]})
        self.make(b"..", write=False)
        self.make(b"E", resume={b"mapped_files": [b"/etc/passwd"]})
        self.make(b"F", resume={b"mapped_files": [b"../../x"]})
        self.make(b"G")
        text = self.split()
        self.assertEqual(text.count("isn't allowed"), 8)
        self.assertEqual(self.silo(), ["G"])

    def test_planted_symlinks(self):
        target = os.path.join(self.d, "outside")
        os.mkdir(target)
        self.make(b"Dir", {(b"a",): b"1"})
        os.symlink(target, os.path.join(self.to, "Dir"))
        self.refused("in the way")
        self.assertEqual(os.listdir(target), [])
        os.unlink(os.path.join(self.to, "Dir"))
        self.make(b"S", data=b"s" * 9, write=False)
        open(target + "/real", "wb").write(b"s" * 9)
        os.symlink(target + "/real", self.old + "/S")
        self.assertIn("symlink", self.split())
        self.assertEqual(self.silo(), ["Dir/a"])

    def test_to_must_be_real(self):
        self.make(b"A")
        os.symlink(self.to, os.path.join(self.d, "l"))
        real, self.to = self.to, os.path.join(self.d, "l")
        self.split(code=2)
        self.to = os.path.join(self.d, "l", "..", "silo")
        self.split(code=2)
        self.to = "silo"
        self.split(code=2)
        self.assertEqual(os.listdir(real), [])

    def test_never_overwrites(self):
        self.make(b"A", data=b"new")
        with open(os.path.join(self.to, "A"), "wb") as f:
            f.write(b"old")
        self.refused("different file is already there")
        self.assertEqual(open(os.path.join(self.to, "A"), "rb").read(), b"old")
        os.unlink(os.path.join(self.to, "A"))
        h = self.make(b"A", data=b"new")
        os.makedirs(self.out, exist_ok=True)
        with open(os.path.join(self.out, h + ".fastresume"), "wb") as f:
            f.write(b"mine")
        self.assertIn("output folder already has", self.split(code=1))
        self.assertEqual(open(os.path.join(self.out, h + ".fastresume"), "rb").read(), b"mine")

    def test_clashes(self):
        other = os.path.join(self.d, "old2")
        os.mkdir(other)
        self.make(b"A", data=b"one")
        self.make(b"A", data=b"two", save=other)
        self.make(b"B", {(b"f",): b"1"})
        self.make(b"B", data=b"file", save=other)
        text = self.split("--from", self.d)
        self.assertEqual(text.count("Left out: 2"), 1)
        self.assertEqual(len(self.outs()), 4)

    def test_shared_files(self):
        self.make(b"A", data=b"same")
        self.make(b"A", data=b"same", info={b"source": b"x"})
        self.assertIn("more than one torrent: 1", self.run_("list", self.bt, "--shared"))
        self.split(code=0)
        self.assertEqual((self.silo(), len(self.outs())), (["A"], 4))

    def test_states(self):
        self.make(b"unfinished", resume={b"pieces": b"\0"})
        self.make(b"partly", resume={b"file_priority": [0]})
        self.make(b"missing", write=False)
        self.make(b"size", data=b"12345")
        open(self.old + "/size", "wb").write(b"1")
        self.make(b"web", resume={b"url-list": [b"http://x.example/"]})
        self.make(b"v2", info={b"meta version": 2, b"pieces": b""}, write=False)
        self.make(b"rel", resume={b"save_path": b"downloads"})
        self.refused("Left out: 7")
        self.assertEqual(self.silo(), [])

    def test_all_or_nothing_per_torrent(self):
        self.make(b"Dir", {(b"a",): b"1", (b"b",): b"2"})
        os.unlink(self.old + "/Dir/b")
        self.refused("file not found")
        self.assertEqual(self.silo(), [])

    def test_other_disk(self):
        shm = tempfile.mkdtemp(dir="/dev/shm")
        self.addCleanup(shutil.rmtree, shm, True)
        if os.stat(shm).st_dev == os.stat(self.d).st_dev:
            self.skipTest("only one disk here")
        self.make(b"A", save=shm)
        self.refused("another disk")
        self.assertEqual(os.listdir(shm), ["A"])

    def test_damaged_state(self):
        h = self.make(b"A")
        good = open(os.path.join(self.bt, h + ".fastresume"), "rb").read()
        for bad in (b"", b"d", b"de extra", b"i5e", b"d1:ai01ee", good[:-1], good + b"x", b"l" * 5000, b"d" + b"1:ai1e" * 2 + b"e",
                    b"9999999999:x", b"d8:trackersl1:xe9:save_pathi5ee", good.replace(b"8:trackers", b"8:trackerz")):
            with open(os.path.join(self.bt, h + ".fastresume"), "wb") as f:
                f.write(bad)
            self.run_("list", self.bt)
            self.split()
            self.assertEqual((self.silo(), self.outs()), ([], []))
        with open(os.path.join(self.bt, h + ".fastresume"), "wb") as f:
            f.write(good)
        os.rename(os.path.join(self.bt, h + ".torrent"), os.path.join(self.bt, "x"))
        self.assertIn(".torrent file is missing", self.split())
        shutil.copy(os.path.join(self.bt, "x"), os.path.join(self.bt, "0" * 40 + ".torrent"))
        shutil.copy(os.path.join(self.bt, h + ".fastresume"), os.path.join(self.bt, "0" * 40 + ".fastresume"))
        self.assertIn("do not belong together", self.split())

    def test_fuzz(self):
        import random
        rnd = random.Random(1)
        h = self.make(b"Dir", {(b"a",): b"1", (b"b",): b"2"})
        for ext in (".fastresume", ".torrent"):
            p = os.path.join(self.bt, h + ext)
            good = open(p, "rb").read()
            for _ in range(400):
                b = bytearray(good)
                for _ in range(rnd.randint(1, 4)):
                    b[rnd.randrange(len(b))] = rnd.randrange(256)
                with open(p, "wb") as f:
                    f.write(b)
                sf.load(self.bt)  # must not raise
            with open(p, "wb") as f:
                f.write(good)

    def test_secret_host(self):
        self.make(b"A", trackers=(b"http://SECRETSECRETSECRET3abcdef.alpha.example/announce",))
        self.assertIn("***.alpha.example", self.run_("list", self.bt, "--torrents"))
        self.split(code=0)

    def test_arguments(self):
        self.make(b"A")
        for h in ("https://alpha.example", "alpha.example/x", "*", "example"):
            self.split(host=h, code=2)
        self.split("--map", "nonsense", code=2)
        self.split("--owner", "root", code=2)
        self.out = os.path.join(self.bt, "o")
        self.split(code=2)
        self.out = os.path.join(self.to, "o")
        self.split(code=2)
        os.mkdir(self.d + "/empty")
        open(self.d + "/torrents.db", "w").close()
        self.assertIn("torrents.db", self.run_("list", self.d + "/empty", code=2))

    # --- old names ---

    def test_oldnames(self):
        self.make(b"gone", data=b"1" * 10)
        stays = self.make(b"shared", data=b"2" * 10)
        self.make(b"shared", data=b"2" * 10, trackers=(B,))
        self.make(b"only-old", trackers=(B,))
        self.split(code=0)
        os.link(self.old + "/shared", self.old + "/second name of shared")
        for f in os.listdir(self.bt):
            t = sf.bdecode(open(os.path.join(self.bt, f), "rb").read())
            if f.endswith(".fastresume") and t[b"trackers"] == [[A]]:
                os.unlink(os.path.join(self.bt, f))
        lst = os.path.join(self.d, "list")
        text = self.run_("oldnames", self.bt, self.old, "--silo", self.to, "--out", lst, code=0)
        self.assertEqual(open(lst, "rb").read(), os.fsencode(self.old) + b"/gone\0", text)
        self.run_("oldnames", self.bt, self.old, "--silo", self.to, "--out", lst, code=2)  # never overwrites
        self.run_("oldnames", self.bt, self.to, "--silo", self.to, code=2)
        self.run_("oldnames", self.bt, self.d, "--silo", self.to, code=2)
        # Anything unknown means: don't say that something is safe.
        h = self.make(b"x", trackers=(B,), resume={b"save_path": b"/downloads"})
        self.assertIn("--map missing", self.run_("oldnames", self.bt, self.old, "--silo", self.to, code=2))
        with open(os.path.join(self.bt, h + ".fastresume"), "wb") as f:
            f.write(b"broken")
        self.assertIn("can't be read", self.run_("oldnames", self.bt, self.old, "--silo", self.to, code=2).replace("the file is damaged", "can't be read"))
        self.assertTrue(stays)

    def test_3000(self):
        for n in range(3000):
            self.make(b"Film %d.mkv" % n, data=b"%d" % n)
        t = time.time()
        self.split(code=0)
        self.assertEqual(len(self.silo()), 3000)
        self.assertLess(time.time() - t, 30)


if __name__ == "__main__":
    unittest.main(verbosity=1)
