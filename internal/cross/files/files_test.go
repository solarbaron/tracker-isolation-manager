package files

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func setup(t *testing.T) (string, *Root) {
	t.Helper()
	d := t.TempDir()
	for _, x := range []string{"silos/a/torrents/Show", "silos/b/torrents", "silos/c/torrents"} {
		ok(t, os.MkdirAll(filepath.Join(d, x), 0o755))
	}
	put(t, d, "silos/a/torrents/Show/e1.mkv", "one")
	put(t, d, "silos/a/torrents/Show/sub/e2.mkv", "two!")
	put(t, d, "silos/c/torrents/secret.mkv", "secret")
	r, err := Open(d)
	ok(t, err)
	t.Cleanup(r.Close)
	return d, r
}

func ok(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func put(t *testing.T, d, rel, s string) {
	t.Helper()
	ok(t, os.MkdirAll(filepath.Dir(filepath.Join(d, rel)), 0o755))
	ok(t, os.WriteFile(filepath.Join(d, rel), []byte(s), 0o644))
}

func target(t *testing.T, r *Root) int {
	t.Helper()
	fd, err := r.Dir("silos/b/torrents/cross", 2, os.Getuid(), os.Getgid())
	ok(t, err)
	t.Cleanup(func() { syscall.Close(fd) })
	return fd
}

func TestLinkAll(t *testing.T) {
	d, r := setup(t)
	fd := target(t, r)
	l, err := r.List("silos/a/torrents/Show", 0)
	ok(t, err)
	if len(l) != 2 {
		t.Fatal(l)
	}
	pairs := []Pair{{"silos/a/torrents/Show/e1.mkv", "New/e1.mkv"}, {"silos/a/torrents/Show/sub/e2.mkv", "New/x/y.mkv"}}
	for range 2 { // the second time everything is already there
		ok(t, r.LinkAll(Hardlink, fd, pairs, os.Getuid(), os.Getgid()))
	}
	a, _ := os.Stat(filepath.Join(d, "silos/a/torrents/Show/sub/e2.mkv"))
	b, err := os.Stat(filepath.Join(d, "silos/b/torrents/cross/New/x/y.mkv"))
	ok(t, err)
	if !os.SameFile(a, b) {
		t.Error("not a hardlink")
	}
}

func TestLinkNeverOverwritesAndUndoes(t *testing.T) {
	d, r := setup(t)
	fd := target(t, r)
	put(t, d, "silos/b/torrents/cross/New/taken.mkv", "mine")
	err := r.LinkAll(Hardlink, fd, []Pair{{"silos/a/torrents/Show/e1.mkv", "New/e1.mkv"}, {"silos/a/torrents/Show/sub/e2.mkv", "New/taken.mkv"}}, os.Getuid(), os.Getgid())
	if err == nil {
		t.Fatal("overwrote")
	}
	if b, _ := os.ReadFile(filepath.Join(d, "silos/b/torrents/cross/New/taken.mkv")); string(b) != "mine" {
		t.Error("changed")
	}
	if _, err := os.Lstat(filepath.Join(d, "silos/b/torrents/cross/New/e1.mkv")); err == nil {
		t.Error("left half a match behind")
	}
}

func TestSymlinksAreNeverFollowed(t *testing.T) {
	d, r := setup(t)
	fd := target(t, r)
	sec := filepath.Join(d, "silos/c/torrents/secret.mkv")
	ok(t, os.Symlink(sec, filepath.Join(d, "silos/a/torrents/link.mkv")))
	ok(t, os.Symlink("../../c/torrents", filepath.Join(d, "silos/a/torrents/dir")))
	ok(t, os.Symlink(sec, filepath.Join(d, "silos/a/torrents/Show/in.mkv")))
	ok(t, syscall.Mkfifo(filepath.Join(d, "silos/a/torrents/Show/pipe"), 0o600))
	// The target client may plant links in its own folder.
	ok(t, os.Symlink(filepath.Join(d, "silos/c/torrents"), filepath.Join(d, "silos/b/torrents/cross/Evil")))
	ok(t, os.Symlink(filepath.Join(d, "silos/c/torrents/new"), filepath.Join(d, "silos/b/torrents/cross/dangling.mkv")))
	for _, p := range []Pair{
		{"silos/a/torrents/link.mkv", "x"}, {"silos/a/torrents/dir/secret.mkv", "x"}, {"silos/a/torrents/Show/in.mkv", "x"},
		{"silos/a/torrents/Show/pipe", "x"}, {"silos/a/torrents/Show", "x"},
		{"silos/a/torrents/Show/e1.mkv", "Evil/x.mkv"}, {"silos/a/torrents/Show/e1.mkv", "dangling.mkv"},
		{"silos/a/torrents/Show/e1.mkv", "../up.mkv"}, {"../outside", "x"}, {"silos/a/torrents/Show/e1.mkv", "/abs"},
	} {
		for _, k := range []string{Hardlink, Reflink} {
			if err := r.LinkAll(k, fd, []Pair{p}, os.Getuid(), os.Getgid()); err == nil {
				t.Errorf("%s %v worked", k, p)
			}
		}
	}
	if r.Exists("silos/a/torrents/link.mkv") && func() bool { l, _ := r.List("silos/a/torrents/link.mkv", 0); return len(l) > 0 }() {
		t.Error("a link was listed")
	}
	if r.IsDir("silos/a/torrents/dir") || r.Exists("silos/a/torrents/dir/secret.mkv") {
		t.Error("followed a folder link")
	}
	l, err := r.List("silos/a/torrents/Show", 0)
	if err != nil || len(l) != 2 {
		t.Error(l, err)
	}
	if es, _ := os.ReadDir(filepath.Join(d, "silos/c/torrents")); len(es) != 1 {
		t.Error("another silo was changed")
	}
	ok(t, os.Symlink(filepath.Join(d, "silos/c"), filepath.Join(d, "silos/d")))
	if fd, err := r.Dir("silos/d/torrents/cross", 2, os.Getuid(), os.Getgid()); err == nil {
		syscall.Close(fd)
		t.Error("made a folder through a link")
	}
}

func TestReflink(t *testing.T) {
	d, r := setup(t)
	fd := target(t, r)
	put(t, d, "silos/a/torrents/big.mkv", strings.Repeat("0123456789abcdef", 100000))
	if err := r.Test(Reflink, "silos/a/torrents/big.mkv", fd, os.Getuid(), os.Getgid()); err != nil {
		// Must fail loudly, and leave nothing.
		if es, _ := os.ReadDir(filepath.Join(d, "silos/b/torrents/cross")); len(es) != 0 {
			t.Error("left something behind")
		}
		t.Skip("no reflinks here: ", err)
	}
	ok(t, r.LinkAll(Reflink, fd, []Pair{{"silos/a/torrents/big.mkv", "big.mkv"}}, os.Getuid(), os.Getgid()))
	dst := filepath.Join(d, "silos/b/torrents/cross/big.mkv")
	if yes, known := Shared(dst); known && !yes {
		t.Error("a full copy")
	}
	ok(t, os.WriteFile(dst, bytes.Repeat([]byte("x"), 1600000), 0o644))
	if yes, known := Shared(dst); known && yes {
		t.Error("a full copy was not noticed")
	}
	if b, _ := os.ReadFile(filepath.Join(d, "silos/a/torrents/big.mkv")); b[0] != '0' {
		t.Error("the source changed")
	}
}

func TestOtherFileSystemFails(t *testing.T) {
	src, err := os.MkdirTemp("/dev/shm", "cs-")
	if err != nil {
		t.Skip(err)
	}
	defer os.RemoveAll(src)
	ok(t, os.WriteFile(filepath.Join(src, "f"), []byte("x"), 0o644))
	_, r := setup(t)
	fd := target(t, r)
	o, err := Open(src)
	ok(t, err)
	defer o.Close()
	for _, k := range []string{Hardlink, Reflink} {
		err := o.Test(k, "f", fd, os.Getuid(), os.Getgid())
		if err == nil {
			t.Errorf("%s across file systems", k)
		}
		if e := Unsupported(k, "tank", err); !strings.Contains(e.Error(), "tank") {
			t.Error(e)
		}
	}
}

func s(x string) string { return fmt.Sprintf("%d:%s", len(x), x) }

func TestTorrentFiles(t *testing.T) {
	one := "d4:infod6:lengthi3e4:name" + s("a.mkv") + "ee"
	if l, err := TorrentFiles([]byte(one)); err != nil || len(l) != 1 || l[0] != (File{"a.mkv", 3}) {
		t.Error(l, err)
	}
	many := "d4:infod5:filesld6:lengthi3e4:pathl" + s("x") + s("y.mkv") + "eed4:attr1:p6:lengthi9e4:pathl" + s(".pad") + s("9") + "eee4:name" + s("Show") + "ee"
	if l, err := TorrentFiles([]byte(many)); err != nil || len(l) != 1 || l[0] != (File{"Show/x/y.mkv", 3}) {
		t.Error(l, err)
	}
	utf := "d4:infod6:lengthi3e4:name" + s("old") + "10:name.utf-8" + s("new") + "ee"
	if l, _ := TorrentFiles([]byte(utf)); len(l) != 1 || l[0].Rel != "new" {
		t.Error(l)
	}
	for _, bad := range []string{
		"", "d", "de", one + "x", strings.Repeat("l", 100),
		"d4:infod6:lengthi3e4:name" + s("..") + "ee",
		"d4:infod6:lengthi3e4:name" + s("a/b") + "ee",
		"d4:infod6:lengthi3e4:name" + s("") + "ee",
		"d4:infod6:lengthi-3e4:name" + s("a") + "ee",
		"d4:infod6:lengthi3e4:name" + s("a\nb") + "ee",
		"d4:infod5:filesld6:lengthi3e4:pathl" + s("..") + s("x") + "eee4:name" + s("S") + "ee",
		"d4:infod5:filesld6:lengthi3e4:pathleee4:name" + s("S") + "ee",
		"d4:infod4:attr1:l6:lengthi3e4:name" + s("a") + "ee",
		"d4:infod6:lengthi3e12:meta versioni2e4:name" + s("a") + "ee",
		"d4:infod4:name" + s("a") + "4:name" + s("b") + "6:lengthi3eee",
	} {
		if l, err := TorrentFiles([]byte(bad)); err == nil {
			t.Errorf("%q gave %v", bad, l)
		}
	}
}

func FuzzTorrentFiles(f *testing.F) {
	f.Add([]byte("d4:infod6:lengthi3e4:name5:a.mkvee"))
	f.Fuzz(func(t *testing.T, b []byte) {
		l, err := TorrentFiles(b)
		for _, x := range l {
			if err == nil && !CleanRel(x.Rel) {
				t.Error(x.Rel)
			}
		}
	})
}

func TestMatch(t *testing.T) {
	have := []File{{"S/a.mkv", 10}, {"S/b.mkv", 10}, {"S/c.nfo", 3}}
	for _, c := range []struct {
		want   []File
		strict bool
		ok     bool
	}{
		{[]File{{"S/a.mkv", 10}, {"S/c.nfo", 3}}, true, true},
		{[]File{{"T/a.mkv", 10}}, true, false},
		{[]File{{"S/a.mkv", 11}}, true, false},
		{[]File{{"T/b.mkv", 10}}, false, true},
		{[]File{{"T/new.nfo", 3}}, false, true},
		{[]File{{"T/unclear.mkv", 10}}, false, false},
		{[]File{{"T/x.nfo", 3}, {"T/y.nfo", 3}}, false, false},
		{nil, true, false},
	} {
		if _, ok := Match(c.want, have, c.strict); ok != c.ok {
			t.Errorf("%v strict=%v: %v", c.want, c.strict, ok)
		}
	}
	if m, _ := Match([]File{{"T/b.mkv", 10}}, have, false); m["T/b.mkv"] != "S/b.mkv" {
		t.Error(m)
	}
}

func TestParseLog(t *testing.T) {
	l := ParseLog(`2026-12-02 20:44:02.023 warn: Using seasonFromEpisodes or includeSingleEpisodes with dataDirs requires a specific data structure and likely needs a maxDataDepth of 3, please read
2026-12-02 20:44:02.099 info: [search] (1/5) Searching for /view/a/0/Bad.mkv | MediaType: MOVIE | IDs: NONE
2026-12-02 20:44:02.152 info: [search] Found Bad.mkv [a2cfe55c...] on FakeTracker by MATCH from dataDir (/view/a/0/Bad [x].mkv) - saved
2026-12-02 20:44:03.152 info: [search] Found Nice S01 [Nice.Pack [a2cfe55d...]] on FakeTracker by MATCH_SIZE_ONLY from dataDir (Nice S01 [/view/a/0/Nice.Pack]) - saved
2026-12-02 20:44:03.200 error: [torznab] Failed to reach http://prowlarr:9696/7/api
Error: stack line`)
	if l.Searched != 1 || len(l.Problems) != 1 || len(l.Matches) != 2 {
		t.Fatalf("%+v", l)
	}
	if l.Matches[0] != (LogMatch{"a2cfe55c", "/view/a/0/Bad [x].mkv", true}) || l.Matches[1] != (LogMatch{"a2cfe55d", "/view/a/0/Nice.Pack", false}) {
		t.Errorf("%+v", l.Matches)
	}
}

func TestBestSource(t *testing.T) {
	l := Log{Matches: []LogMatch{{"a", "weak1", false}, {"a", "exact", true}, {"a", "weak2", false}, {"a", "exact2", true}, {"b", "first", false}, {"b", "second", false}}}
	if m := l.Sources(); m["a"] != "exact" || m["b"] != "first" {
		t.Error(m)
	}
}

func TestWhy(t *testing.T) {
	if Why(nil) != nil || Why(ErrCopied) != ErrCopied || !strings.Contains(Why(&os.LinkError{Err: syscall.EXDEV, Old: "/secret", New: "/b"}).Error(), "same file system") {
		t.Error("wrong words")
	}
	if !errors.Is(Why(fmt.Errorf("x: %w", ErrCopied)), ErrCopied) {
		t.Error("lost the reason")
	}
}
