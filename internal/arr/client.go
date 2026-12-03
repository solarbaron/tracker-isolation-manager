// Package arr keeps Prowlarr, Sonarr, Radarr and Lidarr inside the silos: each
// tracker is searched through its own silo's proxy, and its torrents go to its
// own silo's client. docs/ARR-FINDINGS.md has the tests behind the rules here.
package arr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// obj keeps every setting of an app's record, also the ones TIM does not know,
// so that saving a record never loses anything.
type obj map[string]any

func (o obj) str(k string) string { s, _ := o[k].(string); return s }
func (o obj) flag(k string) bool  { b, _ := o[k].(bool); return b }
func (o obj) num(k string) int    { return toInt(o[k]) }
func (o obj) id() int             { return o.num("id") }
func (o obj) name() string        { return clip(o.str("name"), maxText) }

func (o obj) ints(k string) []int {
	l, _ := o[k].([]any)
	var out []int
	for _, x := range l {
		out = append(out, toInt(x))
	}
	return out
}

func toInt(v any) int {
	switch x := v.(type) {
	case json.Number:
		n, _ := x.Int64()
		return int(n)
	case float64:
		return int(x)
	case int:
		return x
	case string:
		n, _ := strconv.Atoi(x)
		return n
	}
	return 0
}

func (o obj) fieldEntry(name string) map[string]any {
	l, _ := o["fields"].([]any)
	for _, x := range l {
		if m, ok := x.(map[string]any); ok && m["name"] == name {
			return m
		}
	}
	return nil
}

func (o obj) field(name string) any { return o.fieldEntry(name)["value"] }

func (o obj) fieldStr(name string) string { s, _ := o.field(name).(string); return s }

func (o obj) setField(name string, v any) {
	if m := o.fieldEntry(name); m != nil {
		m["value"] = v
		return
	}
	l, _ := o["fields"].([]any)
	o["fields"] = append(l, map[string]any{"name": name, "value": v})
}

// torrent: Lidarr writes the protocol as "TorrentDownloadProtocol".
func (o obj) torrent() bool { return strings.HasPrefix(strings.ToLower(o.str("protocol")), "torrent") }

type client struct {
	name, base, key string
	hc              *http.Client
}

func newClient(name, base, key string, hc *http.Client) client {
	h := http.Client{Timeout: 60 * time.Second}
	if hc != nil {
		h = *hc
	}
	// A redirect would carry the API key to another address.
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return client{name, strings.TrimRight(base, "/"), key, &h}
}

// refused is an answer from the app saying no.
type refused struct {
	code int
	text string
	msg  string // the app's own words
}

func (e *refused) Error() string { return e.text }

// unreachable keeps the cause, to tell a timeout from other trouble. Only the
// cleaned text is ever shown.
type unreachable struct {
	text  string
	cause error
}

func (e *unreachable) Error() string { return e.text }
func (e *unreachable) Unwrap() error { return e.cause }

// Answers are limited, so that a hacked or broken app cannot fill TIM's memory.
// The number of values counts too: as Go maps, JSON takes many times its size.
const (
	maxAnswer  = 8 << 20
	maxValues  = 200_000   // a tracker in Prowlarr has a few hundred, a few have thousands
	maxRecords = 2000      // in one list
	maxRefusal = 256 << 10 // the words of a "no"
)

// room is what answers that are kept at the same time may take together.
type room struct{ bytes, values int }

func newRoom() *room { return &room{maxAnswer, maxValues} }

// values is at least the number of JSON values: each one follows one of these.
func values(b []byte) int {
	return 1 + bytes.Count(b, []byte(",")) + bytes.Count(b, []byte("{")) + bytes.Count(b, []byte("["))
}

// maxText is the longest name or address from an app that is shown or kept.
const maxText = 400

func clip(s string, n int) string {
	if len(s) > n {
		s = strings.ToValidUTF8(s[:n], "") + "…"
	}
	return s
}

func (c client) tooLarge() error { return errors.New(c.name + "'s answer is too large") }

func (c client) unreadable() error {
	return fmt.Errorf("%s sent an answer TIM cannot read. Check its address", c.name)
}

func (c client) call(ctx context.Context, method, path string, in, out any) error {
	return c.callIn(ctx, newRoom(), method, path, in, out)
}

