package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"

	"tim/internal/core"
)

const (
	minPassword = 12   // characters
	maxPassword = 1024 // bytes

	sessionLife = 30 * 24 * time.Hour
	// A session is renewed at most this often, so reading a page is not a disk write.
	renewEvery  = 10 * time.Minute
	pendingLife = 15 * time.Minute
)

var (
	ErrPasswordLength = fmt.Errorf("the password must have at least %d characters and at most %d bytes", minPassword, maxPassword)
	ErrAlreadySetUp   = errors.New("a password has already been chosen")
	ErrNotSetUp       = errors.New("no password has been chosen yet")
	ErrTOTPOn         = errors.New("two-step login is already on")
	ErrTOTPOff        = errors.New("two-step login is not on")
	ErrTOTPNotStarted = errors.New("start setting up two-step login again")
)

type kdf struct {
	Time    uint32 `json:"t"`
	Memory  uint32 `json:"m"` // KiB
	Threads uint8  `json:"p"`
}

// RFC 9106, second recommended choice.
var defaultKDF = kdf{Time: 3, Memory: 64 * 1024, Threads: 4}

// account is the one row in the auth table, encrypted as a whole. That also
// stops someone who can only write the database from planting a password.
type account struct {
	KDF       kdf       `json:"kdf"`
	Salt      []byte    `json:"salt"`
	Hash      []byte    `json:"hash"`
	TOTP      []byte    `json:"totp,omitempty"`
	LastStep  int64     `json:"last_step,omitempty"`
	Pending   []byte    `json:"pending,omitempty"` // TOTP secret waiting to be confirmed
	PendingAt time.Time `json:"pending_at,omitzero"`
}

func (a *account) samePassword(b *account) bool {
	return subtle.ConstantTimeCompare(a.Hash, b.Hash) == 1
}

type sessionKey struct{}

// WithSession tells ChangePassword which session to keep. Without it every
// session ends.
func WithSession(ctx context.Context, token string) context.Context {
	return context.WithValue(ctx, sessionKey{}, token)
}

type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// account returns nil if no password has been chosen.
func (d *DB) account(ctx context.Context, q querier) (*account, error) {
	var blob []byte
	err := q.QueryRowContext(ctx, `SELECT data FROM auth WHERE id = 1`).Scan(&blob)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	plain, err := d.box.open("auth", "1", blob)
	if err != nil {
		return nil, fmt.Errorf("login: %w", err)
	}
	var a account
	if err := decode(plain, &a); err != nil {
		return nil, fmt.Errorf("login: %w", err)
	}
	return &a, nil
}

