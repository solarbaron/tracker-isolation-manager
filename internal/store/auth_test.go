package store

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tim/internal/core"
)

const (
	pass = "correct horse battery"
	ip1  = "192.0.2.1"
)

func authDB(t *testing.T) (*DB, *clock) {
	t.Helper()
	d, c := openAt(t, t.TempDir())
	must(t, d.ChoosePassword(ctx, pass))
	return d, c
}

func login(t *testing.T, d *DB) string {
	t.Helper()
	tok, err := d.Login(ctx, ip1, pass, "")
	must(t, err)
	return tok
}

// withTOTP switches 2FA on and returns a function giving the code `off` steps from now.
func withTOTP(t *testing.T, d *DB, c *clock) func(off int64) string {
	t.Helper()
	secret, _, err := d.TOTPStart(ctx)
	must(t, err)
	raw, err := b32.DecodeString(secret)
	must(t, err)
	code := func(off int64) string { return hotp(raw, c.now().Unix()/30+off) }
	must(t, d.TOTPConfirm(ctx, code(0)))
	c.add(5 * time.Minute)
	return code
}

// wrongCode is never valid near the current time.
func wrongCode(code func(int64) string) string {
	for i := range 10 {
		s := strings.Repeat(fmt.Sprint(i), 6)
		if s != code(-2) && s != code(-1) && s != code(0) && s != code(1) && s != code(2) {
			return s
		}
	}
	panic("unreachable")
}

func TestPasswordRules(t *testing.T) {
	d, _ := openAt(t, t.TempDir())
	if done, err := d.SetUp(ctx); done || err != nil {
		t.Fatal(done, err)
	}
	_, err := d.Login(ctx, ip1, "", "")
	wantErr(t, err, core.ErrBadLogin)
	for _, p := range []string{"", "elevenchars", strings.Repeat("é", 11), strings.Repeat("x", maxPassword+1)} {
		wantErr(t, d.ChoosePassword(ctx, p), ErrPasswordLength)
	}
	wantErr(t, d.ChangePassword(ctx, pass, pass+"2"), ErrNotSetUp)
	_, _, err = d.TOTPStart(ctx)
	wantErr(t, err, ErrNotSetUp)
	must(t, d.ChoosePassword(ctx, strings.Repeat("é", 12)))
	if done, err := d.SetUp(ctx); !done || err != nil {
		t.Fatal(done, err)
	}
	wantErr(t, d.ChoosePassword(ctx, pass), ErrAlreadySetUp)
	_, err = d.Login(ctx, ip1, pass, "")
	wantErr(t, err, core.ErrBadLogin)
	_, err = d.Login(ctx, ip1, strings.Repeat("é", 12), "")
	must(t, err)
	wantErr(t, d.ChangePassword(ctx, strings.Repeat("é", 12), "short"), ErrPasswordLength)
}

func TestRealHashSettings(t *testing.T) {
	d, _ := openAt(t, t.TempDir())
	d.kdf = defaultKDF
	must(t, d.ChoosePassword(ctx, pass))
	login(t, d)
	a, err := d.account(ctx, d.sql)
	must(t, err)
	if a.KDF != defaultKDF || len(a.Salt) != 16 || len(a.Hash) != 32 {
		t.Fatalf("%+v", a.KDF)
	}
}

func TestChoosePasswordOnce(t *testing.T) {
	d, _ := openAt(t, t.TempDir())
	var won atomic.Int32
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			err := d.ChoosePassword(ctx, fmt.Sprintf("password number %d", i))
			if err == nil {
				won.Add(1)
			} else if !errors.Is(err, ErrAlreadySetUp) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if won.Load() != 1 {
		t.Fatalf("%d people set the password", won.Load())
	}
}

