package arr

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// App is a client for Sonarr and Radarr (API v3) or Lidarr (API v1).
type App struct {
	client
	kind appKind
}

type appKind struct{ api, categoryField, category string }

var kinds = map[string]appKind{
	"sonarr": {"/api/v3", "tvCategory", "tv"},
	"radarr": {"/api/v3", "movieCategory", "movies"},
	"lidarr": {"/api/v1", "musicCategory", "music"},
}

// NewApp returns nil for an unknown kind.
func NewApp(kind, name, base, key string, hc *http.Client) *App {
	k, ok := kinds[kind]
	if !ok {
		return nil
	}
	if name == "" {
		name = kind
	}
	return &App{newClient(name, base, key, hc), k}
}

func (a *App) Version(ctx context.Context) (string, error) {
	var o obj
	err := a.call(ctx, "GET", a.kind.api+"/system/status", nil, &o)
	return o.str("version"), err
}

func (a *App) indexerPath() string { return a.kind.api + "/indexer" }
func (a *App) clientPath() string  { return a.kind.api + "/downloadclient" }

type appState struct{ clients, indexers []obj }

func (a *App) load(ctx context.Context) (s appState, err error) {
	r := newRoom() // one for both
	if s.clients, err = a.listIn(ctx, r, a.clientPath()); err == nil {
		s.indexers, err = a.listIn(ctx, r, a.indexerPath())
	}
	return s, err
}

func (s appState) client(id int) obj {
	for _, c := range s.clients {
		if id != 0 && c.id() == id {
			return c
		}
	}
	return nil
}

func (s appState) named(name string) obj {
	for _, c := range s.clients {
		if strings.EqualFold(c.str("name"), name) {
			return c
		}
	}
	return nil
}

var uses = []string{"enableRss", "enableAutomaticSearch", "enableInteractiveSearch"}

func inUse(ix obj) bool {
	for _, u := range uses {
		if ix.flag(u) {
			return true
		}
	}
	return false
}

// prowlarrID finds the Prowlarr indexer behind an app's indexer. The address
// must be <one of Prowlarr's own addresses>/<number>/.
func prowlarrID(ix obj, bases []string) (int, bool) {
	u, err := url.Parse(ix.fieldStr("baseUrl"))
	if err != nil || u.Host == "" {
		return 0, false
	}
	for _, b := range bases {
		p, err := url.Parse(b)
		if err != nil || !strings.EqualFold(hostPort(p), hostPort(u)) {
			continue
		}
		rest, ok := strings.CutPrefix(u.Path, strings.TrimRight(p.Path, "/")+"/")
		if !ok {
			continue
		}
		if n, err := strconv.Atoi(strings.TrimSuffix(rest, "/")); err == nil && n > 0 {
			return n, true
		}
	}
	return 0, false
}

func hostPort(u *url.URL) string {
	p := u.Port()
	if p == "" {
		p = map[string]string{"http": "80", "https": "443"}[u.Scheme]
	}
	return u.Hostname() + ":" + p
}
