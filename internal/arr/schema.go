package arr

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"html"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Option is one choice of a select field.
type Option struct {
	Value any    `json:"value"`
	Name  string `json:"name"`
}

// Field is one thing a person can fill in for a tracker.
type Field struct {
	Name     string   `json:"name"`
	Label    string   `json:"label"`
	Help     string   `json:"help"`
	Type     string   `json:"type"` // text, password, checkbox, select, number, info
	Advanced bool     `json:"advanced"`
	Secret   bool     `json:"secret"`
	Value    any      `json:"value"`
	Options  []Option `json:"options"`
}

// Definition is a kind of tracker that Prowlarr knows.
type Definition struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Privacy     string   `json:"privacy"`
	Language    string   `json:"language"`
	Description string   `json:"description"`
	URLs        []string `json:"urls"`
}

// schema is one definition with Prowlarr's whole record, kept as text because
// there are hundreds.
type schema struct {
	Definition
	fixed bool // the address must be one of URLs
	raw   json.RawMessage
}

const (
	schemaAge = 10 * time.Minute
	// Prowlarr 3.1 sends about 700 definitions. The largest one seen in the tests
	// has 0.2 MB and 7600 values. Each one is kept as text, and one at a time becomes more than that.
	maxSchema           = 32 << 20
	maxDefinitions      = 4000
	maxDefinition       = 1 << 20
	maxDefinitionValues = 50_000
	// Names, descriptions and addresses of all of them together. Prowlarr 3.1 has less than 0.1 MB.
	maxKept = 2 << 20
)

// schemaCache keeps the list of one Prowlarr. Prowlarr asks its own site each
// time it makes the list, and the list has several megabytes.
type schemaCache struct {
	turn chan struct{} // like a lock, but waiting for it can be given up
	key  [32]byte
	at   time.Time
	list []schema
}

var schemas = schemaCache{turn: make(chan struct{}, 1)}

func (c *schemaCache) forget() {
	c.turn <- struct{}{}
	c.list = nil
	<-c.turn
}

