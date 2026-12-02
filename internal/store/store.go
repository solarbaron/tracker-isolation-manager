// Package store keeps silos, settings, events and the login in one SQLite file.
// Silos, settings and the login are encrypted; see crypt.go.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"tim/internal/core"
	"tim/internal/spec"
)

const (
	keepEvents   = 5000
	defaultLimit = 100
	maxEventText = 4000 // bytes
)

var (
	_ core.Store = (*DB)(nil)
	_ core.Auth  = (*DB)(nil)
)

type DB struct {
	sql *sql.DB
	box *box
	// SQLite allows one writer. Queueing here is fairer than its busy loop.
	wmu sync.Mutex

	now      func() time.Time
	kdf      kdf
	hashing  chan struct{} // each password check needs 64 MiB, so only a few at once
	logins   limiter
	accounts accountLimiter
}

// migrations are never edited once released, only added to.
var migrations = []string{
	`CREATE TABLE meta     (key TEXT PRIMARY KEY, data BLOB NOT NULL) STRICT;
	 CREATE TABLE silos    (slug TEXT PRIMARY KEY, data BLOB NOT NULL) STRICT;
	 CREATE TABLE settings (key TEXT PRIMARY KEY, data BLOB NOT NULL) STRICT;
	 CREATE TABLE auth     (id INTEGER PRIMARY KEY CHECK (id = 1), data BLOB NOT NULL) STRICT;
	 CREATE TABLE sessions (hash BLOB PRIMARY KEY, expires INTEGER NOT NULL) STRICT;
	 CREATE TABLE events (
	   id INTEGER PRIMARY KEY AUTOINCREMENT, at INTEGER NOT NULL,
	   slug TEXT NOT NULL, level TEXT NOT NULL, text TEXT NOT NULL) STRICT;
	 CREATE INDEX events_slug ON events (slug, id);`,
}

// Open opens the database in dir, making it and its key on first use.
func Open(dir string) (*DB, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	key, err := loadKey(dir)
	if err != nil {
		return nil, err
	}
	b, err := newBox(key)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, dbFile)
	if err := private(path); err != nil {
		return nil, err
	}
	q := url.Values{
		"_busy_timeout": {"10000"}, "_journal_mode": {"WAL"}, "_foreign_keys": {"1"},
		"_txlock": {"immediate"}, "_defensive": {"1"},
	}
	// EscapedPath: a "?" or "%" in the folder name must not change the options.
	conn, err := sql.Open("sqlite", "file:"+(&url.URL{Path: path}).EscapedPath()+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	conn.SetMaxOpenConns(8)
	d := &DB{sql: conn, box: b, now: time.Now, kdf: defaultKDF, hashing: make(chan struct{}, 2)}
	err = d.prepare(context.Background())
	// Switching to WAL does not honour busy_timeout, so wait here if another
	// process is opening or closing the same file.
	for end := time.Now().Add(10 * time.Second); isBusy(err) && time.Now().Before(end); {
		time.Sleep(20 * time.Millisecond)
		err = d.prepare(context.Background())
	}
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	return d, nil
}

func isBusy(err error) bool {
	var e *sqlite.Error
	return errors.As(err, &e) && e.Code()&0xff == sqlite3.SQLITE_BUSY
}

func (d *DB) Close() error { return d.sql.Close() }

// private makes sure the database exists with mode 0600. SQLite copies that
// mode to the -wal and -shm files it makes next to it.
func private(path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	f.Close()
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		st, err := os.Stat(p)
		if errors.Is(err, os.ErrNotExist) && p != path {
			continue
		}
		if err != nil {
			return err
		}
		if st.Mode().Perm() != 0o600 {
			if err := os.Chmod(p, 0o600); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *DB) prepare(ctx context.Context) error {
	var mode string
	if err := d.sql.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&mode); err != nil {
		return err
	}
	if mode != "wal" {
		return fmt.Errorf("this disk does not support SQLite's WAL mode (got %q)", mode)
	}
	return d.write(ctx, func(tx *sql.Tx) error {
		if err := migrate(ctx, tx); err != nil {
			return err
		}
		return d.checkKey(ctx, tx)
	})
}

