package guard

import (
	"bytes"
	"strings"
	"testing"

	"tim/internal/bencode"
	"tim/internal/spec"
)

const goodURL = "https://t.tracker-a.org/PASSKEY123/announce"

var dom = []string{"tracker-a.org"}

const info = "6:lengthi1e4:name1:a12:piece lengthi16384e6:pieces20:aaaaaaaaaaaaaaaaaaaa7:privatei1e"

// build writes a torrent from parts: top goes before "info", in is added to it.
func build(top, in string) []byte { return []byte("d" + top + "4:infod" + info + in + "ee") }

var ann = "8:announce" + s(goodURL)

func TestParserTricks(t *testing.T) {
	evil := "https://tracker-b.org/PASSKEY123/announce"
	cases := []struct {
		name string
		in   []byte
		ok   bool
	}{
		{"plain", build(ann, ""), true},
		{"keys out of order", []byte("d4:infod" + info + "e" + ann + "7:comment2:hie"), true},
		{"unknown top-level key", build(ann+"9:publisher3:abc", ""), true},
		{"source flag in info", build(ann, "6:source3:ABC"), true},
		{"empty web seed", build(ann+"8:url-list0:", ""), true},
		{"empty web seed list", build(ann+"8:url-listle", ""), true},
		{"empty announce, list", build("8:announce0:13:announce-listll"+s(goodURL)+"ee", ""), true},

		{"repeated announce", build(ann+"8:announce"+s(evil), ""), false},
		{"repeated info", []byte("d" + ann + "4:infod" + info + "e4:infod" + info + "ee"), false},
		{"repeated private", build(ann, "7:privatei0e"), false},
		{"repeated key deep inside", build(ann, "1:zd1:ai1e1:ai2ee"), false},
		{"upper case key", build(ann+"8:Announce"+s(evil), ""), false},
		{"key with space", build(ann+"9:announce "+s(evil), ""), false},
		{"upper case list", build(ann+"13:ANNOUNCE-LISTll"+s(evil)+"ee", ""), false},
		{"announce inside info", build(ann, "8:announce"+s(evil)), false},
		{"list inside info", build(ann, "13:announce-listll"+s(evil)+"ee"), false},
		{"nodes inside info", build(ann, "5:nodesll1:ai1eee"), false},
		{"magnet inside", build(ann+"10:magnet-uri"+s("magnet:?xt=urn:btih:x&tr="+evil), ""), false},
		{"info is text", []byte("d" + ann + "4:info1:a10:magnet-uri1:xe"), false},
		{"no info", []byte("d" + ann + "e"), false},
		{"list entry is text", build(ann+"13:announce-listl"+s(evil)+"e", ""), false},
		{"list is text", build(ann+"13:announce-list"+s(evil), ""), false},
		{"announce is a list", build("8:announcel"+s(goodURL)+"e", ""), false},
		{"list holds a number", build(ann+"13:announce-listlli1eee", ""), false},
		{"nodes of a wrong type", build(ann+"5:nodes3:abc", ""), false},
		{"nodes", build(ann+"5:nodesll1:ai1eee", ""), false},
		{"web seeds as dict", build(ann+"8:url-listd1:a1:be", ""), false},
		{"http seeds", build(ann+"9:httpseedsl"+s(evil)+"e", ""), false},
		{"v2", build(ann, "9:file treede12:meta versioni2e"), false},
		{"hybrid", build(ann, "12:meta versioni2e"), false},
		{"file tree only", build(ann, "9:file treede"), false},
		{"own certificate", build(ann, "8:ssl-cert3:abc"), false},
		{"link to another file", build(ann, "5:filesld4:attr1:l12:symlink pathl2:..eee"), false},
		{"length with zero in front", build("8:announce0"+s(goodURL), ""), false},
		{"key length with zero in front", build("08:announce"+s(goodURL), ""), false},
		{"number with plus", bytes.Replace(build(ann, ""), []byte("privatei1e"), []byte("privatei+1e"), 1), false},
		{"number with zero in front", bytes.Replace(build(ann, ""), []byte("privatei1e"), []byte("privatei01e"), 1), false},
		{"minus zero", build(ann, "1:zi-0e"), false},
		{"empty number", build(ann, "1:zie"), false},
		{"number too big", build(ann, "1:zi99999999999999999999e"), false},
		{"private 2", bytes.Replace(build(ann, ""), []byte("privatei1e"), []byte("privatei2e"), 1), false},
		{"private as text", bytes.Replace(build(ann, ""), []byte("privatei1e"), []byte("private1:1"), 1), false},
		{"not private", bytes.Replace(build(ann, ""), []byte("7:privatei1e"), nil, 1), false},
		{"number as key", []byte("di1e1:ae"), false},
		{"trailing data", append(build(ann, ""), 'e'), false},
		{"leading space", append([]byte(" "), build(ann, "")...), false},
		{"byte order mark", append([]byte("\xef\xbb\xbf"), build(ann, "")...), false},
		{"cut off", build(ann, "")[:60], false},
		{"deep nesting", build(ann, "1:z"+strings.Repeat("l", 40)+strings.Repeat("e", 40)), false},
		{"too many parts", build(ann, "1:zl"+strings.Repeat("le", maxTokens)+"e"), false},
		{"too large", build(ann, "1:z"+s(strings.Repeat("a", MaxTorrent))), false},
		{"empty", nil, false},
	}
	for _, c := range cases {
		out, _, err := CleanTorrent(c.in, dom)
		if (err == nil) != c.ok {
			t.Errorf("%s: want ok=%v, got %v", c.name, c.ok, err)
		}
		if err != nil && (strings.Contains(err.Error(), "PASSKEY") || out != nil) {
			t.Errorf("%s: leaks or returns data", c.name)
		}
		if _, e2 := CheckTorrent(c.in, dom); (e2 == nil) != (err == nil) {
			t.Errorf("%s: CheckTorrent and CleanTorrent disagree", c.name)
		}
	}
}

