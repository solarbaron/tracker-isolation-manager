package api

import (
	"net/http"

	"tim/internal/spec"
)

// SettingsKey is where the settings are kept in the store.
const SettingsKey = "settings"

// Settings are the person's own choices for the whole server.
type Settings struct {
	CheckMinutes int            `json:"check_minutes"`
	MinFreeGB    map[string]int `json:"min_free_gb"`
	// 0 means: never stop a browser by itself.
	BrowserIdleMinutes int `json:"browser_idle_minutes"`
}

func defaultSettings() Settings {
	return Settings{CheckMinutes: 5, MinFreeGB: map[string]int{}, BrowserIdleMinutes: 30}
}

func (s *Server) loadSettings(r *http.Request) (Settings, error) {
	v := defaultSettings()
	_, err := s.d.Store.GetSetting(r.Context(), SettingsKey, &v)
	if v.MinFreeGB == nil {
		v.MinFreeGB = map[string]int{}
	}
	return v, err
}

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) error {
	v, err := s.loadSettings(r)
	if err != nil {
		return err
	}
	return ok(w, v)
}

func (s *Server) putSettings(w http.ResponseWriter, r *http.Request) error {
	v, err := s.loadSettings(r)
	if err != nil {
		return err
	}
	old := v.MinFreeGB
	v.MinFreeGB = nil // a removed limit must not come back from the stored map
	if err := readJSON(w, r, &v); err != nil {
		return err
	}
	if v.MinFreeGB == nil {
		v.MinFreeGB = old
	}
	// The manager never waits longer than an hour.
	if v.CheckMinutes < 1 || v.CheckMinutes > 60 {
		return fail(400, "The time between checks must be 1 to 60 minutes.")
	}
	if v.BrowserIdleMinutes < 0 || v.BrowserIdleMinutes > 1440 {
		return fail(400, "The browser's idle time must be 0 to 1440 minutes.")
	}
	if len(v.MinFreeGB) > 32 {
		return fail(400, "There are too many storage limits.")
	}
	for n, gb := range v.MinFreeGB {
		if !spec.ValidSlug(n) || gb < 0 || gb > 1_000_000 {
			return fail(400, "A free space limit is not valid.")
		}
	}
	if err := s.d.Store.PutSetting(r.Context(), SettingsKey, v); err != nil {
		return err
	}
	s.event(r.Context(), "", "info", "The settings were changed.")
	s.wakeProwlarr()
	return ok(w, v)
}
