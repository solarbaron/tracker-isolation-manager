package helper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"tim/internal/bencode"
	"tim/internal/cross/files"
	"tim/internal/spec"
)

// cross-seed only finds matches. Every source is mounted read-only, it can write
// nowhere but its own settings folder, and it has no login for the torrent
// client. The helper makes the links afterwards (cross-link), and the
// controller checks and adds the torrents.

// CrossSetup describes one search (cross-start), or what to do with its matches
// (cross-link, which only reads Take and Link).
type CrossSetup struct {
	Torznab  []string      `json:"torznab,omitempty"`   // only http://prowlarr-host:port/N/api?apikey=...
	LinkType string        `json:"link_type,omitempty"` // hardlink or reflink
	Match    string        `json:"match,omitempty"`     // strict or flexible
	Sources  []CrossSource `json:"sources,omitempty"`
	// Library adds <storage>/<folder> as extra sources.
	Library   map[string][]string `json:"library,omitempty"`
	DelaySecs int                 `json:"delay_secs,omitempty"` // between two searches
	Limit     int                 `json:"limit,omitempty"`      // searches in this run
	Again     bool                `json:"again,omitempty"`      // also what was searched lately

	// Take is the hash of one match to return in full.
	Take string `json:"take,omitempty"`
	// Link also makes its links.
	Link bool `json:"link,omitempty"`
}

// CrossSource names finished torrents of another silo. Nothing else of that
// silo is searched or linked.
type CrossSource struct {
	Silo    string   `json:"silo"`
	Storage string   `json:"storage"`
	Items   []string `json:"items"` // paths inside its torrents folder
}

// CrossLinked is the answer to cross-link.
type CrossLinked struct {
	Running  bool         `json:"running"`
	Code     int          `json:"code"` // exit code, 0 is good
	Searched int          `json:"searched"`
	Problems []string     `json:"problems,omitempty"`
	Found    []CrossFound `json:"found,omitempty"`
}

// CrossFound is one match. Torrent is a secret: it holds a passkey.
type CrossFound struct {
	Hash     string `json:"hash"`
	Name     string `json:"name"`
	Source   string `json:"source"` // the silo it came from, "" for the library
	Torrent  []byte `json:"torrent,omitempty"`
	SavePath string `json:"save_path,omitempty"` // set once linked
	Error    string `json:"error,omitempty"`
	Copied   bool   `json:"copied,omitempty"` // a link took up its own space
}

// CrossCategory is the qBittorrent category of everything cross-seed adds.
const CrossCategory = "tim-cross"

// crossPrefix only differs in tests, which must not touch a real lab.
var crossPrefix = env("TIM_CROSS_PREFIX", "tim-")

func crossName(s *spec.Silo) string { return crossPrefix + s.Slug + "-cross" }

