package arr

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"tim/internal/core"
)

// settle is how long Prowlarr gets to pass a change on to the apps.
var settle = 4 * time.Second

// Sync sets up Prowlarr and the apps, then audits the result.
//
// Order in Prowlarr: an indexer without a working tag goes straight to its
// tracker, so every indexer that is not safe is turned off first. It is turned
// on again only once everything read back from Prowlarr is right. If something
// fails halfway, those indexers stay off.
func Sync(ctx context.Context, silos []core.Silo, cfg Config) (changes []string, findings []Finding, err error) {
	w, err := newWork(silos, cfg)
	if err != nil {
		return nil, nil, err
	}
	for _, s := range silos {
		if s.ProxyPass == "" || s.ArrPass == "" {
			return nil, nil, fmt.Errorf("silo %s has no passwords yet", s.Spec.Slug)
		}
	}
	if w.cfg.GeneralPass == "" {
		return nil, nil, errors.New("the general proxy login has no password yet")
	}
	if w.ps, err = w.p.load(ctx); err != nil {
		return nil, nil, err
	}
	woke, err := w.syncProwlarr(ctx)
	if err != nil {
		return w.changes, w.findings, err
	}
	if woke {
		select {
		case <-time.After(settle):
		case <-ctx.Done():
			return w.changes, w.findings, ctx.Err()
		}
	}
	for _, ac := range w.cfg.Apps {
		a := NewApp(ac.Kind, ac.Name, ac.URL, ac.Key, w.cfg.HTTP)
		if a == nil {
			continue
		}
		if err := w.syncApp(ctx, a); err != nil {
			w.find("alarm", a.name, "It could not be set up. "+err.Error()+".", false)
		}
	}
	w.audit(ctx)
	return w.changes, w.findings, ctx.Err()
}

func names(ix []obj) string {
	var out []string
	for _, o := range ix {
		out = append(out, o.str("name"))
	}
	return strings.Join(out, ", ")
}

func ids(l []obj) []int {
	var out []int
	for _, o := range l {
		out = append(out, o.id())
	}
	return out
}

func (w *work) syncProwlarr(ctx context.Context) (woke bool, err error) {
	newProxy := false
	for i := range w.silos {
		newProxy = newProxy || w.proxyWrong(&w.silos[i]) == "its proxy is missing"
	}
	// A new proxy has no tags for a moment. Prowlarr 3.1 ignores such a proxy,
	// but another version may not, so nothing is on during that moment.
	var off []obj
	for _, ix := range w.ps.indexers {
		if ix.flag("enable") && (newProxy || w.unsafe(ix) != "" || ix.flag("redirect") && w.owner(ix.id()) != nil) {
			off = append(off, ix)
		}
	}
	if err := w.p.bulk(ctx, pIndexer, ids(off), obj{"enable": false}); err != nil {
		return false, err
	}
	setErr := w.setProwlarr(ctx)

	// The caller giving up must not leave safe indexers off.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	// Read everything again: what counts is what Prowlarr really has.
	if w.ps, err = w.p.load(ctx); err != nil {
		if len(off) > 0 {
			w.changed("Prowlarr: turned off, and still off: %s", names(off))
		}
		return false, errors.Join(setErr, err)
	}
	var on, kept []obj
	for _, o := range off {
		i := slices.IndexFunc(w.ps.indexers, func(x obj) bool { return x.id() == o.id() })
		if i < 0 || w.ps.indexers[i].flag("enable") {
			continue
		}
		if ix := w.ps.indexers[i]; w.unsafe(ix) == "" && !ix.flag("redirect") {
			on = append(on, ix)
		} else {
			kept = append(kept, ix)
		}
	}
	if len(kept) > 0 {
		w.changed("Prowlarr: turned off because not safe: %s", names(kept))
		for _, ix := range kept {
			t := w.unsafe(ix)
			w.find("alarm", where("Prowlarr", ix.str("name")), "It was turned off. "+pick(t != "", t, "Redirect could not be turned off")+".", false)
		}
	}
	if err := w.p.bulk(ctx, pIndexer, ids(on), obj{"enable": true}); err != nil {
		return false, errors.Join(setErr, err)
	}
	for _, ix := range on {
		ix["enable"] = true
	}
	return len(on) > 0 || len(kept) > 0, setErr
}

