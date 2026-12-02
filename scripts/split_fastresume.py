#!/usr/bin/env python3
"""Helps to move torrents from one qBittorrent into silos, tracker by tracker.

It works on a COPY of qBittorrent's BT_backup folder. It never deletes,
overwrites or changes a file that exists, and never prints a passkey.

  list      what is there, per tracker. Only reads.
  split     for one tracker: give its files a second name (a hardlink) in the
            silo's folder, and write copies of its saved state that use the new
            folder. Without --apply it only tells you what it would do.
  oldnames  after the move: which old names are safe to remove. Only reads.
            Use it on old DOWNLOAD folders, never on a library folder: library
            files are second names too, and would be listed.

Run it with: python3 -I split_fastresume.py list /root/move/BT_backup
Needs Python 3.9 or newer and nothing else. How to use it: docs/MIGRATE.md
"""
import argparse
import hashlib
import os
import re
import shlex
import stat
import sys
from urllib.parse import urlsplit

MAX_DEPTH = 64


class Bad(Exception):
    """A problem with one torrent. The text is shown to the person."""


# ---------------------------------------------------------------- bencode ---
# Order and bytes are kept, so writing back what was read gives the same file.

def bdecode(b):
    v, i = _dec(b, 0, 0)
    if i != len(b):
        raise Bad("the file has extra data at the end")
    return v


def _bstr(b, i):
    j = b.find(b":", i, i + 12)
    if j < 0 or not b[i:j].isdigit():
        raise Bad("the file is damaged")
    n = int(b[i:j])
    if n > len(b) - j - 1:
        raise Bad("the file is damaged (cut off)")
    return b[j + 1:j + 1 + n], j + 1 + n


def _dec(b, i, depth):
    if depth > MAX_DEPTH or i >= len(b):
        raise Bad("the file is damaged")
    c = b[i:i + 1]
    if c == b"i":
        j = b.find(b"e", i, i + 30)
        if j < 0 or not re.fullmatch(rb"-?[0-9]+", b[i + 1:j]):
            raise Bad("the file is damaged")
        return int(b[i + 1:j]), j + 1
    if c == b"l":
        out, i = [], i + 1
        while b[i:i + 1] != b"e":
            v, i = _dec(b, i, depth + 1)
            out.append(v)
        return out, i + 1
    if c == b"d":
        out, i = {}, i + 1
        while b[i:i + 1] != b"e":
            k, i = _bstr(b, i)
            if k in out:
                raise Bad("the file is damaged (same key twice)")
            out[k], i = _dec(b, i, depth + 1)
        return out, i + 1
    return _bstr(b, i)


def bencode(v):
    if isinstance(v, int):
        return b"i%de" % v
    if isinstance(v, bytes):
        return b"%d:%s" % (len(v), v)
    if isinstance(v, list):
        return b"l" + b"".join(bencode(x) for x in v) + b"e"
    return b"d" + b"".join(bencode(k) + bencode(x) for k, x in v.items()) + b"e"


def put(d, key, value):
    """Sets a key. A new one goes to its sorted place, as bencode wants."""
    if key in d:
        d[key] = value
        return
    items = list(d.items())
    at = next((n for n, (k, _) in enumerate(items) if k > key), len(items))
    items.insert(at, (key, value))
    d.clear()
    d.update(items)


# --------------------------------------------------------------- printing ---

def show(x):
    """Makes any name safe to print: no control codes, no broken letters."""
    s = x.decode("utf-8", "replace") if isinstance(x, bytes) else str(x)
    return "".join(c if c.isprintable() else "?" for c in s)


def gib(n):
    return "%.1f GiB" % (n / 2**30)


def hide(host):
    """Some trackers put the passkey into the host name."""
    return ".".join("***" if re.fullmatch(r"[a-z0-9_-]{16,}", p) and re.search(r"[0-9]", p) else p
                    for p in host.split("."))


