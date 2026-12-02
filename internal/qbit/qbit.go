// Package qbit is a small client for the qBittorrent 5.x Web API.
//
// Errors never hold addresses, passwords or torrent contents, so they are safe
// to log and to show.
package qbit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"time"
)

var (
	ErrLogin    = errors.New("qBittorrent refused the login")
	ErrNotFound = errors.New("qBittorrent does not know this torrent")
	ErrConflict = errors.New("qBittorrent refused the request, the torrent may already be there")
)

// StatusError is any other answer that is not a success.
type StatusError struct {
	Method string
	Code   int
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("qBittorrent answered %d to %s", e.Code, e.Method)
}

// maxAnswer bounds an answer. 3000 torrents take about 5 MB.
const maxAnswer = 64 << 20

// loginPause stops a wrong password from being tried over and over.
const loginPause = 10 * time.Second

type Client struct {
	base, user, pass string
	hc               *http.Client

	lock      chan struct{} // 1 slot; a channel so that waiting can be cancelled
	cookie    string
	logins    int // counts logins, so that only one caller logs in again
	failedAt  time.Time
	failedErr error
}

// New makes a client. hc may be nil. No network traffic happens yet.
func New(baseURL, user, pass string, hc *http.Client) *Client {
	var h http.Client
	if hc != nil {
		h = *hc
	} else {
		// The default transport reads HTTP_PROXY. Never use a proxy here.
		h = http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: 4, IdleConnTimeout: 30 * time.Second, ResponseHeaderTimeout: 45 * time.Second}}
	}
	h.Jar = nil
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{base: strings.TrimRight(baseURL, "/"), user: user, pass: pass, hc: &h, lock: make(chan struct{}, 1)}
}

// Same reports whether the client was made for this address and login.
func (c *Client) Same(baseURL, user, pass string) bool {
	return c.base == strings.TrimRight(baseURL, "/") && c.user == user && c.pass == pass
}

// Close drops idle connections.
func (c *Client) Close() { c.hc.CloseIdleConnections() }

// Response is an answer as it came in.
type Response struct {
	Code int
	Type string
	Body []byte
}

