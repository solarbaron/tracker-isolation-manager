// Package core holds the types and interfaces shared by the controller's parts.
// See docs/CONTRACT.md.
package core

import (
	"context"
	"errors"
	"time"

	"tim/internal/helper"
	"tim/internal/spec"
)

var ErrNotFound = errors.New("not found")

// Silo is one tracker account. Spec.Slug is its identity and never changes.
type Silo struct {
	Spec    spec.Silo `json:"spec"`
	Name    string    `json:"name"`
	Enabled bool      `json:"enabled"` // the person wants it running
	// ArrPass is the password Sonarr, Radarr, Lidarr and cross-seed use at the
	// torrent guard (user name: the slug).
	ArrPass string `json:"arr_pass"`
	// ProxyPass is the password Prowlarr uses at the proxy mux (user: the slug).
	ProxyPass string    `json:"proxy_pass"`
	Indexers  []int     `json:"indexers"` // Prowlarr indexer ids of this tracker
	Rules     Rules     `json:"rules"`
	Cross     Cross     `json:"cross"`
	Limits    Limits    `json:"limits"`
	CreatedAt time.Time `json:"created_at"`
	// Pinned addresses. Once set, a different address locks the silo.
	PinnedWebIP string `json:"pinned_web_ip"`
}

type Rules struct {
	VPNAllowed       string     `json:"vpn_allowed"`        // yes, no, unknown
	WebVPNAllowed    string     `json:"web_vpn_allowed"`    // yes, no, unknown
	CrossSeedAllowed string     `json:"cross_seed_allowed"` // yes, no, unknown
	MinSeedHours     int        `json:"min_seed_hours"`
	MinRatio         float64    `json:"min_ratio"`
	LoginEveryDays   int        `json:"login_every_days"`
	LastLogin        *time.Time `json:"last_login"`
	ProxyExpires     *time.Time `json:"proxy_expires"`
	AllowedClients   string     `json:"allowed_clients"`
	Notes            string     `json:"notes"`
}

// Limits are the torrent client's speed limits in KiB per second. 0 = none.
type Limits struct {
	Down int64 `json:"down_kib"`
	Up   int64 `json:"up_kib"`
}

// MaxLimit is the highest limit qBittorrent can hold (about 17 Gbit/s).
const MaxLimit = 2_097_151

type Cross struct {
	Share     bool                `json:"share"`     // other silos may use its finished files
	Receive   bool                `json:"receive"`   // it may get matches
	LinkType  string              `json:"link_type"` // hardlink or reflink
	Match     string              `json:"match"`     // strict or flexible
	DelaySecs int                 `json:"delay_secs"`
	Limit     int                 `json:"limit"` // searches per run
	Library   map[string][]string `json:"library"`
	APIKey    string              `json:"api_key"`
}

type Event struct {
	ID    int64     `json:"id"`
	At    time.Time `json:"at"`
	Slug  string    `json:"slug"`
	Level string    `json:"level"` // info, warn, alarm
	Text  string    `json:"text"`
}

type Store interface {
	ListSilos(ctx context.Context) ([]Silo, error)
	GetSilo(ctx context.Context, slug string) (*Silo, error) // ErrNotFound
	PutSilo(ctx context.Context, s *Silo) error              // insert or replace
	DeleteSilo(ctx context.Context, slug string) error
	// Settings are JSON values, always encrypted at rest. ok=false if unset.
	GetSetting(ctx context.Context, key string, out any) (ok bool, err error)
	PutSetting(ctx context.Context, key string, v any) error
	AddEvent(ctx context.Context, slug, level, text string) error
	ListEvents(ctx context.Context, slug string, limit int) ([]Event, error) // slug "" = all, newest first
}