def stop(text):
    print("STOP: " + text, file=sys.stderr)
    sys.exit(2)


# ---------------------------------------------------------------- torrent ---

def read(path):
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_CLOEXEC)
    with os.fdopen(fd, "rb") as f:
        return f.read()


def tracker_host(url):
    try:
        h = urlsplit(url.decode("ascii", "strict")).hostname
    except ValueError:
        h = None
    if not h:
        raise Bad("it has a tracker address I can't read")
    return h.lower().rstrip(".")


def hosts_in(*dicts):
    urls = []
    for d in dicts:
        if d.get(b"announce"):
            urls.append(d[b"announce"])
        for key in (b"announce-list", b"trackers"):
            for tier in d.get(key, []):
                urls += tier if isinstance(tier, list) else [tier]
    return sorted({tracker_host(u) for u in urls if u})


def clean(parts):
    for p in parts:
        if p in (b"", b".", b"..") or b"/" in p or b"\0" in p:
            raise Bad("it has a file name that isn't allowed")
    return b"/".join(parts)


def tree_files(tree, at=()):
    for k, v in tree.items():
        if b"" in v:
            yield at + (k,), v[b""].get(b"length", 0), v[b""].get(b"attr", b"")
        else:
            yield from tree_files(v, at + (k,))


class Torrent:
    def __init__(self, folder, stem):
        self.stem = stem
        self.name = stem
        base = os.path.join(folder, os.fsencode(stem))
        self.resume_raw = read(base + b".fastresume")
        self.resume = r = bdecode(self.resume_raw)
        if not isinstance(r, dict) or bencode(r) != self.resume_raw:
            raise Bad("its saved state has an unusual format")
        try:
            self.torrent_raw = read(base + b".torrent")
        except FileNotFoundError:
            raise Bad("its .torrent file is missing") from None
        t = bdecode(self.torrent_raw)
        info = t.get(b"info") if isinstance(t, dict) else None
        if not isinstance(info, dict) or not isinstance(info.get(b"name"), bytes):
            raise Bad("its .torrent file is damaged")
        if b"info" in r and r[b"info"] != info:
            raise Bad("its two files do not belong together")
        raw = bencode(info)
        if raw not in self.torrent_raw:
            raise Bad("its .torrent file has an unusual format")
        if stem not in (hashlib.sha1(raw).hexdigest(), hashlib.sha256(raw).hexdigest()[:40]):
            raise Bad("its two files do not belong together")
        self.v1 = b"pieces" in info
        self.info = info
        self.name = show(r.get(b"qBt-name") or info.get(b"name.utf-8") or info[b"name"])
        self.hosts = hosts_in(t, r)
        self.webseeds = any(x.get(k) for x in (t, r) for k in (b"url-list", b"httpseeds"))
        self.seeded = r.get(b"seeding_time", 0)
        self.save_path = r.get(b"save_path") or r.get(b"qBt-savePath") or b""
        self.files = self._files()
        self.size = sum(n for _, n in self.files)

    def _files(self):
        """[(path below the save folder, size)], without padding."""
        info = self.info
        name = info.get(b"name.utf-8") or info[b"name"]
        if self.v1 and b"files" in info:
            raw = [((name,) + tuple(f.get(b"path.utf-8") or f[b"path"]), f[b"length"], f.get(b"attr", b"")) for f in info[b"files"]]
        elif self.v1:
            raw = [((name,), info[b"length"], b"")]
        else:
            raw = [(p, n, a) for p, n, a in tree_files(info.get(b"file tree", {}))]
            if not (len(raw) == 1 and raw[0][0] == (name,)):
                raw = [((name,) + p, n, a) for p, n, a in raw]
        if not raw:
            raise Bad("it holds no files")
        renamed = self.resume.get(b"mapped_files", [])
        if renamed and len(renamed) != len(raw):
            raise Bad("its list of renamed files doesn't fit")
        out = []
        for n, (parts, size, attr) in enumerate(raw):
            if b"p" in attr:
                continue
            if b"l" in attr:
                raise Bad("it contains a symlink")
            if renamed and renamed[n]:
                parts = tuple(renamed[n].split(b"/"))
            if not isinstance(size, int) or size < 0:
                raise Bad("its .torrent file is damaged")
            out.append((clean(parts), size))
        return out

    def finished(self):
        r = self.resume
        if r.get(b"unfinished"):
            return False
        have = r.get(b"pieces", b"")
        if not have:
            return bool(r.get(b"seed_mode"))
        if self.v1 and len(have) != len(self.info[b"pieces"]) // 20:
            return False
        return all(x & 1 for x in have)

    def partly_chosen(self):
        return any(p == 0 for p in self.resume.get(b"file_priority", []))


