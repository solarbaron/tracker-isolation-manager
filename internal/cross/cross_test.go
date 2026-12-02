package cross

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"tim/internal/core"
	"tim/internal/helper"
	"tim/internal/spec"
)

var ctx = context.Background()

type store struct {
	core.Store
	silos  []core.Silo
	set    map[string][]byte
	events []string
}

func (s *store) ListSilos(context.Context) ([]core.Silo, error) { return s.silos, nil }
func (s *store) GetSilo(_ context.Context, slug string) (*core.Silo, error) {
	for i := range s.silos {
		if s.silos[i].Spec.Slug == slug {
			return &s.silos[i], nil
		}
	}
	return nil, core.ErrNotFound
}
func (s *store) GetSetting(_ context.Context, k string, out any) (bool, error) {
	b, ok := s.set[k]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(b, out)
}
func (s *store) PutSetting(_ context.Context, k string, v any) (err error) {
	s.set[k], err = json.Marshal(v)
	return err
}
func (s *store) AddEvent(_ context.Context, slug, level, text string) error {
	s.events = append(s.events, level+" "+text)
	return nil
}

// world is one fake helper plus fake clients.
type world struct {
	store
	now     time.Time
	calls   []string
	setup   *helper.CrossSetup
	part    string // state of the cross container
	found   []helper.CrossFound
	items   map[string][]Item
	phase   map[string]core.Phase
	added   []string
	resumed []string
	refuse  bool // the guard
	linked  helper.CrossFound
	startEr error
}

func (w *world) Call(_ context.Context, a string, r helper.Request) (*helper.Response, error) {
	w.calls = append(w.calls, a+" "+r.Silo.Slug)
	switch a {
	case "config":
		return &helper.Response{Config: &helper.PublicConfig{Storage: map[string]string{"tank": "/tank"}}}, nil
	case "cross-start":
		w.setup = r.Cross
		return &helper.Response{}, w.startEr
	case "status":
		return &helper.Response{Parts: map[string]helper.PartState{"cross": {State: w.part}}}, nil
	case "cross-link":
		out := &helper.CrossLinked{Searched: 3}
		for _, f := range w.found {
			if r.Cross.Take != "" && f.Hash != r.Cross.Take {
				continue
			}
			if r.Cross.Take != "" {
				f.Torrent = []byte("torrent " + f.Hash)
			}
			if r.Cross.Link {
				w.calls = append(w.calls, "LINK")
				f.SavePath, f.Error, f.Copied = w.linked.SavePath, w.linked.Error, w.linked.Copied
			}
			out.Found = append(out.Found, f)
		}
		return &helper.Response{Cross: out}, nil
	}
	return &helper.Response{}, nil
}

func silo(slug string) core.Silo {
	s := core.Silo{Spec: spec.Silo{Slug: slug, Storage: []string{"tank"}, Domains: []string{slug + ".org"}}, Indexers: []int{7}}
	s.Cross = core.Cross{Share: true, Receive: true}
	s.Rules.CrossSeedAllowed = "yes"
	return s
}

func item(slug, name string) Item {
	return Item{Hash: strings.Repeat("0", 39) + name[:1], Name: name, Path: helper.SiloDir("/tank", slug) + "/" + name, State: "stalledUP", Progress: 1}
}

