package api

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/ratelimit"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Guards for creates on open pages (contract 0109 §5). An open page has no secret in its address, so these are the
// only line: a bucket per address, a form token the page fetched at least 2 s earlier, a honeypot key, and a cap on
// the link's creates per day.

var (
	portalOpenCreateRate   = ratelimit.Rate{RPS: 1.0 / 30, Burst: 5} // "poc:"+addr, order and intake together
	portalOpenEstimateRate = ratelimit.Rate{RPS: 1, Burst: 15}       // "poe:"+addr
)

const (
	portalFormMinAge, portalFormMaxAge          = 2 * time.Second, 10 * time.Minute
	portalTextMax                               = 1000
	portalCatalogueBodyMax, portalIntakeBodyMax = 16 << 10, 8 << 10

	portalFormKid  = "portal-form" // rk_keys row of the form key
	msgFormStale   = "Formulir perlu dimuat ulang. Coba kirim lagi."
	msgDailyMax    = "Halaman ini sedang ramai, coba lagi besok atau hubungi kami"
	msgPortalText  = "Isian terlalu panjang (paling banyak 1000 karakter)."
	msgPortalNoTxt = "Isian harus berupa teks."
)

// portalFormKey is the key that signs form tokens and salts address hashes: 32 random bytes in rk_keys (kid
// 'portal-form', alg 'HS256', base64 in private_pem), made by the first caller of any process and kept in s after the
// first read.
func (s *Server) portalFormKey(ctx context.Context) ([]byte, error) {
	s.formKeyMu.Lock()
	defer s.formKeyMu.Unlock()
	if s.formKey != nil {
		return s.formKey, nil
	}
	read := func() ([]byte, error) {
		res, err := s.DB.Query(ctx, `select private_pem from rk_keys where kid = $1`, portalFormKid)
		if err != nil || len(res.Rows) == 0 {
			return nil, err
		}
		v, _ := res.Rows[0][0].(string)
		k, err := base64.StdEncoding.DecodeString(v)
		if err != nil || len(k) != 32 {
			return nil, errors.New("rk_keys: portal form key is not 32 bytes of base64")
		}
		return k, nil
	}
	k, err := read()
	if err == nil && k == nil {
		b := make([]byte, 32)
		if _, err := rand.Read(b); err != nil {
			return nil, err
		}
		// another process may make it at the same time: its key wins, and both read the one stored
		if _, err := s.DB.Exec(ctx, `insert into rk_keys (kid, alg, private_pem) values ($1, 'HS256', $2) on conflict (kid) do nothing`,
			portalFormKid, base64.StdEncoding.EncodeToString(b)); err != nil {
			return nil, err
		}
		k, err = read()
		if err == nil && k == nil {
			err = errors.New("rk_keys: portal form key missing after insert")
		}
	}
	if err != nil {
		return nil, err
	}
	s.formKey = k
	return k, nil
}

func portalFormMAC(key []byte, hit *portalHit, unix string) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(hit.org + "|" + hit.page.Name + "|" + hit.id + "|" + unix))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// portalFormToken is "<unix>.<base64url(hmac-sha256(key, org|page|link|unix))>": it is good for this link only.
func portalFormToken(key []byte, hit *portalHit, issued time.Time) string {
	unix := strconv.FormatInt(issued.Unix(), 10)
	return unix + "." + portalFormMAC(key, hit, unix)
}

// portalFormCheck: token was made for hit with key, at least portalFormMinAge and at most portalFormMaxAge before now.
func portalFormCheck(key []byte, hit *portalHit, token string, now time.Time) bool {
	unix, _, found := strings.Cut(token, ".")
	if !found || unix == "" || len(token) > 128 {
		return false
	}
	n, err := strconv.ParseInt(unix, 10, 64)
	if err != nil {
		return false
	}
	// the expected token is rebuilt from n: a time written another way ("+…", "0…") never matches
	if !hmac.Equal([]byte(portalFormToken(key, hit, time.Unix(n, 0))), []byte(token)) {
		return false
	}
	age := now.Sub(time.Unix(n, 0))
	return age >= portalFormMinAge && age <= portalFormMaxAge
}

// portalForm is a fresh form token for hit, issued now (the engine's clock), for {base}/data to answer as `form`.
func (s *Server) portalForm(ctx context.Context, hit *portalHit) (string, error) {
	k, err := s.portalFormKey(ctx)
	if err != nil {
		return "", err
	}
	return portalFormToken(k, hit, s.Engine.Now()), nil
}

// portalAddrHash is an address as the audit keeps it: hex(hmac(key, "addr|"+day+"|"+addr))[:16]. It changes every
// day (day is the organisation's date), so two days' creates from one address cannot be joined.
func portalAddrHash(key []byte, day, addr string) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte("addr|" + day + "|" + addr))
	return hex.EncodeToString(m.Sum(nil))[:16]
}

// portalIdemScope is the idempotency actor of a create on an open link: the open actor and the address as a hash
// (salted with the portal form key and the fixed word "idem", so it does not change with the day and replays keep
// matching), never the address itself (rk_idempotency.actor is kept for a day).
func (s *Server) portalIdemScope(ctx context.Context, hit *portalHit) (string, error) {
	key, err := s.portalFormKey(ctx)
	if err != nil {
		return "", err
	}
	return hit.actor.ID + "|" + portalAddrHash(key, "idem", hit.addr), nil
}