func (d *DB) putAccount(ctx context.Context, tx *sql.Tx, a *account) error {
	plain, err := json.Marshal(a)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO auth (id, data) VALUES (1, ?)
		ON CONFLICT (id) DO UPDATE SET data = excluded.data`, d.box.seal("auth", "1", plain))
	return err
}

// changeAccount reads, changes and saves the account in one step, so that for
// example one 2FA code cannot be used twice at the same moment.
func (d *DB) changeAccount(ctx context.Context, fn func(tx *sql.Tx, a *account) error) error {
	return d.write(ctx, func(tx *sql.Tx) error {
		a, err := d.account(ctx, tx)
		if err != nil {
			return err
		}
		if a == nil {
			return ErrNotSetUp
		}
		if err := fn(tx, a); err != nil {
			return err
		}
		return d.putAccount(ctx, tx, a)
	})
}

func (d *DB) argon(ctx context.Context, password string, salt []byte, k kdf) ([]byte, error) {
	select {
	case d.hashing <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-d.hashing }()
	return argon2.IDKey([]byte(password), salt, k.Time, k.Memory, k.Threads, 32), nil
}

func (d *DB) setPassword(ctx context.Context, a *account, password string) error {
	salt := make([]byte, 16)
	rand.Read(salt)
	h, err := d.argon(ctx, password, salt, d.kdf)
	if err != nil {
		return err
	}
	a.KDF, a.Salt, a.Hash = d.kdf, salt, h
	return nil
}

// checkPassword returns core.ErrBadLogin for a wrong password.
func (d *DB) checkPassword(ctx context.Context, a *account, password string) error {
	if len(password) > maxPassword {
		return core.ErrBadLogin
	}
	h, err := d.argon(ctx, password, a.Salt, a.KDF)
	if err != nil {
		return err
	}
	if subtle.ConstantTimeCompare(h, a.Hash) != 1 {
		return core.ErrBadLogin
	}
	return nil
}

func goodPassword(p string) error {
	if utf8.RuneCountInString(p) < minPassword || len(p) > maxPassword {
		return ErrPasswordLength
	}
	return nil
}

func (d *DB) SetUp(ctx context.Context) (bool, error) {
	a, err := d.account(ctx, d.sql)
	return a != nil, err
}

func (d *DB) ChoosePassword(ctx context.Context, password string) error {
	if err := goodPassword(password); err != nil {
		return err
	}
	if done, err := d.SetUp(ctx); err != nil {
		return err
	} else if done {
		return ErrAlreadySetUp
	}
	var a account
	if err := d.setPassword(ctx, &a, password); err != nil {
		return err
	}
	return d.write(ctx, func(tx *sql.Tx) error {
		// Hashing takes a moment; someone else may have been faster.
		if old, err := d.account(ctx, tx); err != nil {
			return err
		} else if old != nil {
			return ErrAlreadySetUp
		}
		return d.putAccount(ctx, tx, &a)
	})
}

// guarded counts wrong guesses made from inside a session, so that a stolen
// session cannot be used to guess the password or a code.
func (d *DB) guarded(fn func() error) error {
	t, ok := d.accounts.begin(d.now())
	if !ok {
		return core.ErrTooMany
	}
	err := fn()
	if !errors.Is(err, core.ErrBadLogin) {
		d.accounts.cancel(t)
	}
	if err == nil {
		d.accounts.success()
	}
	return err
}

func (d *DB) ChangePassword(ctx context.Context, old, new string) error {
	if err := goodPassword(new); err != nil {
		return err
	}
	return d.guarded(func() error {
		was, err := d.account(ctx, d.sql)
		if err != nil {
			return err
		}
		if was == nil {
			return ErrNotSetUp
		}
		if err := d.checkPassword(ctx, was, old); err != nil {
			return err
		}
		var next account
		if err := d.setPassword(ctx, &next, new); err != nil {
			return err
		}
		token, _ := ctx.Value(sessionKey{}).(string)
		keep, _ := tokenHash(token)
		return d.changeAccount(ctx, func(tx *sql.Tx, a *account) error {
			if !a.samePassword(was) {
				return core.ErrBadLogin
			}
			a.KDF, a.Salt, a.Hash = next.KDF, next.Salt, next.Hash
			_, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE hash <> ?`, keep)
			return err
		})
	})
}

func (d *DB) Login(ctx context.Context, ip, password, code string) (string, error) {
	att, ok := d.logins.begin(ip, d.now())
	if !ok {
		return "", core.ErrTooMany
	}
	token, err := d.login(ctx, password, cleanCode(code))
	switch {
	case err == nil:
		d.logins.success(att)
	case !errors.Is(err, core.ErrBadLogin):
		// ErrNeedCode and technical errors are not wrong guesses.
		d.logins.cancel(att)
	}
	return token, err
}

func (d *DB) login(ctx context.Context, password, code string) (string, error) {
	was, err := d.account(ctx, d.sql)
	if err != nil {
		return "", err
	}
	if was == nil {
		return "", core.ErrBadLogin
	}
	if err := d.checkPassword(ctx, was, password); err != nil {
		return "", err
	}
	token, hash := newToken()
	err = d.changeAccount(ctx, func(tx *sql.Tx, a *account) error {
		// The password may have been changed while this one was being checked.
		if !a.samePassword(was) {
			return core.ErrBadLogin
		}
		now := d.now()
		if err := a.useCode(code, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE expires <= ?`, now.Unix()); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO sessions (hash, expires) VALUES (?, ?)`,
			hash, now.Add(sessionLife).Unix())
		return err
	})
	if err != nil {
		return "", err
	}
	return token, nil
}