// callIn is call with what is left of a room.
func (c client) callIn(ctx context.Context, r *room, method, path string, in, out any) error {
	b, err := c.send(ctx, method, path, in, r.bytes)
	if err != nil || out == nil {
		return err
	}
	r.bytes -= len(b)
	if r.values -= values(b); r.values < 0 {
		return c.tooLarge()
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if d.Decode(out) != nil {
		return c.unreadable()
	}
	return nil
}

// ErrNotRunning is what Config.ProwlarrHTTP reports if nobody answers.
var ErrNotRunning = errors.New("it is not running")

// send makes a request. The answer may have limit bytes.
func (c client) send(ctx context.Context, method, path string, in any, limit int) ([]byte, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return nil, fmt.Errorf("the address of %s is not valid", c.name)
	}
	req.Header.Set("X-Api-Key", c.key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.hc.Do(req)
	if errors.Is(err, ErrNotRunning) {
		return nil, &unreachable{c.name + " is not running", err}
	}
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, &unreachable{fmt.Sprintf("%s cannot be reached: %s", c.name, c.clean(err.Error())), err}
	}
	defer resp.Body.Close()
	fine := resp.StatusCode/100 == 2
	if !fine {
		limit = maxRefusal
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
	if err != nil {
		return nil, &unreachable{c.name + " stopped answering", err}
	}
	switch {
	case resp.StatusCode == 401 || resp.StatusCode == 403:
		return nil, &refused{code: resp.StatusCode, text: c.name + " did not accept the API key"}
	case resp.StatusCode/100 == 3:
		return nil, &refused{code: resp.StatusCode, text: c.name + " sent TIM to another address. Check its address and URL base"}
	case !fine:
		t, m := fmt.Sprintf("%s answered with error %d", c.name, resp.StatusCode), c.clean(message(b))
		if m != "" {
			t += ": " + m
		}
		return nil, &refused{resp.StatusCode, t, m}
	case len(b) > limit:
		return nil, c.tooLarge()
	}
	return b, nil
}

func message(b []byte) string {
	var l []struct {
		Msg string `json:"errorMessage"`
	}
	if json.Unmarshal(b, &l) == nil && len(l) > 0 {
		return l[0].Msg
	}
	var o struct {
		Msg string `json:"message"`
	}
	json.Unmarshal(b, &o)
	return o.Msg
}

var (
	urlRe  = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://\S+`)
	longRe = regexp.MustCompile(`[A-Za-z0-9_+/=-]{20,}`)
	ctrlRe = regexp.MustCompile(`[\x00-\x1f\x7f]+`)
)

// clean removes what could be a passkey: apps repeat tracker addresses in errors.
func (c client) clean(s string) string {
	if len(c.key) > 3 {
		s = strings.ReplaceAll(s, c.key, "(hidden)")
	}
	s = urlRe.ReplaceAllString(s, "(address hidden)")
	s = longRe.ReplaceAllString(s, "(hidden)")
	s = strings.TrimSpace(ctrlRe.ReplaceAllString(s, " "))
	return clip(s, 240)
}

func (c client) list(ctx context.Context, path string) ([]obj, error) {
	return c.listIn(ctx, newRoom(), path)
}

func (c client) listIn(ctx context.Context, r *room, path string) ([]obj, error) {
	var l []obj
	if err := c.callIn(ctx, r, "GET", path, nil, &l); err != nil {
		return nil, err
	}
	if len(l) > maxRecords {
		return nil, c.tooLarge()
	}
	for _, o := range l {
		if o == nil { // nothing can be set in it
			return nil, c.unreadable()
		}
	}
	return l, nil
}

func (c client) get(ctx context.Context, path string, id int) (obj, error) {
	var o obj
	err := c.call(ctx, "GET", path+"/"+strconv.Itoa(id), nil, &o)
	if err == nil && o.id() != id {
		err = c.unreadable()
	}
	return o, err
}

// put saves without the app's connection test where the app allows that.
func (c client) put(ctx context.Context, path string, o obj) error {
	return c.call(ctx, "PUT", fmt.Sprintf("%s/%d?forceSave=true", path, o.id()), o, nil)
}

// bulk edits never run a connection test, so they never contact a tracker and
// they also work while a silo is stopped.
func (c client) bulk(ctx context.Context, path string, ids []int, set obj) error {
	if len(ids) == 0 {
		return nil
	}
	set["ids"] = ids
	return c.call(ctx, "PUT", path+"/bulk", set, nil)
}