func (c *schemaCache) get(ctx context.Context, cfg Config) ([]schema, error) {
	select {
	case c.turn <- struct{}{}:
		defer func() { <-c.turn }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	key := sha256.Sum256([]byte(cfg.Prowlarr.URL + "\n" + cfg.Prowlarr.Key))
	if c.list != nil && c.key == key && time.Since(c.at) < schemaAge {
		return c.list, nil
	}
	if cfg.Prowlarr.URL == "" {
		return nil, errNoProwlarr
	}
	p := cfg.prowlarr()
	b, err := p.send(ctx, "GET", pIndexer+"/schema", nil, maxSchema)
	if err != nil {
		return nil, err
	}
	raw, err := p.records(b)
	if err != nil {
		return nil, err
	}
	list, err := parseSchemas(raw)
	if err != nil {
		return nil, err
	}
	c.list, c.key, c.at = list, key, time.Now()
	return list, nil
}

// records splits a list. What is far too large for one tracker is left out.
func (c client) records(b []byte) ([]json.RawMessage, error) {
	d := json.NewDecoder(bytes.NewReader(b))
	if t, err := d.Token(); err != nil || t != json.Delim('[') {
		return nil, c.unreadable()
	}
	var out []json.RawMessage
	for n := 0; d.More(); n++ {
		if n == maxDefinitions {
			return nil, c.tooLarge()
		}
		var r json.RawMessage
		if d.Decode(&r) != nil {
			return nil, c.unreadable()
		}
		if len(r) <= maxDefinition && values(r) <= maxDefinitionValues {
			out = append(out, r)
		}
	}
	return out, nil
}

// parseSchemas keeps torrent trackers that are not public. Torznab is left out:
// if an app is connected, Prowlarr asks such a tracker what it has at the moment
// it is added, even if it is off.
func parseSchemas(raw []json.RawMessage) ([]schema, error) {
	out := []schema{}
	count := map[string]int{}
	kept := 0
	for _, b := range raw {
		var o struct {
			Definition  string   `json:"definitionName"`
			Kind        string   `json:"implementation"`
			Name        string   `json:"name"`
			Protocol    string   `json:"protocol"`
			Privacy     string   `json:"privacy"`
			Language    string   `json:"language"`
			Description string   `json:"description"`
			URLs        []string `json:"indexerUrls"`
			Fields      []struct {
				Name, Type string
			} `json:"fields"`
		}
		if json.Unmarshal(b, &o) != nil {
			return nil, errors.New("Prowlarr sent an answer TIM cannot read. Check its address")
		}
		if o.Kind == "Torznab" || o.Protocol != "torrent" || o.Privacy != "private" && o.Privacy != "semiPrivate" || o.Name == "" {
			continue
		}
		s := schema{Definition: Definition{ID: o.Definition, Name: clip(plain(o.Name), maxText), Privacy: o.Privacy, Language: clip(o.Language, 40),
			Description: clip(plain(o.Description), 2*maxText), URLs: []string{}}, raw: b}
		for _, u := range o.URLs {
			if u = strings.TrimSpace(u); webRe.MatchString(u) && len(u) <= maxText && len(s.URLs) < maxURLs {
				s.URLs = append(s.URLs, u)
				kept += len(u)
			}
		}
		if kept += len(s.ID) + len(s.Name) + len(s.Language) + len(s.Description); kept > maxKept {
			return nil, client{name: "Prowlarr"}.tooLarge()
		}
		for _, f := range o.Fields {
			s.fixed = s.fixed || f.Name == "baseUrl" && f.Type == "select"
		}
		count[o.Definition]++
		out = append(out, s)
	}
	for i := range out {
		s := &out[i]
		// An id has to be unique and to fit into a web address.
		if count[s.ID] > 1 || !idRe.MatchString(s.ID) {
			h := sha256.Sum256([]byte(s.ID + "\n" + s.Name))
			s.ID = strings.Trim(oddIDRe.ReplaceAllString(clip(s.ID, 80), "-"), "-.") + "-" + hex.EncodeToString(h[:4])
		}
	}
	slices.SortStableFunc(out, func(a, b schema) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	return out, nil
}

var (
	// webRe leaves out odd addresses. No tracker has one, and each < takes six bytes as JSON.
	webRe   = regexp.MustCompile(`(?i)^https?://[!#$%'-;=?-\[\]^_a-z~]+$`)
	idRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)
	oddIDRe = regexp.MustCompile(`[^A-Za-z0-9_-]+`)
	tagRe   = regexp.MustCompile(`<[^<>]*>`)
	breakRe = regexp.MustCompile(`(?i)<(br|li|/p|/ol|/ul)\b[^<>]*>`)
	spaceRe = regexp.MustCompile(`[ \t]+`)
	linesRe = regexp.MustCompile(`\s*\n\s*`)
)

// plain removes the HTML that some texts in the definitions hold.
func plain(s string) string {
	if len(s) > 4<<10 {
		s = strings.ToValidUTF8(s[:4<<10], "")
	}
	s = html.UnescapeString(tagRe.ReplaceAllString(breakRe.ReplaceAllString(s, "\n"), ""))
	return strings.TrimSpace(linesRe.ReplaceAllString(spaceRe.ReplaceAllString(s, " "), "\n"))
}

// Definitions are the private and semi-private torrent trackers Prowlarr knows.
func Definitions(ctx context.Context, cfg Config) ([]Definition, error) {
	l, err := schemas.get(ctx, cfg)
	out := []Definition{}
	for _, s := range l {
		out = append(out, s.copy())
	}
	return out, err
}

func (s schema) copy() Definition {
	d := s.Definition
	d.URLs = slices.Clone(d.URLs)
	return d
}

func definition(ctx context.Context, cfg Config, id string) (*schema, error) {
	l, err := schemas.get(ctx, cfg)
	if err != nil {
		return nil, err
	}
	for i := range l {
		if l[i].ID == id {
			return &l[i], nil
		}
	}
	return nil, userErr("Prowlarr does not know this kind of tracker.")
}

// DefinitionFields is what to fill in for one kind of tracker.
func DefinitionFields(ctx context.Context, cfg Config, id string) (Definition, []Field, error) {
	s, err := definition(ctx, cfg, id)
	if err != nil {
		return Definition{}, nil, err
	}
	ix, err := s.record()
	if err != nil {
		return Definition{}, nil, err
	}
	return s.copy(), s.fields(ix), nil
}

func (s *schema) record() (ix obj, err error) {
	d := json.NewDecoder(bytes.NewReader(s.raw))
	d.UseNumber() // numbers are passed on as they are
	err = d.Decode(&ix)
	return ix, err
}

var secretRe = regexp.MustCompile(`(?i)pass|cookie|key|token|secret|pin$|2fa|twofactor|auth|mamid|^pid$|session`)

const maxURLs = 50 // addresses of one tracker

const captchaNote = "This tracker shows a picture puzzle when you log in. TIM cannot show it. If this tracker cannot be turned on, use a cookie or API key if it offers one."

// fields are the ones a person may set. The address is not among them: it is
// checked on its own.
func (s *schema) fields(ix obj) []Field {
	list, _ := ix["fields"].([]any)
	var first, last []Field
	for _, x := range list {
		m, _ := x.(map[string]any)
		f := obj(m)
		name, kind := f.str("name"), f.str("type")
		if h := f.str("hidden"); name == "" || name == "baseUrl" || name == "definitionFile" || h != "" && h != "visible" {
			continue
		}
		out := Field{Name: name, Label: plain(f.str("label")), Advanced: f.flag("advanced"), Value: f["value"], Options: []Option{}}
		if out.Label == "" {
			out.Label = name
		}
		help := []string{}
		for _, h := range []string{plain(f.str("helpText")), plain(f.str("helpTextWarning"))} {
			if h != "" {
				help = append(help, h)
			}
		}
		if u := f.str("unit"); u != "" {
			help = append(help, "Unit: "+plain(u)+".")
		}
		out.Help = strings.Join(help, " ")
		switch {
		case kind == "info":
			out.Type = "info"
			t, _ := out.Value.(string)
			out.Value = plain(t)
		case kind == "cardigannCaptcha":
			out.Type, out.Label, out.Value = "info", "Picture puzzle", captchaNote
		case kind == "checkbox":
			out.Type = "checkbox"
			out.Value = out.Value == true
		case kind == "number":
			out.Type = "number"
		case kind == "select":
			out.Type = "select"
			opts, _ := f["selectOptions"].([]any)
			for _, o := range opts {
				if m, ok := o.(map[string]any); ok {
					n, _ := m["name"].(string)
					out.Options = append(out.Options, Option{m["value"], plain(n)})
				}
			}
			// A list of choices that only the tracker knows, or several choices
			// at once, stay as Prowlarr has them.
			if _, several := out.Value.([]any); several || len(out.Options) == 0 {
				continue
			}
		default:
			out.Type = "text"
			p := f.str("privacy")
			out.Secret = kind == "password" || p == "password" || p == "apiKey" || secretRe.MatchString(name)
			if t, ok := out.Value.(string); ok {
				out.Value = t
			} else {
				out.Value = ""
			}
			if out.Secret {
				out.Type, out.Value = "password", nil
			}
		}
		// Prowlarr's own limits come after what the tracker needs.
		if strings.Contains(name, "aseSettings.") {
			out.Advanced = true
			last = append(last, out)
		} else {
			first = append(first, out)
		}
	}
	return append(append([]Field{}, first...), last...)
}
