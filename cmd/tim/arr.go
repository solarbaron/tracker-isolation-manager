package main

import (
	"cmp"
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"time"

	"tim/internal/api"
	"tim/internal/arr"
	"tim/internal/core"
	"tim/internal/cross"
	"tim/internal/egress"
	"tim/internal/netname"
)

// --- Prowlarr, Sonarr, Radarr, Lidarr ---

type arrApps struct {
	db      core.Store
	host    string // our name on tim-core
	own     string // address of the Prowlarr that TIM sets up by itself, "" = none
	ownHTTP *http.Client
	one     *sync.Mutex   // one change at a time
	reads   chan struct{} // one big read at a time: each one takes memory
}

// newArrApps: core gives the network tim-core, see coreHTTP.
func newArrApps(db core.Store, host, own string, core func(context.Context) (netip.Prefix, error)) arrApps {
	return arrApps{db: db, host: host, own: own, ownHTTP: coreHTTP(core), one: &sync.Mutex{}, reads: make(chan struct{}, 1)}
}

const arrKey = "arr" // setting that holds api.ArrSettings

// arrHTTP never uses a proxy from our own environment.
var arrHTTP = newArrHTTP(netname.Dial(&net.Dialer{Timeout: 10 * time.Second}))

func newArrHTTP(dial func(ctx context.Context, network, addr string) (net.Conn, error)) *http.Client {
	return &http.Client{Timeout: 60 * time.Second,
		Transport: &http.Transport{Proxy: nil, IdleConnTimeout: 30 * time.Second, DialContext: dial,
			TLSHandshakeTimeout: 10 * time.Second, MaxResponseHeaderBytes: 64 << 10},
		// A redirect would carry the API key to another machine.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// coreHTTP reaches the Prowlarr that TIM sets up by itself. While its container is
// stopped, the home network's name server is asked for its name and may know
// another machine of that name. That one must not get the key and the passwords,
// so nothing outside tim-core is ever connected to.
func coreHTTP(core func(context.Context) (netip.Prefix, error)) *http.Client {
	outside := errors.New("not in tim-core")
	return newArrHTTP(func(ctx context.Context, network, addr string) (net.Conn, error) {
		in, err := core(ctx)
		if err != nil {
			return nil, err
		}
		d := &net.Dialer{Timeout: 10 * time.Second, Control: func(_, to string, _ syscall.RawConn) error {
			if a, err := netip.ParseAddrPort(to); err != nil || !in.Contains(a.Addr().Unmap()) {
				return outside
			}
			return nil
		}}
		c, err := netname.Dial(d)(ctx, network, addr)
		var unknown *net.DNSError
		if err != nil && (errors.As(err, &unknown) || errors.Is(err, outside) ||
			errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.EHOSTUNREACH)) {
			return nil, arr.ErrNotRunning
		}
		return c, err
	})
}

func (a arrApps) Load(ctx context.Context) (api.ArrSettings, error) {
	var s api.ArrSettings
	_, err := a.db.GetSetting(ctx, arrKey, &s)
	return s, err
}

func (a arrApps) Save(ctx context.Context, s api.ArrSettings) error {
	return a.db.PutSetting(ctx, arrKey, s)
}

func (a arrApps) config(ctx context.Context) ([]core.Silo, arr.Config, error) {
	s, err := a.Load(ctx)
	if err != nil {
		return nil, arr.Config{}, err
	}
	c := arr.Config{Prowlarr: arr.Server{URL: s.Prowlarr.URL, Key: s.Prowlarr.Key}, Host: a.host, HTTP: arrHTTP}
	for _, x := range s.Apps {
		c.Apps = append(c.Apps, arr.AppConfig{ID: x.ID, Kind: x.Kind, Name: x.Name, URL: x.URL, Key: x.Key})
	}
	if a.inCore(c.Prowlarr.URL) {
		c.ProwlarrHTTP = cmp.Or(a.ownHTTP, noHTTP)
	}
	if _, err := a.db.GetSetting(ctx, egress.GeneralPassKey, &c.GeneralPass); err != nil {
		return nil, c, err
	}
	silos, err := a.db.ListSilos(ctx)
	return silos, c, err
}

// inCore: this address leads to the Prowlarr in tim-core, however it is spelled. An
// old compose.yml does not say where TIM's own one is. Its name is prowlarr.
func (a arrApps) inCore(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return true // reaches nothing anyway
	}
	if a.own == "" {
		return plainHost(u) == "prowlarr"
	}
	own, err := url.Parse(a.own)
	return err == nil && u.Scheme == own.Scheme && plainHost(u) == plainHost(own) && portOf(u) == portOf(own)
}

