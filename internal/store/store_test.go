package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"tim/internal/core"
	"tim/internal/spec"
)

var ctx = context.Background()

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func openAt(t *testing.T, dir string) (*DB, *clock) {
	t.Helper()
	d, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	c := &clock{t: time.Unix(1_800_000_000, 0)}
	d.now = c.now
	d.kdf = kdf{Time: 1, Memory: 64, Threads: 1} // fast
	return d, c
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func wantErr(t *testing.T, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("got error %v, want %v", err, want)
	}
}

func testSilo(slug string) *core.Silo {
	login := time.Date(2026, 5, 4, 3, 2, 1, 0, time.UTC)
	return &core.Silo{
		Spec: spec.Silo{
			Slug: slug, Domains: []string{slug + ".example"},
			VPN:     map[string]string{"WIREGUARD_PRIVATE_KEY": "PLAINvpnkey-" + slug},
			Web:     spec.WebExit{Kind: spec.WebProxy, ProxyURL: "socks5://u:PLAINproxy@192.0.2.1:1080"},
			GateKey: "PLAINgate" + slug, QbitPass: "PLAINqbit" + slug, Storage: []string{"main"},
		},
		Name: "Tracker " + slug, Enabled: true, ArrPass: "PLAINarr" + slug, ProxyPass: "PLAINmux" + slug,
		Indexers:  []int{3, 4},
		Rules:     core.Rules{VPNAllowed: "yes", MinSeedHours: 72, MinRatio: 1.5, LastLogin: &login},
		Cross:     core.Cross{Share: true, Library: map[string][]string{"main": {"a", "b"}}, APIKey: "PLAINcross" + slug},
		CreatedAt: login, PinnedWebIP: "192.0.2.7",
	}
}

func TestRoundTrip(t *testing.T) {
	// A folder name with characters that mean something in a SQLite address.
	dir := filepath.Join(t.TempDir(), "a b?mode=memory&x%20#y")
	d, _ := openAt(t, dir)
	b, a := testSilo("beta"), testSilo("alpha")
	must(t, d.PutSilo(ctx, b))
	must(t, d.PutSilo(ctx, a))
	b.Name = "renamed"
	must(t, d.PutSilo(ctx, b))
	must(t, d.PutSetting(ctx, "mins", map[string]int{"x": 1}))
	must(t, d.PutSetting(ctx, "mins", map[string]int{"y": 2}))
	must(t, d.AddEvent(ctx, "beta", "alarm", "hello"))
	must(t, d.Close())

	d, _ = openAt(t, dir)
	if _, err := os.Stat(filepath.Join(dir, dbFile)); err != nil {
		t.Fatal("database is not where it should be")
	}
	got, err := d.GetSilo(ctx, "beta")
	must(t, err)
	if !reflect.DeepEqual(got, b) {
		t.Fatalf("got %+v\nwant %+v", got, b)
	}
	list, err := d.ListSilos(ctx)
	must(t, err)
	if len(list) != 2 || !reflect.DeepEqual(list[0], *a) || !reflect.DeepEqual(list[1], *b) {
		t.Fatalf("list: %+v", list)
	}
	var m map[string]int
	ok, err := d.GetSetting(ctx, "mins", &m)
	must(t, err)
	if !ok || len(m) != 1 || m["y"] != 2 {
		t.Fatalf("setting: %v %v", ok, m)
	}
	if ok, err := d.GetSetting(ctx, "nothing", &m); ok || err != nil {
		t.Fatalf("unset setting: %v %v", ok, err)
	}
	ev, err := d.ListEvents(ctx, "", 0)
	must(t, err)
	if len(ev) != 1 || ev[0].Text != "hello" || ev[0].Level != "alarm" || ev[0].Slug != "beta" {
		t.Fatalf("events: %+v", ev)
	}
	must(t, d.DeleteSilo(ctx, "beta"))
	_, err = d.GetSilo(ctx, "beta")
	wantErr(t, err, core.ErrNotFound)
	wantErr(t, d.DeleteSilo(ctx, "beta"), core.ErrNotFound)
	if d.PutSilo(ctx, &core.Silo{}) == nil || d.PutSilo(ctx, nil) == nil {
		t.Fatal("saved a silo without a name")
	}
}