func TestTrackerAddresses(t *testing.T) {
	ok := []string{
		goodURL, "http://tracker-a.org/a", "udp://tracker-a.org:6969/announce", "https://TRACKER-A.org:443/x?passkey=1&y=%20",
		"https://tracker-a.org", "https://a.b.tracker-a.org/x@y:z",
	}
	bad := []string{
		"", "tracker-a.org", "//tracker-a.org/a", "https:/tracker-a.org/a", "https:///tracker-a.org/a", "HTTPS://tracker-a.org/a",
		"https://user:pw@tracker-a.org/a", "https://tracker-a.org@evil.com/a", "https://evil.com@tracker-a.org/a",
		"https://tracker-a.org:80@evil.com/a", "https://evil.com#.tracker-a.org/a", "https://evil.com?.tracker-a.org/a",
		"https://evil.com/.tracker-a.org", `https://evil.com\.tracker-a.org/a`, `https://evil.com\@tracker-a.org/a`, `https://tracker-a.org/\..`,
		"https://tracker-a.org#@evil.com/", "https://tracker-a.org/#x", "https://tracker-a.org?x=1",
		"https://tracker%2da.org/a", "https://evil.com%2f.tracker-a.org/a", "https://evil.com%00.tracker-a.org/a", "https://tracker-a%2eorg/a",
		"https://trаcker-a.org/a", "https://tracker-a。org/a", "https://tracker-a.org／evil.com/", "https://tä.tracker-a.org/a", "https://tracker-a.org/ä",
		"https://tracker-a.org​/a", "https://xn--trcker-a-x2a.org/a",
		"https://tracker-a.org./a", "https://.tracker-a.org/a", "https://x..tracker-a.org/a", "https://tracker-a.org.evil.com/a",
		"https://eviltracker-a.org/a", "https://org/a", "https://tracker-a.org:/a", "https://tracker-a.org:0/a", "https://tracker-a.org:99999/a", "https://tracker-a.org:8a/a",
		"https://[::1]/a", "https://[tracker-a.org]/a", "https://1.2.3.4/a", "https://0x7f.1/a", "https://2130706433/a",
		"wss://tracker-a.org/a", "ftp://tracker-a.org/a", "file:///etc/passwd", "javascript:tracker-a.org", "magnet:?xt=tracker-a.org",
		" https://tracker-a.org/a", "https://tracker-a.org/a ", "https://tracker-a.org/a\nhttps://evil.com/", "https://tracker-a.org/a\x00", "https://tracker-a.org/a\r\nHost: evil.com", "https://tracker-a.org /a", "https://tracker-a.org\t/a",
		"https://tracker_a.org/a", "https://" + strings.Repeat("a", 3000) + ".tracker-a.org/",
	}
	for _, u := range ok {
		if err := CheckTrackerURL(u, dom); err != nil {
			t.Errorf("%q: %v", u, err)
		}
	}
	for _, u := range bad {
		if err := CheckTrackerURL(u, dom); err == nil {
			t.Errorf("%q was accepted", u)
		}
	}
	if err := CheckTrackerURL("https://a1b2c3d4e5f60718293a.evil.com/SECRET", dom); err == nil || strings.Contains(err.Error(), "a1b2c3") || strings.Contains(err.Error(), "SECRET") {
		t.Error("a passkey in the host name must be hidden:", err)
	}
	// A punycode domain is fine if it is exactly the silo's own.
	if err := CheckTrackerURL("https://xn--bcher-kva.example/a", []string{"xn--bcher-kva.example"}); err != nil {
		t.Error(err)
	}
}

