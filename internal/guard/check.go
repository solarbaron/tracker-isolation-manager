// Package guard stands between everything that can add a torrent (Sonarr,
// cross-seed, the web page, the silo browser) and the silo's qBittorrent.
package guard

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"tim/internal/bencode"
	"tim/internal/spec"
)

var ErrRefused = errors.New("refused")

func refuse(f string, a ...any) error { return fmt.Errorf("%w: %s", ErrRefused, fmt.Sprintf(f, a...)) }

// MaxTorrent is the largest torrent file that is accepted.
const MaxTorrent = 12 << 20

// trackerRe is far stricter than a URL parser. Two parsers can disagree about
// logins, percent codes, brackets, backslashes or foreign letters in the host.
// An address made only of these parts means the same thing to every parser.
var (
	trackerRe = regexp.MustCompile(`^(http|https|udp)://([A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+)(?::([0-9]{1,5}))?(/[!-~]*)?$`)
	schemeRe  = regexp.MustCompile(`^(http|https|udp)://`)
)

// CheckTrackerURL accepts a tracker address only if it belongs to the silo.
// Errors name the host only: the full address holds the passkey.
func CheckTrackerURL(raw string, domains []string) error {
	if len(raw) > 2048 {
		return refuse("a tracker address is too long")
	}
	if !schemeRe.MatchString(raw) {
		return refuse("a tracker address is not http, https or udp")
	}
	m := trackerRe.FindStringSubmatch(raw)
	if m == nil || strings.ContainsAny(m[4], `\#`) {
		return refuse("a tracker address is written in an unusual way")
	}
	if m[3] != "" {
		if p, _ := strconv.Atoi(m[3]); p < 1 || p > 65535 {
			return refuse("a tracker address has an impossible port")
		}
	}
	if !spec.HostAllowed(m[2], domains) {
		return refuse("tracker %s does not belong to this silo", maskHost(m[2]))
	}
	return nil
}

// maskHost hides parts of a host name that look like a passkey. Some trackers
// put it there.
func maskHost(h string) string {
	l := strings.Split(strings.ToLower(h), ".")
	for i, p := range l {
		if len(p) >= 16 && strings.ContainsAny(p, "0123456789") {
			l[i] = "***"
		}
	}
	return strings.Join(l, ".")
}

// CheckTorrent is the torrent guard.
func CheckTorrent(data []byte, domains []string) (*bencode.Torrent, error) {
	// The strict scan comes first: it bounds the work of the parser after it.
	if _, err := scanTorrent(data); err != nil {
		return nil, err
	}
	t, err := bencode.ParseTorrent(data)
	if err != nil {
		return nil, refuse("%v", err)
	}
	if len(t.Trackers) == 0 {
		return t, refuse("it lists no tracker")
	}
	for _, tr := range t.Trackers {
		if err := CheckTrackerURL(tr, domains); err != nil {
			return t, err
		}
	}
	if t.Nodes {
		return t, refuse("it carries DHT nodes")
	}
	if t.WebSeeds {
		return t, refuse("it carries web seeds, which could point anywhere")
	}
	if !t.Private {
		return t, refuse("it is not marked private")
	}
	return t, nil
}
