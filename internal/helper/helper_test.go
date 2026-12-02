package helper

import (
	"strings"
	"testing"
)

func TestMergeINI(t *testing.T) {
	old := "[BitTorrent]\nSession\\DHTEnabled=true\nSession\\MaxConnections=9\n\n[Preferences]\nWebUI\\Port=1\nGeneral\\Locale=en\n"
	f := qbitForced("u", `"h"`, "/x")
	got := mergeINI(old, f)
	for _, want := range []string{"Session\\DHTEnabled=false\n", "Session\\MaxConnections=9\n", "WebUI\\Port=8080\n", "General\\Locale=en\n", "[LegalNotice]\nAccepted=true\n", "Session\\Interface=tun0\n"} {
		if strings.Count(got, want) != 1 {
			t.Errorf("want %q once in\n%s", want, got)
		}
	}
	if strings.Contains(got, "DHTEnabled=true") {
		t.Error("kept old value")
	}
	if mergeINI(got, f) != got {
		t.Error("not stable")
	}
	if len(f["BitTorrent"]) == 0 {
		t.Error("input changed")
	}
}

func TestRedact(t *testing.T) {
	in := "GET https://tracker.org/abcdef0123456789abcdef0123456789/announce?x=1 socks5://me:secret@1.2.3.4:1080 key=AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	out := Redact(in)
	for _, bad := range []string{"abcdef0123", "secret", "AAAA", "announce"} {
		if strings.Contains(out, bad) {
			t.Errorf("%q left in %q", bad, out)
		}
	}
	if !strings.Contains(out, "tracker.org") {
		t.Error("host removed")
	}
}
