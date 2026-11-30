package auth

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

// TOTP of contract 0100 §3: RFC 6238 with HMAC-SHA-1, 6 digits, 30-second steps, one step of drift either side.
const (
	TOTPDigits = 6
	TOTPPeriod = 30 // seconds
	TOTPDrift  = 1  // steps accepted before and after the current one
	totpSecret = 20 // bytes of a new secret
)

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// NewTOTPSecret returns 20 random bytes.
func NewTOTPSecret() []byte {
	b := make([]byte, totpSecret)
	rand.Read(b)
	return b
}

// TOTPBase32 is the secret as people type it: base32 without padding.
func TOTPBase32(secret []byte) string { return b32.EncodeToString(secret) }

// TOTPStep is the 30-second step that t falls in.
func TOTPStep(t time.Time) int64 { return t.Unix() / TOTPPeriod }

// TOTPCode is the 6-digit code of secret at step (RFC 4226 dynamic truncation).
func TOTPCode(secret []byte, step int64) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(step))
	m := hmac.New(sha1.New, secret)
	m.Write(msg[:])
	sum := m.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	v := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	return fmt.Sprintf("%06d", v%1000000)
}

// totpMatch returns the step of code within the drift window around now that is later than last (the last step
// already accepted: a replay is refused), or 0 when none matches. It compares every candidate in constant time.
func totpMatch(secret []byte, code string, now time.Time, last int64) int64 {
	if len(code) != TOTPDigits {
		return 0
	}
	cur := TOTPStep(now)
	var found int64
	for d := -TOTPDrift; d <= TOTPDrift; d++ {
		st := cur + int64(d)
		if subtle.ConstantTimeCompare([]byte(TOTPCode(secret, st)), []byte(code)) == 1 && st > last && found == 0 {
			found = st
		}
	}
	return found
}

// TOTPURI is the otpauth:// URI an authenticator app scans.
func TOTPURI(secret []byte, email string) string {
	q := url.Values{"secret": {TOTPBase32(secret)}, "issuer": {"Rangka"}, "algorithm": {"SHA1"},
		"digits": {fmt.Sprint(TOTPDigits)}, "period": {fmt.Sprint(TOTPPeriod)}}
	return "otpauth://totp/" + url.PathEscape("Rangka:"+email) + "?" + q.Encode()
}

// normaliseCode drops spaces and dashes and lowers the case of what a person typed as a code.
func normaliseCode(s string) string {
	return strings.ToLower(strings.Map(func(r rune) rune {
		if r == ' ' || r == '-' || r == '\t' {
			return -1
		}
		return r
	}, strings.TrimSpace(s)))
}

// isTOTPCode reports whether a normalised code is six digits (else it is read as a recovery code).
func isTOTPCode(s string) bool {
	if len(s) != TOTPDigits {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// Recovery codes (contract 0100 §5): 10 codes of 16 characters from an alphabet without look-alikes, in groups of 4.
const (
	RecoveryCodes   = 10
	recoveryLen     = 16
	recoveryChars   = "abcdefghjkmnpqrstuvwxyz23456789"
	recoveryGroupOf = 4
)

// NewRecoveryCode returns one code, formatted abcd-efgh-jkmn-pqrs. Bytes of 248 and up are drawn again, so every
// character is equally likely (248 = 8 × 31).
func NewRecoveryCode() string {
	var b strings.Builder
	buf := make([]byte, 1)
	for n := 0; n < recoveryLen; {
		rand.Read(buf)
		if buf[0] >= 248 {
			continue
		}
		if n > 0 && n%recoveryGroupOf == 0 {
			b.WriteByte('-')
		}
		b.WriteByte(recoveryChars[int(buf[0])%len(recoveryChars)])
		n++
	}
	return b.String()
}

// recoveryHash is how a recovery code is stored: sha256 of its normalised form.
func recoveryHash(code string) string { return HashToken("rk_recovery|" + normaliseCode(code)) }
