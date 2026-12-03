package helper

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha512"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

// qbitForced are the settings every silo gets. They are rewritten before each
// start, so a change made inside qBittorrent does not survive.
func qbitForced(user, hash, savePath string) map[string]map[string]string {
	return map[string]map[string]string{
		"BitTorrent": {
			`Session\DHTEnabled`: "false", `Session\LSDEnabled`: "false", `Session\PeXEnabled`: "false",
			`Session\Interface`: "tun0", `Session\InterfaceName`: "tun0", `Session\InterfaceAddress`: "",
			`Session\ProxyType`: "None", `Session\AnonymousModeEnabled`: "false",
			`Session\DefaultSavePath`: savePath, `Session\TempPathEnabled`: "false",
			`Session\AddTrackersEnabled`: "false", `Session\AddTrackersFromURLEnabled`: "false",
			`Session\ReannounceWhenAddressChanged`: "false",
		},
		"Network": {"PortForwardingEnabled": "false", `Proxy\Type`: "None",
			`Proxy\Profiles\BitTorrent`: "false", `Proxy\Profiles\Misc`: "false", `Proxy\Profiles\RSS`: "false"},
		"LegalNotice": {"Accepted": "true"},
		"AutoRun":     {"enabled": "false", "program": "", `OnTorrentAdded\Enabled`: "false", `OnTorrentAdded\Program`: ""},
		"RSS":         {`Session\EnableProcessing`: "false", `AutoDownloader\EnableProcessing`: "false"},
		"Preferences": {
			`WebUI\Username`: user, `WebUI\Password_PBKDF2`: hash, `WebUI\Port`: "8080", `WebUI\Address`: "*",
			`WebUI\LocalHostAuth`: "true", `WebUI\AuthSubnetWhitelistEnabled`: "false", `WebUI\UseUPnP`: "false",
			`WebUI\HostHeaderValidation`: "false", `WebUI\HTTPS\Enabled`: "false", `DynDNS\Enabled`: "false",
			`WebUI\MaxAuthenticationFailCount`: "0",
			// At its first start it would download a country list from db-ip.com.
			`Connection\ResolvePeerCountries`: "false", `Connection\ResolvePeerHostNames`: "false",
		},
	}
}

func qbitHash(pass string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	k, err := pbkdf2.Key(sha512.New, pass, salt, 100000, 64)
	if err != nil {
		return "", err
	}
	e := base64.StdEncoding
	return `"@ByteArray(` + e.EncodeToString(salt) + ":" + e.EncodeToString(k) + `)"`, nil
}

// mergeINI sets keys in an ini file while keeping everything else.
func mergeINI(old string, forced map[string]map[string]string) string {
	left := map[string]map[string]string{}
	for s, kv := range forced {
		left[s] = map[string]string{}
		for k, v := range kv {
			left[s][k] = v
		}
	}
	var out []string
	sec := ""
	flush := func() {
		ks := make([]string, 0)
		for k := range left[sec] {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		for _, k := range ks {
			out = append(out, k+"="+left[sec][k])
		}
		delete(left, sec)
	}
	for _, line := range strings.Split(old, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]") {
			flush()
			sec = t[1 : len(t)-1]
			out = append(out, t)
			continue
		}
		if t == "" {
			continue
		}
		k, _, ok := strings.Cut(t, "=")
		if _, forcedKey := forced[sec][k]; ok && forcedKey {
			if v, pending := left[sec][k]; pending {
				out = append(out, k+"="+v)
				delete(left[sec], k)
			}
			continue
		}
		out = append(out, t)
	}
	flush()
	ss := make([]string, 0)
	for s := range left {
		ss = append(ss, s)
	}
	sort.Strings(ss)
	for _, s := range ss {
		sec = s
		out = append(out, "["+s+"]")
		flush()
	}
	return strings.Join(out, "\n") + "\n"
}

// keepSections are the only parts of an old settings file that are carried over.
var keepSections = map[string]bool{"Application": true, "AutoRun": true, "BitTorrent": true, "Core": true, "LegalNotice": true, "Meta": true, "Network": true, "Preferences": true, "RSS": true}

// dropOddSections removes sections whose name is not spelled exactly, so that a
// lookalike cannot override a forced setting.
func dropOddSections(old string) string {
	var out []string
	keep := false
	for _, line := range strings.Split(old, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "[") {
			keep = strings.HasSuffix(t, "]") && keepSections[t[1:len(t)-1]]
		}
		if keep {
			out = append(out, t)
		}
	}
	return strings.Join(out, "\n")
}

// writeQbitConf runs as root in a folder the torrent client can write to, so
// nothing in there is trusted: no links are followed, and only a plain file of
// the client's own user is read.
func writeQbitConf(dir string, uid, gid int, user, pass, savePath string) error {
	if err := mkdirOwned(filepath.Join(dir, "qBittorrent"), uid, gid); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	const name = "qBittorrent/qBittorrent.conf"
	old, err := readOwn(root, name, uid)
	if err != nil {
		return err
	}
	h, err := qbitHash(pass)
	if err != nil {
		return err
	}
	return writeIn(root, name, mergeINI(dropOddSections(old), qbitForced(user, h, savePath)), 0o600, uid, gid)
}

// readOwn returns "" for anything that is not a plain file owned by uid.
func readOwn(root *os.Root, name string, uid int) (string, error) {
	// Non-blocking: opening a planted pipe must not hang the helper.
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", nil
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || !fi.Mode().IsRegular() || int(st.Uid) != uid || st.Nlink != 1 || fi.Size() > 1<<20 {
		return "", nil
	}
	b, err := io.ReadAll(io.LimitReader(f, 1<<20))
	return string(b), err
}

func writeIn(root *os.Root, name, content string, mode os.FileMode, uid, gid int) error {
	tmp := fmt.Sprintf("%s.tim%d", name, time.Now().UnixNano())
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	if _, err = f.WriteString(content); err == nil {
		err = f.Chown(uid, gid)
	}
	if err == nil {
		err = f.Chmod(mode)
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err == nil {
		err = root.Rename(tmp, name)
	}
	if err != nil {
		root.Remove(tmp)
	}
	return err
}

// mkdirOwned makes the last folder for uid. Its parents stay root's, so a
// container cannot swap the folder for a link.
func mkdirOwned(d string, uid, gid int) error {
	if fi, err := os.Lstat(d); err == nil {
		if !fi.IsDir() {
			return &os.PathError{Op: "mkdir", Path: d, Err: os.ErrExist} // never follow a link
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(d), 0o755); err != nil {
		return err
	}
	if err := os.Mkdir(d, 0o755); err != nil && !os.IsExist(err) {
		return err
	}
	return os.Lchown(d, uid, gid)
}

// writeOwned replaces f. Its folder must not be writable by any container.
func writeOwned(f, content string, mode os.FileMode, uid, gid int) error {
	if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(filepath.Dir(f))
	if err != nil {
		return err
	}
	defer root.Close()
	return writeIn(root, filepath.Base(f), content, mode, uid, gid)
}

func isDir(d string) bool { fi, err := os.Stat(d); return err == nil && fi.IsDir() }
