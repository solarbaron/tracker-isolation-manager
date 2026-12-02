package guard

import (
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"tim/internal/qbit"
	"tim/internal/spec"
)

// call is one thing the apps may do. build makes a fresh request from checked
// values; anything it does not ask for is dropped.
type call struct {
	api    string // name at qBittorrent
	change bool   // changes something: POST only
	build  func(p map[string]string, slug string) (url.Values, error)
	filter func([]byte) ([]byte, string, error)
}

// calls was taken from the source code of Sonarr, Radarr, Lidarr (develop) and
// cross-seed (v6, v7). torrents/add is in add.go. Left out on purpose:
// torrents/export (the file holds the passkey) and sync/maindata (nobody asks
// for it, and it mixes up apps that share one session).
var calls = map[string]call{
	"app/version":       {"app/version", false, none, versionText},
	"app/webapiVersion": {"app/webapiVersion", false, none, versionText},
	"app/preferences":   {"app/preferences", false, none, object(prefKeys)},
	"transfer/info":     {"transfer/info", false, none, object(transferKeys)},

	"torrents/info":       {"torrents/info", false, infoQuery, list(infoKeys)},
	"torrents/properties": {"torrents/properties", false, oneHash, object(propKeys)},
	"torrents/files":      {"torrents/files", false, oneHash, list(fileKeys)},
	"torrents/trackers":   {"torrents/trackers", false, oneHash, trackerList},
	"torrents/categories": {"torrents/categories", false, none, categoryMap},

	"torrents/createCategory": {"torrents/createCategory", true, category, empty},
	"torrents/editCategory":   {"torrents/editCategory", true, category, empty},
	"torrents/setCategory":    {"torrents/setCategory", true, setCategory, empty},
	"torrents/addTags":        {"torrents/addTags", true, hashesAnd(addTags), empty},
	"torrents/createTags":     {"torrents/createTags", true, createTags, empty},

	"torrents/start":          {"torrents/start", true, hashesAnd(nil), empty},
	"torrents/resume":         {"torrents/start", true, hashesAnd(nil), empty}, // name before 5.0
	"torrents/stop":           {"torrents/stop", true, hashesAnd(nil), empty},
	"torrents/pause":          {"torrents/stop", true, hashesAnd(nil), empty},
	"torrents/recheck":        {"torrents/recheck", true, hashesAnd(nil), empty},
	"torrents/topPrio":        {"torrents/topPrio", true, hashesAnd(nil), empty},
	"torrents/setForceStart":  {"torrents/setForceStart", true, hashesAnd(forceStart), empty},
	"torrents/setShareLimits": {"torrents/setShareLimits", true, hashesAnd(shareLimits), empty},
	"torrents/delete":         {"torrents/delete", true, hashesAnd(deleteFiles), empty},
}

func none(map[string]string, string) (url.Values, error) { return nil, nil }

// hashes refuses "all" and an empty list: no app needs them, and one slip would
// hit every torrent.
func hashes(v string) (string, error) {
	l := strings.Split(strings.TrimSuffix(v, "|"), "|")
	for _, h := range l {
		if !qbit.ValidHash(h) {
			return "", refuse("a torrent id is not valid")
		}
	}
	return strings.Join(l, "|"), nil
}

func oneHash(p map[string]string, _ string) (url.Values, error) {
	if !qbit.ValidHash(p["hash"]) {
		return nil, refuse("a torrent id is not valid")
	}
	return url.Values{"hash": {p["hash"]}}, nil
}

func hashesAnd(more func(p map[string]string, f url.Values) error) func(map[string]string, string) (url.Values, error) {
	return func(p map[string]string, _ string) (url.Values, error) {
		h, err := hashes(p["hashes"])
		if err != nil {
			return nil, err
		}
		f := url.Values{"hashes": {h}}
		if more != nil {
			err = more(p, f)
		}
		return f, err
	}
}

func infoQuery(p map[string]string, _ string) (url.Values, error) {
	f := url.Values{}
	if v, ok := p["category"]; ok {
		if v != "" && !goodCategory(v) {
			return nil, refuse("a category name is not valid")
		}
		f.Set("category", v)
	}
	if v := p["hashes"]; v != "" {
		h, err := hashes(v)
		if err != nil {
			return nil, err
		}
		f.Set("hashes", h)
	}
	for _, k := range []string{"includeFiles", "includeTrackers"} {
		if b, ok := boolean(p[k]); ok && b {
			f.Set(k, "true")
		}
	}
	return f, nil
}

func category(p map[string]string, slug string) (url.Values, error) {
	if !goodCategory(p["category"]) {
		return nil, refuse("a category name is not valid")
	}
	if err := goodPath(p["savePath"], slug); err != nil {
		return nil, err
	}
	// Always sent: without it qBittorrent would refuse an edit.
	return url.Values{"category": {p["category"]}, "savePath": {p["savePath"]}}, nil
}