func TestSessions(t *testing.T) {
	d, _ := authDB(t)
	a, b := login(t, d), login(t, d)
	if a == b || !d.Valid(ctx, a) || !d.Valid(ctx, b) {
		t.Fatal("sessions")
	}
	raw, err := base64.RawURLEncoding.DecodeString(a)
	if err != nil || len(raw) != 32 {
		t.Fatal("token is not 32 bytes")
	}
	sum := sha256.Sum256(raw)
	var n int
	must(t, d.sql.QueryRow(`SELECT count(*) FROM sessions WHERE hash = ?`, sum[:]).Scan(&n))
	if n != 1 {
		t.Fatal("hash not stored")
	}
	stored := base64.RawURLEncoding.EncodeToString(sum[:])
	for _, bad := range []string{"", "x", a + "A", a[:42], a + "\n", strings.Repeat("A", 43), stored} {
		if d.Valid(ctx, bad) {
			t.Fatalf("%q accepted", bad)
		}
	}
	must(t, d.Logout(ctx, a))
	must(t, d.Logout(ctx, a))
	must(t, d.Logout(ctx, "junk"))
	if d.Valid(ctx, a) || !d.Valid(ctx, b) {
		t.Fatal("logout ended the wrong session")
	}
}

func TestSessionExpiry(t *testing.T) {
	d, c := authDB(t)
	used, idle := login(t, d), login(t, d)
	for range 5 { // 100 days of regular use
		c.add(20 * 24 * time.Hour)
		if !d.Valid(ctx, used) {
			t.Fatal("a session in use ended")
		}
	}
	if d.Valid(ctx, idle) {
		t.Fatal("an unused session lived on")
	}
	c.add(sessionLife - time.Second)
	if !d.Valid(ctx, used) {
		t.Fatal("ended too early")
	}
	c.add(sessionLife)
	if d.Valid(ctx, used) {
		t.Fatal("ended too late")
	}
	login(t, d) // also clears old ones
	var n int
	must(t, d.sql.QueryRow(`SELECT count(*) FROM sessions`).Scan(&n))
	if n != 1 {
		t.Fatalf("%d sessions stored", n)
	}
}

func TestChangePassword(t *testing.T) {
	d, _ := authDB(t)
	mine, other := login(t, d), login(t, d)
	wantErr(t, d.ChangePassword(ctx, "not the password", "another long one"), core.ErrBadLogin)
	if !d.Valid(ctx, other) {
		t.Fatal("a failed change ended a session")
	}
	must(t, d.ChangePassword(WithSession(ctx, mine), pass, "another long one"))
	if !d.Valid(ctx, mine) || d.Valid(ctx, other) {
		t.Fatal("only the other session should have ended")
	}
	_, err := d.Login(ctx, ip1, pass, "")
	wantErr(t, err, core.ErrBadLogin)
	tok, err := d.Login(ctx, ip1, "another long one", "")
	must(t, err)
	must(t, d.ChangePassword(ctx, "another long one", pass))
	if d.Valid(ctx, mine) || d.Valid(ctx, tok) {
		t.Fatal("without a known session, all must end")
	}
}

// A login with the old password that is still being checked while the password
// changes must not end up with a session.
func TestLoginDuringPasswordChange(t *testing.T) {
	d, _ := authDB(t)
	for i := range 20 {
		old, next := fmt.Sprintf("password number %d", i), fmt.Sprintf("password number %d", i+1)
		if i == 0 {
			old = pass
		}
		var tok string
		var wg sync.WaitGroup
		wg.Go(func() { tok, _ = d.Login(ctx, fmt.Sprintf("198.51.100.%d", i), old, "") })
		wg.Go(func() {
			if err := d.ChangePassword(ctx, old, next); err != nil {
				t.Error(err)
			}
		})
		wg.Wait()
		if d.Valid(ctx, tok) {
			t.Fatal("a session from the old password survived")
		}
		d.logins = limiter{}
	}
}

func TestHOTPVectors(t *testing.T) {
	key := []byte("12345678901234567890")
	// RFC 4226, appendix D.
	for i, want := range strings.Fields("755224 287082 359152 969429 338314 254676 287922 162583 399871 520489") {
		if got := hotp(key, int64(i)); got != want {
			t.Errorf("step %d: %s, want %s", i, got, want)
		}
	}
	// RFC 6238, appendix B (SHA1), last six of eight digits.
	for at, want := range map[int64]string{
		59: "94287082", 1111111109: "07081804", 1111111111: "14050471",
		1234567890: "89005924", 2000000000: "69279037", 20000000000: "65353130",
	} {
		if step, ok := checkTOTP(key, want[2:], time.Unix(at, 0), 0); !ok || step != at/30 {
			t.Errorf("time %d: %v %v", at, step, ok)
		}
	}
}