const hash = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func newWorld(t *testing.T) (*world, *Service) {
	t.Helper()
	w := &world{now: time.Unix(1e9, 0), part: "running", phase: map[string]core.Phase{"aa": core.Running, "bb": core.Running}}
	w.set, w.silos = map[string][]byte{}, []core.Silo{silo("aa"), silo("bb")}
	w.items = map[string][]Item{"aa": {item("aa", "Film")}}
	w.linked.SavePath = "/tank/silos/bb/torrents/cross"
	s := New(Deps{Store: &w.store, Helper: w,
		Torrents: func(_ context.Context, slug string) ([]Item, error) { return w.items[slug], nil },
		Add: func(_ context.Context, slug string, b []byte, dir, cat string) error {
			w.added = append(w.added, slug+" "+string(b)+" "+dir+" "+cat)
			return nil
		},
		Recheck: func(context.Context, string, string) error { return nil },
		Resume:  func(_ context.Context, slug, h string) error { w.resumed = append(w.resumed, h); return nil },
		CheckTorrent: func([]byte, []string) error {
			if w.refuse {
				return errors.New("no")
			}
			return nil
		},
		Prowlarr: func(context.Context) (Prowlarr, error) {
			return Prowlarr{"http://prowlarr:9696/", strings.Repeat("k", 32)}, nil
		},
		Phase: func(slug string) core.Phase { return w.phase[slug] },
		Now:   func() time.Time { return w.now },
		Rand:  func(int64) int64 { return 0 }, Shuffle: func(int, func(i, j int)) {}, Poll: time.Millisecond})
	ok(t, s.SetSettings(ctx, Settings{EveryHours: 24, DailySearches: 10}))
	return w, s
}