func migrate(ctx context.Context, tx *sql.Tx) error {
	var v int
	if err := tx.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&v); err != nil {
		return err
	}
	if v > len(migrations) {
		return fmt.Errorf("the database is from a newer version of this program (%d, this one knows %d)", v, len(migrations))
	}
	for ; v < len(migrations); v++ {
		if _, err := tx.ExecContext(ctx, migrations[v]); err != nil {
			return fmt.Errorf("migration %d: %w", v+1, err)
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version = %d`, v+1)); err != nil {
			return err
		}
	}
	return nil
}

// checkKey finds out at start, not at the first read, that the key is wrong.
func (d *DB) checkKey(ctx context.Context, tx *sql.Tx) error {
	var blob []byte
	err := tx.QueryRowContext(ctx, `SELECT data FROM meta WHERE key = 'keycheck'`).Scan(&blob)
	if errors.Is(err, sql.ErrNoRows) {
		var n int
		err = tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM silos) +
			(SELECT count(*) FROM settings) + (SELECT count(*) FROM auth)`).Scan(&n)
		if err != nil {
			return err
		}
		if n > 0 {
			return errDamaged
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO meta (key, data) VALUES ('keycheck', ?)`,
			d.box.seal("meta", "keycheck", []byte("ok")))
		return err
	}
	if err != nil {
		return err
	}
	if _, err := d.box.open("meta", "keycheck", blob); err != nil {
		return errors.New("master.key does not belong to this database")
	}
	return nil
}

// write runs fn in one transaction that holds the write lock from the start.
func (d *DB) write(ctx context.Context, fn func(*sql.Tx) error) error {
	d.wmu.Lock()
	defer d.wmu.Unlock()
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (d *DB) exec(ctx context.Context, query string, args ...any) (n int64, err error) {
	err = d.write(ctx, func(tx *sql.Tx) error {
		r, err := tx.ExecContext(ctx, query, args...)
		if err != nil {
			return err
		}
		n, err = r.RowsAffected()
		return err
	})
	return n, err
}

// decode hides the JSON error, because it can quote the secret it stumbled on.
func decode(plain []byte, out any) error {
	if json.Unmarshal(plain, out) != nil {
		return errors.New("stored data has an unexpected form")
	}
	return nil
}

func (d *DB) openSilo(slug string, blob []byte) (*core.Silo, error) {
	plain, err := d.box.open("silos", slug, blob)
	if err != nil {
		return nil, fmt.Errorf("silo %q: %w", slug, err)
	}
	var s core.Silo
	if err := decode(plain, &s); err != nil {
		return nil, fmt.Errorf("silo %q: %w", slug, err)
	}
	if s.Spec.Slug != slug {
		return nil, fmt.Errorf("silo %q: %w", slug, errDamaged)
	}
	return &s, nil
}

// ListSilos fails if any silo cannot be read: leaving one out would also leave
// it out of the checks that keep silos apart.
func (d *DB) ListSilos(ctx context.Context) ([]core.Silo, error) {
	rows, err := d.sql.QueryContext(ctx, `SELECT slug, data FROM silos ORDER BY slug`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []core.Silo{}
	for rows.Next() {
		var slug string
		var blob []byte
		if err := rows.Scan(&slug, &blob); err != nil {
			return nil, err
		}
		s, err := d.openSilo(slug, blob)
		if err != nil {
			return nil, err
		}
		out = append(out, *s)
	}
	return out, rows.Err()
}

func (d *DB) GetSilo(ctx context.Context, slug string) (*core.Silo, error) {
	var blob []byte
	err := d.sql.QueryRowContext(ctx, `SELECT data FROM silos WHERE slug = ?`, slug).Scan(&blob)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, core.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return d.openSilo(slug, blob)
}

func (d *DB) PutSilo(ctx context.Context, s *core.Silo) error {
	if s == nil || !spec.ValidSlug(s.Spec.Slug) {
		return errors.New("the silo has no valid short name")
	}
	plain, err := json.Marshal(s)
	if err != nil {
		return errors.New("the silo cannot be saved as JSON")
	}
	slug := s.Spec.Slug
	_, err = d.exec(ctx, `INSERT INTO silos (slug, data) VALUES (?, ?)
		ON CONFLICT (slug) DO UPDATE SET data = excluded.data`, slug, d.box.seal("silos", slug, plain))
	return err
}

func (d *DB) DeleteSilo(ctx context.Context, slug string) error {
	n, err := d.exec(ctx, `DELETE FROM silos WHERE slug = ?`, slug)
	if err == nil && n == 0 {
		return core.ErrNotFound
	}
	return err
}

func (d *DB) GetSetting(ctx context.Context, key string, out any) (bool, error) {
	var blob []byte
	err := d.sql.QueryRowContext(ctx, `SELECT data FROM settings WHERE key = ?`, key).Scan(&blob)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	plain, err := d.box.open("settings", key, blob)
	if err == nil {
		err = decode(plain, out)
	}
	if err != nil {
		return false, fmt.Errorf("setting %q: %w", key, err)
	}
	return true, nil
}

func (d *DB) PutSetting(ctx context.Context, key string, v any) error {
	plain, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("setting %q cannot be saved as JSON", key)
	}
	_, err = d.exec(ctx, `INSERT INTO settings (key, data) VALUES (?, ?)
		ON CONFLICT (key) DO UPDATE SET data = excluded.data`, key, d.box.seal("settings", key, plain))
	return err
}

func (d *DB) AddEvent(ctx context.Context, slug, level, text string) error {
	switch level {
	case "info", "warn", "alarm":
	default:
		level = "warn" // better a wrong colour than a lost event
	}
	if len(text) > maxEventText {
		text = text[:maxEventText]
	}
	text = strings.ToValidUTF8(text, "")
	return d.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO events (at, slug, level, text) VALUES (?, ?, ?, ?)`,
			d.now().UnixMilli(), slug, level, text)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM events WHERE id <=
			(SELECT id FROM events ORDER BY id DESC LIMIT 1 OFFSET ?)`, keepEvents)
		return err
	})
}

func (d *DB) ListEvents(ctx context.Context, slug string, limit int) ([]core.Event, error) {
	if limit <= 0 {
		limit = defaultLimit
	}
	limit = min(limit, keepEvents)
	q, args := `SELECT id, at, slug, level, text FROM events ORDER BY id DESC LIMIT ?`, []any{limit}
	if slug != "" {
		q = `SELECT id, at, slug, level, text FROM events WHERE slug = ? ORDER BY id DESC LIMIT ?`
		args = []any{slug, limit}
	}
	rows, err := d.sql.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []core.Event{}
	for rows.Next() {
		var e core.Event
		var at int64
		if err := rows.Scan(&e.ID, &at, &e.Slug, &e.Level, &e.Text); err != nil {
			return nil, err
		}
		e.At = time.UnixMilli(at).UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}