func plainHost(u *url.URL) string { return strings.TrimSuffix(strings.ToLower(u.Hostname()), ".") }

func portOf(u *url.URL) string {
	return cmp.Or(u.Port(), map[string]string{"http": "80", "https": "443"}[u.Scheme])
}

// noHTTP reaches nothing, so that a forgotten client is not a way around.
var noHTTP = coreHTTP(func(context.Context) (netip.Prefix, error) {
	return netip.Prefix{}, errors.New("tim-core is not known")
})

var errNoProwlarr = &arr.UserError{Text: "Add Prowlarr in the settings first."}

// prowlarr is config for calls that need Prowlarr.
func (a arrApps) prowlarr(ctx context.Context) ([]core.Silo, arr.Config, error) {
	silos, c, err := a.config(ctx)
	if err == nil && c.Prowlarr.URL == "" {
		err = errNoProwlarr
	}
	return silos, c, err
}

// read waits for its turn. It gives up when the caller does.
func (a arrApps) read(ctx context.Context) (done func(), err error) {
	select {
	case a.reads <- struct{}{}:
		return func() { <-a.reads }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (a arrApps) Indexers(ctx context.Context) ([]api.Indexer, error) {
	done, err := a.read(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	_, c, err := a.prowlarr(ctx)
	if err != nil {
		return nil, err
	}
	l, err := arr.Indexers(ctx, c)
	out := make([]api.Indexer, 0, len(l))
	for _, x := range l {
		out = append(out, api.Indexer(x))
	}
	return out, err
}

func findings(l []arr.Finding) []api.Finding {
	out := make([]api.Finding, 0, len(l))
	for _, f := range l {
		out = append(out, api.Finding(f))
	}
	return out
}

func (a arrApps) Audit(ctx context.Context) ([]api.Finding, error) {
	done, err := a.read(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	silos, c, err := a.config(ctx)
	if err != nil {
		return nil, err
	}
	l, err := arr.Audit(ctx, silos, c)
	return findings(l), err
}

// Everything that changes Prowlarr holds the lock: two at once would undo each
// other's steps. The settings are read under it, so they are never older.

func (a arrApps) Sync(ctx context.Context) ([]string, []api.Finding, error) {
	a.one.Lock()
	defer a.one.Unlock()
	silos, c, err := a.config(ctx)
	if err != nil {
		return nil, nil, err
	}
	changes, l, err := arr.Sync(ctx, silos, c)
	return changes, findings(l), err
}

func (a arrApps) Setup(ctx context.Context, want arr.Login, definitionsDone bool) ([]string, arr.SetupState, error) {
	a.one.Lock()
	defer a.one.Unlock()
	silos, c, err := a.prowlarr(ctx)
	if err != nil {
		return nil, arr.SetupState{}, err
	}
	// A person may have changed the address since the caller looked.
	if a.own == "" || c.Prowlarr.URL != a.own {
		return nil, arr.SetupState{}, &arr.UserError{Text: "You use another Prowlarr, so TIM does not set it up by itself."}
	}
	return arr.Setup(ctx, silos, c, want, definitionsDone)
}

// AddTracker also saves it, under the same lock: no Sync may see a tracker that
// no silo knows of yet.
func (a arrApps) AddTracker(ctx context.Context, slug string, in arr.NewTracker, save func(arr.Tracker) error) (arr.Tracker, error) {
	a.one.Lock()
	defer a.one.Unlock()
	silos, c, err := a.prowlarr(ctx)
	if err != nil {
		return arr.Tracker{}, err
	}
	if err := a.fetchDefinitions(ctx, silos, c); err != nil {
		return arr.Tracker{}, err
	}
	c.DefinitionsDone = true
	t, err := arr.AddTracker(ctx, silos, c, slug, in)
	if err != nil {
		return t, err
	}
	serr := save(t)
	if serr == nil {
		return t, nil
	}
	// Nobody would know of it, so it must not stay. Only a tracker of the silo, and
	// of no other, can be removed, so pretend that it was saved.
	for i := range silos {
		silos[i].Indexers = arr.Without(silos[i].Indexers, t.ID)
		if silos[i].Spec.Slug == slug {
			silos[i].Indexers = append(silos[i].Indexers, t.ID)
		}
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	_, err = arr.RemoveTracker(ctx, silos, c, slug, t.ID)
	return arr.Tracker{}, errors.Join(serr, err)
}

// fetchTime is how long a person who adds a tracker waits for the definitions.
const fetchTime = time.Minute

// fetchDefinitions makes sure that this Prowlarr has downloaded every definition.
// Setup does that for TIM's own Prowlarr, unless it failed. Nobody has done it for
// another one.
func (a arrApps) fetchDefinitions(ctx context.Context, silos []core.Silo, c arr.Config) error {
	done, err := api.DefinitionsDone(ctx, a.db, c.Prowlarr.Key)
	if err != nil || done {
		return err
	}
	short, cancel := context.WithTimeout(ctx, fetchTime)
	defer cancel()
	if err := arr.FetchDefinitions(short, silos, c); err != nil {
		return err
	}
	return api.SetDefinitionsDone(ctx, a.db, c.Prowlarr.Key)
}

func (a arrApps) EnableTracker(ctx context.Context, slug string, id int, on bool) (arr.Tracker, error) {
	a.one.Lock()
	defer a.one.Unlock()
	silos, c, err := a.prowlarr(ctx)
	if err != nil {
		return arr.Tracker{}, err
	}
	return arr.EnableTracker(ctx, silos, c, slug, id, on)
}

// TestTracker holds the lock too: nothing may change while the tracker is asked.
func (a arrApps) TestTracker(ctx context.Context, slug string, id int) error {
	a.one.Lock()
	defer a.one.Unlock()
	silos, c, err := a.prowlarr(ctx)
	if err != nil {
		return err
	}
	return arr.TestTracker(ctx, silos, c, slug, id)
}

func (a arrApps) RemoveTracker(ctx context.Context, slug string, id int) (removed bool, err error) {
	a.one.Lock()
	defer a.one.Unlock()
	silos, c, err := a.prowlarr(ctx)
	if err != nil {
		return false, err
	}
	return arr.RemoveTracker(ctx, silos, c, slug, id)
}

// The calls below only read.

func (a arrApps) Definitions(ctx context.Context) ([]arr.Definition, error) {
	done, err := a.read(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	_, c, err := a.prowlarr(ctx)
	if err != nil {
		return nil, err
	}
	return arr.Definitions(ctx, c)
}

func (a arrApps) DefinitionFields(ctx context.Context, id string) (arr.Definition, []arr.Field, error) {
	done, err := a.read(ctx)
	if err != nil {
		return arr.Definition{}, nil, err
	}
	defer done()
	_, c, err := a.prowlarr(ctx)
	if err != nil {
		return arr.Definition{}, nil, err
	}
	return arr.DefinitionFields(ctx, c, id)
}

func (a arrApps) Trackers(ctx context.Context) ([]arr.Tracker, error) {
	done, err := a.read(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	silos, c, err := a.prowlarr(ctx)
	if err != nil {
		return nil, err
	}
	return arr.Trackers(ctx, silos, c)
}

// forCross is what the cross-seed programs need. They get the key of TIM's own
// Prowlarr only while that one really answers.
func (a arrApps) forCross(ctx context.Context) (cross.Prowlarr, error) {
	_, c, err := a.prowlarr(ctx)
	if err == nil && c.Prowlarr.Key == "" {
		err = errNoProwlarr
	}
	if err == nil && c.ProwlarrHTTP != nil {
		err = arr.Reachable(ctx, c)
	}
	if err != nil {
		return cross.Prowlarr{}, err
	}
	return cross.Prowlarr{URL: c.Prowlarr.URL, Key: c.Prowlarr.Key}, nil
}