// useCode accepts a 2FA code once. It does nothing if 2FA is off.
func (a *account) useCode(code string, now time.Time) error {
	if len(a.TOTP) == 0 {
		return nil
	}
	if code == "" {
		return core.ErrNeedCode
	}
	step, ok := checkTOTP(a.TOTP, code, now, a.LastStep)
	if !ok {
		return core.ErrBadLogin
	}
	a.LastStep = step
	return nil
}

func newToken() (token string, hash []byte) {
	raw := make([]byte, 32)
	rand.Read(raw)
	h := sha256.Sum256(raw)
	return base64.RawURLEncoding.EncodeToString(raw), h[:]
}

// tokenHash returns an empty, non-nil hash for anything that is not a token.
func tokenHash(token string) ([]byte, bool) {
	if len(token) != base64.RawURLEncoding.EncodedLen(32) { // the decoder skips line breaks
		return []byte{}, false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || len(raw) != 32 {
		return []byte{}, false
	}
	h := sha256.Sum256(raw)
	return h[:], true
}

// Valid looks the session up by the hash of the token. Timing of that lookup
// reveals nothing useful, because nobody can steer a SHA-256 value.
func (d *DB) Valid(ctx context.Context, token string) bool {
	hash, ok := tokenHash(token)
	if !ok {
		return false
	}
	var expires int64
	err := d.sql.QueryRowContext(ctx, `SELECT expires FROM sessions WHERE hash = ?`, hash).Scan(&expires)
	now := d.now()
	if err != nil || expires <= now.Unix() {
		return false
	}
	if next := now.Add(sessionLife).Unix(); next-expires >= int64(renewEvery/time.Second) {
		// UPDATE, never INSERT: a session that was just ended stays ended.
		_, _ = d.exec(ctx, `UPDATE sessions SET expires = ? WHERE hash = ? AND expires < ?`, next, hash, next)
	}
	return true
}

func (d *DB) Logout(ctx context.Context, token string) error {
	hash, ok := tokenHash(token)
	if !ok {
		return nil
	}
	_, err := d.exec(ctx, `DELETE FROM sessions WHERE hash = ?`, hash)
	return err
}

func (d *DB) TOTPEnabled(ctx context.Context) (bool, error) {
	a, err := d.account(ctx, d.sql)
	return a != nil && len(a.TOTP) > 0, err
}

// TOTPStart is refused while 2FA is on. Otherwise a stolen session could swap
// the secret without knowing the password.
func (d *DB) TOTPStart(ctx context.Context) (string, string, error) {
	secret := newTOTPSecret()
	err := d.changeAccount(ctx, func(_ *sql.Tx, a *account) error {
		if len(a.TOTP) > 0 {
			return ErrTOTPOn
		}
		a.Pending, a.PendingAt = secret, d.now()
		return nil
	})
	if err != nil {
		return "", "", err
	}
	return b32.EncodeToString(secret), totpURL(secret), nil
}

func (d *DB) TOTPConfirm(ctx context.Context, code string) error {
	return d.guarded(func() error {
		return d.changeAccount(ctx, func(_ *sql.Tx, a *account) error {
			now := d.now()
			if len(a.TOTP) > 0 {
				return ErrTOTPOn
			}
			if len(a.Pending) == 0 || now.Sub(a.PendingAt) > pendingLife {
				return ErrTOTPNotStarted
			}
			step, ok := checkTOTP(a.Pending, cleanCode(code), now, 0)
			if !ok {
				return core.ErrBadLogin
			}
			a.TOTP, a.LastStep = a.Pending, step // this code is used up as well
			a.Pending, a.PendingAt = nil, time.Time{}
			return nil
		})
	})
}

func (d *DB) TOTPDisable(ctx context.Context, password, code string) error {
	return d.guarded(func() error {
		was, err := d.account(ctx, d.sql)
		if err != nil {
			return err
		}
		if was == nil || len(was.TOTP) == 0 {
			return ErrTOTPOff
		}
		if err := d.checkPassword(ctx, was, password); err != nil {
			return err
		}
		return d.changeAccount(ctx, func(_ *sql.Tx, a *account) error {
			if !a.samePassword(was) {
				return core.ErrBadLogin
			}
			if err := a.useCode(cleanCode(code), d.now()); err != nil {
				return err
			}
			a.TOTP, a.LastStep = nil, 0
			return nil
		})
	})
}