def load(folder):
    """-> torrents, [(name, problem)]"""
    folder = os.fsencode(folder)
    if not os.path.isdir(folder):
        stop("%s is not a folder" % show(folder))
    names = os.listdir(folder)
    good, bad = [], []
    for n in sorted(names):
        if not n.endswith(b".fastresume"):
            continue
        stem = os.fsdecode(n[:-len(b".fastresume")])
        try:
            if not re.fullmatch(r"[0-9a-f]{40}", stem):
                raise Bad("its file name is unusual")
            good.append(Torrent(folder, stem))
        except Bad as e:
            bad.append((show(stem), str(e)))
        except (OSError, ValueError, KeyError, TypeError, AttributeError, RecursionError):
            bad.append((show(stem), "its files can't be read"))
    if not good and not bad:
        hint = ""
        for d in (folder, os.path.dirname(os.path.abspath(folder))):
            if os.path.exists(os.path.join(d, b"torrents.db")):
                hint = " qBittorrent keeps it in torrents.db. See docs/MIGRATE.md, step 2."
        stop("no saved torrents found here." + hint)
    return good, bad


# ------------------------------------------------------------------ paths ---

def full(text, what):
    p = os.fsencode(text)
    if not p.startswith(b"/") or p.startswith(b"//"):
        stop("%s must be a full path, starting with one /" % what)
    n = os.path.normpath(p)
    if b".." in p.split(b"/"):
        stop("%s must not contain .." % what)
    return n


def inside(path, folder):
    return path == folder or path.startswith(folder.rstrip(b"/") + b"/")


def parse_maps(values):
    out = []
    for v in values:
        if v.count("=") != 1:
            stop("--map must look like /old/path=/real/path")
        a, b = v.split("=")
        out.append((full(a, "--map"), full(b, "--map")))
    return sorted(out, key=lambda m: -len(m[0]))


def to_host(path, maps):
    """The old client may see its files under another path than this computer."""
    if not path.startswith(b"/"):
        raise Bad("its folder is not a full path")
    path = os.path.normpath(path)
    for a, b in maps:
        if inside(path, a):
            return os.path.normpath(b + b"/" + path[len(a.rstrip(b"/")):])
    return path


def host_ok(host, wanted):
    return any(host == w or host.endswith("." + w) for w in wanted)


def unreadable(bad):
    if bad:
        print("\nNOT READABLE (could belong to any tracker): %d" % len(bad))
        for n, w in bad:
            print("  %s: %s" % (n, w))


# ------------------------------------------------------------------- list ---