func TestWrongTypeDoesNotLeak(t *testing.T) {
	d, _ := openAt(t, t.TempDir())
	must(t, d.PutSetting(ctx, "k", "PLAINsecret"))
	var n int
	if ok, err := d.GetSetting(ctx, "k", &n); ok || err == nil || strings.Contains(err.Error(), "PLAIN") {
		t.Fatalf("%v %v", ok, err)
	}
}

func TestFileModes(t *testing.T) {
	old := syscall.Umask(0)
	defer syscall.Umask(old)
	dir := t.TempDir()
	d, _ := openAt(t, dir)
	must(t, d.PutSetting(ctx, "a", 1))
	check := func() {
		t.Helper()
		for _, n := range []string{keyFile, dbFile, dbFile + "-wal", dbFile + "-shm"} {
			st, err := os.Stat(filepath.Join(dir, n))
			must(t, err)
			if st.Mode().Perm() != 0o600 {
				t.Errorf("%s has mode %o", n, st.Mode().Perm())
			}
		}
	}
	check()
	must(t, d.Close())
	must(t, os.Chmod(filepath.Join(dir, dbFile), 0o644))
	d, _ = openAt(t, dir)
	must(t, d.PutSetting(ctx, "a", 2))
	check()
	left, _ := filepath.Glob(filepath.Join(dir, ".master-*"))
	if len(left) > 0 {
		t.Errorf("temporary key left behind: %v", left)
	}
}

func TestPragmas(t *testing.T) {
	d, _ := openAt(t, t.TempDir())
	// Hold several connections open: every one must have the settings.
	for range 4 {
		c, err := d.sql.Conn(ctx)
		must(t, err)
		defer c.Close()
		for q, want := range map[string]string{"journal_mode": "wal", "busy_timeout": "10000", "foreign_keys": "1"} {
			var got string
			must(t, c.QueryRowContext(ctx, "PRAGMA "+q).Scan(&got))
			if got != want {
				t.Errorf("%s = %s", q, got)
			}
		}
	}
}

// everything returns all bytes on disk except the key.
func everything(t *testing.T, dir string) []byte {
	t.Helper()
	var all []byte
	files, err := os.ReadDir(dir)
	must(t, err)
	for _, f := range files {
		if f.Name() == keyFile {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, f.Name()))
		must(t, err)
		all = append(all, b...)
	}
	return all
}

func TestNothingSecretOnDisk(t *testing.T) {
	dir := t.TempDir()
	d, c := openAt(t, dir)
	must(t, d.PutSilo(ctx, testSilo("one")))
	must(t, d.PutSetting(ctx, "arr", map[string]string{"key": "PLAINarrkey"}))
	const pw = "PLAIN correct horse"
	must(t, d.ChoosePassword(ctx, pw))
	secret, _, err := d.TOTPStart(ctx)
	must(t, err)
	raw, err := b32.DecodeString(secret)
	must(t, err)
	must(t, d.TOTPConfirm(ctx, hotp(raw, c.now().Unix()/30)))
	c.add(time.Minute)
	token, err := d.Login(ctx, "192.0.2.1", pw, hotp(raw, c.now().Unix()/30))
	must(t, err)
	rawToken, err := base64.RawURLEncoding.DecodeString(token)
	must(t, err)
	acc, err := d.account(ctx, d.sql)
	must(t, err)

	look := func(when string) {
		t.Helper()
		all := everything(t, dir)
		if !bytes.Contains(all, []byte("keycheck")) {
			t.Fatalf("%s: the search itself does not work", when)
		}
		for name, s := range map[string][]byte{
			"plain text": []byte("PLAIN"), "tracker domain": []byte("one.example"), "pinned address": []byte("192.0.2.7"),
			"2FA secret": raw, "2FA secret text": []byte(secret), "token": []byte(token), "raw token": rawToken,
			"password hash": acc.Hash, "password hash text": []byte(base64.StdEncoding.EncodeToString(acc.Hash)),
		} {
			if bytes.Contains(all, s) {
				t.Errorf("%s: %s is readable on disk", when, name)
			}
		}
	}
	look("running")
	must(t, d.Close())
	look("closed")
}

