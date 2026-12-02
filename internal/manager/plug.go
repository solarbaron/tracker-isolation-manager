package manager

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"tim/internal/core"
	"tim/internal/helper"
	"tim/internal/spec"
)

// plugTest: see Manager.PlugTest. A leak that was proven keeps the silo blocked
// until a later plug test passes. A test that could not be carried out fails
// too, but does not lock the silo.
func (a *silo) plugTest(ctx context.Context) (core.PlugTest, error) {
	none := core.PlugTest{}
	if p := a.phase(); !a.on || p != core.Running && p != core.Blocked {
		return none, errors.New("the silo must have finished starting before this test")
	}
	s, err := a.load(ctx)
	if err != nil {
		return none, errors.New("the silo's settings could not be read")
	}
	if a.phase() == core.Running {
		q, err := a.client(a.applied)
		if err != nil {
			return none, err
		}
		qctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		list, err := q.List(qctx)
		cancel()
		if err != nil {
			return none, errors.New("the torrents could not be listed, so a download could be going on")
		}
		if i := slices.IndexFunc(list, func(t core.Torrent) bool { return downloading(&t) }); i >= 0 {
			return none, errors.New("a torrent is downloading; wait for it or pause it first")
		}
	}
	announce := a.mark(core.Checking, "pull-the-plug test")
	if !a.stopTorrents(0) {
		return none, errInterrupted
	}
	a.mark(core.Checking, "pull-the-plug test")
	announce()

	var ds []core.Check
	escaped := a.plugSteps(ctx, s, &ds)

	// Always, and not tied to ctx: even a cancelled test, or a controller that is
	// closing, must not leave the VPN off. If this fails, the next start finds it
	// stopped and switches it on.
	rerr := a.m.vpnSet(context.WithoutCancel(a.m.ctx), &s.Spec, "running", min(a.m.o.VPNWait, 30*time.Second))
	a.alive()

	if len(escaped) > 0 {
		l := a.lock
		l.Escape = "The pull-the-plug test found a leak: " + strings.Join(escaped, ", ") + "."
		a.saveLock(l)
	}
	if ctx.Err() != nil {
		return none, errInterrupted
	}
	stepsOK := failures(ds) == ""
	if stepsOK && a.lock.Escape != "" {
		l := a.lock
		l.Escape = ""
		a.saveLock(l)
	}
	a.mu.Lock()
	a.st.Checks = []core.Check{} // so only new results can end up in the record
	a.mu.Unlock()
	a.bringUp(ctx)
	if ctx.Err() != nil {
		return none, errInterrupted
	}
	st := a.state()
	ds = append(ds, st.Checks...)
	back := st.Phase == core.Running
	// A slow VPN gets a second chance in bringUp, which has the last word.
	if rerr == nil || back {
		ds = append(ds, core.Check{Name: "vpn_restarted", OK: true, Detail: "The VPN is back.", At: time.Now()})
	} else {
		ds = append(ds, core.Check{Name: "vpn_restarted", Detail: "The VPN did not come back: " + rerr.Error() + ".", At: time.Now()})
	}
	if back {
		ds = append(ds, core.Check{Name: "back", OK: true, Detail: "All checks passed and torrents run again.", At: time.Now()})
	} else {
		ds = append(ds, core.Check{Name: "back", Detail: "Torrents stay off: " + st.Reason, At: time.Now()})
	}
	p := core.PlugTest{At: time.Now(), OK: stepsOK && back, Details: ds}
	a.mu.Lock()
	a.st.PlugTest = &p
	a.mu.Unlock()
	if err := a.m.store.PutSetting(ctx, plugKey(a.slug), &p); err != nil {
		a.m.event(a.slug, "warn", "The result of the pull-the-plug test could not be saved.")
	}
	if p.OK {
		a.m.event(a.slug, "info", "The pull-the-plug test passed.")
	} else {
		a.m.event(a.slug, "alarm", "The pull-the-plug test failed. "+failures(ds))
	}
	return p, nil
}

// plugSteps does the part with the VPN off. It returns proven leaks.
func (a *silo) plugSteps(ctx context.Context, s *core.Silo, ds *[]core.Check) (escaped []string) {
	add := func(name string, ok bool, detail string) bool {
		*ds = append(*ds, core.Check{Name: name, OK: ok, Detail: detail, At: time.Now()})
		return ok
	}
	probe := func(name, part, good string) {
		if ctx.Err() != nil {
			return
		}
		a.alive()
		r, err := a.m.call(ctx, 3*time.Minute, "probe", helper.Request{Silo: s.Spec, Part: part})
		switch {
		case err != nil:
			add(name, false, "The probe could not run: "+err.Error()+".")
		case r.Probe == nil || r.Probe.Tried == 0:
			add(name, false, "The probe tried nothing, so it proves nothing.")
		case len(r.Probe.Escapes) > 0:
			escaped = append(escaped, r.Probe.Escapes...)
			add(name, false, "Something got out: "+strings.Join(r.Probe.Escapes, ", ")+".")
		default:
			add(name, true, fmt.Sprintf("%s (%d attempts).", good, r.Probe.Tried))
		}
	}
	dead := func(name, what string, ask func(context.Context, *spec.Silo) (string, error)) {
		if ctx.Err() != nil {
			return
		}
		ip, err := ask(ctx, &s.Spec)
		var g *gateError
		var ans *answerError
		switch {
		case err == nil:
			escaped = append(escaped, "the "+what)
			add(name, false, fmt.Sprintf("The %s still works with the VPN off, as %s.", what, ip))
		case errors.As(err, &ans):
			escaped = append(escaped, "the "+what)
			add(name, false, fmt.Sprintf("The %s still works with the VPN off.", what))
		case errors.As(err, &g) && g.code == 502:
			add(name, true, "The "+what+" is dead while the VPN is off.")
		default:
			// Not reaching the gate says nothing about what is behind it.
			add(name, false, "The "+what+" could not be tested: "+err.Error()+".")
		}
	}

	probe("probe_tunnel_up", "torrent-tunnel-up", "Nothing gets around the tunnel")
	probe("probe_browser", "browser", "The browser has no way out of its own")
	if ctx.Err() != nil {
		return escaped
	}
	if err := a.m.vpnSet(ctx, &s.Spec, "stopped", 20*time.Second); err != nil {
		// With the VPN up, the rest would report the tunnel itself as a leak.
		add("vpn_stopped", false, "The VPN could not be stopped for the test: "+err.Error()+".")
		return escaped
	}
	add("vpn_stopped", true, "The VPN was stopped.")
	if !sleep(ctx, a.m.o.PlugWait) {
		return escaped
	}
	probe("probe_tunnel_down", "torrent", "Nothing gets out with the VPN off")
	dead("torrent_exit_dead", "torrent exit", a.m.torrentAddress)
	if s.Spec.Web.Kind == spec.WebVPN || s.Spec.Web.Kind == spec.WebProxy && s.Spec.Web.ViaVPN {
		dead("web_exit_dead", "web exit", a.m.webAddress)
	}
	// A VPN that came back by itself would make the results above worthless.
	if ctx.Err() == nil {
		if st, err := a.m.vpnStatus(ctx, &s.Spec); err != nil || st != "stopped" {
			add("vpn_stayed_off", false, "The VPN did not stay off during the test.")
		}
	}
	return escaped
}