def cmd_list(a):
    maps = parse_maps(a.map)
    good, bad = load(a.backup)
    groups, users = {}, {}
    for t in good:
        groups.setdefault(" + ".join(sorted({hide(h) for h in t.hosts})) or "(no tracker)", []).append(t)
        try:
            d = to_host(t.save_path, maps)
        except Bad:
            continue
        for rel, _ in t.files:
            users.setdefault(d + b"/" + rel, []).append(t)
    print("%7s %9s %11s %12s  %s" % ("torrents", "finished", "size", "least seeded", "tracker"))
    for g, ts in sorted(groups.items(), key=lambda x: -len(x[1])):
        done = [t for t in ts if t.finished()]
        low = "%.0f h" % (min(t.seeded for t in done) / 3600) if done else "-"
        print("%8d %9d %11s %12s  %s" % (len(ts), len(done), gib(sum(t.size for t in ts)), low, g))
    print()
    print("Old folders (as the old client sees them -> on this computer):")
    folders = {}
    for t in good:
        folders[t.save_path] = folders.get(t.save_path, 0) + 1
    for f, n in sorted(folders.items(), key=lambda x: -x[1])[:40]:
        try:
            real = to_host(f, maps)
            mark = "" if os.path.isdir(real) else "   NOT FOUND: you need --map"
        except Bad:
            real, mark = f, "   not a full path"
        print("%8d  %s -> %s%s" % (n, show(f), show(real), mark))
    shared = {p: ts for p, ts in users.items() if len(ts) > 1}
    print("\nFiles used by more than one torrent: %d" % len(shared))
    if a.shared:
        for p, ts in sorted(shared.items()):
            print("  %s  (%d torrents)" % (show(p), len(ts)))
    mixed = [t for t in good if len({h for h in t.hosts}) > 1]
    if mixed:
        print("Torrents with more than one tracker host: %d. Look at these yourself." % len(mixed))
    if a.torrents:
        print()
        for g, ts in sorted(groups.items()):
            print(g)
            for t in sorted(ts, key=lambda t: t.name.lower()):
                print("  %s  %s%s" % (t.stem, t.name, "" if t.finished() else "  (not finished)"))
    problems(bad)
    return 0


def problems(bad):
    if bad:
        print("\nLeft out: %d" % len(bad))
        for n, why in bad:
            print("  %s: %s" % (n, why))


# ------------------------------------------------------------------ split ---

class Plan:
    """What has been planned so far, so that two torrents can't fight."""

    def __init__(self, to):
        self.to = to
        self.files = {}  # path below `to` -> (dev, ino)
        self.dirs = set()

    def add(self, rel, ident):
        parts = rel.split(b"/")
        for n in range(1, len(parts)):
            up = b"/".join(parts[:n])
            if up in self.files:
                raise Bad("a file is in the way: %s" % show(up))
        if rel in self.dirs:
            raise Bad("a folder is in the way: %s" % show(rel))
        if self.files.get(rel, ident) != ident:
            raise Bad("another torrent has a different file called %s. Use a second --to folder and --from" % show(rel))

    def keep(self, links):
        for rel, _, ident in links:
            self.files[rel] = ident
            parts = rel.split(b"/")
            for n in range(1, len(parts)):
                self.dirs.add(b"/".join(parts[:n]))


def open_dir(at, name):
    # O_NOFOLLOW: a symlink planted in the silo's folder must not lead us away.
    return os.open(name, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW | os.O_CLOEXEC, dir_fd=at)


def look(to_fd, rel):
    """What is at rel below the silo folder? -> stat or None"""
    parts = rel.split(b"/")
    fd = os.dup(to_fd)
    try:
        for p in parts[:-1]:
            try:
                nxt = open_dir(fd, p)
            except FileNotFoundError:
                return None
            except OSError:
                raise Bad("something that is not a folder is in the way: %s" % show(p)) from None
            os.close(fd)
            fd = nxt
        try:
            return os.stat(parts[-1], dir_fd=fd, follow_symlinks=False)
        except FileNotFoundError:
            return None
    finally:
        os.close(fd)


def link(to_fd, src, rel, ident, owner):
    parts = rel.split(b"/")
    fd = os.dup(to_fd)
    try:
        for p in parts[:-1]:
            try:
                os.mkdir(p, 0o775, dir_fd=fd)
                made = True
            except FileExistsError:
                made = False
            nxt = open_dir(fd, p)
            os.close(fd)
            fd = nxt
            if made and owner:
                os.fchown(fd, *owner)
        try:
            os.link(src, parts[-1], dst_dir_fd=fd, follow_symlinks=False)
            new = True
        except FileExistsError:
            new = False
        st = os.stat(parts[-1], dir_fd=fd, follow_symlinks=False)
        if (st.st_dev, st.st_ino) != ident:
            raise Bad("a different file is already there: %s" % show(rel))
        return new
    finally:
        os.close(fd)


