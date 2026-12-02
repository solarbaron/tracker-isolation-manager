package helper

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"tim/internal/spec"
)

func downloadsDir(t *testing.T) (*Helper, string) {
	t.Helper()
	h := &Helper{cfg: Config{State: t.TempDir()}}
	d := filepath.Join(h.cfg.State, "alpha", "browser", "downloads")
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	return h, d
}

func put(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// take fails the test if takeDownloads hangs, for example on a fifo.
func take(t *testing.T, h *Helper, slug string) ([]Download, error) {
	t.Helper()
	type res struct {
		d   []Download
		err error
	}
	c := make(chan res, 1)
	go func() { d, err := h.takeDownloads(slug); c <- res{d, err} }()
	select {
	case r := <-c:
		return r.d, r.err
	case <-time.After(10 * time.Second):
		t.Fatal("takeDownloads hangs")
		return nil, nil
	}
}

func TestTakeDownloads(t *testing.T) {
	h, d := downloadsDir(t)
	put(t, filepath.Join(d, "a.torrent"), "d1:xe")
	put(t, filepath.Join(d, "B (1).TORRENT"), "d1:ye")
	put(t, filepath.Join(d, "photo.jpg"), "no")
	put(t, filepath.Join(d, "half.torrent"), "")
	put(t, filepath.Join(d, "half.torrent.part"), "d")
	got, err := take(t, h, "alpha")
	if err != nil || len(got) != 2 {
		t.Fatalf("%v %v", got, err)
	}
	seen := map[string]string{}
	for _, g := range got {
		seen[g.Name] = string(g.Data)
	}
	if seen["a.torrent"] != "d1:xe" || seen["B (1).TORRENT"] != "d1:ye" {
		t.Fatalf("%v", seen)
	}
	if b, _ := json.Marshal(Download{"n", []byte("d1:xe")}); string(b) != `{"name":"n","data":"ZDE6eGU="}` {
		t.Errorf("not base64: %s", b)
	}
	for _, n := range []string{"photo.jpg", "half.torrent", "half.torrent.part"} {
		if _, err := os.Lstat(filepath.Join(d, n)); err != nil {
			t.Errorf("%s was removed", n)
		}
	}
	if got, err := take(t, h, "alpha"); err != nil || len(got) != 0 {
		t.Errorf("handed out twice: %v %v", got, err)
	}
}

func TestTakeDownloadsTricks(t *testing.T) {
	h, d := downloadsDir(t)
	secret := filepath.Join(h.cfg.State, "secret")
	put(t, secret, "secret")
	inside := filepath.Join(d, "..", "cookies.sqlite")
	put(t, inside, "cookies")
	try := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	try(os.Symlink(secret, filepath.Join(d, "abs.torrent")))
	try(os.Symlink("../cookies.sqlite", filepath.Join(d, "rel.torrent")))
	try(os.Symlink("/dev/zero", filepath.Join(d, "dev.torrent")))
	try(os.Symlink("gone", filepath.Join(d, "dangling.torrent")))
	try(os.Link(inside, filepath.Join(d, "hard.torrent")))
	try(syscall.Mkfifo(filepath.Join(d, "pipe.torrent"), 0o666))
	try(os.Mkdir(filepath.Join(d, "dir.torrent"), 0o755))
	s, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	try(err)
	defer syscall.Close(s)
	t.Chdir(d) // a socket's path must be short
	try(syscall.Bind(s, &syscall.SockaddrUnix{Name: "sock.torrent"}))
	big, err := os.Create(filepath.Join(d, "big.torrent"))
	try(err)
	try(big.Truncate(maxDownload + 1))
	big.Close()
	put(t, filepath.Join(d, "good\x1b[2J\n.torrent"), "d1:xe")

	got, err := take(t, h, "alpha")
	if err != nil || len(got) != 1 || got[0].Name != "good_[2J_.torrent" || string(got[0].Data) != "d1:xe" {
		t.Fatalf("%+v %v", got, err)
	}
	if b, _ := os.ReadFile(secret); string(b) != "secret" {
		t.Error("the file behind a link was touched")
	}
	if b, _ := os.ReadFile(inside); string(b) != "cookies" {
		t.Error("the file behind a hard link was touched")
	}
}

func TestTakeDownloadsLinkedFolder(t *testing.T) {
	outside := t.TempDir()
	put(t, filepath.Join(outside, "x.torrent"), "d1:xe")
	for _, part := range []string{"downloads", "browser"} {
		h := &Helper{cfg: Config{State: t.TempDir()}}
		p := filepath.Join(h.cfg.State, "alpha", "browser", "downloads")
		if part == "browser" {
			p = filepath.Dir(p)
			os.Mkdir(filepath.Join(outside, "downloads"), 0o755)
			put(t, filepath.Join(outside, "downloads", "x.torrent"), "d1:xe")
		}
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.Symlink(outside, p); err != nil {
			t.Fatal(err)
		}
		if got, err := take(t, h, "alpha"); err == nil || len(got) != 0 {
			t.Errorf("%s: followed a linked folder: %v", part, got)
		}
	}
	// A fifo in place of the folder must not hang either.
	h, d := downloadsDir(t)
	os.Remove(d)
	syscall.Mkfifo(d, 0o666)
	if got, err := take(t, h, "alpha"); err == nil || len(got) != 0 {
		t.Errorf("fifo folder: %v %v", got, err)
	}
	if _, err := os.Lstat(filepath.Join(outside, "x.torrent")); err != nil {
		t.Error("removed a file outside")
	}
}

func TestTakeDownloadsNames(t *testing.T) {
	h, _ := downloadsDir(t)
	for _, s := range []string{"", "..", "../alpha", "alpha/../alpha", "/alpha", "Alpha"} {
		if got, err := take(t, h, s); err == nil || got != nil {
			t.Errorf("%q accepted", s)
		}
	}
	if got, err := take(t, h, "never-started"); err != nil || got != nil {
		t.Errorf("%v %v", got, err)
	}
}

func TestTakeDownloadsLimits(t *testing.T) {
	h, d := downloadsDir(t)
	for i := range 3 {
		put(t, filepath.Join(d, fmt.Sprintf("big%d.torrent", i)), strings.Repeat("x", maxDownload))
	}
	got, err := take(t, h, "alpha")
	if err != nil || len(got) != 2 {
		t.Fatalf("%d %v", len(got), err)
	}
	// What did not fit comes with the next call.
	if got, err = take(t, h, "alpha"); err != nil || len(got) != 1 {
		t.Fatalf("%d %v", len(got), err)
	}
	for i := range maxDownloads + 7 {
		put(t, filepath.Join(d, fmt.Sprintf("s%d.torrent", i)), "d1:xe")
	}
	if got, err = take(t, h, "alpha"); err != nil || len(got) != maxDownloads {
		t.Fatalf("%d %v", len(got), err)
	}
	if got, err = take(t, h, "alpha"); err != nil || len(got) != 7 {
		t.Fatalf("%d %v", len(got), err)
	}
}

func TestBrowserConfig(t *testing.T) {
	h := &Helper{cfg: Config{UID: 911, GID: 911, Images: map[string]string{"browser": "img"}}}
	s := &spec.Silo{Slug: "alpha", Domains: []string{"example.org"}, Timezone: "Europe/Berlin", Lang: "de_DE.UTF-8"}
	c := h.browserConfig(s, "/state/alpha/browser", "/state/alpha/p.json", firefoxPolicies(s.Lang))
	env := strings.Join(c["Env"].([]string), "\n") + "\n"
	for _, want := range []string{"TZ=Europe/Berlin\n", "LANG=de_DE.UTF-8\n", "VNC_LISTENING_PORT=-1\n", "WEB_FILE_MANAGER=0\n", "WEB_TERMINAL=0\n", "WEB_HOST_CLIPBOARD_SYNC=0\n", "WEB_AUDIO=0\n", "WEB_MICROPHONE=0\n", "WEB_NOTIFICATION=0\n"} {
		if !strings.Contains(env, want) {
			t.Errorf("%q missing", want)
		}
	}
	hc := c["HostConfig"].(m)
	if hc["NetworkMode"] != "tim-alpha-link" || hc["Privileged"] != nil || hc["PortBindings"] != nil {
		t.Errorf("%v", hc)
	}
	// New policies must lead to a new container.
	other := h.browserConfig(s, "/state/alpha/browser", "/state/alpha/p.json", firefoxPolicies("fr_FR"))
	if c["Labels"].(m)["tim.policies"] == other["Labels"].(m)["tim.policies"] {
		t.Error("policies are not part of the settings")
	}
}

func TestFirefoxPolicies(t *testing.T) {
	var p struct {
		Policies struct {
			Proxy       map[string]any
			Preferences map[string]struct {
				Value  any
				Status string
			}
			ExtensionSettings map[string]map[string]string
		}
	}
	if err := json.Unmarshal([]byte(firefoxPolicies("de_DE.UTF-8")), &p); err != nil {
		t.Fatal(err)
	}
	if p.Policies.Proxy["HTTPProxy"] != "gate:3128" || p.Policies.Proxy["Locked"] != true || p.Policies.Proxy["Passthrough"] != "" {
		t.Errorf("%v", p.Policies.Proxy)
	}
	for k, v := range p.Policies.Preferences {
		if v.Status != "locked" {
			t.Errorf("%s is not locked", k)
		}
		if strings.Contains(k, "resistFingerprinting") {
			t.Errorf("%s makes the browser stand out", k)
		}
	}
	if p.Policies.Preferences["intl.accept_languages"].Value != "de, en-US, en" || p.Policies.ExtensionSettings["*"]["installation_mode"] != "blocked" {
		t.Error("language or add-ons")
	}
}

func TestAcceptLanguages(t *testing.T) {
	for in, want := range map[string]string{"": "en-US, en", "en": "en-US, en", "en_US.UTF-8": "en-US, en", "en_GB.UTF-8": "en-GB, en", "de_AT": "de, en-US, en",
		"fr_FR.UTF-8": "fr, fr-FR, en-US, en", "es_ES": "es-ES, es, en-US, en", "sv_SE": "sv-SE, sv, en-US, en", "it": "it, en-US, en"} {
		if got := acceptLanguages(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