// portalOpenBucket takes a token of key under rate from the portal limiter; false means 429 rate_limited (with
// Retry-After) was written. The create guard uses "poc:"+hit.addr; an open page's estimate uses "poe:"+hit.addr with
// portalOpenEstimateRate.
func (s *Server) portalOpenBucket(w http.ResponseWriter, r *http.Request, key string, rate ratelimit.Rate) bool {
	if _, err := s.portal.Wait(r.Context(), key, rate); err != nil {
		s.portalMiss(w, http.StatusTooManyRequests, err, nil)
		return false
	}
	return true
}

// portalReadBody parses the body as a JSON object; false means 400 was written. It applies no cap of its own: on an
// open link portalIdempotent has already read the body under its cap (413 portal_body_too_large) and left a buffered
// copy in r.Body, so this must run inside portalIdempotent's run.
func portalReadBody(w http.ResponseWriter, r *http.Request) (map[string]any, bool) {
	var m map[string]any
	if err := readJSON(r, &m); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", "Isian tidak bisa dibaca.")
		return nil, false
	}
	if m == nil {
		m = map[string]any{}
	}
	return m, true
}

// portalDayStart is the start of today in the organisation's time zone, and today's date there.
func (s *Server) portalDayStart() (time.Time, string) {
	now := s.Engine.Now().In(s.Engine.Location())
	y, m, d := now.Date()
	start := time.Date(y, m, d, 0, 0, 0, 0, now.Location())
	return start, start.Format("2006-01-02")
}

// portalOpenGuard runs, in this order: the create bucket (429 rate_limited + Retry-After), the body (400 when it is
// no JSON object; its size was capped before, see portalReadBody), the honeypot (a non-empty body["website"] →
// honey == true, nothing else checked, nothing written: the caller answers 201 and creates nothing), the form token
// body["form"] (400 portal_form_stale), and the day's count of the link's creates against daily (429
// portal_daily_max). ok == false means the answer was written. The body comes back without its "form" and
// "website" keys. It must run inside portalIdempotent's run.
func (s *Server) portalOpenGuard(w http.ResponseWriter, r *http.Request, hit *portalHit, daily int) (body map[string]any, honey, ok bool) {
	if !s.portalOpenBucket(w, r, "poc:"+hit.addr, portalOpenCreateRate) {
		return nil, false, false
	}
	body, ok = portalReadBody(w, r)
	if !ok {
		return nil, false, false
	}
	if hp, isStr := body["website"].(string); strings.TrimSpace(hp) != "" || (!isStr && body["website"] != nil) {
		return nil, true, true
	}
	form, _ := body["form"].(string)
	delete(body, "form")
	delete(body, "website")
	ctx := pg.WithOrg(r.Context(), hit.org)
	key, err := s.portalFormKey(ctx)
	if err != nil {
		s.portalMiss(w, http.StatusInternalServerError, fmt.Errorf("form key: %w", err), nil)
		return nil, false, false
	}
	if !portalFormCheck(key, hit, form, s.Engine.Now()) {
		writeError(w, http.StatusBadRequest, "portal_form_stale", msgFormStale)
		return nil, false, false
	}
	if daily <= 0 {
		s.portalMiss(w, http.StatusInternalServerError, fmt.Errorf("open page %s: no daily limit", hit.page.Name), nil)
		return nil, false, false
	}
	start, _ := s.portalDayStart()
	n, err := s.portalCountOrders(ctx, hit, portalCount{CreatedBy: hit.actor.ID, Since: start})
	if err != nil {
		s.portalMiss(w, http.StatusInternalServerError, fmt.Errorf("open page %s: day's count: %w", hit.page.Name, err), nil)
		return nil, false, false
	}
	if n >= daily {
		writeError(w, http.StatusTooManyRequests, "portal_daily_max", msgDailyMax)
		return nil, false, false
	}
	return body, false, true
}

// portalOpenText is a visitor's text: trimmed, control characters (but "\n" when multiline; "\r\n" counts as one)
// become spaces. A value that is no string, or longer than portalTextMax characters, is 400 portal_text; nil is "".
// The caller sets the refusal's key.
func portalOpenText(v any, multiline bool) (string, *portalErr) {
	if v == nil {
		return "", nil
	}
	str, ok := v.(string)
	if !ok {
		return "", badBody("portal_text", msgPortalNoTxt)
	}
	str = strings.ReplaceAll(str, "\r\n", "\n")
	str = strings.Map(func(c rune) rune {
		if c == '\n' && multiline {
			return c
		}
		if unicode.IsControl(c) {
			return ' '
		}
		return c
	}, strings.ToValidUTF8(str, "�"))
	str = strings.TrimSpace(str)
	if utf8.RuneCountInString(str) > portalTextMax {
		return "", badBody("portal_text", msgPortalText)
	}
	return str, nil
}

// portalOpenAudit writes portal.open.create for a record an open page made: actor the open link, data the page, the
// link and the address as a hash salted with the day (never the address, a phone or an email), plus extra (an intake's
// file count and consent hash, contract 0129).
func (s *Server) portalOpenAudit(ctx context.Context, r *http.Request, hit *portalHit, target string, extra map[string]any) {
	addr := hit.addr
	if addr == "" {
		addr = s.clientKey(r)
	}
	data := map[string]any{"page": hit.page.Name, "link": hit.id}
	for k, v := range extra {
		data[k] = v
	}
	if key, err := s.portalFormKey(ctx); err == nil {
		_, day := s.portalDayStart()
		data["addr"] = portalAddrHash(key, day, addr)
	} else {
		s.logf("portal: form key for audit of %s: %v", hit.id, err)
	}
	if err := store.Audit(pg.WithOrg(ctx, hit.org), s.DB, hit.org, hit.actor.ID, "portal.open.create", target, hit.page.Name, data); err != nil {
		s.logf("portal: audit open create %s: %v", hit.id, err)
	}
}