def check(t, maps, to_fd, plan, only_from):
    """-> links to make, or Bad"""
    if not t.v1:
        raise Bad("it is a v2-only torrent. Move it by hand")
    if t.webseeds:
        raise Bad("it also downloads from a website (web seed). Move it by hand")
    if t.partly_chosen():
        raise Bad("only some of its files were chosen. Move it by hand")
    if not t.finished():
        raise Bad("it is not finished")
    d = to_host(t.save_path, maps)
    dev = os.fstat(to_fd).st_dev
    links = []
    for rel, size in t.files:
        src = d + b"/" + rel
        if inside(os.path.normpath(src), plan.to):
            raise Bad("it already uses the new folder")
        try:
            st = os.lstat(src)
        except OSError:
            raise Bad("file not found: %s" % show(src)) from None
        if stat.S_ISLNK(st.st_mode):
            raise Bad("this is a symlink: %s" % show(src))
        if not stat.S_ISREG(st.st_mode):
            raise Bad("this is not a normal file: %s" % show(src))
        if st.st_size != size:
            raise Bad("wrong size: %s" % show(src))
        if st.st_dev != dev:
            raise Bad("it is on another disk or dataset than the new folder")
        ident = (st.st_dev, st.st_ino)
        plan.add(rel, ident)
        there = look(to_fd, rel)
        if there and (there.st_dev, there.st_ino) != ident:
            raise Bad("a different file is already there: %s" % show(rel))
        links.append((rel, src, ident))
    # Two entries of one torrent with the same name would be one file.
    if len({r for r, _, _ in links}) != len(links):
        raise Bad("two of its files have the same name")
    return links


def new_state(t, to):
    r = bdecode(t.resume_raw)
    put(r, b"save_path", to)
    put(r, b"qBt-savePath", to)  # also turns automatic folders off
    if r.get(b"qBt-downloadPath"):
        put(r, b"qBt-downloadPath", b"")
    put(r, b"paused", 1)  # stopped, so you can start small batches
    put(r, b"auto_managed", 0)
    return bencode(r)


def write_new(fd, name, data, owner):
    """Writes a file that must not exist. The same content is fine."""
    try:
        f = os.open(name, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW | os.O_CLOEXEC, 0o600, dir_fd=fd)
    except FileExistsError:
        g = os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_CLOEXEC, dir_fd=fd)
        with os.fdopen(g, "rb") as h:
            if h.read() != data:
                raise Bad("the output folder already has a different %s" % name) from None
        return
    with os.fdopen(f, "wb") as h:
        h.write(data)
        h.flush()
        os.fsync(h.fileno())
        if owner:
            os.fchown(h.fileno(), *owner)


