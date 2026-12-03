package manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"tim/internal/gate"
	"tim/internal/helper"
	"tim/internal/spec"
)

// ctl talks to gluetun's control server through the gate's relay.
func (m *Manager) ctl(ctx context.Context, s *spec.Silo, method, path, body string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, min(m.o.HTTPTimeout, 10*time.Second))
	defer cancel()
	u := "http://" + net.JoinHostPort(s.GateName(), gate.PortCtrl) + path
	req, err := http.NewRequestWithContext(ctx, method, u, strings.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("X-API-Key", s.CtrlKey)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	hc := &http.Client{Transport: &http.Transport{DialContext: m.dial, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := hc.Do(req)
	if err != nil {
		return errors.New("the VPN's control server did not answer")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the VPN's control server answered %d", resp.StatusCode)
	}
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(out); err != nil {
		return errors.New("the VPN's control server gave an unreadable answer")
	}
	return nil
}

func (m *Manager) vpnStatus(ctx context.Context, s *spec.Silo) (string, error) {
	var o struct{ Status string }
	err := m.ctl(ctx, s, http.MethodGet, "/v1/vpn/status", "", &o)
	return o.Status, err
}

// vpnSet asks for a status and waits until the VPN really has it.
func (m *Manager) vpnSet(ctx context.Context, s *spec.Silo, status string, max time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, max)
	defer cancel()
	var last error
	for {
		if last = m.ctl(ctx, s, http.MethodPut, "/v1/vpn/status", `{"status":"`+status+`"}`, nil); last == nil {
			var got string
			if got, last = m.vpnStatus(ctx, s); last == nil && got == status {
				return nil
			}
			if last == nil {
				last = fmt.Errorf("the VPN is %q instead of %q", got, status)
			}
		}
		if !sleep(ctx, min(m.o.VPNPoll, time.Second)) {
			return last
		}
	}
}

// cutVPN kills the tunnel within moments and needs no helper. It is best effort
// and short: the torrent client is stopped right after it.
func (m *Manager) cutVPN(s *spec.Silo) {
	ctx, cancel := context.WithTimeout(m.ctx, 2*time.Second)
	defer cancel()
	m.ctl(ctx, s, http.MethodPut, "/v1/vpn/status", `{"status":"stopped"}`, nil)
}

// gateUp asks the helper first: the name of a gate that is not there would be
// looked up in the home network. Without an answer it is simply tried.
func (m *Manager) gateUp(ctx context.Context, s *spec.Silo) bool {
	r, err := m.call(ctx, 15*time.Second, "status", helper.Request{Silo: *s})
	return err != nil || r.Parts["gate"].State == "running"
}

// waitVPN waits for a running VPN. A VPN found stopped is switched on: a plug
// test that was cut short may have left it off.
func (m *Manager) waitVPN(ctx context.Context, s *spec.Silo) error {
	end := time.Now().Add(m.o.VPNWait)
	for {
		st, err := "", errors.New("the gate is not running")
		if m.gateUp(ctx, s) {
			st, err = m.vpnStatus(ctx, s)
		}
		if err == nil && st == "running" {
			return nil
		}
		if err == nil && st == "stopped" {
			err = m.ctl(ctx, s, http.MethodPut, "/v1/vpn/status", `{"status":"running"}`, nil)
		}
		if err == nil {
			err = fmt.Errorf("it is %q", st)
		}
		if time.Now().After(end) {
			return fmt.Errorf("the VPN did not come up: %w", err)
		}
		if !sleep(ctx, m.o.VPNPoll) {
			return ctx.Err()
		}
	}
}

// forwardedPort is the port other peers can reach, or 0. Providers that forward
// a fixed port name it in FIREWALL_VPN_INPUT_PORTS instead.
func (m *Manager) forwardedPort(ctx context.Context, s *spec.Silo) (int, error) {
	if s.VPN["VPN_PORT_FORWARDING"] != "on" {
		first, _, _ := strings.Cut(s.VPN["FIREWALL_VPN_INPUT_PORTS"], ",")
		p, _ := strconv.Atoi(strings.TrimSpace(first))
		return validPort(p), nil
	}
	var last error
	for _, path := range []string{"/v1/portforward", "/v1/openvpn/portforwarded"} {
		var o struct {
			Port  int
			Ports []int
		}
		if last = m.ctl(ctx, s, http.MethodGet, path, "", &o); last != nil {
			continue
		}
		if o.Port == 0 && len(o.Ports) > 0 {
			o.Port = o.Ports[0]
		}
		return validPort(o.Port), nil
	}
	return 0, last
}

func validPort(p int) int {
	if p < 1 || p > 65535 {
		return 0
	}
	return p
}