func TestCleanTorrent(t *testing.T) {
	in := []byte("d9:publisher3:evi4:infod" + info + "3:zzz2:hie13:announce-listll" + s(goodURL) + "el" + s("https://tracker-a.org/2") + "ee" + ann + "7:comment2:hi13:creation datei5e6:custom1:xe")
	out, tr, err := CleanTorrent(in, dom)
	if err != nil {
		t.Fatal(err)
	}
	want := "d" + ann + "13:announce-listll" + s(goodURL) + "el" + s("https://tracker-a.org/2") + "ee7:comment2:hi13:creation datei5e4:infod" + info + "3:zzz2:hiee"
	if string(out) != want {
		t.Fatalf("\n%s\n%s", out, want)
	}
	again, t2, err := CleanTorrent(out, dom)
	if err != nil || !bytes.Equal(again, out) || t2.InfoHash != tr.InfoHash || len(t2.Trackers) != 2 {
		t.Fatal("cleaning twice must change nothing", err)
	}
}

// FuzzClean: whatever comes out must hold only the silo's trackers.
func FuzzClean(f *testing.F) {
	f.Add(build(ann, ""))
	f.Add(build(ann+"13:announce-listll"+s("https://tracker-a.org/2")+"ee", ""))
	f.Add([]byte("d4:infod" + info + "e" + ann + "e"))
	f.Add(build(ann+"8:Announce"+s("https://evil.com/"), ""))
	f.Fuzz(func(t *testing.T, b []byte) {
		out, tr, err := CleanTorrent(b, dom)
		if err != nil {
			return
		}
		n, err := bencode.ParseTorrent(out)
		if err != nil || !n.Private || n.Nodes || n.WebSeeds || len(n.Trackers) == 0 || n.InfoHash != tr.InfoHash {
			t.Fatalf("bad result %+v %v", n, err)
		}
		for _, u := range n.Trackers {
			if libtorrentHost(u) == "" || !spec.HostAllowed(libtorrentHost(u), dom) {
				t.Fatalf("foreign tracker %q", u)
			}
		}
	})
}

// libtorrentHost finds the host the way libtorrent does (parse_url.cpp), which
// is not how Go does it.
func libtorrentHost(u string) string {
	u = strings.TrimLeft(u, " \t\n\r\f\v")
	_, r, ok := strings.Cut(u, "://")
	if !ok {
		return ""
	}
	end := strings.IndexAny(r, "/?#")
	if end < 0 {
		end = len(r)
	}
	at, colon := strings.IndexByte(r, '@'), strings.IndexByte(r, ':')
	if at >= 0 && colon >= 0 && colon < at && at < end {
		r, end = r[at+1:], end-at-1
	}
	h := r[:end]
	if c := strings.IndexByte(h, ':'); c >= 0 {
		h = h[:c]
	}
	return h
}

func FuzzTrackerURL(f *testing.F) {
	for _, u := range []string{goodURL, "https://a@tracker-a.org/", "https://tracker-a.org:80@evil.com/", `https://evil.com\.tracker-a.org/`} {
		f.Add(u)
	}
	f.Fuzz(func(t *testing.T, u string) {
		if CheckTrackerURL(u, dom) == nil {
			if h := libtorrentHost(u); !spec.HostAllowed(h, dom) || strings.ContainsAny(u, "@\\") && strings.ContainsAny(strings.SplitN(u, "/", 4)[2], "@\\%") {
				t.Fatalf("%q -> %q", u, h)
			}
		}
	})
}