var (
	torznabRe  = regexp.MustCompile(`^http://([a-z0-9-]+)(:\d{1,5})?(/[a-z0-9_-]+)*/\d{1,9}/api\?apikey=[A-Za-z0-9]{16,64}$`)
	folderRe   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_. -]*(/[A-Za-z0-9_][A-Za-z0-9_. -]*)*$`)
	infoHashRe = regexp.MustCompile(`^[0-9a-f]{40}$`)
	crossLogRe = regexp.MustCompile(`^info\.\d{4}-\d\d-\d\d\.log$`)
	// File work can be slow, and stopping a silo must not wait for it.
	crossLock sync.Mutex
)

const (
	viewMount   = "/view"
	savedDir    = "cross-seeds"
	maxSaved    = 2000
	maxSavedLen = 5 << 20
)

func (h *Helper) checkCross(s *spec.Silo, c *CrossSetup) error {
	if c == nil || len(c.Torznab) == 0 {
		return errors.New("no Prowlarr search is linked to this silo")
	}
	if len(c.Torznab) > 10 || len(c.Sources) > 200 {
		return errors.New("cross-seed settings are not valid")
	}
	for _, t := range c.Torznab {
		m := torznabRe.FindStringSubmatch(t)
		if m == nil || m[1] == "tim" || m[1] == h.cfg.Controller {
			return errors.New("a search address is not valid")
		}
	}
	if c.LinkType != files.Hardlink && c.LinkType != files.Reflink || c.Match != "strict" && c.Match != "flexible" {
		return errors.New("cross-seed settings are not valid")
	}
	if c.LinkType == files.Hardlink && c.Match != "strict" {
		return errors.New("with hardlinks only exact matches are allowed: a wrong match could damage the other silo's file")
	}
	if c.DelaySecs < 30 || c.DelaySecs > 3600 {
		return errors.New("the pause between searches must be 30 to 3600 seconds")
	}
	if c.Limit < 1 || c.Limit > 1000 {
		return errors.New("searches per run must be 1 to 1000")
	}
	own := map[string]bool{}
	for _, n := range s.Storage {
		if h.cfg.Storage[n] == "" {
			return fmt.Errorf("storage %q is not set up", n)
		}
		own[n] = true
	}
	for _, o := range c.Sources {
		if !spec.ValidSlug(o.Silo) || o.Silo == s.Slug {
			return errors.New("a source silo is not valid")
		}
		// Links cannot cross storage roots.
		if !own[o.Storage] {
			return fmt.Errorf("this silo has no folder on storage %q", o.Storage)
		}
		for _, it := range o.Items {
			// What other silos linked in there is not a source.
			if !files.CleanRel(it) || it == "cross" || strings.HasPrefix(it, "cross/") {
				return errors.New("a source torrent is not valid")
			}
		}
	}
	for n, fs := range c.Library {
		if !own[n] {
			return fmt.Errorf("this silo has no folder on storage %q", n)
		}
		if len(fs) > 50 {
			return errors.New("too many library folders")
		}
		for _, f := range fs {
			// Other silos are only reached through Sources.
			if !folderRe.MatchString(f) || !files.CleanRel(f) || f == "silos" || strings.HasPrefix(f, "silos/") {
				return errors.New("a library folder is not valid")
			}
		}
	}
	return nil
}

// crossRecord is written at the start of a search. cross-seed can read it, but
// not change it.
type crossRecord struct {
	LinkType string            `json:"link_type"`
	Match    string            `json:"match"`
	Parents  map[string]string `json:"parents"` // "<silo>/<n>" -> "<storage> <path below its torrents folder>"
	Library  map[string]string `json:"library"` // "library/<n>" -> "<storage> <folder>"
}

func siloRel(slug string) string { return "silos/" + slug + "/torrents" }

// crossTarget opens the folder the links go to.
func (h *Helper) crossTarget(r *files.Root, slug string) (int, error) {
	return r.Dir(siloRel(slug)+"/cross", 2, h.cfg.UID, h.cfg.GID)
}

// prepareCross builds the folder of shortcuts that cross-seed looks through and
// proves that links work before anything is searched.
func (h *Helper) prepareCross(s *spec.Silo, c *CrossSetup) (binds, data []string, err error) {
	view := filepath.Join(h.cfg.State, s.Slug, "cross-view")
	// The helper's own, so nobody else can change it.
	if err := mkdirOwned(view, os.Getuid(), os.Getgid()); err != nil {
		return nil, nil, err
	}
	vr, err := os.OpenRoot(view)
	if err != nil {
		return nil, nil, err
	}
	defer vr.Close()
	es, err := os.ReadDir(view)
	if err != nil {
		return nil, nil, err
	}
	for _, e := range es {
		if err := vr.RemoveAll(e.Name()); err != nil {
			return nil, nil, err
		}
	}
	rec := crossRecord{LinkType: c.LinkType, Match: c.Match, Parents: map[string]string{}, Library: map[string]string{}}
	for _, n := range s.Storage {
		root, err := files.Open(h.cfg.Storage[n])
		if err != nil {
			return nil, nil, err
		}
		defer root.Close()
		var samples []string
		sample := func(rel string) {
			if len(samples) < 10 {
				if l, err := root.List(rel, 1); err == nil && len(l) > 0 {
					samples = append(samples, path.Join(path.Dir(rel), l[0].Rel))
				}
			}
		}
		used := false
		dirs := map[string]string{}
		for _, o := range c.Sources {
			if o.Storage != n {
				continue
			}
			bound := false
			for _, it := range o.Items {
				rel := siloRel(o.Silo) + "/" + it
				if !root.Exists(rel) {
					continue
				}
				// One folder per silo and parent, so equal names cannot collide.
				key := o.Silo + " " + path.Dir(it)
				d := dirs[key]
				if d == "" {
					d = fmt.Sprintf("%s/%d", o.Silo, len(rec.Parents))
					if err := vr.MkdirAll(d, 0o755); err != nil {
						return nil, nil, err
					}
					dirs[key] = d
					rec.Parents[d] = n + " " + path.Dir(it)
					data = append(data, viewMount+"/"+d)
				}
				real := filepath.Join(SiloDir(h.cfg.Storage[n], o.Silo), it)
				if err := os.Symlink(real, filepath.Join(view, d, path.Base(it))); err != nil && !os.IsExist(err) {
					return nil, nil, err
				}
				sample(rel)
				bound = true
			}
			if bound {
				used = true
				d := SiloDir(h.cfg.Storage[n], o.Silo)
				binds = append(binds, d+":"+d+":ro")
			}
		}
		for _, f := range c.Library[n] {
			if !root.IsDir(f) {
				return nil, nil, fmt.Errorf("there is no folder %q on storage %q", f, n)
			}
			used = true
			d := fmt.Sprintf("/library/%d", len(rec.Library))
			rec.Library[d] = n + " " + f
			data = append(data, d)
			binds = append(binds, filepath.Join(h.cfg.Storage[n], f)+":"+d+":ro")
			sample(f)
		}
		if !used {
			continue
		}
		dir, err := h.crossTarget(root, s.Slug)
		if err != nil {
			return nil, nil, files.Why(err)
		}
		for _, f := range samples {
			if err = root.Test(c.LinkType, f, dir, h.cfg.UID, h.cfg.GID); err != nil {
				break
			}
		}
		closeFD(dir)
		if err := files.Unsupported(c.LinkType, n, err); err != nil {
			return nil, nil, err
		}
	}
	if len(data) == 0 {
		return nil, nil, errors.New("there are no finished files to look through yet")
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return nil, nil, err
	}
	return append(binds, view+":"+viewMount+":ro"), data, vr.WriteFile("record.json", b, 0o600)
}

// crossConfig is for cross-seed 6.13. It refuses unknown settings.
func crossConfig(c *CrossSetup, data []string) m {
	return m{
		// Finding only: matches are saved, nothing is linked or added.
		"action": "save", "outputDir": nil, "linkDirs": []string{}, "linkType": c.LinkType, "torrentClients": []string{}, "useClientTorrents": false, "torrentDir": nil,
		"torznab": c.Torznab, "dataDirs": data, "maxDataDepth": 2, "matchMode": c.Match, "fuzzySizeThreshold": 0.02,
		"includeSingleEpisodes": true, "includeNonVideos": true, "seasonFromEpisodes": nil,
		"delay": c.DelaySecs, "searchLimit": c.Limit, "excludeRecentSearch": "30 days", "excludeOlder": "1 year", "snatchTimeout": "1 minute", "searchTimeout": "2 minutes",
		// These only matter to the daemon, which never runs, or to adding.
		"rssCadence": nil, "searchCadence": nil, "port": nil, "skipRecheck": false, "autoResumeMaxDownload": 0, "duplicateCategories": false, "flatLinking": true,
		"blockList": []string{}, "sonarr": []string{}, "radarr": []string{}, "notificationWebhookUrls": []string{},
	}
}

// crossStart runs one search and exits. A daemon would sit in memory for every
// silo, watch every file, and could only search on a timetable of its own.
func (h *Helper) crossStart(ctx context.Context, s *spec.Silo, c *CrossSetup) error {
	if err := h.checkCross(s, c); err != nil {
		return err
	}
	st := h.silo(s.Slug)
	stops := st.stops.Load()
	crossLock.Lock()
	defer crossLock.Unlock()
	if err := h.remove(ctx, s, crossName(s)); err != nil {
		return err
	}
	binds, data, err := h.prepareCross(s, c)
	if err != nil {
		return err
	}
	conf, err := h.dir(s, "cross")
	if err != nil {
		return err
	}
	if err := h.freshConf(conf, crossConfig(c, data)); err != nil {
		return err
	}
	cmd := []string{"search"}
	if c.Again {
		cmd = append(cmd, "--no-exclude-recent-search", "--no-exclude-older")
	}
	st.Lock()
	defer st.Unlock()
	if st.stops.Load() != stops {
		return errors.New("the silo was stopped meanwhile")
	}
	if _, err := h.ensure(ctx, crossName(s), m{
		"Image": h.cfg.Images["crossseed"], "Cmd": cmd, "Env": []string{"HOME=/config", "NO_COLOR=1"},
		"User": fmt.Sprintf("%d:%d", h.cfg.UID, h.cfg.GID), "Labels": labels(s),
		"HostConfig": m{"NetworkMode": h.cfg.CoreNet, "DnsSearch": noSearch, "Binds": append(binds, conf+":/config"), "RestartPolicy": m{"Name": "no"}, "LogConfig": logLimit,
			"ReadonlyRootfs": true, "Tmpfs": m{"/tmp": "size=64m,mode=1777"},
			"CapDrop": []string{"ALL"}, "SecurityOpt": []string{"no-new-privileges"}, "Memory": 1 << 30, "PidsLimit": 200},
	}); err != nil {
		return err
	}
	return h.d.Start(ctx, crossName(s))
}

// freshConf writes the settings and removes the last run's results. cross-seed
// can change this folder, so it is only touched through os.Root.
func (h *Helper) freshConf(dir string, cfg m) error {
	r, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer r.Close()
	for _, d := range []string{"logs", savedDir, "config.js"} {
		if err := r.RemoveAll(d); err != nil {
			return err
		}
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	// The database holds the Prowlarr key and passkeys.
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	return writeOwned(filepath.Join(dir, "config.js"), "module.exports = "+string(b)+";\n", 0o600, h.cfg.UID, h.cfg.GID)
}

// crossLink reads what a search found, returns one match in full, or links it.
// Nothing cross-seed wrote is trusted: sources are looked up in the helper's
// own record, and the file list comes from the torrent itself.
func (h *Helper) crossLink(ctx context.Context, s *spec.Silo, c *CrossSetup) (*CrossLinked, error) {
	if c == nil || c.Take != "" && !infoHashRe.MatchString(c.Take) || c.Link && c.Take == "" {
		return nil, errors.New("cross-seed settings are not valid")
	}
	out := &CrossLinked{}
	if k, err := h.d.Inspect(ctx, crossName(s)); err == nil {
		out.Running, out.Code = k.State.Running, k.State.ExitCode
	}
	if out.Running && c.Link {
		return nil, errors.New("the search is still running")
	}
	crossLock.Lock()
	defer crossLock.Unlock()
	conf, err := h.dir(s, "cross")
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(conf)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	l := readCrossLog(root)
	out.Searched = l.Searched
	for _, p := range l.Problems {
		out.Problems = append(out.Problems, Redact(p))
	}
	hints := l.Sources()
	rec, err := h.readRecord(s)
	if err != nil {
		return out, nil // never searched
	}
	d, err := root.Open(savedDir)
	if err != nil {
		return out, nil // nothing found
	}
	names, _ := d.Readdirnames(maxSaved)
	d.Close()
	sort.Strings(names)
	for _, n := range names {
		if !strings.HasSuffix(n, ".torrent") {
			continue
		}
		b, err := files.ReadAll(root, savedDir+"/"+n, maxSavedLen)
		if err != nil {
			continue
		}
		t, err := bencode.ParseTorrent(b)
		if err != nil || c.Take != "" && t.InfoHash != c.Take {
			continue
		}
		f := CrossFound{Hash: t.InfoHash, Name: t.Name}
		h.matchCross(s, c, rec, &f, b, hints[t.InfoHash[:8]])
		out.Found = append(out.Found, f)
		if c.Take != "" {
			break
		}
	}
	return out, nil
}

func (h *Helper) readRecord(s *spec.Silo) (*crossRecord, error) {
	b, err := os.ReadFile(filepath.Join(h.cfg.State, s.Slug, "cross-view", "record.json"))
	if err != nil {
		return nil, err
	}
	rec := &crossRecord{}
	return rec, json.Unmarshal(b, rec)
}

func readCrossLog(root *os.Root) files.Log {
	d, err := root.Open("logs")
	if err != nil {
		return files.Log{}
	}
	names, _ := d.Readdirnames(200)
	d.Close()
	sort.Strings(names)
	var all strings.Builder
	for _, n := range names {
		if crossLogRe.MatchString(n) {
			b, _ := files.ReadAll(root, "logs/"+n, 16<<20)
			all.Write(b)
		}
	}
	return files.ParseLog(all.String())
}

// crossSource turns the source cross-seed named into a storage and a path below
// its root. It only knows the sources of this search.
func (h *Helper) crossSource(s *spec.Silo, rec *crossRecord, hint string) (silo, storage, rel string, ok bool) {
	if !path.IsAbs(hint) || !files.CleanRel(hint[1:]) {
		return
	}
	if rest, in := strings.CutPrefix(hint, viewMount+"/"); in {
		p := strings.SplitN(rest, "/", 3)
		if len(p) != 3 {
			return
		}
		parent, known := rec.Parents[p[0]+"/"+p[1]]
		if !known || !spec.ValidSlug(p[0]) || p[0] == s.Slug {
			return
		}
		// Only what was offered, not everything next to it.
		name, _, _ := strings.Cut(p[2], "/")
		if fi, err := os.Lstat(filepath.Join(h.cfg.State, s.Slug, "cross-view", p[0], p[1], name)); err != nil || fi.Mode()&os.ModeSymlink == 0 {
			return
		}
		var dir string
		storage, dir, _ = strings.Cut(parent, " ")
		return p[0], storage, path.Join(siloRel(p[0]), dir, p[2]), h.cfg.Storage[storage] != ""
	}
	for d, x := range rec.Library {
		if rest, in := strings.CutPrefix(hint, d+"/"); in {
			st, folder, _ := strings.Cut(x, " ")
			return "", st, folder + "/" + rest, h.cfg.Storage[st] != ""
		}
	}
	return
}

func (h *Helper) matchCross(s *spec.Silo, c *CrossSetup, rec *crossRecord, f *CrossFound, torrent []byte, hint string) {
	silo, storage, rel, ok := h.crossSource(s, rec, hint)
	if !ok {
		f.Error = "its source is not known"
		return
	}
	f.Source = silo
	if c.Take == "" {
		return
	}
	f.Torrent = torrent
	err := func() error {
		want, err := files.TorrentFiles(torrent)
		if err != nil {
			return err
		}
		root, err := files.Open(h.cfg.Storage[storage])
		if err != nil {
			return err
		}
		defer root.Close()
		have, err := root.List(rel, 0)
		if err != nil {
			return files.Why(err)
		}
		// Empty files need no source: the client makes them.
		n := 0
		for _, w := range want {
			if w.Size > 0 {
				want[n] = w
				n++
			}
		}
		pick, ok := files.Match(want[:n], have, rec.Match == "strict")
		if !ok {
			return errors.New("the files do not fit the torrent")
		}
		if !c.Link {
			return nil
		}
		dir, err := h.crossTarget(root, s.Slug)
		if err != nil {
			return files.Why(err)
		}
		defer closeFD(dir)
		var pairs []files.Pair
		for _, w := range want[:n] {
			pairs = append(pairs, files.Pair{From: path.Join(path.Dir(rel), pick[w.Rel]), To: w.Rel})
		}
		if err := root.LinkAll(rec.LinkType, dir, pairs, h.cfg.UID, h.cfg.GID); err != nil {
			f.Copied = errors.Is(err, files.ErrCopied)
			return err
		}
		f.SavePath = filepath.Join(SiloDir(h.cfg.Storage[storage], s.Slug), "cross")
		return nil
	}()
	if err != nil {
		f.Error = Redact(err.Error())
	}
}

func closeFD(fd int) { os.NewFile(uintptr(fd), "dir").Close() }
