package netname

import "testing"

func TestFull(t *testing.T) {
	for in, want := range map[string]string{
		"tim-alpha-gate": "tim-alpha-gate.", "prowlarr": "prowlarr.", "": "", "prowlarr.": "prowlarr.",
		"sonarr.lan": "sonarr.lan", "192.168.1.2": "192.168.1.2", "fd00::1": "fd00::1", "localhost": "localhost.",
	} {
		if got := Full(in); got != want {
			t.Errorf("Full(%q) = %q, want %q", in, got, want)
		}
	}
}
