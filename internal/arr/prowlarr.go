package arr

import (
	"context"
	"net/http"
	"net/url"
	"strings"
)

// Prowlarr is a client for Prowlarr's API v1.
type Prowlarr struct{ client }

func NewProwlarr(base, key string, hc *http.Client) *Prowlarr {
	return &Prowlarr{newClient("Prowlarr", base, key, hc)}
}

// Indexer is one tracker in Prowlarr. Host is only the name of the site.
type Indexer struct {
	ID      int    `json:"id"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	Host    string `json:"host"`
}

const (
	pIndexer = "/api/v1/indexer"
	pProxy   = "/api/v1/indexerproxy"
	pTag     = "/api/v1/tag"
	pApp     = "/api/v1/applications"
	pClient  = "/api/v1/downloadclient"
	pHost    = "/api/v1/config/host"
)

func (p *Prowlarr) Indexers(ctx context.Context) ([]Indexer, error) {
	l, err := p.list(ctx, pIndexer)
	out := []Indexer{}
	for _, o := range l {
		out = append(out, Indexer{o.id(), o.name(), o.flag("enable"), clip(indexerHost(o), maxText)})
	}
	return out, err
}

// Indexers are all trackers in Prowlarr.
func Indexers(ctx context.Context, cfg Config) ([]Indexer, error) {
	return cfg.prowlarr().Indexers(ctx)
}

// Reachable tells whether Prowlarr answers and accepts the key.
func Reachable(ctx context.Context, cfg Config) error {
	_, err := cfg.prowlarr().Version(ctx)
	return err
}

func (p *Prowlarr) Version(ctx context.Context) (string, error) {
	var o obj
	err := p.call(ctx, "GET", "/api/v1/system/status", nil, &o)
	return o.str("version"), err
}

// indexerHost: the chosen site address, or else the first one known.
func indexerHost(o obj) string { return hostOf(baseURL(o)) }

func hostOf(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	return strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
}

func (p *Prowlarr) load(ctx context.Context) (*prowlState, error) {
	s, r := &prowlState{tags: map[string]int{}}, newRoom() // one room for all of it
	tags, err := p.listIn(ctx, r, pTag)
	if err != nil {
		return nil, err
	}
	for _, t := range tags {
		s.tags[strings.ToLower(t.str("label"))] = t.id()
	}
	for path, to := range map[string]*[]obj{pIndexer: &s.indexers, pProxy: &s.proxies, pApp: &s.apps, pClient: &s.clients} {
		if *to, err = p.listIn(ctx, r, path); err != nil {
			return nil, err
		}
	}
	if err = p.callIn(ctx, r, "GET", pHost, nil, &s.host); err == nil && s.host == nil {
		err = p.unreadable()
	}
	if err != nil {
		return nil, err
	}
	return s, nil
}

type prowlState struct {
	tags                             map[string]int // label -> id
	indexers, proxies, apps, clients []obj
	host                             obj
}
