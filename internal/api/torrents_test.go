package api

import (
	"bytes"
	"errors"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"

	"tim/internal/core"
)

func form(t *testing.T, file []byte, fields map[string]string) (body []byte, ctype func(*http.Request)) {
	t.Helper()
	var b bytes.Buffer
	m := multipart.NewWriter(&b)
	for k, v := range fields {
		m.WriteField(k, v)
	}
	if file != nil {
		p, _ := m.CreateFormFile("file", "../../x.torrent")
		p.Write(file)
	}
	m.Close()
	return b.Bytes(), header("Content-Type", m.FormDataContentType())
}

func torrentWorld(t *testing.T, rules core.Rules) *world {
	w := newWorld(t)
	w.want(200, "POST", "/api/silos", input("alpha", "a.example.org"))
	x := w.get("alpha")
	x.Rules = rules
	w.st.PutSilo(t.Context(), x)
	w.man.states["alpha"] = core.State{Phase: core.Running}
	return w
}

const hashA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func TestOwesSeed(t *testing.T) {
	for _, c := range []struct {
		rules core.Rules
		tor   core.Torrent
		owes  bool
	}{
		{core.Rules{}, core.Torrent{Progress: 1}, false},
		{core.Rules{MinSeedHours: 72}, core.Torrent{Progress: 1, SeedTime: 72*3600 - 1}, true},
		{core.Rules{MinSeedHours: 72}, core.Torrent{Progress: 1, SeedTime: 72 * 3600}, false},
		{core.Rules{MinRatio: 1}, core.Torrent{Progress: 1, Ratio: 0.99}, true},
		{core.Rules{MinRatio: 1}, core.Torrent{Progress: 1, Ratio: 1}, false},
		{core.Rules{MinSeedHours: 1, MinRatio: 1}, core.Torrent{Progress: 1, Ratio: 5, SeedTime: 10}, true},
		{core.Rules{MinSeedHours: 1, MinRatio: 1}, core.Torrent{Progress: 1, Ratio: 5, SeedTime: 3600}, false},
		{core.Rules{MinSeedHours: 1}, core.Torrent{Progress: 0}, false},
		{core.Rules{MinSeedHours: 1}, core.Torrent{Progress: 0.2}, true},
	} {
		if got := owesSeed(&c.tor, &c.rules); got != c.owes {
			t.Errorf("%+v %+v: %v", c.rules, c.tor, got)
		}
	}
}

func TestDeleteTorrent(t *testing.T) {
	w := torrentWorld(t, core.Rules{MinSeedHours: 10})
	w.tor.list = []core.Torrent{{Hash: hashA, Name: "a name", Progress: 1, SeedTime: 60}}
	url := "/api/silos/alpha/torrents/" + hashA + "/delete"
	if l := w.want(200, "GET", "/api/silos/alpha/torrents", nil)["torrents"].([]any); l[0].(dict)["owes_seed"] != true {
		t.Error(l)
	}
	for _, body := range []any{nil, dict{"files": true}, dict{"files": true, "force": false}, `{"force":"yes"}`} {
		if rec := w.do("POST", url, body); rec.Code == 200 {
			t.Errorf("%v was accepted", body)
		}
	}
	w.want(409, "POST", url, dict{"files": true})
	if len(w.tor.calls) != 0 {
		t.Fatal(w.tor.calls)
	}
	w.want(200, "POST", url, dict{"files": true, "force": true})
	w.tor.list[0].SeedTime = 36000
	w.want(200, "POST", strings.Replace(url, hashA, strings.ToUpper(hashA), 1), nil)
	if strings.Join(w.tor.calls, ",") != "delete files=true "+hashA+",delete files=false "+hashA {
		t.Fatal(w.tor.calls)
	}
	// Unknown torrent, or no list: nothing is deleted.
	w.tor.calls = nil
	w.want(404, "POST", strings.ReplaceAll(url, "a", "a")[:len(url)-len(hashA)-7]+strings.Repeat("b", 40)+"/delete", nil)
	w.tor.err = errors.New("no answer")
	w.want(502, "POST", url, dict{"force": true})
	if len(w.tor.calls) != 0 {
		t.Fatal(w.tor.calls)
	}
}