func (c *Client) send(ctx context.Context, method, api, query string, body []byte, ctype, cookie string) (*Response, *http.Response, error) {
	u := c.base + "/api/v2/" + api
	if query != "" {
		u += "?" + query
	}
	req, err := http.NewRequestWithContext(ctx, method, u, bytes.NewReader(body))
	if err != nil {
		return nil, nil, errors.New("the qBittorrent address is not valid")
	}
	// No Origin and no Referer: qBittorrent compares them with its own address.
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, nil, unreachable(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if err != nil {
		return nil, nil, unreachable(err)
	}
	if len(b) > maxAnswer {
		return nil, nil, errors.New("the answer from qBittorrent is too large")
	}
	return &Response{resp.StatusCode, resp.Header.Get("Content-Type"), b}, resp, nil
}

// unreachable drops the address from the error.
func unreachable(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	return fmt.Errorf("qBittorrent cannot be reached: %w", err)
}

// session returns the cookie to use. It logs in if there is none, or if the one
// from login number old was turned down.
func (c *Client) session(ctx context.Context, old int) (string, int, error) {
	select {
	case c.lock <- struct{}{}:
	case <-ctx.Done():
		return "", 0, ctx.Err()
	}
	defer func() { <-c.lock }()
	if c.logins > old {
		return c.cookie, c.logins, nil
	}
	if c.failedErr != nil && time.Since(c.failedAt) < loginPause {
		return "", 0, c.failedErr
	}
	f := url.Values{"username": {c.user}, "password": {c.pass}}
	r, raw, err := c.send(ctx, http.MethodPost, "auth/login", "", []byte(f.Encode()), "application/x-www-form-urlencoded", "")
	if err != nil {
		return "", 0, err
	}
	// 5.2 answers 204. Older ones answer 200 with "Ok." or "Fails.".
	ok := r.Code == 204 || r.Code == 200 && strings.TrimSpace(string(r.Body)) != "Fails."
	if !ok {
		c.failedErr = ErrLogin
		if r.Code >= 500 {
			c.failedErr = &StatusError{"auth/login", r.Code}
		}
		c.failedAt = time.Now()
		return "", 0, c.failedErr
	}
	c.cookie = ""
	for _, k := range raw.Cookies() {
		if k.Name == "SID" || strings.HasPrefix(k.Name, "QBT_SID") {
			c.cookie = k.Name + "=" + k.Value
		}
	}
	c.failedErr = nil
	c.logins++
	return c.cookie, c.logins, nil
}

// Raw sends one request and logs in again when the session has ended. Any
// status may come back, except that a lasting 401 or 403 becomes ErrLogin.
func (c *Client) Raw(ctx context.Context, method, api, query string, body []byte, ctype string) (*Response, error) {
	old := 0
	for try := 0; try < 2; try++ {
		cookie, n, err := c.session(ctx, old)
		if err != nil {
			return nil, err
		}
		r, _, err := c.send(ctx, method, api, query, body, ctype, cookie)
		if err != nil {
			return nil, err
		}
		if r.Code != http.StatusForbidden && r.Code != http.StatusUnauthorized {
			return r, nil
		}
		old = n
	}
	return nil, ErrLogin
}

// Call sends form as a query (GET) or as a form (POST).
func (c *Client) Call(ctx context.Context, method, api string, form url.Values) (*Response, error) {
	if method == http.MethodGet {
		return c.Raw(ctx, method, api, form.Encode(), nil, "")
	}
	return c.Raw(ctx, method, api, "", []byte(form.Encode()), "application/x-www-form-urlencoded")
}

func check(api string, r *Response, err error) ([]byte, error) {
	if err != nil {
		return nil, err
	}
	switch {
	case r.Code >= 200 && r.Code < 300:
		return r.Body, nil
	case r.Code == 404:
		return nil, ErrNotFound
	case r.Code == 409:
		return nil, ErrConflict
	}
	return nil, &StatusError{api, r.Code}
}

func (c *Client) get(ctx context.Context, api string, q url.Values, out any) error {
	r, err := c.Call(ctx, http.MethodGet, api, q)
	b, err := check(api, r, err)
	if err != nil {
		return err
	}
	if json.Unmarshal(b, out) != nil {
		return fmt.Errorf("the answer from qBittorrent to %s could not be read", api)
	}
	return nil
}

func (c *Client) post(ctx context.Context, api string, f url.Values) error {
	r, err := c.Call(ctx, http.MethodPost, api, f)
	_, err = check(api, r, err)
	return err
}

// Torrent is one row of torrents/info.
type Torrent struct {
	Hash            string  `json:"hash"`
	InfoHashV1      string  `json:"infohash_v1"`
	InfoHashV2      string  `json:"infohash_v2"`
	Name            string  `json:"name"`
	Size            int64   `json:"size"`
	TotalSize       int64   `json:"total_size"`
	AmountLeft      int64   `json:"amount_left"`
	Progress        float64 `json:"progress"`
	State           string  `json:"state"`
	Ratio           float64 `json:"ratio"`
	Downloaded      int64   `json:"downloaded"`
	Uploaded        int64   `json:"uploaded"`
	DownSpeed       int64   `json:"dlspeed"`
	UpSpeed         int64   `json:"upspeed"`
	Category        string  `json:"category"`
	Tags            string  `json:"tags"`
	SavePath        string  `json:"save_path"`
	ContentPath     string  `json:"content_path"`
	AddedOn         int64   `json:"added_on"`
	CompletionOn    int64   `json:"completion_on"`
	SeedingTime     int64   `json:"seeding_time"` // seconds
	ETA             int64   `json:"eta"`
	Private         *bool   `json:"private"` // nil: not known yet
	AutoTMM         bool    `json:"auto_tmm"`
	ForceStart      bool    `json:"force_start"`
	Seeds           int     `json:"num_seeds"`
	Leechers        int     `json:"num_leechs"`
	LastActivity    int64   `json:"last_activity"`
	RatioLimit      float64 `json:"ratio_limit"`
	SeedTimeLimit   int64   `json:"seeding_time_limit"`
	TrackersCount   int     `json:"trackers_count"`
	CreatedByClient string  `json:"created_by"`
}

// Stopped reports whether the torrent is paused ("stopped" since 5.0).
func (t Torrent) Stopped() bool {
	return strings.HasPrefix(t.State, "stopped") || strings.HasPrefix(t.State, "paused")
}

// Downloading reports whether data is still missing and it is not stopped.
func (t Torrent) Downloading() bool {
	switch t.State {
	case "downloading", "metaDL", "forcedMetaDL", "queuedDL", "stalledDL", "checkingDL", "forcedDL", "allocating":
		return true
	}
	return false
}

func (c *Client) List(ctx context.Context) ([]Torrent, error) {
	var l []Torrent
	err := c.get(ctx, "torrents/info", nil, &l)
	return l, err
}

// Get returns one torrent.
func (c *Client) Get(ctx context.Context, hash string) (*Torrent, error) {
	var l []Torrent
	if err := c.get(ctx, "torrents/info", url.Values{"hashes": {hash}}, &l); err != nil {
		return nil, err
	}
	if len(l) == 0 {
		return nil, ErrNotFound
	}
	return &l[0], nil
}

// Transfer is transfer/info: speeds and totals since qBittorrent started.
type Transfer struct {
	DownSpeed int64  `json:"dl_info_speed"`
	DownTotal int64  `json:"dl_info_data"`
	UpSpeed   int64  `json:"up_info_speed"`
	UpTotal   int64  `json:"up_info_data"`
	DHTNodes  int    `json:"dht_nodes"`
	Status    string `json:"connection_status"` // connected, firewalled, disconnected
}

func (c *Client) Transfer(ctx context.Context) (Transfer, error) {
	var t Transfer
	err := c.get(ctx, "transfer/info", nil, &t)
	return t, err
}

// Totals are the all-time numbers.
type Totals struct {
	Down      int64
	Up        int64
	Ratio     float64
	FreeSpace int64 // on the disk of the default folder
}

func (c *Client) Totals(ctx context.Context) (Totals, error) {
	var d struct {
		S struct {
			Down int64 `json:"alltime_dl"`
			Up   int64 `json:"alltime_ul"`
			Free int64 `json:"free_space_on_disk"`
		} `json:"server_state"`
	}
	if err := c.get(ctx, "sync/maindata", url.Values{"rid": {"0"}}, &d); err != nil {
		return Totals{}, err
	}
	t := Totals{Down: d.S.Down, Up: d.S.Up, FreeSpace: d.S.Free}
	if t.Down > 0 {
		t.Ratio = float64(t.Up) / float64(t.Down)
	}
	return t, nil
}

// Tracker is one tracker of a torrent. URL holds the passkey: never log it.
type Tracker struct {
	URL    string `json:"url"`
	Status int    `json:"status"` // 0 off, 1 not contacted, 2 working, 3 updating, 4 not working
	Tier   int    `json:"tier"`
	Msg    string `json:"msg"`
	Peers  int    `json:"num_peers"`
	Seeds  int    `json:"num_seeds"`
}

// Trackers leaves out the made-up rows "** [DHT] **", "** [PeX] **", "** [LSD] **".
func (c *Client) Trackers(ctx context.Context, hash string) ([]Tracker, error) {
	var all, out []Tracker
	if err := c.get(ctx, "torrents/trackers", url.Values{"hash": {hash}}, &all); err != nil {
		return nil, err
	}
	for _, t := range all {
		if !PseudoTracker(t.URL) {
			out = append(out, t)
		}
	}
	return out, nil
}

// PseudoTracker matches those rows exactly, so that a real address can never
// hide from the tracker audit by looking a bit like one.
func PseudoTracker(u string) bool {
	return u == "** [DHT] **" || u == "** [PeX] **" || u == "** [LSD] **"
}

// AddOptions are the choices for a new torrent. nil means qBittorrent's default.
type AddOptions struct {
	SavePath, DownloadPath string
	Category               string
	Tags                   []string
	ContentLayout          string // Original, Subfolder, NoSubfolder
	Stopped                *bool
	AutoTMM                *bool
	SkipChecking           bool
	Sequential             bool
	FirstLast              bool
	RatioLimit             *float64
	SeedMinutes            *int64
	InactiveSeedMinutes    *int64
}

// Form returns the options as qBittorrent's field names.
func (o AddOptions) Form() url.Values {
	f := url.Values{}
	str := func(k, v string) {
		if v != "" {
			f.Set(k, v)
		}
	}
	flag := func(k string, v *bool) {
		if v != nil {
			f.Set(k, strconv.FormatBool(*v))
		}
	}
	num := func(k string, v *int64) {
		if v != nil {
			f.Set(k, strconv.FormatInt(*v, 10))
		}
	}
	str("savepath", o.SavePath)
	str("downloadPath", o.DownloadPath)
	str("category", o.Category)
	str("tags", strings.Join(o.Tags, ","))
	str("contentLayout", o.ContentLayout)
	flag("stopped", o.Stopped)
	flag("autoTMM", o.AutoTMM)
	for k, v := range map[string]bool{"skip_checking": o.SkipChecking, "sequentialDownload": o.Sequential, "firstLastPiecePrio": o.FirstLast} {
		if v {
			f.Set(k, "true")
		}
	}
	if o.RatioLimit != nil {
		f.Set("ratioLimit", strconv.FormatFloat(*o.RatioLimit, 'f', -1, 64))
	}
	num("seedingTimeLimit", o.SeedMinutes)
	num("inactiveSeedingTimeLimit", o.InactiveSeedMinutes)
	return f
}

// AddFiles uploads torrent files and returns the raw answer.
func (c *Client) AddFiles(ctx context.Context, torrents [][]byte, o AddOptions) (*Response, error) {
	if len(torrents) == 0 {
		return nil, errors.New("no torrent file was given")
	}
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	for i, t := range torrents {
		h := textproto.MIMEHeader{}
		// qBittorrent keeps files by name, so every name must be different.
		h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="torrents"; filename="%d.torrent"`, i))
		h.Set("Content-Type", "application/x-bittorrent")
		p, err := w.CreatePart(h)
		if err != nil {
			return nil, err
		}
		p.Write(t)
	}
	for k, v := range o.Form() {
		if err := w.WriteField(k, v[0]); err != nil {
			return nil, err
		}
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return c.Raw(ctx, http.MethodPost, "torrents/add", "", b.Bytes(), w.FormDataContentType())
}

// Add uploads one torrent file. The caller must have checked it
// (guard.CleanTorrent): this client does not look inside.
func (c *Client) Add(ctx context.Context, torrent []byte, o AddOptions) error {
	r, err := c.AddFiles(ctx, [][]byte{torrent}, o)
	b, err := check("torrents/add", r, err)
	if err == nil && strings.TrimSpace(string(b)) == "Fails." {
		err = ErrConflict
	}
	return err
}

// hashForm refuses "all" and empty lists. One mistake must not hit every torrent.
func hashForm(hashes []string) (url.Values, error) {
	if len(hashes) == 0 {
		return nil, errors.New("no torrent was given")
	}
	for _, h := range hashes {
		if !ValidHash(h) {
			return nil, errors.New("a torrent id is not valid")
		}
	}
	return url.Values{"hashes": {strings.Join(hashes, "|")}}, nil
}

// ValidHash accepts v1 (40) and v2 (64) ids in hex.
func ValidHash(h string) bool {
	if len(h) != 40 && len(h) != 64 {
		return false
	}
	for i := 0; i < len(h); i++ {
		if c := h[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

func (c *Client) onHashes(ctx context.Context, api string, hashes []string, more url.Values) error {
	f, err := hashForm(hashes)
	if err != nil {
		return err
	}
	for k, v := range more {
		f[k] = v
	}
	return c.post(ctx, api, f)
}

// Delete removes a torrent, and its files if files is true.
func (c *Client) Delete(ctx context.Context, hash string, files bool) error {
	return c.onHashes(ctx, "torrents/delete", []string{hash}, url.Values{"deleteFiles": {strconv.FormatBool(files)}})
}

// Pause and Resume are called "stop" and "start" since 5.0.
func (c *Client) Pause(ctx context.Context, hashes ...string) error {
	return c.onHashes(ctx, "torrents/stop", hashes, nil)
}

func (c *Client) Resume(ctx context.Context, hashes ...string) error {
	return c.onHashes(ctx, "torrents/start", hashes, nil)
}

func (c *Client) Recheck(ctx context.Context, hashes ...string) error {
	return c.onHashes(ctx, "torrents/recheck", hashes, nil)
}

// Version returns for example "v5.2.4".
func (c *Client) Version(ctx context.Context) (string, error) {
	r, err := c.Call(ctx, http.MethodGet, "app/version", nil)
	b, err := check("app/version", r, err)
	return strings.TrimSpace(string(b)), err
}
