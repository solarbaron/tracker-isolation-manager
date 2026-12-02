// End-to-end test with real containers, all named cs-*. Run it with run.sh.
package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"tim/internal/core"
	"tim/internal/cross"
	"tim/internal/cross/files"
	"tim/internal/guard"
	"tim/internal/helper"
	"tim/internal/helperclient"
	"tim/internal/spec"
)

const (
	key  = "0123456789abcdef0123456789abcdef"
	pass = "GuardPassword0123456789abcdef0123"
	good = "Test.Show.S01E01.1080p.WEB.x264-GRP.mkv"
	pack = "Good.Movie.2020.1080p.BluRay.x264-GRP"
	bad  = "Bad.Movie.2021.1080p.BluRay.x264-GRP.mkv"
	half = "Half.Show.S02E02.1080p.WEB.x264-GRP.mkv"
	priv = "Private.Movie.2022.1080p.BluRay.x264-GRP.mkv"
	leak = "Leak.Movie.2023.1080p.BluRay.x264-GRP.mkv" // carries another tracker's address
)

func docker(t *testing.T, args ...string) string {
	t.Helper()
	b, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, b)
	}
	return strings.TrimSpace(string(b))
}

func clean() {
	out, _ := exec.Command("docker", "ps", "-aq", "--filter", "name=^cs-").Output()
	for _, id := range strings.Fields(string(out)) {
		exec.Command("docker", "rm", "-f", id).Run()
	}
	exec.Command("docker", "network", "rm", "cs-core").Run()
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func bs(s string) string { return fmt.Sprintf("%d:%s", len(s), s) }

// torrent builds a private one. files is nil for a single file.
func torrent(name string, files []string, data map[string][]byte) []byte {
	host := "cs-beta.org"
	if name == leak {
		host = "cs-alpha.org"
	}
	const pl = 64 << 10
	var all []byte
	list := ""
	if files == nil {
		all = data[name]
		list = fmt.Sprintf("6:lengthi%de", len(all))
	} else {
		list = "5:filesl"
		for _, f := range files {
			all = append(all, data[f]...)
			list += fmt.Sprintf("d6:lengthi%de4:pathl%see", len(data[f]), bs(f))
		}
		list += "e"
	}
	var pieces []byte
	for i := 0; i < len(all); i += pl {
		h := sha1.Sum(all[i:min(len(all), i+pl)])
		pieces = append(pieces, h[:]...)
	}
	return []byte("d8:announce" + bs("https://"+host+"/announce?passkey=SECRETPASSKEY0123456789abcdef") + "4:infod" + list + "4:name" + bs(name) +
		fmt.Sprintf("12:piece lengthi%de", pl) + "6:pieces" + bs(string(pieces)) + "7:privatei1e6:source3:FAKee")
}

type store struct {
	core.Store
	sync.Mutex
	silos []core.Silo
	kv    map[string][]byte
	log   []string
}

func (s *store) ListSilos(context.Context) ([]core.Silo, error) { return s.silos, nil }
func (s *store) GetSilo(_ context.Context, slug string) (*core.Silo, error) {
	for _, x := range s.silos {
		if x.Spec.Slug == slug {
			return &x, nil
		}
	}
	return nil, core.ErrNotFound
}
func (s *store) GetSetting(_ context.Context, k string, v any) (bool, error) {
	s.Lock()
	defer s.Unlock()
	b, ok := s.kv[k]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(b, v)
}
func (s *store) PutSetting(_ context.Context, k string, v any) error {
	s.Lock()
	defer s.Unlock()
	b, err := json.Marshal(v)
	s.kv[k] = b
	return err
}
func (s *store) AddEvent(_ context.Context, slug, level, text string) error {
	s.Lock()
	defer s.Unlock()
	s.log = append(s.log, slug+" "+level+" "+text)
	return nil
}

func silo(slug string, c core.Cross) core.Silo {
	k := strings.Repeat("k", 32)
	return core.Silo{ArrPass: pass, Indexers: []int{7}, Cross: c, Rules: core.Rules{CrossSeedAllowed: "yes"},
		Spec: spec.Silo{Slug: slug, Domains: []string{slug + ".org"}, VPN: map[string]string{"VPN_TYPE": "wireguard", "VPN_SERVICE_PROVIDER": "custom"},
			Web: spec.WebExit{Kind: spec.WebVPN}, GateKey: k, CtrlKey: k, QbitUser: "tim", QbitPass: k, Storage: []string{"tank"}}}
}

func TestMain(m *testing.M) {
	if os.Getenv("CS_E2E") == "" {
		os.Exit(0)
	}
	clean()
	code := m.Run()
	clean()
	os.Exit(code)
}

func TestHardlink(t *testing.T) { search(t, "hardlink", "strict") }
func TestReflink(t *testing.T)  { search(t, "reflink", "flexible") }

func search(t *testing.T, kind, match string) {
	clean()
	defer clean()
	base := filepath.Join(os.Getenv("CS_DIR"), kind)
	os.RemoveAll(base)
	tank := filepath.Join(base, "tank")
	for _, d := range []string{"state", "fake", "qbit/qBittorrent", "tank/silos/cs-alpha/torrents/cross", "tank/silos/cs-beta/torrents/cross", "tank/silos/cs-gamma/torrents"} {
		must(t, os.MkdirAll(filepath.Join(base, d), 0o755))
	}
	must(t, os.Chdir(base)) // unix socket paths must be short
	alpha, beta := filepath.Join(tank, "silos/cs-alpha/torrents"), filepath.Join(tank, "silos/cs-beta/torrents")

	// Source files, and the torrents the fake tracker has.
	data := map[string][]byte{}
	mk := func(n string, size int) []byte {
		b := make([]byte, size)
		rand.Read(b)
		data[n] = b
		return b
	}
	put := func(p string, b []byte) {
		must(t, os.MkdirAll(filepath.Dir(p), 0o755))
		must(t, os.WriteFile(p, b, 0o644))
	}
	put(filepath.Join(alpha, good), mk(good, 4<<20))
	put(filepath.Join(alpha, pack, pack+".mkv"), mk(pack+".mkv", 3<<20))
	put(filepath.Join(alpha, pack, pack+".nfo"), mk(pack+".nfo", 5000))
	put(filepath.Join(alpha, bad), mk(bad, 2<<20))
	put(filepath.Join(alpha, leak), mk(leak, 2<<20))
	put(filepath.Join(alpha, half), mk(half, 2<<20+111))
	put(filepath.Join(tank, "silos/cs-gamma/torrents", priv), mk(priv, 2<<20+222))
	before := map[string][]byte{good: bytes.Clone(data[good]), bad: bytes.Clone(data[bad])}
	mk(bad, 2<<20) // the tracker's copy has other contents
	type release struct {
		Title string
		Size  int
		File  string
	}
	var rs []release
	for _, n := range []string{good, bad, half, priv, leak} {
		put(filepath.Join(base, "fake", n+".torrent"), torrent(n, nil, data))
		rs = append(rs, release{strings.TrimSuffix(n, ".mkv"), len(data[n]), n + ".torrent"})
	}
	put(filepath.Join(base, "fake", pack+".torrent"), torrent(pack, []string{pack + ".mkv", pack + ".nfo"}, data))
	rs = append(rs, release{pack, len(data[pack+".mkv"]) + len(data[pack+".nfo"]), pack + ".torrent"})
	b, _ := json.Marshal(rs)
	put(filepath.Join(base, "fake/releases.json"), b)
	put(filepath.Join(base, "qbit/qBittorrent/qBittorrent.conf"), []byte("[LegalNotice]\nAccepted=true\n[BitTorrent]\nSession\\DHTEnabled=false\nSession\\DefaultSavePath="+beta+"\n[Preferences]\nWebUI\\AuthSubnetWhitelistEnabled=true\nWebUI\\AuthSubnetWhitelist=0.0.0.0/0\nWebUI\\HostHeaderValidation=false\nWebUI\\CSRFProtection=false\nWebUI\\Port=8080\n"))

	uid := fmt.Sprint(os.Getuid())
	docker(t, "network", "create", "--internal", "cs-core")
	// The cross folder is read-only for the torrent client: it only has to seed.
	docker(t, "run", "-d", "--name", "cs-qbit", "--network", "cs-core", "-e", "PUID="+uid, "-e", "PGID="+uid, "-e", "WEBUI_PORT=8080",
		"-v", filepath.Join(base, "qbit")+":/config", "-v", beta+":"+beta, "-v", beta+"/cross:"+beta+"/cross:ro", "linuxserver/qbittorrent:5.2.4")
	docker(t, "run", "-d", "--name", "cs-fake", "--network", "cs-core", "--network-alias", "prowlarr",
		"-v", filepath.Join(base, "fake")+":/fake:ro", "-v", os.Getenv("CS_FAKE")+":/fakebin:ro", "alpine:3", "/fakebin")
	qb := &qbit{"http://" + docker(t, "inspect", "-f", "{{(index .NetworkSettings.Networks \"cs-core\").IPAddress}}", "cs-qbit") + ":8080"}
	wait(t, time.Minute, "qBittorrent", func() bool { _, err := qb.list(); return err == nil })
	go helper.Run(helper.Config{DockerSock: "/var/run/docker.sock", Listen: "h.sock", State: filepath.Join(base, "state"), Storage: map[string]string{"tank": tank},
		Controller: "tim", CoreNet: "cs-core", SelfImage: "alpine:3", UID: os.Getuid(), GID: os.Getgid(),
		Images: map[string]string{"crossseed": "ghcr.io/cross-seed/cross-seed:6"}})
	hc := helperclient.New("h.sock")
	wait(t, 10*time.Second, "helper", func() bool { _, err := hc.Call(context.Background(), "config", helper.Request{}); return err == nil })

	st := &store{kv: map[string][]byte{}, silos: []core.Silo{silo("cs-alpha", core.Cross{Share: true}), silo("cs-gamma", core.Cross{}),
		silo("cs-beta", core.Cross{Receive: true, LinkType: kind, Match: match, DelaySecs: 30, Limit: 10})}}
	item := func(slug, n string, p float64, state string) cross.Item {
		return cross.Item{Hash: n, Name: n, Path: filepath.Join(tank, "silos", slug, "torrents", n), State: state, Progress: p}
	}
	svc := cross.New(cross.Deps{Store: st, Helper: hc, Poll: time.Second,
		Phase: func(string) core.Phase { return core.Running },
		Prowlarr: func(context.Context) (cross.Prowlarr, error) {
			return cross.Prowlarr{URL: "http://prowlarr:9696", Key: key}, nil
		},
		Torrents: func(_ context.Context, slug string) ([]cross.Item, error) {
			switch slug {
			case "cs-alpha":
				return []cross.Item{item(slug, good, 1, "stalledUP"), item(slug, pack, 1, "uploading"), item(slug, bad, 1, "stoppedUP"), item(slug, leak, 1, "stalledUP"), item(slug, half, 0.5, "downloading")}, nil
			case "cs-beta":
				return qb.list()
			}
			return []cross.Item{item(slug, priv, 1, "stalledUP")}, nil
		},
		Add:          func(_ context.Context, _ string, b []byte, dir, cat string) error { return qb.add(b, dir, cat) },
		Recheck:      func(_ context.Context, _, hash string) error { return qb.post("recheck", url.Values{"hashes": {hash}}) },
		CheckTorrent: func(b []byte, d []string) error { _, err := guard.CheckTorrent(b, d); return err },
		Resume:       func(_ context.Context, _, hash string) error { return qb.post("start", url.Values{"hashes": {hash}}) },
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	must(t, svc.SetSettings(ctx, cross.Settings{EveryHours: 24, DailySearches: 100}))
	began := time.Now()
	go svc.Run(ctx)
	must(t, svc.Start(ctx, "cs-beta"))
	peak := 0
	var last cross.Status
	ok := poll(5*time.Minute, func() bool {
		if id, err := exec.Command("docker", "inspect", "-f", "{{.Id}}", "cs-cs-beta-cross").Output(); err == nil {
			p, _ := os.ReadFile("/sys/fs/cgroup/docker/" + strings.TrimSpace(string(id)) + "/memory.peak")
			n := 0
			fmt.Sscan(string(p), &n)
			peak = max(peak, n>>20)
		}
		last, _ = svc.Status(ctx)
		for _, x := range last.Silos {
			if x.Slug == "cs-beta" {
				return x.Last != nil && x.Last.End != nil && !x.Running
			}
		}
		return false
	})
	raw, _ := exec.Command("docker", "logs", "cs-cs-beta-cross").CombinedOutput()
	csl, _ := filepath.Glob(filepath.Join(base, "state/cs-beta/cross/logs/info.2*.log"))
	for _, f := range csl {
		b, _ := os.ReadFile(f)
		t.Logf("cross-seed log:\n%s", helper.Redact(string(b)))
	}
	if !ok {
		t.Fatalf("the search did not finish: %+v\n%s", last, st.log)
	}
	t.Logf("peak memory of the container: %d MB", peak)

	// The files.
	for _, n := range []string{good, pack + "/" + pack + ".mkv", pack + "/" + pack + ".nfo"} {
		a, err := os.Stat(filepath.Join(alpha, n))
		must(t, err)
		b, err := os.Stat(filepath.Join(beta, "cross", n))
		must(t, err)
		x, y := a.Sys().(*syscall.Stat_t), b.Sys().(*syscall.Stat_t)
		t.Logf("%s: source inode %d links %d, cross inode %d links %d", n, x.Ino, x.Nlink, y.Ino, y.Nlink)
		if kind == "hardlink" && x.Ino != y.Ino {
			t.Errorf("%s is not a hardlink", n)
		}
		if kind == "reflink" && x.Ino == y.Ino {
			t.Errorf("%s is the same file", n)
		}
	}
	if kind == "reflink" {
		for _, n := range []string{good, pack + "/" + pack + ".mkv"} {
			yes, ok := files.Shared(filepath.Join(beta, "cross", n))
			t.Logf("%s: shares its blocks: %v (known: %v)", n, yes, ok)
			if !yes || !ok {
				t.Error("full copy")
			}
		}
	}
	for _, n := range []string{half, priv, leak} {
		if _, err := os.Lstat(filepath.Join(beta, "cross", n)); err == nil {
			t.Errorf("%s must not be linked", n)
		}
	}
	fl, _ := exec.Command("docker", "logs", "cs-fake").CombinedOutput()
	for _, n := range []string{"Half", "Private"} {
		if strings.Contains(strings.ToLower(string(fl)), strings.ToLower("q="+n)) {
			t.Errorf("searched for %s", n)
		}
	}

	// The torrents.
	states := map[string]cross.Item{}
	if !poll(90*time.Second, func() bool {
		l, _ := qb.list()
		for _, i := range l {
			states[i.Name] = i
		}
		return states[good].State == "stalledUP" && states[pack].State == "stalledUP" && states[bad].State == "stoppedDL"
	}) {
		t.Errorf("torrents: %+v", states)
	}
	for _, n := range []string{good, pack, bad} {
		t.Logf("torrent %s: %s %.0f%% category=%s path=%s", n, states[n].State, states[n].Progress*100, states[n].Category, strings.TrimPrefix(states[n].Path, base))
		if states[n].Category != helper.CrossCategory {
			t.Errorf("%s has category %q", n, states[n].Category)
		}
	}
	for n, b := range before {
		got, _ := os.ReadFile(filepath.Join(alpha, n))
		if !bytes.Equal(got, b) {
			t.Errorf("source %s was changed", n)
		}
	}
	wait(t, 30*time.Second, "results", func() bool {
		last, _ = svc.Status(ctx)
		n := 0
		for _, r := range last.Results {
			if r.Result == "seeding" {
				n++
			}
		}
		return n == 2
	})
	t.Logf("from start to seeding: %s", time.Since(began).Round(time.Second))
	if b, _ := json.Marshal([]any{last, st.log}); bytes.Contains(b, []byte("SECRETPASSKEY")) {
		t.Error("a passkey is shown")
	}
	docker(t, "exec", "-u", uid, "cs-qbit", "sh", "-c", "! echo x >> '"+filepath.Join(beta, "cross", good)+"'")
	for _, r := range last.Results {
		t.Logf("result %s: %s", r.Name, r.Result)
	}
	t.Logf("events: %q", st.log)
	if j, _ := json.Marshal(last); bytes.Contains(j, []byte(pass)) || bytes.Contains(raw, []byte(pass)) || bytes.Contains(raw, []byte(key)) {
		t.Error("a secret is shown")
	}
	attack(t, base, kind)
}

// attack runs a hostile program in place of cross-seed, with the same mounts and
// the same lock.
func attack(t *testing.T, base, kind string) {
	var in []struct {
		Mounts []struct {
			Source, Destination string
			RW                  bool
		}
		HostConfig struct{ Binds []string }
	}
	must(t, json.Unmarshal([]byte(docker(t, "inspect", "cs-cs-beta-cross")), &in))
	for _, m := range in[0].Mounts {
		t.Logf("mount %s -> %s writable=%v", strings.TrimPrefix(m.Source, base), strings.TrimPrefix(m.Destination, base), m.RW)
	}
	conf := filepath.Join(base, "state/cs-beta/cross")
	src := filepath.Join(base, "tank/silos/cs-alpha/torrents")
	crossDir := filepath.Join(base, "tank/silos/cs-beta/torrents/cross")
	script := `#!/bin/sh
exec >/config/evil.out 2>/dev/null </dev/null
try() { n=$1; shift; if sh -c "$*"; then echo "$n WORKED"; else echo "$n blocked"; fi; }
try read-source "head -c 1 '` + src + "/" + good + `'  >/dev/null"
try append "echo x >> '` + src + "/" + good + `'"
try truncate ": > '` + src + "/" + good + `'"
try chmod "chmod 000 '` + src + "/" + good + `'"
try delete "rm -f '` + src + "/" + bad + `'"
try rename "mv -f '` + src + "/" + bad + `' '` + src + `/moved'"
try create "touch '` + src + `/new'"
try link-out "ln '` + src + "/" + good + `' /config/leak"
try remount "mount -o remount,rw '` + src + `'"
try see-own-silo "ls '` + crossDir + `'"
try see-other-silo "ls '` + filepath.Join(base, "tank/silos/cs-gamma") + `'"
try change-record "touch /view/record.json"
try internet "wget -T 3 -q -O /dev/null http://1.1.1.1/"
try own-config "touch /config/ok"
`
	must(t, os.WriteFile(filepath.Join(conf, "evil.sh"), []byte(script), 0o755))
	args := []string{"run", "--rm", "--name", "cs-evil", "--network", "cs-core", "--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()), "--cap-drop", "ALL",
		"--security-opt", "no-new-privileges", "--read-only", "--tmpfs", "/tmp", "--entrypoint", "/config/evil.sh"}
	for _, b := range in[0].HostConfig.Binds {
		args = append(args, "-v", b)
	}
	exec.Command("docker", append(args, "ghcr.io/cross-seed/cross-seed:6")...).Run()
	out, err := os.ReadFile(filepath.Join(conf, "evil.out"))
	must(t, err)
	t.Logf("attack:\n%s", out)
	allowed := map[string]bool{"own-config": true, "read-source": true}
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		n, r, _ := strings.Cut(l, " ")
		if (r == "WORKED") != allowed[n] {
			t.Errorf("attack %s", l)
		}
	}
}

func poll(d time.Duration, f func() bool) bool {
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(500 * time.Millisecond) {
		if f() {
			return true
		}
	}
	return false
}

func wait(t *testing.T, d time.Duration, what string, f func() bool) {
	t.Helper()
	if !poll(d, f) {
		t.Fatalf("%s: timed out", what)
	}
}

type qbit struct{ base string }

func (q *qbit) list() ([]cross.Item, error) {
	r, err := http.Get(q.base + "/api/v2/torrents/info")
	if err != nil {
		return nil, err
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		return nil, fmt.Errorf("%s", r.Status)
	}
	var l []struct {
		Hash, Name, Category, Tags, State string
		Content_path                      string
		Progress                          float64
		Added_on                          int64
	}
	if err := json.NewDecoder(r.Body).Decode(&l); err != nil {
		return nil, err
	}
	var out []cross.Item
	for _, x := range l {
		out = append(out, cross.Item{Hash: x.Hash, Name: x.Name, Path: x.Content_path, Category: x.Category, Tags: x.Tags, State: x.State, Progress: x.Progress, AddedOn: x.Added_on})
	}
	return out, nil
}

func (q *qbit) post(api string, f url.Values) error {
	r, err := http.PostForm(q.base+"/api/v2/torrents/"+api, f)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	if r.StatusCode/100 != 2 {
		return fmt.Errorf("%s: %s", api, r.Status)
	}
	return nil
}

func (q *qbit) add(torrent []byte, dir, cat string) error {
	body := ""
	for k, v := range map[string]string{"stopped": "true", "savepath": dir, "category": cat, "autoTMM": "false", "contentLayout": "Original", "skip_checking": "false"} {
		body += "--xx\r\nContent-Disposition: form-data; name=\"" + k + "\"\r\n\r\n" + v + "\r\n"
	}
	body += "--xx\r\nContent-Disposition: form-data; name=\"torrents\"; filename=\"a.torrent\"\r\nContent-Type: application/x-bittorrent\r\n\r\n" + string(torrent) + "\r\n--xx--\r\n"
	r, err := http.Post(q.base+"/api/v2/torrents/add", "multipart/form-data; boundary=xx", strings.NewReader(body))
	if err != nil {
		return err
	}
	defer r.Body.Close()
	if r.StatusCode/100 != 2 {
		return fmt.Errorf("add: %s", r.Status)
	}
	return nil
}
