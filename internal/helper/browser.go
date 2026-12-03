package helper

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"tim/internal/gate"
	"tim/internal/spec"
)

func (h *Helper) browserStart(ctx context.Context, s *spec.Silo) error {
	st := h.silo(s.Slug)
	st.Lock()
	defer st.Unlock()
	conf, err := h.dir(s, "browser")
	if err != nil {
		return err
	}
	pol := filepath.Join(h.cfg.State, s.Slug, "firefox-policies.json")
	text := firefoxPolicies(s.Lang)
	if err := writeOwned(pol, text, 0o644, 0, 0); err != nil {
		return err
	}
	if _, err := h.ensure(ctx, s.BrowserName(), h.browserConfig(s, conf, pol, text)); err != nil {
		return err
	}
	return h.d.Start(ctx, s.BrowserName())
}

func (h *Helper) browserConfig(s *spec.Silo, conf, pol, polText string) m {
	lang := s.Lang
	if lang == "" {
		lang = "en_US"
	}
	if !strings.Contains(lang, ".") {
		lang += ".UTF-8"
	}
	lb := labels(s)
	// Part of the settings hash only: new policies mean a new container.
	sum := sha256.Sum256([]byte(polText))
	lb["tim.policies"] = hex.EncodeToString(sum[:8])
	return m{
		"Image": h.cfg.Images["browser"], "Labels": lb, "Hostname": "pc",
		"Env": []string{fmt.Sprintf("USER_ID=%d", h.cfg.UID), fmt.Sprintf("GROUP_ID=%d", h.cfg.GID), "TZ=" + orUTC(s.Timezone), "LANG=" + lang,
			"DISPLAY_WIDTH=1920", "DISPLAY_HEIGHT=1080", "KEEP_APP_RUNNING=1", "DARK_MODE=0", "FF_OPEN_URL=https://" + s.Domains[0],
			// Spelled out, so that a newer image cannot switch them on by default.
			"VNC_LISTENING_PORT=-1", "WEB_LISTENING_PORT=5800", "WEB_FILE_MANAGER=0", "WEB_TERMINAL=0", "WEB_NOTIFICATION=0",
			"WEB_AUDIO=0", "WEB_MICROPHONE=0", "INSTALL_PACKAGES=", "FF_CUSTOM_ARGS=",
			// Would copy the person's clipboard into every silo they look at.
			"WEB_HOST_CLIPBOARD_SYNC=0"},
		"HostConfig": m{"NetworkMode": s.LinkNet(), "Binds": []string{conf + ":/config", pol + ":/etc/firefox/policies/policies.json:ro"},
			// No name server: the browser must ask the gate for everything.
			"Dns": []string{"127.0.0.1"}, "DnsSearch": noSearch, "RestartPolicy": m{"Name": "no"}, "LogConfig": logLimit, "ShmSize": 512 << 20,
			"Sysctls": m{"net.ipv6.conf.all.disable_ipv6": "1"},
			// The image sets up its user as root and then drops to it. NET_BIND_SERVICE is
			// stamped on its nginx file, which the kernel refuses to run without it.
			"CapDrop": []string{"ALL"}, "CapAdd": []string{"CHOWN", "SETUID", "SETGID", "DAC_OVERRIDE", "FOWNER", "KILL", "NET_BIND_SERVICE"},
			"SecurityOpt": []string{"no-new-privileges"}, "PidsLimit": 1500, "Memory": 4 << 30},
		"NetworkingConfig": m{"EndpointsConfig": m{s.LinkNet(): m{"Aliases": []string{"browser", s.BrowserName()}}}},
	}
}

// acceptLanguages is what a stock Firefox of that language sends.
func acceptLanguages(lang string) string {
	lang, _, _ = strings.Cut(lang, ".")
	base, region, _ := strings.Cut(lang, "_")
	switch {
	case base == "" || lang == "en_US" || lang == "en":
		return "en-US, en"
	case base == "en":
		return "en-" + region + ", en"
	// These ship under the bare language, whatever the country.
	case base == "de" || base == "nl" || base == "pl" || base == "ja" || region == "":
		return base + ", en-US, en"
	case base == "fr":
		return "fr, fr-FR, en-US, en"
	}
	return base + "-" + region + ", " + base + ", en-US, en"
}