func (w *work) setProwlarr(ctx context.Context) error {
	if w.hostWrong() != "" {
		h := w.ps.host
		for k, v := range map[string]any{"proxyEnabled": true, "proxyType": "http", "proxyHostname": w.cfg.Host,
			"proxyPort": w.cfg.MuxPort, "proxyUsername": generalUser, "proxyPassword": w.cfg.GeneralPass,
			"proxyBypassLocalAddresses": true, "proxyBypassFilter": w.bypass()} {
			h[k] = v
		}
		// Not fatal: an indexer that depends on this proxy is turned off anyway.
		if err := w.p.call(ctx, "PUT", fmt.Sprintf("%s/%d", pHost, h.id()), h, nil); err != nil {
			w.find("alarm", "Prowlarr", "The general proxy could not be set. "+err.Error()+".", false)
		} else {
			w.changed("Prowlarr: set the general proxy")
		}
	}
	for i := range w.silos {
		if err := w.setSilo(ctx, &w.silos[i]); err != nil {
			return err
		}
	}
	return nil
}

func (w *work) setSilo(ctx context.Context, s *core.Silo) error {
	slug := s.Spec.Slug
	tag := w.ps.tags[tagName(slug)]
	if tag == 0 {
		var t obj
		if err := w.p.call(ctx, "POST", pTag, obj{"label": tagName(slug)}, &t); err != nil {
			return err
		}
		if tag = t.id(); tag == 0 {
			return errors.New("Prowlarr did not create the tag")
		}
		w.ps.tags[tagName(slug)] = tag
		w.changed("Prowlarr: added tag %s", tagName(slug))
	}
	wrong := w.proxyWrong(s)
	var px obj
	for _, p := range w.ps.proxies {
		if sameName(p.str("name"), timName(slug)) {
			px = p
		}
	}
	fresh := px == nil
	if fresh {
		px = obj{"name": timName(slug), "implementation": "Http", "configContract": "HttpSettings", "tags": []int{}, "fields": []any{}}
	}
	// Prowlarr never shows the password, so it is written every time.
	px["implementation"], px["configContract"] = "Http", "HttpSettings"
	for k, v := range map[string]any{"host": w.cfg.Host, "port": w.cfg.MuxPort, "username": slug, "password": s.ProxyPass} {
		px.setField(k, v)
	}
	// Creating a proxy with tags makes Prowlarr test it against its own site,
	// which a silo refuses. Creating it without and adding the tag does not.
	if fresh {
		var made obj
		if err := w.p.call(ctx, "POST", pProxy+"?forceSave=true", px, &made); err != nil {
			return err
		}
		px["id"] = made["id"]
	}
	px["tags"] = []int{tag}
	if err := w.p.put(ctx, pProxy, px); err != nil {
		if fresh {
			w.p.call(ctx, "DELETE", fmt.Sprintf("%s/%d", pProxy, px.id()), nil, nil)
		}
		return err
	}
	if fresh {
		w.changed("Prowlarr: added the proxy of silo %s", slug)
	} else if wrong != "" {
		w.changed("Prowlarr: repaired the proxy of silo %s", slug)
	}
	for _, ix := range w.ps.indexers {
		if o := w.owner(ix.id()); o == nil || o.Spec.Slug != slug {
			continue
		}
		if err := w.setIndexer(ctx, ix, s, tag); err != nil {
			return err
		}
	}
	return nil
}

func (w *work) setIndexer(ctx context.Context, ix obj, s *core.Silo, tag int) error {
	id := []int{ix.id()}
	if !slices.Contains(ix.ints("tags"), tag) {
		if err := w.p.bulk(ctx, pIndexer, id, obj{"tags": []int{tag}, "applyTags": "add"}); err != nil {
			return err
		}
		w.changed("Prowlarr: put tag %s on %s", tagName(s.Spec.Slug), ix.str("name"))
	}
	if stray := w.strayTags(ix, s); len(stray) > 0 {
		if err := w.p.bulk(ctx, pIndexer, id, obj{"tags": stray, "applyTags": "remove"}); err != nil {
			return err
		}
		w.changed("Prowlarr: removed another silo's tag from %s", ix.str("name"))
	}
	if ix.flag("redirect") {
		// It is off at this point, so saving it does not contact the tracker.
		cur, err := w.p.get(ctx, pIndexer, ix.id())
		if err != nil {
			return err
		}
		cur["redirect"], cur["enable"] = false, false
		if err := w.p.put(ctx, pIndexer, cur); err != nil {
			return err
		}
		w.changed("Prowlarr: turned Redirect off for %s", ix.str("name"))
	}
	return nil
}

