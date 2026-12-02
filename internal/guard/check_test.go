package guard

import (
	"fmt"
	"strings"
	"testing"

	"tim/internal/bencode"
)

func s(x string) string { return fmt.Sprintf("%d:%s", len(x), x) }

func tor(announce string, extra string, private bool) []byte {
	p := ""
	if private {
		p = "7:privatei1e"
	}
	return []byte("d8:announce" + s(announce) + extra + "4:infod6:lengthi1e4:name1:a12:piece lengthi1e6:pieces0:" + p + "ee")
}

func TestCheckTorrent(t *testing.T) {
	dom := []string{"tracker-a.org"}
	al := func(u ...string) string {
		o := "13:announce-listl"
		for _, x := range u {
			o += "l" + s(x) + "e"
		}
		return o + "e"
	}
	good := "https://t.tracker-a.org/PASSKEY123/announce"
	cases := []struct {
		name string
		in   []byte
		ok   bool
	}{
		{"own tracker", tor(good, "", true), true},
		{"own tracker, list", tor(good, al(good, "https://tracker-a.org/x"), true), true},
		{"other tracker", tor("https://tracker-b.org/PASSKEY123/announce", "", true), false},
		{"second tracker hidden in list", tor(good, al(good, "https://tracker-b.org/x"), true), false},
		{"lookalike suffix", tor("https://eviltracker-a.org/a", "", true), false},
		{"lookalike prefix", tor("https://tracker-a.org.evil.com/a", "", true), false},
		{"login trick", tor("https://tracker-a.org@evil.com/a", "", true), false},
		{"backslash trick", tor(`https://evil.com\.tracker-a.org/a`, "", true), false},
		{"space trick", tor("https://tracker-a.org /a", "", true), false},
		{"upper case", tor("https://TRACKER-A.ORG/a", "", true), true},
		{"ip address", tor("https://1.2.3.4/a", "", true), false},
		{"websocket", tor("wss://tracker-a.org/a", "", true), false},
		{"not private", tor(good, "", false), false},
		{"no tracker", tor("", "", true), false},
		{"trailing data", append(tor(good, "", true), 'x'), false},
		{"repeated announce", []byte("d8:announce" + s(good) + "8:announce" + s("https://evil.com/") + "4:infod7:privatei1eee"), false},
		{"web seed", append([]byte(strings.TrimSuffix(string(tor(good, "", true)), "e")), []byte("8:url-list"+s("https://evil.com/")+"e")...), false},
		{"garbage", []byte("<html>"), false},
		{"huge length", []byte("d9999999999:"), false},
	}
	for _, c := range cases {
		_, err := CheckTorrent(c.in, dom)
		if (err == nil) != c.ok {
			t.Errorf("%s: ok=%v err=%v", c.name, c.ok, err)
		}
		if err != nil && strings.Contains(err.Error(), "PASSKEY123") {
			t.Errorf("%s: error leaks the passkey", c.name)
		}
	}
}

func FuzzParse(f *testing.F) {
	f.Add(tor("https://a.b/c", "", true))
	f.Fuzz(func(t *testing.T, b []byte) { bencode.ParseTorrent(b) })
}
