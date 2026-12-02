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
		out = append(out, Indexer{o.id(), o.str("name"), o.flag("enable"), indexerHost(o)})
	}
	return out, err
}

func (p *Prowlarr) Version(ctx context.Context) (string, error) {
	var o obj
	err := p.call(ctx, "GET", "/api/v1/system/status", nil, &o)
	return o.str("version"), err
}

// indexerHost: the chosen site address, or else the first one known.
func indexerHost(o obj) string {
	raw := o.fieldStr("baseUrl")
	if l, _ := o["indexerUrls"].([]any); raw == "" && len(l) > 0 {
		raw, _ = l[0].(string)
	}
	return hostOf(raw)
}

func hostOf(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	return strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
}

func (p *Prowlarr) load(ctx context.Context) (*prowlState, error) {
	s := &prowlState{tags: map[string]int{}}
	tags, err := p.list(ctx, pTag)
	if err != nil {
		return nil, err
	}
	for _, t := range tags {
		s.tags[strings.ToLower(t.str("label"))] = t.id()
	}
	for path, to := range map[string]*[]obj{pIndexer: &s.indexers, pProxy: &s.proxies, pApp: &s.apps, pClient: &s.clients} {
		if *to, err = p.list(ctx, path); err != nil {
			return nil, err
		}
	}
	return s, p.call(ctx, "GET", pHost, nil, &s.host)
}

type prowlState struct {
	tags                             map[string]int // label -> id
	indexers, proxies, apps, clients []obj
	host                             obj
}