func TestTOTPWindow(t *testing.T) {
	key, now := []byte("12345678901234567890"), time.Unix(1111111111, 0)
	cur := now.Unix() / 30
	for off := int64(-3); off <= 3; off++ {
		_, ok := checkTOTP(key, hotp(key, cur+off), now, 0)
		if want := off >= -1 && off <= 1; ok != want {
			t.Errorf("offset %d: %v", off, ok)
		}
	}
	for _, bad := range []string{"", "1", "14050471", "05047", "0504710", "٠٥٠٤٧١"} {
		if _, ok := checkTOTP(key, bad, now, 0); ok {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestTOTPFlow(t *testing.T) {
	d, c := authDB(t)
	wantErr(t, d.TOTPConfirm(ctx, "123456"), ErrTOTPNotStarted)
	wantErr(t, d.TOTPDisable(ctx, pass, "123456"), ErrTOTPOff)
	secret, link, err := d.TOTPStart(ctx)
	must(t, err)
	u, err := url.Parse(link)
	must(t, err)
	if u.Scheme != "otpauth" || u.Host != "totp" || u.Query().Get("secret") != secret || strings.Contains(link, "+") {
		t.Fatalf("link %q", link)
	}
	raw, err := b32.DecodeString(secret)
	if err != nil || len(raw) != 20 {
		t.Fatal("secret", err)
	}
	code := func(off int64) string { return hotp(raw, c.now().Unix()/30+off) }

	// Not active until confirmed.
	if on, _ := d.TOTPEnabled(ctx); on {
		t.Fatal("active too early")
	}
	login(t, d)
	wantErr(t, d.TOTPConfirm(ctx, wrongCode(code)), core.ErrBadLogin)
	// Starting again replaces the waiting secret, and it does not wait for ever.
	oldCode := code(0)
	secret, _, err = d.TOTPStart(ctx)
	must(t, err)
	raw, _ = b32.DecodeString(secret)
	if oldCode != code(-1) && oldCode != code(0) && oldCode != code(1) {
		wantErr(t, d.TOTPConfirm(ctx, oldCode), core.ErrBadLogin)
	}
	c.add(pendingLife + time.Second)
	wantErr(t, d.TOTPConfirm(ctx, code(0)), ErrTOTPNotStarted)
	secret, _, err = d.TOTPStart(ctx)
	must(t, err)
	raw, _ = b32.DecodeString(secret)
	used := code(0)
	must(t, d.TOTPConfirm(ctx, used[:3]+" "+used[3:]))
	if on, err := d.TOTPEnabled(ctx); !on || err != nil {
		t.Fatal("not active", err)
	}
	_, _, err = d.TOTPStart(ctx)
	wantErr(t, err, ErrTOTPOn)
	wantErr(t, d.TOTPConfirm(ctx, code(1)), ErrTOTPOn)

	// The confirmation code is used up.
	_, err = d.Login(ctx, ip1, pass, used)
	wantErr(t, err, core.ErrBadLogin)
	c.add(2 * time.Minute)

	// A missing code is only admitted to someone who knows the password.
	_, err = d.Login(ctx, ip1, "not the password", "")
	wantErr(t, err, core.ErrBadLogin)
	_, err = d.Login(ctx, ip1, "not the password", code(0))
	wantErr(t, err, core.ErrBadLogin)
	_, err = d.Login(ctx, ip1, pass, " ")
	wantErr(t, err, core.ErrNeedCode)
	now := code(0)
	_, err = d.Login(ctx, ip1, pass, now)
	must(t, err)

	// Switching off needs both.
	c.add(2 * time.Minute)
	wantErr(t, d.TOTPDisable(ctx, "not the password", code(0)), core.ErrBadLogin)
	wantErr(t, d.TOTPDisable(ctx, pass, ""), core.ErrNeedCode)
	wantErr(t, d.TOTPDisable(ctx, pass, wrongCode(code)), core.ErrBadLogin)
	if on, _ := d.TOTPEnabled(ctx); !on {
		t.Fatal("switched off")
	}
	must(t, d.TOTPDisable(ctx, pass, code(0)))
	if on, _ := d.TOTPEnabled(ctx); on {
		t.Fatal("still on")
	}
	login(t, d)
}

func TestTOTPReplay(t *testing.T) {
	d, c := authDB(t)
	code := withTOTP(t, d, c)
	before, now, next := code(-1), code(0), code(1)
	_, err := d.Login(ctx, ip1, pass, now)
	must(t, err)
	for _, s := range []string{now, before} { // used, and older than the used one
		_, err = d.Login(ctx, ip1, pass, s)
		wantErr(t, err, core.ErrBadLogin)
	}
	wantErr(t, d.TOTPDisable(ctx, pass, now), core.ErrBadLogin)
	_, err = d.Login(ctx, ip1, pass, next)
	must(t, err)
	// Changing the password must not forget which codes were used.
	must(t, d.ChangePassword(ctx, pass, pass+"2"))
	_, err = d.Login(ctx, ip1, pass+"2", next)
	wantErr(t, err, core.ErrBadLogin)
}

func TestTOTPReplayAfterRestart(t *testing.T) {
	dir := t.TempDir()
	d, c := openAt(t, dir)
	must(t, d.ChoosePassword(ctx, pass))
	code := withTOTP(t, d, c)
	s := code(0)
	_, err := d.Login(ctx, ip1, pass, s)
	must(t, err)
	must(t, d.Close())
	d, c2 := openAt(t, dir)
	c2.t = c.now()
	_, err = d.Login(ctx, ip1, pass, s)
	wantErr(t, err, core.ErrBadLogin)
}

func TestTOTPReplayAtOnce(t *testing.T) {
	d, c := authDB(t)
	s := withTOTP(t, d, c)(0)
	var won atomic.Int32
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			_, err := d.Login(ctx, fmt.Sprintf("198.51.100.%d", i), pass, s)
			if err == nil {
				won.Add(1)
			} else if !errors.Is(err, core.ErrBadLogin) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if won.Load() != 1 {
		t.Fatalf("one code worked %d times", won.Load())
	}
}

// fail makes wrong guesses until refused and returns how many were looked at.
func fail(t *testing.T, d *DB, ip string) (n int) {
	t.Helper()
	for ; n < 1000; n++ {
		_, err := d.Login(ctx, ip, "wrong wrong wrong", "")
		if errors.Is(err, core.ErrTooMany) {
			return n
		}
		wantErr(t, err, core.ErrBadLogin)
	}
	t.Fatal("never refused")
	return
}

func TestLimiterPerIP(t *testing.T) {
	d, c := authDB(t)
	if n := fail(t, d, ip1); n != ipPolicy.free {
		t.Fatalf("%d guesses", n)
	}
	_, err := d.Login(ctx, ip1, pass, "")
	wantErr(t, err, core.ErrTooMany)
	_, err = d.Login(ctx, "192.0.2.2", pass, "")
	must(t, err) // someone else may still log in
	// The wait doubles up to the maximum.
	for _, w := range []time.Duration{30, 60, 120, 240, 480, 900, 900} {
		c.add(w*time.Second - time.Second)
		if n := fail(t, d, ip1); n != 0 {
			t.Fatalf("let in before %v", w*time.Second)
		}
		c.add(time.Second)
		if n := fail(t, d, ip1); n != 1 {
			t.Fatalf("%d guesses after %v", n, w*time.Second)
		}
	}
	// Right password after waiting: forgiven.
	c.add(15 * time.Minute)
	login(t, d)
	if n := fail(t, d, ip1); n != ipPolicy.free {
		t.Fatalf("%d guesses after a login", n)
	}
	c.add(forgetAfter + time.Second)
	if n := fail(t, d, ip1); n != ipPolicy.free {
		t.Fatalf("%d guesses after an hour", n)
	}
}

func TestLimiterGlobal(t *testing.T) {
	d, c := authDB(t)
	for i := range globalPolicy.free {
		_, err := d.Login(ctx, fmt.Sprintf("198.51.100.%d", i), "wrong wrong wrong", "")
		wantErr(t, err, core.ErrBadLogin)
	}
	_, err := d.Login(ctx, "203.0.113.1", pass, "")
	wantErr(t, err, core.ErrTooMany)
	// A login gets through after the wait, but does not reset the count.
	c.add(globalPolicy.base)
	_, err = d.Login(ctx, "203.0.113.1", pass, "")
	must(t, err)
	_, err = d.Login(ctx, "203.0.113.2", "wrong wrong wrong", "")
	wantErr(t, err, core.ErrBadLogin)
	_, err = d.Login(ctx, "203.0.113.3", pass, "")
	wantErr(t, err, core.ErrTooMany)
	c.add(globalPolicy.base) // now it is double
	_, err = d.Login(ctx, "203.0.113.3", pass, "")
	wantErr(t, err, core.ErrTooMany)
	if w := globalPolicy.wait(1 << 20); w != globalPolicy.max {
		t.Fatalf("longest wait %v", w)
	}
}

func TestLimiterBurst(t *testing.T) {
	d, _ := authDB(t)
	var looked atomic.Int32
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			if _, err := d.Login(ctx, ip1, "wrong wrong wrong", ""); errors.Is(err, core.ErrBadLogin) {
				looked.Add(1)
			}
		})
	}
	wg.Wait()
	if int(looked.Load()) != ipPolicy.free {
		t.Fatalf("%d parallel guesses were checked", looked.Load())
	}
}

