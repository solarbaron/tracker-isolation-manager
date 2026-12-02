package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"tim/internal/core"
	"tim/internal/helper"
	"tim/internal/spec"
)

const (
	plugTestAge  = 30 * 24 * time.Hour
	proxyNotice  = 14 * 24 * time.Hour
	maxEvents    = 1000
	eventsIfNone = 100
)

func (s *Server) helperConfig(ctx context.Context) (*helper.PublicConfig, error) {
	if s.d.HelperConfig == nil {
		return nil, errors.New("no helper")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	c, err := s.d.HelperConfig(ctx)
	if err == nil && c == nil {
		err = errors.New("empty answer")
	}
	return c, err
}

func (s *Server) overview(w http.ResponseWriter, r *http.Request) error {
	all, err := s.d.Store.ListSilos(r.Context())
	if err != nil {
		return err
	}
	totp, err := s.d.Auth.TOTPEnabled(r.Context())
	if err != nil {
		return err
	}
	entries, storage, warn := []entry{}, map[string]string{}, []string{}
	if s.d.Warnings != nil {
		warn = append(warn, s.d.Warnings()...)
	}
	if c, err := s.helperConfig(r.Context()); err != nil {
		warn = append(warn, "The helper cannot be reached. Silos cannot be started, stopped or changed.")
	} else {
		if c.Storage != nil {
			storage = c.Storage
		}
		for i := range all {
			if x := &all[i]; x.Spec.Web.Kind == spec.WebHome && c.HomeSilo != x.Spec.Slug {
				warn = append(warn, x.Name+": it is set to use your home address for its website, but the helper does not allow that. Set TIM_HOME_SILO="+x.Spec.Slug+" for the helper.")
			}
		}
	}
	home := ""
	if s.d.HomeIP != nil {
		home = s.d.HomeIP()
	}
	if s.d.HomeIP != nil && home == "" {
		warn = append(warn, "Your home address is not known yet. No silo can pass its checks until it is.")
	}
	if !totp {
		warn = append(warn, "Two-step login is off. Turn it on in the settings.")
	}
	for i := range all {
		e := s.entry(&all[i])
		entries = append(entries, e)
		warn = append(warn, warnings(&all[i], &e.State, s.d.Now())...)
	}
	return ok(w, map[string]any{"silos": entries, "home_ip": home, "warnings": warn, "storage": storage, "version": s.d.Version})
}

func warnings(x *core.Silo, st *core.State, now time.Time) []string {
	var out []string
	add := func(f string, a ...any) { out = append(out, x.Name+": "+fmt.Sprintf(f, a...)) }
	switch st.Phase {
	case core.Blocked:
		add("blocked by a safety check. Its torrents are stopped. %s", sentence(st.Reason))
	case core.Failed:
		add("something broke. %s", sentence(st.Reason))
	}
	if x.Enabled {
		switch p := st.PlugTest; {
		case p == nil:
			add("the pull-the-plug test has never been run.")
		case !p.OK:
			add("the last pull-the-plug test failed.")
		case now.Sub(p.At) > plugTestAge:
			add("the last pull-the-plug test is more than 30 days old.")
		}
	}
	if e := x.Rules.ProxyExpires; e != nil && x.Spec.Web.Kind == spec.WebProxy {
		switch left := e.Sub(now); {
		case left <= 0:
			add("the proxy rental has run out.")
		case left <= proxyNotice:
			add("the proxy rental runs out %s.", inDays(left))
		}
	}
	if n := x.Rules.LoginEveryDays; n > 0 {
		every := time.Duration(n) * 24 * time.Hour
		// Trackers close accounts that miss this, so warn a little early.
		early := min(3*24*time.Hour, every/4)
		switch l := x.Rules.LastLogin; {
		case l == nil:
			add("the tracker wants a login every %s. No login is recorded yet.", days(n))
		case now.Sub(*l) >= every:
			add("a login on the tracker's website is overdue.")
		case now.Sub(*l) >= every-early:
			add("a login on the tracker's website is due %s.", inDays(every-now.Sub(*l)))
		}
	}
	return out
}

func days(n int) string {
	if n == 1 {
		return "day"
	}
	return strconv.Itoa(n) + " days"
}

func inDays(d time.Duration) string {
	switch n := int(d / (24 * time.Hour)); n {
	case 0:
		return "within a day"
	case 1:
		return "in 1 day"
	default:
		return fmt.Sprintf("in %d days", n)
	}
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	slug, limit := q.Get("slug"), eventsIfNone
	if slug != "" && !spec.ValidSlug(slug) {
		return fail(400, "This silo does not exist.")
	}
	if l := q.Get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 1 {
			return fail(400, "The limit must be a number above 0.")
		}
		limit = min(n, maxEvents)
	}
	l, err := s.d.Store.ListEvents(r.Context(), slug, limit)
	if err != nil {
		return err
	}
	return ok(w, map[string]any{"events": orEmpty(l)})
}