func TestTorrentActions(t *testing.T) {
	w := torrentWorld(t, core.Rules{})
	base := "/api/silos/alpha/torrents/"
	for _, a := range []string{"pause", "resume", "recheck"} {
		w.want(200, "POST", base+hashA+"/"+a, nil)
	}
	if strings.Join(w.tor.calls, ",") != "pause "+hashA+",resume "+hashA+",recheck "+hashA {
		t.Error(w.tor.calls)
	}
	w.tor.calls = nil
	for _, h := range []string{"all", hashA + "%7C" + hashA, hashA[1:], "z" + hashA[1:], hashA + "0"} {
		for _, a := range []string{"pause", "delete"} {
			w.want(404, "POST", base+h+"/"+a, dict{"files": true, "force": true})
		}
	}
	w.want(404, "POST", base+hashA+"/nope", nil)
	if len(w.tor.calls) != 0 {
		t.Error(w.tor.calls)
	}
}

func TestAddTorrent(t *testing.T) {
	w := torrentWorld(t, core.Rules{})
	url := "/api/silos/alpha/torrents"
	b, ct := form(t, []byte("good one"), map[string]string{"category": "tv shows"})
	w.want(200, "POST", url, b, ct)
	if string(w.tor.added) != "clean:good one" || w.tor.calls[0] != "add tv shows" {
		t.Fatalf("%s %v", w.tor.added, w.tor.calls)
	}
	w.tor.added = nil
	b, ct = form(t, []byte("a bad one"), nil)
	if e := w.want(422, "POST", url, b, ct); !strings.Contains(e["error"].(string), "does not belong to this silo") {
		t.Error(e)
	}
	if e := w.st.events[len(w.st.events)-1]; e.Level != "warn" || e.Slug != "alpha" {
		t.Error(e)
	}
	b, ct = form(t, nil, map[string]string{"category": "x"})
	w.want(400, "POST", url, b, ct)
	b, ct = form(t, []byte("good"), map[string]string{"category": "../x"})
	w.want(400, "POST", url, b, ct)
	b, ct = form(t, bytes.Repeat([]byte("x"), maxTorrent+1), nil)
	w.want(413, "POST", url, b, ct)
	b, ct = form(t, bytes.Repeat([]byte("x"), maxTorrent+1<<20), nil)
	w.want(413, "POST", url, b, ct)
	w.want(400, "POST", url, "not a form")
	for _, p := range []core.Phase{core.Stopped, core.Starting, core.Checking, core.Blocked, core.Failed} {
		w.man.states["alpha"] = core.State{Phase: p}
		b, ct = form(t, []byte("good"), nil)
		w.want(409, "POST", url, b, ct)
	}
	if w.tor.added != nil {
		t.Error("something was added")
	}
}

// The name of a silo that is off must never reach the home network's DNS.
func TestTorrentsOfAStoppedSiloAreNotAskedFor(t *testing.T) {
	w := torrentWorld(t, core.Rules{})
	w.tor.list = []core.Torrent{{Hash: hashA, Name: "a name", Progress: 1}}
	for _, p := range []core.Phase{core.Stopped, core.Starting, core.Blocked, core.Failed} {
		w.man.phase("alpha", p)
		w.want(409, "GET", "/api/silos/alpha/torrents", nil)
		for _, a := range []string{"pause", "resume", "recheck", "delete"} {
			w.want(409, "POST", "/api/silos/alpha/torrents/"+hashA+"/"+a, nil)
		}
	}
	if len(w.tor.calls) != 0 || w.tor.listed != 0 {
		t.Error(w.tor.calls, w.tor.listed)
	}
	// A regular check is no reason for an empty list.
	for _, p := range []core.Phase{core.Running, core.Checking} {
		w.man.phase("alpha", p)
		w.want(200, "GET", "/api/silos/alpha/torrents", nil)
	}
}
