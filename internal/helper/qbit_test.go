package helper

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A hacked torrent client owns its settings folder. None of its tricks may make
// the helper read another file, write elsewhere, or hang.
func TestHostileConfigFolder(t *testing.T) {
	uid, gid := os.Getuid(), os.Getgid()
	secret := filepath.Join(t.TempDir(), "secret")
	os.WriteFile(secret, []byte("[BitTorrent]\nTOPSECRET=1\n"), 0o600)
	setups := map[string]func(d, f string){
		"link":          func(d, f string) { os.Symlink(secret, f) },
		"hard link":     func(d, f string) { os.Link(secret, f) },
		"pipe":          func(d, f string) { syscall.Mkfifo(f, 0o600) },
		"device link":   func(d, f string) { os.Symlink("/dev/zero", f) },
		"folder":        func(d, f string) { os.Mkdir(f, 0o755) },
		"nothing there": func(d, f string) {},
		"linked folder": func(d, f string) { os.Remove(d); os.Symlink(filepath.Dir(secret), d) },
		"odd section":   func(d, f string) { os.WriteFile(f, []byte("[ BitTorrent ]\nSession\\DHTEnabled=true\n"), 0o600) },
		"forced changed": func(d, f string) {
			os.WriteFile(f, []byte("[BitTorrent]\nSession\\DHTEnabled=true\nSession\\MaxUploads=7\n"), 0o600)
		},
	}
	for name, setup := range setups {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			d := filepath.Join(dir, "qBittorrent")
			os.Mkdir(d, 0o755)
			f := filepath.Join(d, "qBittorrent.conf")
			setup(d, f)
			done := make(chan error, 1)
			go func() { done <- writeQbitConf(dir, uid, gid, "u", "p", "/x") }()
			var err error
			select {
			case err = <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("hangs")
			}
			if b, _ := os.ReadFile(secret); string(b) != "[BitTorrent]\nTOPSECRET=1\n" {
				t.Fatal("secret file was changed")
			}
			if _, e := os.Stat(filepath.Join(filepath.Dir(secret), "qBittorrent.conf")); e == nil {
				t.Fatal("wrote outside")
			}
			if err != nil {
				return // refusing is fine
			}
			b, _ := os.ReadFile(f)
			got := string(b)
			if strings.Contains(got, "TOPSECRET") || strings.Contains(got, "DHTEnabled=true") || !strings.Contains(got, "DHTEnabled=false") {
				t.Fatalf("bad result:\n%s", got)
			}
			if name == "forced changed" && !strings.Contains(got, "MaxUploads=7") {
				t.Fatal("lost an ordinary setting")
			}
		})
	}
}
