package helper

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tim/internal/cross/files"
	"tim/internal/spec"
)

func crossHelper(t *testing.T) (*Helper, *spec.Silo, string) {
	t.Helper()
	d := t.TempDir()
	tank := filepath.Join(d, "tank")
	for _, x := range []string{"state", "tank/silos/aa/torrents/Show", "tank/silos/aa/torrents/tv", "tank/silos/cc/torrents", "tank/films/Film", "tank/silos/bb/torrents"} {
		if err := os.MkdirAll(filepath.Join(d, x), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"silos/aa/torrents/Show/e1.mkv", "silos/aa/torrents/tv/Show", "silos/aa/torrents/half.mkv", "silos/cc/torrents/private.mkv", "films/Film/film.mkv"} {
		if err := os.WriteFile(filepath.Join(tank, f), []byte(f), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return &Helper{cfg: Config{State: filepath.Join(d, "state"), Storage: map[string]string{"tank": tank, "music": "/nowhere"}, Controller: "tim-controller", UID: os.Getuid(), GID: os.Getgid()}},
		&spec.Silo{Slug: "bb", Storage: []string{"tank"}}, tank
}

func goodCross() *CrossSetup {
	return &CrossSetup{Torznab: []string{"http://prowlarr:9696/7/api?apikey=0123456789abcdef0123456789abcdef"}, LinkType: "hardlink", Match: "strict",
		Sources: []CrossSource{{Silo: "aa", Storage: "tank", Items: []string{"Show", "tv/Show", "gone"}}}, Library: map[string][]string{"tank": {"films"}}, DelaySecs: 60, Limit: 50}
}

func TestCheckCross(t *testing.T) {
	h, s, _ := crossHelper(t)
	if err := h.checkCross(s, goodCross()); err != nil {
		t.Fatal(err)
	}
	bad := map[string]func(*CrossSetup){
		"no search":  func(c *CrossSetup) { c.Torznab = nil },
		"https":      func(c *CrossSetup) { c.Torznab[0] = strings.Replace(c.Torznab[0], "http:", "https:", 1) },
		"other host": func(c *CrossSetup) { c.Torznab[0] = "http://evil.com/7/api?apikey=0123456789abcdef0123456789abcdef" },
		"login in address": func(c *CrossSetup) {
			c.Torznab[0] = "http://u:p@prowlarr/7/api?apikey=0123456789abcdef0123456789abcdef"
		},
		"controller": func(c *CrossSetup) { c.Torznab[0] = "http://tim:8422/7/api?apikey=0123456789abcdef0123456789abcdef" },
		"controller 2": func(c *CrossSetup) {
			c.Torznab[0] = "http://tim-controller/7/api?apikey=0123456789abcdef0123456789abcdef"
		},
		"extra parameter":    func(c *CrossSetup) { c.Torznab[0] += "&x=1" },
		"dots":               func(c *CrossSetup) { c.Torznab[0] = "http://prowlarr/../7/api?apikey=0123456789abcdef0123456789abcdef" },
		"full copies":        func(c *CrossSetup) { c.LinkType = "reflinkOrCopy" },
		"symlinks":           func(c *CrossSetup) { c.LinkType = "symlink" },
		"partial":            func(c *CrossSetup) { c.LinkType, c.Match = "reflink", "partial" },
		"flexible hardlinks": func(c *CrossSetup) { c.Match = "flexible" },
		"too fast":           func(c *CrossSetup) { c.DelaySecs = 29 },
		"too slow":           func(c *CrossSetup) { c.DelaySecs = 3601 },
		"no limit":           func(c *CrossSetup) { c.Limit = 0 },
		"itself":             func(c *CrossSetup) { c.Sources[0].Silo = "bb" },
		"bad slug":           func(c *CrossSetup) { c.Sources[0].Silo = "../aa" },
		"other storage":      func(c *CrossSetup) { c.Sources[0].Storage = "music" },
		"unknown storage":    func(c *CrossSetup) { c.Library = map[string][]string{"etc": {"x"}} },
		"up":                 func(c *CrossSetup) { c.Sources[0].Items[0] = "../../cc/torrents" },
		"absolute":           func(c *CrossSetup) { c.Sources[0].Items[0] = "/etc/passwd" },
		"everything":         func(c *CrossSetup) { c.Sources[0].Items[0] = "." },
		"its links":          func(c *CrossSetup) { c.Sources[0].Items[0] = "cross/x" },
		"new line":           func(c *CrossSetup) { c.Sources[0].Items[0] = "a\nb" },
		"all silos":          func(c *CrossSetup) { c.Library["tank"] = []string{"silos"} },
		"one silo":           func(c *CrossSetup) { c.Library["tank"] = []string{"silos/cc/torrents"} },
		"library up":         func(c *CrossSetup) { c.Library["tank"] = []string{"films/../silos"} },
		"mount trick":        func(c *CrossSetup) { c.Library["tank"] = []string{"films:rw"} },
	}
	for n, f := range bad {
		c := goodCross()
		f(c)
		if h.checkCross(s, c) == nil {
			t.Errorf("%s was accepted", n)
		}
	}
}

func TestPrepareCross(t *testing.T) {
	h, s, tank := crossHelper(t)
	binds, data, err := h.prepareCross(s, goodCross())
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range binds {
		if !strings.HasSuffix(b, ":ro") {
			t.Errorf("%s is writable", b)
		}
		if strings.Contains(b, "silos/cc") || strings.HasPrefix(b, tank+":") || strings.Contains(b, "silos/bb/") {
			t.Errorf("%s must not be mounted", b)
		}
	}
	if len(binds) != 3 || len(data) != 3 {
		t.Errorf("%v %v", binds, data)
	}
	// Equal names are kept apart, what was not offered is not there.
	view := filepath.Join(h.cfg.State, "bb", "cross-view")
	n := 0
	filepath.WalkDir(view, func(p string, e os.DirEntry, err error) error {
		if e.Type()&os.ModeSymlink != 0 {
			n++
			if e.Name() != "Show" {
				t.Error(p)
			}
		}
		return nil
	})
	if n != 2 {
		t.Errorf("%d shortcuts", n)
	}
	if es, _ := os.ReadDir(filepath.Join(tank, "silos/bb/torrents/cross")); len(es) != 0 {
		t.Error("the test left a file behind")
	}

	// A source that is really a link elsewhere is left out.
	os.Symlink(filepath.Join(tank, "silos/cc/torrents"), filepath.Join(tank, "silos/aa/torrents/trick"))
	c := goodCross()
	c.Library, c.Sources[0].Items = nil, []string{"trick/private.mkv"}
	if _, _, err := h.prepareCross(s, c); err == nil {
		t.Error("followed a link into another silo")
	}
	os.Symlink(filepath.Join(tank, "silos"), filepath.Join(tank, "films/all"))
	c = goodCross()
	c.Library["tank"] = []string{"films/all"}
	if _, _, err := h.prepareCross(s, c); err == nil {
		t.Error("a library link was followed")
	}
}

func TestCrossSource(t *testing.T) {
	h, s, tank := crossHelper(t)
	if _, _, err := h.prepareCross(s, goodCross()); err != nil {
		t.Fatal(err)
	}
	rec, err := h.readRecord(s)
	if err != nil {
		t.Fatal(err)
	}
	silo, st, rel, ok := h.crossSource(s, rec, "/view/aa/0/Show/e1.mkv")
	if !ok || silo != "aa" || st != "tank" || rel != "silos/aa/torrents/Show/e1.mkv" {
		t.Error(silo, st, rel, ok)
	}
	if _, _, rel, ok := h.crossSource(s, rec, "/view/aa/1/Show"); !ok || rel != "silos/aa/torrents/tv/Show" {
		t.Error(rel, ok)
	}
	if silo, _, rel, ok := h.crossSource(s, rec, "/library/0/Film"); !ok || silo != "" || rel != "films/Film" {
		t.Error(rel, ok)
	}
	for _, bad := range []string{"", "Show", "/view/aa/0/half.mkv", "/view/aa/0", "/view/aa/9/Show", "/view/cc/0/private.mkv", "/view/aa/0/../../cc", "/library/1/x", "/library/0/../silos",
		tank + "/silos/aa/torrents/Show", "/etc/passwd"} {
		if _, _, rel, ok := h.crossSource(s, rec, bad); ok {
			t.Errorf("%q became %q", bad, rel)
		}
	}
}

func TestMatchCross(t *testing.T) {
	h, s, tank := crossHelper(t)
	if _, _, err := h.prepareCross(s, goodCross()); err != nil {
		t.Fatal(err)
	}
	rec, _ := h.readRecord(s)
	tor := func(name, file string, size int) []byte {
		b := func(x string) string { return strings.TrimSpace(strings.Join([]string{itoa(len(x)), x}, ":")) }
		return []byte("d4:infod5:filesld6:lengthi" + itoa(size) + "e4:pathl" + b(file) + "eee4:name" + b(name) + "ee")
	}
	size := len("silos/aa/torrents/Show/e1.mkv")
	f := &CrossFound{}
	h.matchCross(s, &CrossSetup{Take: "x", Link: true}, rec, f, tor("Show", "e1.mkv", size), "/view/aa/0/Show")
	if f.Error != "" || f.Source != "aa" || f.SavePath != filepath.Join(tank, "silos/bb/torrents/cross") {
		t.Fatalf("%+v", f)
	}
	a, _ := os.Stat(filepath.Join(tank, "silos/aa/torrents/Show/e1.mkv"))
	b, err := os.Stat(filepath.Join(tank, "silos/bb/torrents/cross/Show/e1.mkv"))
	if err != nil || !os.SameFile(a, b) {
		t.Error("not linked")
	}
	for n, x := range map[string][]byte{"size": tor("Show2", "e1.mkv", size+1), "name": tor("Other", "e1.mkv", size), "path": tor("Show", "../../x", size), "junk": []byte("junk")} {
		f := &CrossFound{}
		h.matchCross(s, &CrossSetup{Take: "x", Link: true}, rec, f, x, "/view/aa/0/Show")
		if f.Error == "" || f.SavePath != "" {
			t.Errorf("%s was linked", n)
		}
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func TestCrossConfig(t *testing.T) {
	h, _, _ := crossHelper(t)
	dir := filepath.Join(h.cfg.State, "conf")
	os.MkdirAll(filepath.Join(dir, "cross-seeds"), 0o755)
	// cross-seed owns this folder and may plant a link.
	out := filepath.Join(h.cfg.State, "victim")
	os.WriteFile(out, []byte("keep"), 0o644)
	os.Symlink(out, filepath.Join(dir, "config.js"))
	os.Symlink(h.cfg.State, filepath.Join(dir, "logs"))
	if err := h.freshConf(dir, crossConfig(goodCross(), []string{"/view/aa/0"})); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(out); string(b) != "keep" {
		t.Error("wrote through a link")
	}
	b, _ := os.ReadFile(filepath.Join(dir, "config.js"))
	for _, want := range []string{`"action": "save"`, `"torrentClients": []`, `"linkDirs": []`, `"searchCadence": null`} {
		if !strings.Contains(string(b), want) {
			t.Error(want)
		}
	}
	if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o700 {
		t.Error(fi.Mode())
	}
	if files.Unsupported("reflink", "tank", nil) != nil {
		t.Error("made up a problem")
	}
}