// firefoxPolicies keeps Firefox an ordinary one to look at, but one that only
// knows the gate. The network is what stops leaks; this keeps it quiet.
func firefoxPolicies(lang string) string {
	lock := func(v any) m { return m{"Value": v, "Status": "locked"} }
	no := m{"BlockNewRequests": true, "Locked": true}
	b, _ := json.MarshalIndent(m{"policies": m{
		"Proxy":            m{"Mode": "manual", "Locked": true, "HTTPProxy": "gate:" + gate.PortBrowse, "UseHTTPProxyForAllProtocols": true, "Passthrough": "", "UseProxyForDNS": true},
		"DNSOverHTTPS":     m{"Enabled": false, "Locked": true},
		"HttpsOnlyMode":    "force_enabled",
		"DisableTelemetry": true, "DisableFirefoxStudies": true, "DisableFirefoxAccounts": true, "DisableRemoteImprovements": true, "DisableFeedbackCommands": true,
		"DisableAppUpdate": true, "DisableSystemAddonUpdate": true, "ExtensionUpdate": false,
		"DontCheckDefaultBrowser": true, "NoDefaultBookmarks": true, "CaptivePortal": false, "NetworkPrediction": false,
		"OverrideFirstRunPage": "", "OverridePostUpdatePage": "", "SkipTermsOfUse": true, "SearchSuggestEnabled": false, "NewTabPage": false,
		"FirefoxSuggest": m{"WebSuggestions": false, "SponsoredSuggestions": false, "ImproveSuggest": false, "Locked": true},
		"FirefoxHome":    m{"Search": false, "TopSites": false, "SponsoredTopSites": false, "Highlights": false, "Stories": false, "SponsoredStories": false, "Locked": true},
		"UserMessaging":  m{"ExtensionRecommendations": false, "FeatureRecommendations": false, "UrlbarInterventions": false, "SkipOnboarding": true, "MoreFromMozilla": false, "Locked": true},
		"GenerativeAI":   m{"Enabled": false, "Locked": true}, "TranslateEnabled": false,
		// Mozilla's own proxy, which would be a second way out.
		"IPProtectionAvailable": false,
		// An add-on may answer "go direct" for a request, past the locked proxy.
		"ExtensionSettings": m{"*": m{"installation_mode": "blocked"}},
		"BlockAboutConfig":  true, "BlockAboutProfiles": true,
		"Permissions":       m{"Camera": no, "Microphone": no, "Location": no, "Notifications": no},
		"DownloadDirectory": "/config/downloads",
		"Preferences": m{
			"intl.accept_languages":        lock(acceptLanguages(lang)),
			"media.peerconnection.enabled": lock(false), "media.gmp-manager.updateEnabled": lock(false),
			"network.proxy.allow_hijacking_localhost": lock(true), "network.proxy.failover_direct": lock(false), "network.proxy.allow_bypass": lock(false),
			"network.http.http3.enable": lock(false), "network.connectivity-service.enabled": lock(false),
			"dom.security.https_only_mode_send_http_background_request": lock(false),
			"dom.push.connection.enabled":                               lock(false),
			"geo.provider.network.url":                                  lock(""),
			"browser.region.network.url":                                lock(""), "browser.region.update.enabled": lock(false),
			"browser.safebrowsing.downloads.remote.enabled": lock(false), "browser.search.update": lock(false), "browser.topsites.contile.enabled": lock(false),
			"extensions.getAddons.cache.enabled": lock(false),
		},
	}}, "", "  ")
	return string(b)
}

const (
	maxDownload      = 10 << 20
	maxDownloads     = 50       // files per call
	maxDownloadTotal = 20 << 20 // bytes per call
)

// Download is one .torrent file a person saved in a silo's browser. Data is
// base64 in JSON.
type Download struct {
	Name string `json:"name"`
	Data []byte `json:"data"`
}

// takeDownloads returns the .torrent files in a silo's download folder and
// removes them. Everything below the mounted folder belongs to the browser,
// which may be hostile: we walk it by handle, follow no links, and never wait
// on anything that is not a plain file. What does not fit stays for next time.
func (h *Helper) takeDownloads(slug string) ([]Download, error) {
	if !spec.ValidSlug(slug) {
		return nil, errors.New("unknown silo")
	}
	const dirFlags = syscall.O_RDONLY | syscall.O_DIRECTORY | syscall.O_NOFOLLOW | syscall.O_CLOEXEC
	top, err := syscall.Open(filepath.Join(h.cfg.State, slug, "browser"), dirFlags, 0)
	if err == syscall.ENOENT {
		return nil, nil // never started
	}
	if err != nil {
		return nil, errors.New("the download folder cannot be opened")
	}
	defer syscall.Close(top)
	fd, err := syscall.Openat(top, "downloads", dirFlags, 0)
	if err == syscall.ENOENT {
		return nil, nil
	}
	if err != nil {
		return nil, errors.New("the download folder cannot be opened")
	}
	dir := os.NewFile(uintptr(fd), "downloads")
	defer dir.Close()
	var out []Download
	total := 0
	for seen := 0; seen < 5000 && len(out) < maxDownloads; {
		names, err := dir.Readdirnames(500)
		for _, n := range names {
			if len(out) >= maxDownloads || total >= maxDownloadTotal {
				break
			}
			if !strings.EqualFold(filepath.Ext(n), ".torrent") {
				continue
			}
			data := readPlain(fd, n, maxDownloadTotal-total)
			if data == nil || syscall.Unlinkat(fd, n) != nil {
				continue // what stays would be handed out again and again
			}
			total += len(data)
			out = append(out, Download{cleanName(n), data})
		}
		seen += len(names)
		if err != nil {
			break
		}
	}
	return out, nil
}

// readPlain reads a regular file of 1 byte to 10 MB, or returns nil.
func readPlain(dir int, name string, room int) []byte {
	// O_NONBLOCK: opening a fifo must not hang. O_NOFOLLOW: no links.
	fd, err := syscall.Openat(dir, name, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_NOCTTY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil
	}
	f := os.NewFile(uintptr(fd), "download")
	defer f.Close()
	var st syscall.Stat_t
	// A second name means another file in the folder is being passed off as a download.
	if syscall.Fstat(fd, &st) != nil || st.Mode&syscall.S_IFMT != syscall.S_IFREG || st.Nlink != 1 {
		return nil
	}
	limit := int64(min(maxDownload, room))
	// Empty: Firefox holds the name while it is still downloading.
	if st.Size < 1 || st.Size > limit {
		return nil
	}
	// The file may grow while we read.
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(data) == 0 || int64(len(data)) > limit {
		return nil
	}
	return data
}

func cleanName(n string) string {
	n = strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f || r == '/' || r == '\\' || r == '�' {
			return '_'
		}
		return r
	}, n)
	return n
}