// --- Sonarr, Radarr, Lidarr ---

func (w *work) syncApp(ctx context.Context, a *App) error {
	s, err := a.load(ctx)
	if err != nil {
		return err
	}
	for i := range w.silos {
		if err := w.setClient(ctx, a, s, &w.silos[i]); err != nil {
			return err
		}
	}
	var old []obj
	for _, c := range s.clients {
		if c.flag("enable") && c.torrent() && isTIM(c.str("name")) && w.siloOfClient(c) == nil {
			old = append(old, c)
		}
	}
	if err := a.bulk(ctx, a.clientPath(), ids(old), obj{"enable": false}); err != nil {
		return err
	}
	if len(old) > 0 {
		w.changed("%s: turned off the clients of silos that are gone: %s", a.name, names(old))
	}
	if s, err = a.load(ctx); err != nil {
		return err
	}
	bases := w.bases()
	for _, ix := range s.indexers {
		id, ok := prowlarrID(ix, bases)
		si := w.owner(id)
		if !ok || si == nil || !ix.torrent() {
			continue
		}
		c := s.named(timName(si.Spec.Slug))
		if c == nil {
			return fmt.Errorf("%s did not keep the client of silo %s", a.name, si.Spec.Slug)
		}
		if ix.num("downloadClientId") == c.id() {
			continue
		}
		if err := a.tie(ctx, ix, c.id()); err != nil {
			return err
		}
		w.changed("%s: %s now sends its torrents to silo %s", a.name, ix.str("name"), si.Spec.Slug)
	}
	return nil
}

func (w *work) setClient(ctx context.Context, a *App, s appState, si *core.Silo) error {
	c, slug := s.named(timName(si.Spec.Slug)), si.Spec.Slug
	fresh, wrong := c == nil, ""
	if fresh {
		l, err := a.list(ctx, a.clientPath()+"/schema")
		if err != nil {
			return err
		}
		i := slices.IndexFunc(l, func(o obj) bool { return o.str("implementation") == "QBittorrent" })
		if i < 0 {
			return fmt.Errorf("%s does not know qBittorrent", a.name)
		}
		c = l[i]
		delete(c, "presets")
		c["name"] = timName(slug)
		// The silo decides when a torrent may go, not the app.
		c["removeCompletedDownloads"], c["removeFailedDownloads"] = false, false
		c.setField(a.kind.categoryField, a.kind.category)
	} else if c.str("implementation") != "QBittorrent" {
		return fmt.Errorf("%s already has a client named %q that is not qBittorrent", a.name, c.str("name"))
	} else {
		wrong = w.clientWrong(c, si)
	}
	// The app never shows the password, so it is written every time.
	for k, v := range map[string]any{"host": w.cfg.Host, "port": w.cfg.GuardPort, "useSsl": false, "urlBase": "/" + slug,
		"username": slug, "password": si.ArrPass} {
		c.setField(k, v)
	}
	save := func() error {
		if fresh {
			var made obj
			err := a.call(ctx, "POST", a.clientPath()+"?forceSave=true", c, &made)
			if err == nil {
				c["id"] = made["id"]
			}
			return err
		}
		return a.put(ctx, a.clientPath(), c)
	}
	c["enable"] = true
	err := save()
	var no *refused
	if errors.As(err, &no) && no.code == 400 {
		// The app tests a client that is on, which fails while the silo is
		// stopped. Off, then on by bulk edit, is never tested.
		c["enable"] = false
		if err = save(); err == nil {
			err = a.bulk(ctx, a.clientPath(), []int{c.id()}, obj{"enable": true})
		}
	}
	if err != nil {
		return err
	}
	if fresh {
		w.changed("%s: added the client of silo %s", a.name, slug)
	} else if wrong != "" {
		w.changed("%s: repaired the client of silo %s", a.name, slug)
	}
	return nil
}

// tie sets an indexer's client. Like a client, an indexer that is on gets
// tested, so it falls back to off and on again.
func (a *App) tie(ctx context.Context, ix obj, client int) error {
	ix["downloadClientId"] = client
	err := a.put(ctx, a.indexerPath(), ix)
	var no *refused
	if !errors.As(err, &no) || no.code != 400 {
		return err
	}
	back := obj{}
	for _, u := range uses {
		back[u], ix[u] = ix.flag(u), false
	}
	if err := a.put(ctx, a.indexerPath(), ix); err != nil {
		return err
	}
	return a.bulk(ctx, a.indexerPath(), []int{ix.id()}, back)
}