func setCategory(p map[string]string, _ string) (url.Values, error) {
	h, err := hashes(p["hashes"])
	if err != nil {
		return nil, err
	}
	if c := p["category"]; c != "" && !goodCategory(c) {
		return nil, refuse("a category name is not valid")
	}
	return url.Values{"hashes": {h}, "category": {p["category"]}}, nil
}

func addTags(p map[string]string, f url.Values) error {
	t, err := tags(p["tags"])
	f.Set("tags", strings.Join(t, ","))
	return err
}

func createTags(p map[string]string, _ string) (url.Values, error) {
	t, err := tags(p["tags"])
	if len(t) == 0 && err == nil {
		err = refuse("a tag is not valid")
	}
	return url.Values{"tags": {strings.Join(t, ",")}}, err
}

func forceStart(p map[string]string, f url.Values) error {
	b, ok := boolean(p["value"])
	if !ok {
		return refuse("a yes/no value is not valid")
	}
	f.Set("value", strconv.FormatBool(b))
	return nil
}

// shareLimits fills in what 5.2 insists on and Sonarr leaves out. The action at
// the limit is never taken from the app: it could be "delete the files".
func shareLimits(p map[string]string, f url.Values) error {
	r, err := ratio(p["ratioLimit"])
	if err != nil {
		return err
	}
	f.Set("ratioLimit", strconv.FormatFloat(or(r, -2), 'f', -1, 64))
	for _, k := range []string{"seedingTimeLimit", "inactiveSeedingTimeLimit"} {
		m, err := minutes(p[k])
		if err != nil {
			return err
		}
		f.Set(k, strconv.FormatInt(or(m, -2), 10))
	}
	f.Set("shareLimitAction", "Default")
	return nil
}

// deleteFiles: 5.2 wants the field, Sonarr leaves it out to keep the files.
func deleteFiles(p map[string]string, f url.Values) error {
	b, ok := boolean(p["deleteFiles"])
	if !ok && p["deleteFiles"] != "" {
		return refuse("a yes/no value is not valid")
	}
	f.Set("deleteFiles", strconv.FormatBool(b))
	return nil
}

func or[T any](v *T, d T) T {
	if v != nil {
		return *v
	}
	return d
}

// boolean: Sonarr writes "True", cross-seed "true".
func boolean(v string) (val, ok bool) {
	switch strings.ToLower(v) {
	case "true", "1":
		return true, true
	case "false", "0":
		return false, true
	}
	return false, false
}

func ratio(v string) (*float64, error) {
	if v == "" {
		return nil, nil
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || math.IsNaN(f) || f < -2 || f > 1e6 {
		return nil, refuse("a ratio is not valid")
	}
	return &f, nil
}

func minutes(v string) (*int64, error) {
	if v == "" {
		return nil, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < -2 || n > 10_000_000 {
		return nil, refuse("a seeding time is not valid")
	}
	return &n, nil
}

func plain(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == '\\' || r == 0xfffd || r >= 0x80 && r < 0xa0 {
			return false
		}
	}
	return true
}

// goodCategory: qBittorrent turns a category name into a folder.
func goodCategory(c string) bool {
	if c == "" || len(c) > 200 || !plain(c) || strings.TrimSpace(c) != c {
		return false
	}
	for _, s := range strings.Split(c, "/") {
		if s == "" || s == "." || s == ".." {
			return false
		}
	}
	return true
}

func tags(v string) ([]string, error) {
	var out []string
	for _, t := range strings.Split(v, ",") {
		if t = strings.TrimSpace(t); t == "" {
			continue
		}
		if len(t) > 100 || !plain(t) || len(out) >= 50 {
			return nil, refuse("a tag is not valid")
		}
		out = append(out, t)
	}
	return out, nil
}

// goodPath accepts only <storage>/silos/<slug>/torrents and folders in it. Empty
// means qBittorrent's default. The client sees no other silo anyway, but it does
// see its own settings folder, where a download could replace its settings.
func goodPath(p, slug string) error {
	if p == "" {
		return nil
	}
	bad := refuse("a folder is outside this silo")
	if len(p) > 1024 || p[0] != '/' || !plain(p) || strings.TrimSpace(p) != p {
		return bad
	}
	segs := strings.Split(strings.TrimSuffix(p[1:], "/"), "/")
	for _, s := range segs {
		if s == "" || s == "." || s == ".." {
			return bad
		}
	}
	// The first match counts, so another silo's folder cannot contain ours.
	for i := 1; i+2 < len(segs); i++ {
		if segs[i] == "silos" && segs[i+2] == "torrents" && spec.ValidSlug(segs[i+1]) {
			if segs[i+1] == slug {
				return nil
			}
			return bad
		}
	}
	return bad
}

var layouts = regexp.MustCompile(`^(Original|Subfolder|NoSubfolder)$`)