func blobOf(t *testing.T, d *DB, table, col, key string) []byte {
	t.Helper()
	var b []byte
	must(t, d.sql.QueryRow(`SELECT data FROM `+table+` WHERE `+col+` = ?`, key).Scan(&b))
	return b
}

func setBlob(t *testing.T, d *DB, table, col, key string, b []byte) {
	t.Helper()
	_, err := d.sql.Exec(`UPDATE `+table+` SET data = ? WHERE `+col+` = ?`, b, key)
	must(t, err)
}

func TestTampering(t *testing.T) {
	d, _ := openAt(t, t.TempDir())
	must(t, d.PutSilo(ctx, testSilo("one")))
	good := blobOf(t, d, "silos", "slug", "one")
	for i := range good {
		bad := bytes.Clone(good)
		bad[i] ^= 1
		if _, err := d.box.open("silos", "one", bad); !errors.Is(err, errDamaged) {
			t.Fatalf("changed byte %d was not noticed", i)
		}
	}
	for n := range good {
		if _, err := d.box.open("silos", "one", good[:n]); !errors.Is(err, errDamaged) {
			t.Fatalf("cut to %d bytes was not noticed", n)
		}
	}
	bad := bytes.Clone(good)
	bad[len(bad)-1] ^= 1
	setBlob(t, d, "silos", "slug", "one", bad)
	_, err := d.GetSilo(ctx, "one")
	wantErr(t, err, errDamaged)
	_, err = d.ListSilos(ctx)
	wantErr(t, err, errDamaged)
}

func TestNonceIsRandom(t *testing.T) {
	d, _ := openAt(t, t.TempDir())
	a, b := d.box.seal("silos", "x", []byte("same")), d.box.seal("silos", "x", []byte("same"))
	if bytes.Equal(a[:13], b[:13]) {
		t.Fatal("nonce used twice")
	}
}

func TestRowSwap(t *testing.T) {
	d, _ := openAt(t, t.TempDir())
	must(t, d.PutSilo(ctx, testSilo("one")))
	must(t, d.PutSilo(ctx, testSilo("two")))
	must(t, d.PutSetting(ctx, "one", testSilo("one")))
	must(t, d.PutSetting(ctx, "two", 2))
	one, two := blobOf(t, d, "silos", "slug", "one"), blobOf(t, d, "silos", "slug", "two")

	setBlob(t, d, "silos", "slug", "one", two)
	setBlob(t, d, "silos", "slug", "two", one)
	for _, s := range []string{"one", "two"} {
		_, err := d.GetSilo(ctx, s)
		wantErr(t, err, errDamaged)
	}
	// Same key, other table.
	setBlob(t, d, "silos", "slug", "one", blobOf(t, d, "settings", "key", "one"))
	_, err := d.GetSilo(ctx, "one")
	wantErr(t, err, errDamaged)
	// Other key, same table.
	setBlob(t, d, "settings", "key", "one", blobOf(t, d, "settings", "key", "two"))
	var v any
	_, err = d.GetSetting(ctx, "one", &v)
	wantErr(t, err, errDamaged)
	// A renamed row is a swap too.
	setBlob(t, d, "silos", "slug", "one", one)
	_, err = d.sql.Exec(`UPDATE silos SET slug = 'three' WHERE slug = 'one'`)
	must(t, err)
	_, err = d.GetSilo(ctx, "three")
	wantErr(t, err, errDamaged)
}

func TestAccountCannotBePlanted(t *testing.T) {
	d, _ := openAt(t, t.TempDir())
	other, _ := openAt(t, t.TempDir())
	must(t, d.ChoosePassword(ctx, "the right password"))
	must(t, other.ChoosePassword(ctx, "attacker password"))
	setBlob(t, d, "auth", "id", "1", blobOf(t, other, "auth", "id", "1"))
	if tok, err := d.Login(ctx, "192.0.2.1", "attacker password", ""); err == nil || tok != "" {
		t.Fatal("a planted password worked")
	}
	if done, err := d.SetUp(ctx); done && err == nil {
		t.Fatal("damage was not reported")
	}
}