def cmd_split(a):
    maps = parse_maps(a.map)
    wanted = [h.lower().strip(".") for h in a.host]
    if any(not re.fullmatch(r"[a-z0-9.-]+", w) or "." not in w for w in wanted):
        stop("--host must look like tracker.example.org, without https:// or anything behind it")
    owner = None
    if a.owner:
        m = re.fullmatch(r"(\d+):(\d+)", a.owner)
        if not m:
            stop("--owner must look like 911:911")
        owner = (int(m[1]), int(m[2]))
        if owner != (os.geteuid(), os.getegid()) and os.geteuid() != 0:
            stop("--owner works only as root")
    elif os.geteuid() == 0 and a.apply:
        stop("you are root: add --owner with the silo's user, for example --owner 911:911")
    to, out = full(a.to, "--to"), full(a.out, "--out")
    backup = os.path.realpath(os.fsencode(a.backup))
    only = full(a.old_folder, "--from") if a.old_folder else None
    if inside(os.path.realpath(out), backup) or inside(os.path.realpath(out), to):
        stop("--out must not be inside the backup or the silo folder")
    try:
        to_fd = os.open(to, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW | os.O_CLOEXEC)
    except OSError:
        stop("%s is not a folder. Start the silo once, it makes its own folder" % show(to))
    if os.path.realpath(to) != to:
        stop("--to goes through a symlink. Use the real path: %s" % show(os.path.realpath(to)))

    good, bad = load(a.backup)
    plan, todo, mixed, nlinks = Plan(to), [], [], 0
    for t in good:
        mine = [h for h in t.hosts if host_ok(h, wanted)]
        if not mine:
            continue
        if len(mine) != len(t.hosts):
            mixed.append((t.name, "it also uses another tracker. Decide yourself"))
            continue
        if only:
            try:
                if not inside(to_host(t.save_path, maps), only) and not inside(os.path.normpath(t.save_path), only):
                    continue
            except Bad:
                continue
        try:
            links = check(t, maps, to_fd, plan, only)
            plan.keep(links)
            todo.append((t, links))
            nlinks += len(links)
        except Bad as e:
            mixed.append((t.name, str(e)))
    if not todo and not mixed:
        unreadable(bad)
        stop("no torrents of this tracker found. Try: list")
    print("%s: %d torrents, %d files, %s" % ("Moving" if a.apply else "WOULD move", len(todo), nlinks,
                                             gib(sum(t.size for t, _ in todo))))
    if a.commands:
        print("\n# The same links as commands, for reading. ln never overwrites here.")
        for _, links in todo:
            for rel, src, _ in links:
                dst = to + b"/" + rel
                # A terminal could obey control codes hidden in a name.
                if show(src + dst) != (src + dst).decode("utf-8", "surrogateescape"):
                    print("# left out, unusual letters in the name (--apply can do it): %s" % show(rel))
                    continue
                q = [shlex.quote(os.fsdecode(x)) for x in (os.path.dirname(dst), src, dst)]
                print("mkdir -p -- %s && ln -T -- %s %s" % tuple(q))
        print()
    done = 0
    if a.apply:
        try:
            os.makedirs(out, mode=0o700, exist_ok=True)
            out_fd = os.open(out, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW | os.O_CLOEXEC)
        except OSError as e:
            stop("can't use the output folder: %s" % e.strerror)
        for t, links in todo:
            try:
                for rel, src, ident in links:
                    link(to_fd, src, rel, ident, owner)
                # Saved state last: it exists only if every file is in place.
                write_new(out_fd, t.stem + ".torrent", t.torrent_raw, owner)
                write_new(out_fd, t.stem + ".fastresume", new_state(t, to), owner)
                done += 1
            except Bad as e:
                mixed.append((t.name, str(e)))
            except OSError as e:
                mixed.append((t.name, e.strerror or "failed"))
        print("Done: %d torrents. The old names are untouched." % done)
        print("Saved state for the silo is in %s. It holds passkeys: keep it private." % show(out))
    problems(mixed)
    unreadable(bad)
    if not a.apply:
        print("\nNothing was changed. Add --apply to do it.")
    return 1 if a.apply and done != len(todo) else 0


# --------------------------------------------------------------- oldnames ---

def walk_files(top):
    def fail(e):
        stop("can't read %s: %s" % (show(os.fsencode(e.filename or "")), e.strerror))
    for d, dirs, files in os.walk(top, onerror=fail):
        for f in files:
            p = os.path.join(d, f)
            st = os.lstat(p)
            if stat.S_ISREG(st.st_mode):
                yield p, st


