package store

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/url"
	"strings"
	"time"
)

const (
	totpPeriod = 30
	totpName   = "Tracker Isolation Manager"
)

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

func newTOTPSecret() []byte {
	s := make([]byte, 20)
	rand.Read(s)
	return s
}

func totpURL(secret []byte) string {
	q := url.Values{
		"secret": {b32.EncodeToString(secret)}, "issuer": {totpName},
		"algorithm": {"SHA1"}, "digits": {"6"}, "period": {"30"},
	}
	// Some authenticator apps show "+" literally, so spaces must be %20.
	return "otpauth://totp/" + url.PathEscape(totpName) + ":owner?" +
		strings.ReplaceAll(q.Encode(), "+", "%20")
}

// hotp is RFC 4226 with 6 digits.
func hotp(secret []byte, step int64) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(step))
	m := hmac.New(sha1.New, secret)
	m.Write(msg[:])
	sum := m.Sum(nil)
	off := sum[len(sum)-1] & 0xf
	v := binary.BigEndian.Uint32(sum[off:]) & 0x7fffffff
	return fmt.Sprintf("%06d", v%1_000_000)
}

// cleanCode drops spaces, because apps show "123 456".
func cleanCode(s string) string { return strings.Join(strings.Fields(s), "") }

// checkTOTP returns the time step the code belongs to. Steps up to and
// including last were used before and are refused.
func checkTOTP(secret []byte, code string, now time.Time, last int64) (step int64, ok bool) {
	cur := now.Unix() / totpPeriod
	for s := cur - 1; s <= cur+1; s++ {
		match := subtle.ConstantTimeCompare([]byte(hotp(secret, s)), []byte(code)) == 1
		if match && s > last {
			step, ok = s, true
		}
	}
	return step, ok
}