func TestKeyProblems(t *testing.T) {
	setup := func(t *testing.T) (dir, key string) {
		dir = t.TempDir()
		d, _ := openAt(t, dir)
		must(t, d.PutSetting(ctx, "a", 1))
		must(t, d.Close())
		return dir, filepath.Join(dir, keyFile)
	}
	refuse := func(t *testing.T, dir, why string) {
		t.Helper()
		d, err := Open(dir)
		if err == nil {
			d.Close()
			t.Fatal("started anyway")
		}
		if !strings.Contains(err.Error(), why) {
			t.Fatalf("error %q does not mention %q", err, why)
		}
	}
	t.Run("missing", func(t *testing.T) {
		dir, key := setup(t)
		must(t, os.Remove(key))
		refuse(t, dir, "missing")
		if _, err := os.Stat(key); err == nil {
			t.Fatal("made a new key next to old data")
		}
	})
	t.Run("missing, data only in the log", func(t *testing.T) {
		dir := t.TempDir()
		must(t, os.WriteFile(filepath.Join(dir, dbFile+"-wal"), []byte("x"), 0o600))
		refuse(t, dir, "missing")
	})
	t.Run("wrong", func(t *testing.T) {
		dir, key := setup(t)
		must(t, os.WriteFile(key, make([]byte, keySize), 0o600))
		refuse(t, dir, "does not belong")
	})
	t.Run("check row removed and wrong key", func(t *testing.T) {
		dir, key := setup(t)
		raw, err := sql.Open("sqlite", filepath.Join(dir, dbFile))
		must(t, err)
		_, err = raw.Exec(`DELETE FROM meta`)
		must(t, err)
		must(t, raw.Close())
		must(t, os.WriteFile(key, make([]byte, keySize), 0o600))
		refuse(t, dir, "damaged")
	})
	t.Run("length", func(t *testing.T) {
		for _, n := range []int{0, keySize - 1, keySize + 1} {
			dir, key := setup(t)
			must(t, os.WriteFile(key, make([]byte, n), 0o600))
			refuse(t, dir, "32 bytes")
		}
	})
	t.Run("modes", func(t *testing.T) {
		for _, m := range []os.FileMode{0o640, 0o604, 0o620, 0o610, 0o601, 0o644, 0o666} {
			dir, key := setup(t)
			must(t, os.Chmod(key, m))
			refuse(t, dir, "other users")
			must(t, os.Chmod(key, 0o400))
			d, err := Open(dir)
			must(t, err)
			d.Close()
		}
	})
	t.Run("folder", func(t *testing.T) {
		dir := t.TempDir()
		must(t, os.Mkdir(filepath.Join(dir, keyFile), 0o700))
		refuse(t, dir, "not a normal file")
	})
	t.Run("kept", func(t *testing.T) {
		dir, key := setup(t)
		a, err := os.ReadFile(key)
		must(t, err)
		d, _ := openAt(t, dir)
		d.Close()
		b, err := os.ReadFile(key)
		must(t, err)
		if !bytes.Equal(a, b) {
			t.Fatal("key changed")
		}
	})
}

func TestMigrations(t *testing.T) {
	dir := t.TempDir()
	d, _ := openAt(t, dir)
	must(t, d.PutSetting(ctx, "a", 1))
	must(t, d.Close())

	saved := migrations
	defer func() { migrations = saved }()

	// A broken step changes nothing.
	migrations = append(append([]string{}, saved...), `CREATE TABLE extra (x) STRICT; nonsense`)
	if d, err := Open(dir); err == nil {
		d.Close()
		t.Fatal("broken migration accepted")
	}
	migrations = saved
	d, _ = openAt(t, dir)
	must(t, d.Close())

	migrations = append(append([]string{}, saved...), `CREATE TABLE extra (x INTEGER) STRICT`)
	for range 2 {
		d, _ = openAt(t, dir)
		_, err := d.sql.Exec(`INSERT INTO extra VALUES (1)`)
		must(t, err)
		var n int
		ok, err := d.GetSetting(ctx, "a", &n)
		must(t, err)
		if !ok || n != 1 {
			t.Fatal("data lost")
		}
		must(t, d.Close())
	}
	migrations = saved
	if d, err := Open(dir); err == nil || !strings.Contains(err.Error(), "newer") {
		d.Close()
		t.Fatalf("newer database accepted: %v", err)
	}
}