func ok(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (w *world) has(s string) bool { return strings.Contains(strings.Join(w.calls, "\n"), s) }

func results(t *testing.T, s *Service) string {
	t.Helper()
	l, err := s.API().Results(ctx)
	ok(t, err)
	var out []string
	for _, r := range l {
		out = append(out, r.Result)
	}
	return strings.Join(out, ",")
}

func TestBuild(t *testing.T) {
	b := silo("bb")
	off := silo("cc")
	off.Cross.Share = false
	all := []core.Silo{silo("aa"), b, off}
	half := item("aa", "Half")
	half.Progress, half.State = 0.5, "downloading"
	// Checking again: complete on paper only.
	check := item("aa", "Check")
	check.State = "checkingUP"
	tag := item("aa", "Tag")
	tag.Tags = "x, no-cross"
	crossed := item("aa", "Linked")
	crossed.Category = helper.CrossCategory
	inCross := item("aa", "In")
	inCross.Path = "/tank/silos/aa/torrents/cross/In"
	elsewhere := item("aa", "Else")
	elsewhere.Path = "/tank/silos/cc/torrents/Else"
	items := map[string][]Item{"aa": {item("aa", "Film"), item("aa", "Have"), half, check, tag, crossed, inCross, elsewhere}, "bb": {item("bb", "Have")}, "cc": {item("cc", "Secret")}}
	p := Prowlarr{"http://prowlarr:9696/", strings.Repeat("k", 32)}
	build := func(x *core.Silo) (*helper.CrossSetup, error) {
		return Build(x, all, items, map[string]string{"tank": "/tank"}, p, 5, func(int, func(i, j int)) {})
	}
	c, err := build(&b)
	ok(t, err)
	if len(c.Sources) != 1 || c.Sources[0].Silo != "aa" || len(c.Sources[0].Items) != 1 || c.Sources[0].Items[0] != "Film" {
		t.Errorf("%+v", c.Sources)
	}
	if c.Limit != 5 || c.LinkType != "reflink" || c.Match != "strict" || c.DelaySecs != 60 {
		t.Errorf("%+v", c)
	}
	for n, f := range map[string]func(*core.Silo){
		"unknown":  func(x *core.Silo) { x.Rules.CrossSeedAllowed = "unknown" },
		"no":       func(x *core.Silo) { x.Rules.CrossSeedAllowed = "no" },
		"not set":  func(x *core.Silo) { x.Rules.CrossSeedAllowed = "" },
		"off":      func(x *core.Silo) { x.Cross.Receive = false },
		"no index": func(x *core.Silo) { x.Indexers = nil },
	} {
		x := silo("bb")
		f(&x)
		if _, err := build(&x); err == nil {
			t.Errorf("%s was allowed", n)
		}
	}
}

func TestSearchAndAdd(t *testing.T) {
	w, s := newWorld(t)
	w.found = []helper.CrossFound{{Hash: hash, Name: "Film", Source: "aa"}}
	ok(t, s.Start(ctx, "bb"))
	ok(t, s.tick(ctx))
	if w.setup == nil || w.setup.Limit != 10 {
		t.Fatalf("%+v", w.setup)
	}
	if s.Start(ctx, "bb") == nil {
		t.Error("started twice")
	}
	if st, _ := s.API().Status(ctx, "bb"); !st.Running || st.LastRun == nil {
		t.Error(st)
	}
	// One silo at a time.
	ok(t, s.Start(ctx, "aa"))
	w.items["bb"] = []Item{item("bb", "Own")}
	ok(t, s.tick(ctx))
	if w.has("cross-start aa") || len(w.added) != 0 {
		t.Error("did not wait")
	}
	w.part = "exited"
	ok(t, s.tick(ctx))
	if want := "bb torrent " + hash + " /tank/silos/bb/torrents/cross tim-cross"; len(w.added) != 1 || w.added[0] != want {
		t.Fatal(w.added)
	}
	if !w.has("cross-start aa") {
		t.Error("the next silo did not start")
	}
	if results(t, s) != "checking" {
		t.Error(results(t, s))
	}

	w.part = "running" // the other silo's search goes on

	// Only a fully checked torrent is resumed.
	x := Item{Hash: hash, State: "checkingUP", Progress: 1}
	for _, c := range []struct {
		state string
		p     float64
	}{{"checkingUP", 1}, {"stoppedUP", 0.9}, {"stoppedDL", 0.5}} {
		x.State, x.Progress = c.state, c.p
		w.items["bb"] = []Item{x}
		w.now = w.now.Add(time.Minute)
		ok(t, s.tick(ctx))
	}
	if len(w.resumed) != 0 {
		t.Fatal("resumed too early")
	}
	x.State, x.Progress = "stoppedUP", 1
	w.items["bb"] = []Item{x}
	w.now = w.now.Add(time.Minute)
	ok(t, s.tick(ctx))
	if len(w.resumed) != 1 || results(t, s) != "seeding" {
		t.Error(w.resumed, results(t, s))
	}
}

// search runs one search of bb to its end.
func search(t *testing.T, w *world, s *Service) {
	t.Helper()
	w.found = []helper.CrossFound{{Hash: hash, Name: "Film", Source: "aa"}}
	ok(t, s.Start(ctx, "bb"))
	ok(t, s.tick(ctx))
	w.part = "exited"
	ok(t, s.tick(ctx))
}

func TestWrongFilesStayPaused(t *testing.T) {
	w, s := newWorld(t)
	search(t, w, s)
	w.items["bb"] = []Item{{Hash: hash, State: "stoppedDL", Progress: 0.2}}
	for range 8 {
		w.now = w.now.Add(time.Minute)
		ok(t, s.tick(ctx))
	}
	if len(w.resumed) != 0 || results(t, s) != textWrong || !strings.Contains(strings.Join(w.events, "\n"), "Do not resume") {
		t.Error(w.resumed, results(t, s), w.events)
	}
}

func TestGuardComesFirst(t *testing.T) {
	for _, missing := range []bool{false, true} {
		w, s := newWorld(t)
		w.refuse = true
		if missing {
			s.d.CheckTorrent = nil
		}
		search(t, w, s)
		if len(w.added) != 0 || w.has("LINK") || results(t, s) != textGuard {
			t.Error(w.added, w.calls, results(t, s))
		}
	}
}

func TestFullCopyStopsAutomaticSearches(t *testing.T) {
	w, s := newWorld(t)
	w.linked = helper.CrossFound{Copied: true, Error: "x"}
	search(t, w, s)
	if len(w.added) != 0 || results(t, s) != textCopied || !strings.Contains(strings.Join(w.events, "\n"), "alarm ") {
		t.Error(w.added, results(t, s), w.events)
	}
	w.silos[0].Cross.Receive = false
	ok(t, s.SetSettings(ctx, Settings{Auto: true, EveryHours: 24, DailySearches: 100}))
	w.calls = nil
	w.now = w.now.Add(100 * time.Hour)
	ok(t, s.tick(ctx))
	if w.has("cross-start") {
		t.Error("searched again by itself")
	}
}

func TestLinkFailureAddsNothing(t *testing.T) {
	w, s := newWorld(t)
	w.linked = helper.CrossFound{Error: "another file with this name is already there"}
	search(t, w, s)
	if len(w.added) != 0 || !strings.HasPrefix(results(t, s), "failed: another file") {
		t.Error(w.added, results(t, s))
	}
}

func TestStopsWithTheSilo(t *testing.T) {
	for n, f := range map[string]func(*world){
		"blocked": func(w *world) { w.phase["bb"] = core.Blocked },
		"rules":   func(w *world) { w.silos[1].Rules.CrossSeedAllowed = "no" },
		"time":    func(w *world) { w.now = w.now.Add(1000 * time.Hour) },
	} {
		w, s := newWorld(t)
		w.found = []helper.CrossFound{{Hash: hash, Name: "Film"}}
		ok(t, s.Start(ctx, "bb"))
		ok(t, s.tick(ctx))
		f(w)
		ok(t, s.tick(ctx))
		if !w.has("cross-stop bb") {
			t.Errorf("%s: went on", n)
		}
		if n != "time" && len(w.added) != 0 {
			t.Errorf("%s: added %v", n, w.added)
		}
	}
}

func TestAddsAfterRestart(t *testing.T) {
	w, s := newWorld(t)
	w.found = []helper.CrossFound{{Hash: hash, Name: "Film"}}
	ok(t, s.Start(ctx, "bb"))
	ok(t, s.tick(ctx))
	w.phase["bb"] = core.Blocked
	ok(t, s.tick(ctx))
	if len(w.added) != 0 {
		t.Fatal("added to a blocked silo")
	}
	n := New(s.d)
	ok(t, n.tick(ctx))
	if len(w.added) != 0 {
		t.Fatal("added to a blocked silo")
	}
	w.phase["bb"] = core.Running
	ok(t, n.tick(ctx))
	if len(w.added) != 1 {
		t.Error("forgot the matches")
	}
}

func TestDailyLimit(t *testing.T) {
	w, s := newWorld(t)
	ok(t, s.SetSettings(ctx, Settings{EveryHours: 24, DailySearches: 4}))
	search(t, w, s) // uses 3
	w.part = "running"
	ok(t, s.Start(ctx, "bb"))
	ok(t, s.tick(ctx))
	if w.setup.Limit != 1 {
		t.Error(w.setup.Limit)
	}
	w.part = "exited"
	ok(t, s.tick(ctx))
	if s.Start(ctx, "bb") == nil {
		t.Error("over the limit")
	}
	w.now = w.now.Add(25 * time.Hour)
	ok(t, s.Start(ctx, "bb"))
}

func TestNotAllowedOrNotRunning(t *testing.T) {
	w, s := newWorld(t)
	w.phase["bb"] = core.Stopped
	if s.Start(ctx, "bb") == nil {
		t.Error("not running")
	}
	w.silos[0].Rules.CrossSeedAllowed = "no"
	if s.Start(ctx, "aa") == nil {
		t.Error("not allowed")
	}
	if s.SetSettings(ctx, Settings{EveryHours: 1, DailySearches: 5}) == nil {
		t.Error("bad settings")
	}
}

func TestStartErrorsHideSecrets(t *testing.T) {
	w, s := newWorld(t)
	w.startEr = errors.New("bad http://prowlarr:9696/7/api?apikey=" + strings.Repeat("k", 32))
	ok(t, s.Start(ctx, "bb"))
	ok(t, s.tick(ctx))
	st, _ := s.Status(ctx)
	b, _ := json.Marshal(st)
	if all := string(b) + strings.Join(w.events, ""); strings.Contains(all, "kkkk") || !strings.Contains(all, "did not start") {
		t.Error(all)
	}
}