func TestLimiterCodes(t *testing.T) {
	d, c := authDB(t)
	code := withTOTP(t, d, c)
	// Missing codes are not wrong guesses, and do not forgive any either.
	for range 4 {
		_, err := d.Login(ctx, ip1, pass, wrongCode(code))
		wantErr(t, err, core.ErrBadLogin)
	}
	for range 30 {
		_, err := d.Login(ctx, ip1, pass, "")
		wantErr(t, err, core.ErrNeedCode)
	}
	_, err := d.Login(ctx, ip1, pass, wrongCode(code))
	wantErr(t, err, core.ErrBadLogin)
	_, err = d.Login(ctx, ip1, pass, code(0))
	wantErr(t, err, core.ErrTooMany)
	// After the wait both steps of one login work, with no wait in between.
	c.add(ipPolicy.base)
	_, err = d.Login(ctx, ip1, pass, "")
	wantErr(t, err, core.ErrNeedCode)
	_, err = d.Login(ctx, ip1, pass, code(0))
	must(t, err)
}

func TestLimiterInsideSession(t *testing.T) {
	d, c := authDB(t)
	for range accountPolicy.free {
		wantErr(t, d.ChangePassword(ctx, "not the password", pass), core.ErrBadLogin)
	}
	wantErr(t, d.ChangePassword(ctx, pass, pass), core.ErrTooMany)
	wantErr(t, d.TOTPDisable(ctx, pass, "1"), core.ErrTooMany)
	login(t, d) // the login page is counted apart
	c.add(accountPolicy.base)
	must(t, d.ChangePassword(ctx, pass, pass))
}

