package arr

import (
	"context"
	"os"
	"slices"
	"testing"
	"time"

	"tim/internal/core"
)

// Runs against real apps. They must hold nothing of value: it changes settings.
// Prowlarr needs two working indexers, already synced to the apps.
//
//	TIM_ARR_KEY       API key of all four apps
//	TIM_ARR_PROWLARR  addresses, as seen from this test
//	TIM_ARR_SONARR TIM_ARR_RADARR TIM_ARR_LIDARR
func TestRealApps(t *testing.T) {
	base, key := os.Getenv("TIM_ARR_PROWLARR"), os.Getenv("TIM_ARR_KEY")
	if base == "" {
		t.Skip("TIM_ARR_PROWLARR is not set")
	}
	settle = 8 * time.Second
	defer func() { settle = 0 }()
	ctx := context.Background()
	p := NewProwlarr(base, key, nil)
	ix, err := p.Indexers(ctx)
	if err != nil || len(ix) < 2 {
		t.Fatal(ix, err)
	}
	silos := []core.Silo{silo("alpha", ix[0].Host, ix[0].ID), silo("beta", ix[1].Host, ix[1].ID)}
	cfg := Config{Prowlarr: Server{base, key}, GeneralPass: "general-pass"}
	for _, k := range []string{"sonarr", "radarr", "lidarr"} {
		if u := os.Getenv(map[string]string{"sonarr": "TIM_ARR_SONARR", "radarr": "TIM_ARR_RADARR", "lidarr": "TIM_ARR_LIDARR"}[k]); u != "" {
			cfg.Apps = append(cfg.Apps, AppConfig{k, k, k, u, key})
		}
	}
	run := func(what string) ([]string, []Finding) {
		t.Helper()
		c, f, err := Sync(ctx, silos, cfg)
		t.Logf("%s: err=%v\n  changes %q", what, err, c)
		for _, x := range f {
			t.Logf("  %s [%s] %s", x.Level, x.Where, x.Text)
		}
		if err != nil {
			t.Fatal(err)
		}
		return c, f
	}
	if _, f := run("first"); len(alarms(f)) > 0 {
		t.Fatal("alarms after the first run")
	}
	if c, _ := run("second"); len(c) > 0 {
		t.Error("second run changed something")
	}
	state := func(id int) (bool, []int) {
		o, err := p.get(ctx, pIndexer, id)
		if err != nil {
			t.Fatal(err)
		}
		return o.flag("enable"), o.ints("tags")
	}
	for _, s := range silos {
		if on, tags := state(s.Indexers[0]); !on || len(tags) != 1 {
			t.Error(s.Spec.Slug, on, tags)
		}
	}
	// Someone removes a tag, turns Redirect on elsewhere, and unties a client.
	if err := p.bulk(ctx, pIndexer, []int{ix[0].ID}, obj{"tags": []int{}, "applyTags": "replace"}); err != nil {
		t.Fatal(err)
	}
	o, _ := p.get(ctx, pIndexer, ix[1].ID)
	o["redirect"] = true
	if err := p.put(ctx, pIndexer, o); err != nil {
		t.Fatal(err)
	}
	for _, ac := range cfg.Apps {
		a := NewApp(ac.Kind, ac.Name, ac.URL, ac.Key, nil)
		l, err := a.list(ctx, a.indexerPath())
		if err != nil {
			t.Fatal(err)
		}
		if err := a.tie(ctx, l[0], 0); err != nil {
			t.Fatal(err)
		}
	}
	f, err := Audit(ctx, silos, cfg)
	if err != nil || !has(f, "alarm", ix[0].Name, "tag of its silo") || !has(f, "alarm", ix[1].Name, "Redirect") || !has(f, "alarm", "", "no fixed client") {
		t.Error("not noticed", f, err)
	}
	if _, f := run("repair"); len(alarms(f)) > 0 {
		t.Error("not repaired")
	}
	// The tracker leaves its silo: it must end up off.
	silos[1].Indexers = nil
	run("unowned")
	if on, _ := state(ix[1].ID); on {
		t.Error("unowned indexer is on")
	}
	silos[1].Indexers = []int{ix[1].ID}
	if err := p.bulk(ctx, pIndexer, []int{ix[1].ID}, obj{"enable": true}); err != nil {
		t.Fatal(err)
	}
	if _, f := run("owned again"); len(alarms(f)) > 0 {
		t.Error("alarms")
	}
	if l, _ := p.Indexers(ctx); slices.ContainsFunc(l, func(x Indexer) bool { return !x.Enabled }) {
		t.Error(l)
	}
}