def cmd_oldnames(a):
    maps = parse_maps(a.map)
    old, silo = full(a.old, "the old folder"), full(a.silo, "--silo")
    for p in (old, silo):
        if os.path.realpath(p) != p or not os.path.isdir(p):
            stop("%s must be a real folder" % show(p))
    if inside(old, silo) or inside(silo, old):
        stop("the old folder and the silo folder must be separate")
    good, bad = load(a.backup)
    if bad:
        problems(bad)
        stop("some torrents can't be read, so I can't tell which files they use")
    used_paths, used_ids = set(), set()
    for t in good:
        try:
            d = to_host(t.save_path, maps)
        except Bad as e:
            stop("%s: %s" % (t.name, e))
        for rel, _ in t.files:
            p = d + b"/" + rel
            used_paths.add(p)
            try:
                st = os.stat(p)
                used_ids.add((st.st_dev, st.st_ino))
                used_paths.add(os.path.realpath(p))
            except OSError:
                # Not found: either an unfinished torrent or a missing --map.
                if t.finished():
                    stop("%s: file not found. Is a --map missing?" % t.name)
    have = {(st.st_dev, st.st_ino) for _, st in walk_files(silo)}
    safe, busy, keep = [], 0, 0
    for p, st in walk_files(old):
        ident = (st.st_dev, st.st_ino)
        if ident not in have:
            keep += 1
        elif ident in used_ids or p in used_paths:
            busy += 1
        else:
            safe.append(p)
    print("Old names you can remove (the silo has the same file): %d" % len(safe))
    print("Old names the old client still uses:                   %d" % busy)
    print("Files the silo does not have. Keep these:              %d" % keep)
    if a.out:
        try:
            fd = os.open(os.fsencode(a.out), os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW | os.O_CLOEXEC, 0o600)
        except OSError as e:
            stop("can't write --out: %s" % e.strerror)
        with os.fdopen(fd, "wb") as f:
            f.write(b"".join(p + b"\0" for p in safe))
        print("Their names are in %s. Nothing was removed." % show(a.out))
    else:
        for p in safe:
            print("  " + show(p))
    return 0


def main(argv=None):
    for s in (sys.stdout, sys.stderr):
        s.reconfigure(errors="backslashreplace")
    os.umask(0o002)
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = ap.add_subparsers(dest="cmd", required=True)

    def common(p):
        p.add_argument("--map", action="append", default=[], metavar="OLD=REAL",
                       help="the old client's path = the real path, for example --map /downloads=/tank/downloads")

    p = sub.add_parser("list", help="what is there, per tracker")
    p.add_argument("backup", help="a copy of BT_backup")
    p.add_argument("--torrents", action="store_true", help="also list every torrent")
    p.add_argument("--shared", action="store_true", help="also list files used by several torrents")
    common(p)
    p.set_defaults(f=cmd_list)

    p = sub.add_parser("split", help="prepare one tracker's torrents for its silo")
    p.add_argument("backup", help="a copy of BT_backup")
    p.add_argument("--host", action="append", required=True, help="tracker host. Subdomains count too. May be repeated")
    p.add_argument("--to", required=True, help="the silo's torrent folder")
    p.add_argument("--out", required=True, help="new folder for the changed saved state")
    p.add_argument("--from", dest="old_folder", help="only torrents saved below this old folder")
    p.add_argument("--owner", help="user:group for new folders and files, for example 911:911")
    p.add_argument("--commands", action="store_true", help="also print the links as shell commands")
    p.add_argument("--apply", action="store_true", help="really do it")
    common(p)
    p.set_defaults(f=cmd_split)

    p = sub.add_parser("oldnames", help="which old names are safe to remove")
    p.add_argument("backup", help="a NEW copy of BT_backup, made after removing the torrents there")
    p.add_argument("old", help="the old download folder. Never a library folder")
    p.add_argument("--silo", required=True, help="the silo's torrent folder")
    p.add_argument("--out", help="write the names to this new file, separated by zero bytes")
    common(p)
    p.set_defaults(f=cmd_oldnames)

    a = ap.parse_args(argv)
    return a.f(a)


if __name__ == "__main__":
    sys.exit(main())