func TestLimiterMemory(t *testing.T) {
	var l limiter
	now := time.Unix(1_800_000_000, 0)
	for i := range 5 * maxIPs {
		now = now.Add(globalPolicy.max)
		if _, ok := l.begin(fmt.Sprintf("10.%d.%d.%d", i>>16, i>>8&255, i&255), now); !ok {
			t.Fatal("refused")
		}
		if len(l.ips) > maxIPs {
			t.Fatalf("%d addresses remembered", len(l.ips))
		}
	}
	// When full, the one seen longest ago goes first.
	l = limiter{ips: map[string]*bucket{}}
	for i := range maxIPs {
		l.ips[fmt.Sprint(i)] = &bucket{n: 1, last: now.Add(time.Duration(i-maxIPs) * time.Second)}
	}
	l.begin("192.0.2.9", now)
	if l.ips["0"] != nil || l.ips["1"] == nil || l.ips["192.0.2.9"] == nil || len(l.ips) != maxIPs {
		t.Fatal("wrong address forgotten")
	}
}

func TestIPKey(t *testing.T) {
	for in, want := range map[string]string{
		"192.0.2.1": "192.0.2.1", "192.0.2.1:99": "192.0.2.1", "::ffff:192.0.2.1": "192.0.2.1",
		"2001:db8::1": "2001:db8::/64", "2001:db8::2:3": "2001:db8::/64", "[2001:db8::1]:80": "2001:db8::/64",
		"fe80::1%eth0": "fe80::/64", "": "unknown", strings.Repeat("x", 1<<20): "unknown",
	} {
		if got := ipKey(in); got != want {
			t.Errorf("%.40q: %q, want %q", in, got, want)
		}
	}
}