// Auth guards the web page. One user.
type Auth interface {
	SetUp(ctx context.Context) (bool, error)                   // has a password been chosen?
	ChoosePassword(ctx context.Context, password string) error // only when not set up
	ChangePassword(ctx context.Context, old, new string) error // ends other sessions
	// Login returns a session token. code is the 6-digit 2FA code, "" if off.
	Login(ctx context.Context, ip, password, code string) (token string, err error)
	Valid(ctx context.Context, token string) bool
	Logout(ctx context.Context, token string) error
	TOTPEnabled(ctx context.Context) (bool, error)
	TOTPStart(ctx context.Context) (secret, otpauthURL string, err error) // not active until confirmed
	TOTPConfirm(ctx context.Context, code string) error
	TOTPDisable(ctx context.Context, password, code string) error
}

var (
	ErrBadLogin = errors.New("wrong password or code")
	ErrTooMany  = errors.New("too many attempts, wait a few minutes")
	ErrNeedCode = errors.New("code required")
)

type Phase string

const (
	Stopped  Phase = "stopped"
	Starting Phase = "starting"
	Checking Phase = "checking"
	Running  Phase = "running"
	Blocked  Phase = "blocked" // a safety check failed, torrents are stopped
	Failed   Phase = "failed"  // something broke that is not a safety problem
)

type Check struct {
	Name   string    `json:"name"` // torrent_ip, web_ip, not_home, unique_ip, pinned_ip, settings
	OK     bool      `json:"ok"`
	Detail string    `json:"detail"`
	At     time.Time `json:"at"`
}

type PlugTest struct {
	At      time.Time `json:"at"`
	OK      bool      `json:"ok"`
	Details []Check   `json:"details"`
}

type State struct {
	Slug      string                      `json:"slug"`
	Phase     Phase                       `json:"phase"`
	Reason    string                      `json:"reason"`
	Parts     map[string]helper.PartState `json:"parts"`
	TorrentIP string                      `json:"torrent_ip"`
	WebIP     string                      `json:"web_ip"`
	Port      int                         `json:"port"` // forwarded port, 0 if none
	Checks    []Check                     `json:"checks"`
	PlugTest  *PlugTest                   `json:"plug_test"`
	Torrents  int                         `json:"torrents"`
	DownSpeed int64                       `json:"down_speed"`
	UpSpeed   int64                       `json:"up_speed"`
	Ratio     float64                     `json:"ratio"` // all-time, from qBittorrent
	FreeSpace map[string]int64            `json:"free_space"`
}

// Manager owns every silo's life cycle.
type Manager interface {
	State(slug string) (State, bool)
	States() []State
	Start(ctx context.Context, slug string) error // returns at once; watch State
	Stop(ctx context.Context, slug string) error
	StopAll(ctx context.Context) error
	Apply(ctx context.Context, slug string) error // settings changed: re-apply if enabled
	Delete(ctx context.Context, slug string) error
	BrowserStart(ctx context.Context, slug string) error
	BrowserStop(ctx context.Context, slug string) error
	PlugTest(ctx context.Context, slug string) (PlugTest, error)
	CheckNow(ctx context.Context, slug string) error
	AcceptAddress(ctx context.Context, slug string) error // pin the current web address
	Logs(ctx context.Context, slug, part string) (string, error)
}

// Helper is the client side of the privileged helper.
type Helper interface {
	Call(ctx context.Context, action string, req helper.Request) (*helper.Response, error)
}

// Torrent is one row in the web page's torrent list.
type Torrent struct {
	Hash      string  `json:"hash"`
	Name      string  `json:"name"`
	Size      int64   `json:"size"`
	Progress  float64 `json:"progress"`
	State     string  `json:"state"`
	Ratio     float64 `json:"ratio"`
	UpSpeed   int64   `json:"up_speed"`
	DownSpeed int64   `json:"down_speed"`
	Category  string  `json:"category"`
	AddedOn   int64   `json:"added_on"`
	SeedTime  int64   `json:"seed_time"` // seconds
	SavePath  string  `json:"save_path"`
	// OwesSeed is true while the silo's rules are not met yet.
	OwesSeed bool `json:"owes_seed"`
}