func TestOpenTogether(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			d, err := Open(dir)
			if err != nil {
				t.Error(err)
				return
			}
			defer d.Close()
			if err := d.PutSetting(ctx, fmt.Sprint(i), i); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	d, _ := openAt(t, dir)
	for i := range 8 {
		var n int
		if ok, err := d.GetSetting(ctx, fmt.Sprint(i), &n); !ok || err != nil || n != i {
			t.Errorf("%d: %v %v %v", i, ok, err, n)
		}
	}
}

func TestEvents(t *testing.T) {
	d, c := openAt(t, t.TempDir())
	// Fill quickly, then go over the limit the normal way.
	_, err := d.sql.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < ?)
		INSERT INTO events (at, slug, level, text) SELECT 0, 'old', 'info', 'e' || i FROM n`, keepEvents+50)
	must(t, err)
	must(t, d.AddEvent(ctx, "one", "warn", "first"))
	c.add(time.Second)
	must(t, d.AddEvent(ctx, "", "odd", strings.Repeat("é", maxEventText)))
	count := func() (n int) {
		must(t, d.sql.QueryRow(`SELECT count(*) FROM events`).Scan(&n))
		return n
	}
	if count() != keepEvents {
		t.Fatalf("%d events kept", count())
	}
	all, err := d.ListEvents(ctx, "", 1<<30)
	must(t, err)
	if len(all) != keepEvents || all[0].ID <= all[1].ID || all[0].Level != "warn" || len(all[0].Text) > maxEventText {
		t.Fatalf("%d events, first %+v", len(all), all[1])
	}
	if !all[0].At.Equal(c.now()) || all[1].Text != "first" || all[len(all)-1].Text != "e53" {
		t.Fatalf("order: %v, %+v, %+v", all[0].At, all[1], all[len(all)-1])
	}
	one, err := d.ListEvents(ctx, "one", 10)
	must(t, err)
	if len(one) != 1 || one[0].Text != "first" {
		t.Fatalf("filter: %+v", one)
	}
	some, err := d.ListEvents(ctx, "old", 7)
	must(t, err)
	if len(some) != 7 || some[0].Text != fmt.Sprintf("e%d", keepEvents+50) {
		t.Fatalf("limit: %+v", some)
	}
	none, err := d.ListEvents(ctx, "nobody", 7)
	must(t, err)
	if none == nil || len(none) != 0 {
		t.Fatal("an empty list must not be nil, the web page expects []")
	}
}

func TestConcurrentUse(t *testing.T) {
	d, _ := openAt(t, t.TempDir())
	must(t, d.ChoosePassword(ctx, "a good long password"))
	token, err := d.Login(ctx, "192.0.2.1", "a good long password", "")
	must(t, err)
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			slug := fmt.Sprintf("silo%d", i%4)
			for j := range 10 {
				var errs []error
				errs = append(errs, d.PutSilo(ctx, testSilo(slug)))
				_, err := d.GetSilo(ctx, slug)
				errs = append(errs, err)
				_, err = d.ListSilos(ctx)
				errs = append(errs, err, d.PutSetting(ctx, slug, j))
				var n int
				_, err = d.GetSetting(ctx, slug, &n)
				errs = append(errs, err, d.AddEvent(ctx, slug, "info", "x"))
				_, err = d.ListEvents(ctx, slug, 5)
				errs = append(errs, err)
				tok, err := d.Login(ctx, fmt.Sprintf("198.51.100.%d", i), "a good long password", "")
				// All workers together are over the free limit while logins are in flight.
				if err == nil {
					errs = append(errs, d.Logout(ctx, tok))
				} else if !errors.Is(err, core.ErrTooMany) {
					errs = append(errs, err)
				}
				if !d.Valid(ctx, token) {
					errs = append(errs, errors.New("session lost"))
				}
				if err := errors.Join(errs...); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
}
