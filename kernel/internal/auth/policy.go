package auth

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode/utf8"
)

// Password policy (contract 0099 §1): a minimum length, and optionally a check against known leaked passwords, when
// a password is set or changed (never at sign-in).

// DefaultPasswordMinLength is auth.password_min_length when system.rk does not set it.
const DefaultPasswordMinLength = 12

// WeakPasswordError is a password shorter than the minimum (or longer than bcrypt reads); errors.Is(err,
// ErrWeakPassword) holds.
type WeakPasswordError struct {
	Min     int
	TooLong bool
}

func (e *WeakPasswordError) Error() string {
	if e.TooLong {
		return "Kata sandi paling panjang 72 byte."
	}
	return fmt.Sprintf("Kata sandi minimal %d karakter.", e.Min)
}

func (e *WeakPasswordError) Is(target error) bool { return target == ErrWeakPassword }

// ErrBreachedPassword is a password found in a breach list.
var ErrBreachedPassword = errors.New("Kata sandi ini pernah bocor di internet. Pilih kata sandi lain.")

// MinPasswordLength is auth.password_min_length: DefaultPasswordMinLength when unset, clamped to 8–64.
func (s *Service) MinPasswordLength() int {
	n := DefaultPasswordMinLength
	if s.PasswordMin != nil {
		if v := s.PasswordMin(); v > 0 {
			n = v
		}
	}
	return min(max(n, 8), 64)
}

// CheckNewPassword applies the policy to a password being set: *WeakPasswordError, ErrBreachedPassword or nil. A
// breach source that cannot answer lets the password through (fail open, logged).
func (s *Service) CheckNewPassword(ctx context.Context, pw string) error {
	if len(pw) > 72 {
		return &WeakPasswordError{Min: s.MinPasswordLength(), TooLong: true}
	}
	if utf8.RuneCountInString(pw) < s.MinPasswordLength() {
		return &WeakPasswordError{Min: s.MinPasswordLength()}
	}
	if s.Breach == nil {
		return nil
	}
	b := s.Breach()
	if b == nil {
		return nil
	}
	if b.Log == nil {
		b.Log = s.Log
	}
	if b.Breached(ctx, pw) {
		return ErrBreachedPassword
	}
	return nil
}

// PwnedRangeURL is the public k-anonymity range API of the breached-password corpus. It is fixed here, not in
// system.rk, so a company that controls system.rk cannot point the kernel's request elsewhere.
const PwnedRangeURL = "https://api.pwnedpasswords.com/range/"

// BreachCheck is auth.breached_passwords: Online asks the range API (only the first 5 hex characters of the SHA-1
// leave the kernel, with Add-Padding), List names a file of SHA-1 hashes sorted by hash (HASH or HASH:count per
// line), searched on disk.
type BreachCheck struct {
	Online bool
	List   string
	// Endpoint replaces PwnedRangeURL (tests); HTTP the client (nil: 3-second timeout).
	Endpoint string
	HTTP     *http.Client
	Log      func(format string, args ...any)
}

func (b *BreachCheck) logf(format string, args ...any) {
	if b.Log != nil {
		b.Log(format, args...)
	}
}

// Breached reports whether pw is in the list or the online corpus. Any source that cannot answer counts as "not
// found" and is logged without the password or its hash.
func (b *BreachCheck) Breached(ctx context.Context, pw string) bool {
	sum := sha1.Sum([]byte(pw))
	h := strings.ToUpper(hex.EncodeToString(sum[:]))
	if b.List != "" {
		found, err := searchSortedHashes(b.List, h)
		if err != nil {
			b.logf("breached-password check unavailable: list: %v", err)
		} else if found {
			return true
		}
	}
	if b.Online {
		found, err := b.online(ctx, h)
		if err != nil {
			b.logf("breached-password check unavailable: online: %v", err)
			return false
		}
		return found
	}
	return false
}

func (b *BreachCheck) online(ctx context.Context, h string) (bool, error) {
	base := b.Endpoint
	if base == "" {
		base = PwnedRangeURL
	}
	c := b.HTTP
	if c == nil {
		c = &http.Client{Timeout: 3 * time.Second}
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", base+h[:5], nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Add-Padding", "true")
	req.Header.Set("User-Agent", "rangka-kernel")
	resp, err := c.Do(req)
	if err != nil {
		return false, errors.New("the service did not answer")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return false, fmt.Errorf("the service answered %d", resp.StatusCode)
	}
	suffix := h[5:]
	sc := bufio.NewScanner(io.LimitReader(resp.Body, 4<<20))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		s, count, _ := strings.Cut(line, ":")
		if strings.EqualFold(s, suffix) && strings.TrimSpace(count) != "0" { // count 0 is padding
			return true, nil
		}
	}
	return false, sc.Err()
}

// searchSortedHashes binary-searches a file of SHA-1 hex lines sorted by hash (upper or lower case, optionally
// ":count") for h, reading only a few blocks of it.
func searchSortedHashes(path, h string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return false, err
	}
	lo, hi := int64(0), st.Size()
	buf := make([]byte, 256)
	// lineAt returns the first whole line that starts at or after off, and where it starts
	lineAt := func(off int64) (string, int64, error) {
		start := off
		if off > 0 {
			// skip to the next line start
			for {
				n, err := f.ReadAt(buf, start-1)
				if n == 0 {
					return "", hi, err
				}
				if i := bytes.IndexByte(buf[:n], '\n'); i >= 0 {
					start += int64(i)
					break
				}
				start += int64(n)
			}
		}
		if start >= st.Size() {
			return "", st.Size(), nil
		}
		n, err := f.ReadAt(buf, start)
		if n == 0 {
			return "", st.Size(), err
		}
		line := buf[:n]
		if i := bytes.IndexByte(line, '\n'); i >= 0 {
			line = line[:i]
		}
		hash, _, _ := strings.Cut(strings.TrimSpace(string(line)), ":")
		return strings.ToUpper(hash), start, nil
	}
	for lo < hi {
		mid := lo + (hi-lo)/2
		line, start, err := lineAt(mid)
		if err != nil && err != io.EOF {
			return false, err
		}
		switch {
		case start >= hi || line == "":
			hi = mid
		case line == h:
			return true, nil
		case line < h:
			lo = start + 1 // the hash, if present, starts after this line
		default:
			hi = mid
		}
	}
	return false, nil
}
