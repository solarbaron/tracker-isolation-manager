package guard

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"tim/internal/core"
	"tim/internal/qbit"
)

// add takes torrent files, checks every one, and uploads fresh copies. One bad
// file refuses the whole request.
func (s *Server) add(w http.ResponseWriter, r *http.Request, silo *core.Silo) {
	slug := silo.Spec.Slug
	select {
	case s.adds <- struct{}{}:
		defer func() { <-s.adds }()
	case <-r.Context().Done():
		return
	}
	// 415 is what qBittorrent itself says to a bad torrent file. Sonarr and
	// cross-seed take it as a failure, and neither tries again at once.
	no := func(why string) {
		s.event(r.Context(), slug, "The torrent guard refused a torrent: "+why)
		text(w, http.StatusUnsupportedMediaType, "Refused by the torrent guard: "+why)
	}
	p, files, err := readForm(w, r, maxUpload)
	if errors.Is(err, errTooLarge) {
		no("the upload is too large")
		return
	}
	if err != nil {
		no("the upload could not be read")
		return
	}
	for k, v := range p {
		if strings.EqualFold(strings.TrimSpace(k), "urls") && strings.TrimSpace(v) != "" {
			no("magnet links and web addresses are not allowed, only torrent files")
			return
		}
	}
	o, err := addOptions(p, slug)
	if err != nil {
		no(reason(err))
		return
	}
	if len(files) == 0 {
		no("it came without a torrent file")
		return
	}
	clean := make([][]byte, len(files))
	for i, f := range files {
		c, t, err := CleanTorrent(f, silo.Spec.Domains)
		if err != nil {
			why := reason(err)
			if t != nil && t.Name != "" {
				why += " (" + shortName(t.Name) + ")"
			}
			no(why)
			return
		}
		clean[i] = c
	}
	q := s.client(slug)
	if q == nil {
		text(w, http.StatusServiceUnavailable, "This silo is not running")
		return
	}
	resp, err := q.AddFiles(r.Context(), clean, o)
	s.reply(w, resp, err, addAnswer)
}

func addOptions(p map[string]string, slug string) (o qbit.AddOptions, err error) {
	if c := p["category"]; c != "" && !goodCategory(c) {
		return o, refuse("a category name is not valid")
	}
	o.Category = p["category"]
	if o.Tags, err = tags(p["tags"]); err != nil {
		return o, err
	}
	o.SavePath, o.DownloadPath = p["savepath"], p["downloadPath"]
	for _, d := range []string{o.SavePath, o.DownloadPath} {
		if err := goodPath(d, slug); err != nil {
			return o, err
		}
	}
	if l := p["contentLayout"]; l != "" && !layouts.MatchString(l) {
		return o, refuse("a folder layout is not valid")
	}
	o.ContentLayout = p["contentLayout"]
	flag := func(names ...string) (*bool, error) {
		for _, n := range names {
			if p[n] == "" {
				continue
			}
			b, ok := boolean(p[n])
			if !ok {
				return nil, refuse("a yes/no value is not valid")
			}
			return &b, nil
		}
		return nil, nil
	}
	if o.Stopped, err = flag("stopped", "paused"); err != nil {
		return o, err
	}
	if o.AutoTMM, err = flag("autoTMM"); err != nil {
		return o, err
	}
	for _, x := range []struct {
		to    *bool
		names []string
	}{{&o.SkipChecking, []string{"skip_checking", "seedMode"}}, {&o.Sequential, []string{"sequentialDownload"}}, {&o.FirstLast, []string{"firstLastPiecePrio"}}} {
		b, err := flag(x.names...)
		if err != nil {
			return o, err
		}
		*x.to = or(b, false)
	}
	if o.RatioLimit, err = ratio(p["ratioLimit"]); err != nil {
		return o, err
	}
	if o.SeedMinutes, err = minutes(p["seedingTimeLimit"]); err != nil {
		return o, err
	}
	o.InactiveSeedMinutes, err = minutes(p["inactiveSeedingTimeLimit"])
	return o, err
}

// shortName makes a torrent's name fit for the event list. A name could be made
// to hold an address, so anything that looks like one is left out.
func shortName(n string) string {
	if strings.Contains(n, "://") || strings.Contains(n, "announce") || strings.Contains(strings.ToLower(n), "passkey") {
		return "name hidden"
	}
	o := []rune{}
	for _, r := range n {
		if r < 0x20 || r == 0x7f || r == 0xfffd {
			r = ' '
		}
		if o = append(o, r); len(o) == 100 {
			break
		}
	}
	return string(o)
}

// addAnswer keeps the numbers and ids. Old versions answer "Ok.".
func addAnswer(b []byte) ([]byte, string, error) {
	t := strings.TrimSpace(string(b))
	if t == "Ok." || t == "Fails." || t == "" {
		return []byte(t), "text/plain; charset=UTF-8", nil
	}
	var a struct {
		Success int      `json:"success_count"`
		Failure int      `json:"failure_count"`
		Pending int      `json:"pending_count"`
		IDs     []string `json:"added_torrent_ids"`
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return nil, "", err
	}
	out, err := json.Marshal(a)
	return out, "application/json", err
}
