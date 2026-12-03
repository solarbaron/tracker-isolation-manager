package main

import (
	"strings"
	"testing"
	"time"
)

func TestManagerOptions(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	o := managerOptions(env(map[string]string{"TIM_HOME_ECHO_HOST": "echo.example.org"}), nil)
	if o.HomeEcho != "echo.example.org" || o.HomeIP != "" {
		t.Errorf("%+v", o)
	}
	// Only tests may go without the random pauses.
	if o.HomeGap != 0 || o.AskGap != 0 || o.StartSpread != 0 || o.RecheckSpread != 0 {
		t.Errorf("%+v", o)
	}
	// A person may set the home address by hand, and keeps the pauses.
	o = managerOptions(env(map[string]string{"TIM_HOME_IP": "203.0.113.77", "TIM_TEST_MODE": "1"}), nil)
	if o.HomeIP != "203.0.113.77" || o.HomeGap != 0 || o.AskGap != 0 || o.StartSpread != 0 || o.RecheckSpread != 0 {
		t.Errorf("%+v", o)
	}
	o = managerOptions(env(map[string]string{"TIM_TEST_MODE": "i-understand-this-is-unsafe"}), nil)
	if o.HomeGap >= 0 || o.AskGap >= 0 || o.StartSpread >= 0 || o.RecheckSpread >= 0 {
		t.Errorf("%+v", o)
	}
	if o.ForcedPrefs == nil || o.Qbit == nil {
		t.Error("the torrent client is not connected")
	}
}

func TestMuxOptions(t *testing.T) {
	for mode, pause := range map[string]bool{"": true, "1": true, "i-understand-this-is-unsafe": false} {
		env := func(k string) string {
			return map[string]string{"TIM_TEST_MODE": mode, "TIM_HOME_IP": "203.0.113.77"}[k]
		}
		o := muxOptions(env, func(string) error { return nil })
		if (o.Pause == 0) != pause || o.Pause > 0 || o.Ready == nil {
			t.Errorf("mode %q: %+v", mode, o)
		}
	}
}

// A typing mistake must be said at the start. It would only show as silos that are
// all blocked.
func TestHomeEchoHost(t *testing.T) {
	for in, want := range map[string]string{"": "", "  ": "", "checkip.amazonaws.com": "checkip.amazonaws.com", " Echo.Example.org ": "echo.example.org"} {
		got, err := homeEcho(func(string) string { return in })
		if err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for _, in := range []string{"https://icanhazip.com", "icanhazip.com/", "icanhazip.com:443", "icanhazip", "a b.org", "203.0.113.9", "icanhazip.com.", "user@icanhazip.com", "icanhazip.com?x"} {
		if got, err := homeEcho(func(string) string { return in }); err == nil || !strings.Contains(err.Error(), "TIM_HOME_ECHO_HOST must be a plain name") || got != "" {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	t.Setenv("TIM_HOME_ECHO_HOST", "https://icanhazip.com")
	t.Setenv("TIM_DATA", t.TempDir())
	t.Setenv("TIM_LISTEN", "127.0.0.1:0")
	done := make(chan error, 1)
	go func() { done <- serve() }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "TIM_HOME_ECHO_HOST") {
			t.Error(err)
		}
	case <-time.After(5 * time.Second):
		t.Error("it started")
	}
}
