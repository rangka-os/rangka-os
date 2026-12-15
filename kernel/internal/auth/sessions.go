package auth

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Session management (contract 0114 §1-§3): where each session was last used, the person's list, ending one, the
// others, or (an owner) every session of a member.

const (
	// MaxSessionsListed is the most sessions GET /api/v1/me/sessions answers.
	MaxSessionsListed = 200
	maxUserAgent      = 400
	maxIP             = 64
	// seenEvery is how stale last_seen_at must be before a request writes it again.
	seenEvery = time.Minute
	// SessionRefLen is the length of a session's id in the API: a prefix of the stored sha256.
	SessionRefLen = 16
)

var sessionRef = regexp.MustCompile(`^[0-9a-f]{16}$`)

// ErrSessionNotFound answers a session id the account does not have (404 not_found).
var ErrSessionNotFound = errors.New("Sesi itu tidak ada atau sudah berakhir.")

func clip(s string, n int) string {
	s = strings.ToValidUTF8(s, "")
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 && !utf8Start(s[len(s)-1]) {
		s = s[:len(s)-1]
	}
	return strings.ToValidUTF8(s, "")
}

func utf8Start(b byte) bool { return b < 0x80 || b >= 0xC0 }

// NoteSession records the address and browser of the session of cookie now (the sign-in routes, contract 0114 §1).
// A failure is not the caller's: it is ignored.
func (s *Service) NoteSession(ctx context.Context, cookie, ip, userAgent string) {
	if cookie == "" {
		return
	}
	s.DB.Query(context.WithoutCancel(ctx), "update rk_sessions set ip = $2, user_agent = $3, last_seen_at = $4 where id = $1",
		HashToken(cookie), clip(ip, maxIP), clip(userAgent, maxUserAgent), s.now())
}

// seen keeps a session's address, browser and last use current (contract 0114 §1): it writes only when the address or
// browser changed or the last write is older than seenEvery. A failure never fails the request.
func (s *Service) seen(ctx context.Context, id, ip, ua, storedIP, storedUA string, last *time.Time) {
	ip, ua = clip(ip, maxIP), clip(ua, maxUserAgent)
	now := s.now()
	if ip == storedIP && ua == storedUA && last != nil && now.Sub(*last) < seenEvery {
		return
	}
	s.DB.Query(context.WithoutCancel(ctx), "update rk_sessions set ip = $2, user_agent = $3, last_seen_at = $4 where id = $1", id, ip, ua, now)
}

// SessionInfo is one session in GET /api/v1/me/sessions.
type SessionInfo struct {
	ID         string          `json:"id"`
	Current    bool            `json:"current"`
	Method     string          `json:"method"`
	System     bool            `json:"system"`
	Pending    bool            `json:"pending"`
	TwoFactor  bool            `json:"two_factor"`
	Browser    string          `json:"browser"`
	OS         string          `json:"os"`
	Device     *SessionDevice  `json:"device"`
	IP         string          `json:"ip"`
	CreatedAt  time.Time       `json:"created_at"`
	LastSeenAt *time.Time      `json:"last_seen_at"`
	ExpiresAt  time.Time       `json:"expires_at"`
	Org        SessionOrgBrief `json:"org"`
}

// SessionDevice is the paired device of a PIN session.
type SessionDevice struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// SessionOrgBrief names the organisation a session is in.
type SessionOrgBrief struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Sessions lists the account's sessions that have not expired, in every organisation: current (the stored id of the
// asking session, "" for none) first, then the most recently used (contract 0114 §2).
func (s *Service) Sessions(ctx context.Context, userID int64, current string) ([]SessionInfo, error) {
	res, err := s.DB.Query(pg.WithOrg(ctx, ""), `select x.id, x.method, x.system, x.stage <> '', x.two_factor, x.user_agent, x.ip, x.created_at,
		x.last_seen_at, x.expires_at, x.org_id, coalesce(o.name, ''), coalesce(x.device_id, ''), coalesce(d.name, d.code, '')
		from rk_sessions x left join rk_orgs o on o.id = x.org_id left join rk_devices d on d.id = x.device_id
		where x.user_id = $1 and x.expires_at > $2 and x.method <> 'support' -- a support session is not theirs (contract 0152 §3.3)
		order by (x.id = $3) desc, coalesce(x.last_seen_at, x.created_at) desc, x.id limit $4`, userID, s.now(), current, MaxSessionsListed)
	if err != nil {
		return nil, err
	}
	out := make([]SessionInfo, 0, len(res.Rows))
	for _, r := range res.Rows {
		id := r[0].(string)
		browser, os := ParseUserAgent(r[5].(string))
		si := SessionInfo{ID: id[:min(SessionRefLen, len(id))], Current: current != "" && id == current, Method: r[1].(string),
			Browser: browser, OS: os, IP: r[6].(string), LastSeenAt: timePtr(r[8]), Org: SessionOrgBrief{ID: r[10].(string), Name: r[11].(string)}}
		si.System, _ = r[2].(bool)
		si.Pending, _ = r[3].(bool)
		si.TwoFactor, _ = r[4].(bool)
		si.CreatedAt, _ = r[7].(time.Time)
		si.ExpiresAt, _ = r[9].(time.Time)
		if dev := r[12].(string); dev != "" {
			si.Device = &SessionDevice{ID: dev, Name: r[13].(string)}
		}
		out = append(out, si)
	}
	return out, nil
}

// EndSession ends the account's session named by ref (the API id); it answers how it was opened and whether it was
// the asking one (current). ErrSessionNotFound when the account has none by that id.
func (s *Service) EndSession(ctx context.Context, u *User, ref, current string) (method string, wasCurrent bool, err error) {
	if !sessionRef.MatchString(ref) {
		return "", false, ErrSessionNotFound
	}
	res, err := s.DB.Query(ctx, "delete from rk_sessions where user_id = $1 and left(id, $3) = $2 returning id, method", u.ID, ref, SessionRefLen)
	if err != nil {
		return "", false, err
	}
	if len(res.Rows) == 0 {
		return "", false, ErrSessionNotFound
	}
	for _, r := range res.Rows {
		if r[0].(string) == current {
			wasCurrent = true
		}
	}
	method = res.Rows[0][1].(string)
	store.Audit(ctx, s.DB, u.Org, u.Email, "auth.session_ended", "user/"+u.Email, "one session ended", map[string]any{"method": method, "current": wasCurrent})
	return method, wasCurrent, nil
}

// EndOtherSessions ends every session of the account except keep (the stored id of the asking one) and answers how
// many it ended.
func (s *Service) EndOtherSessions(ctx context.Context, u *User, keep string) (int, error) {
	res, err := s.DB.Query(ctx, "delete from rk_sessions where user_id = $1 and id <> $2 returning id", u.ID, keep)
	if err != nil {
		return 0, err
	}
	store.Audit(ctx, s.DB, u.Org, u.Email, "auth.sessions_ended", "user/"+u.Email, "every other session ended", map[string]any{"count": len(res.Rows)})
	return len(res.Rows), nil
}

// EndAllSessions ends every session of the account, in every organisation, and forgets its known browsers (an
// owner's DELETE /api/v1/members/{user_id}/sessions, contract 0114 §3). API tokens and paired devices stay. It
// answers how many sessions it ended; the caller audits and tells the person.
func (s *Service) EndAllSessions(ctx context.Context, userID int64) (int, error) {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	res, err := tx.Query(ctx, "delete from rk_sessions where user_id = $1 returning id", userID)
	if err != nil {
		return 0, err
	}
	if err := ForgetKnownBrowsers(ctx, tx, userID); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return len(res.Rows), nil
}

// NoticeSessionsEnded tells the person an owner (by) ended all their sessions (kernel.auth.sessions_ended).
func (s *Service) NoticeSessionsEnded(ctx context.Context, userID int64, by string) {
	if s.Notify == nil {
		return
	}
	s.Notify(context.WithoutCancel(ctx), Notice{UserID: userID, Kind: "kernel.auth.sessions_ended",
		ID:    "kernel.auth.sessions_ended:" + strconv.FormatInt(userID, 10) + ":" + strconv.FormatInt(s.now().Unix(), 10),
		Title: "Semua sesimu diakhiri",
		Text:  "Semua sesimu diakhiri oleh " + by + ". Masuk lagi dengan kata sandimu. Kalau kamu tidak memintanya, hubungi pemilik usaha.",
		Local: fixedNotice("Semua sesimu diakhiri", "Semua sesimu diakhiri oleh {by}. Masuk lagi dengan kata sandimu. Kalau kamu tidak memintanya, hubungi pemilik usaha.", map[string]string{"by": by})})
}

// OpenSessionCounts answers how many full sessions each account has open now (GET /api/v1/team sessions).
func (s *Service) OpenSessionCounts(ctx context.Context, userIDs []int64) (map[int64]int, error) {
	out := map[int64]int{}
	if len(userIDs) == 0 {
		return out, nil
	}
	ids := make([]string, len(userIDs))
	for i, id := range userIDs {
		ids[i] = strconv.FormatInt(id, 10)
	}
	res, err := s.DB.Query(pg.WithOrg(ctx, ""), `select user_id, count(*) from rk_sessions where user_id = any($1::bigint[]) and expires_at > $2 and stage = '' and method <> 'support'
		group by user_id`, pg.Array(ids), s.now())
	if err != nil {
		return nil, err
	}
	for _, r := range res.Rows {
		out[toInt64(r[0])] = int(toInt64(r[1]))
	}
	return out, nil
}

// StillValid reports whether p's credential still holds now, for an open event stream (contract 0114 §4): its session
// exists, has not expired and is not pending; its API token exists and has not expired; and ip is allowed for its
// role (§5). A database error decides nothing: the stream stays until the next check.
func (s *Service) StillValid(ctx context.Context, p *Principal, ip string) bool {
	if p == nil {
		return false
	}
	if p.Session != "" {
		res, err := s.DB.Query(ctx, "select 1 from rk_sessions where id = $1 and expires_at > $2 and stage = ''", p.Session, s.now())
		if err != nil {
			return true
		}
		if len(res.Rows) == 0 {
			return false
		}
	}
	if !s.ImpersonationActive(ctx, p) { // a stream opened while viewing as a member ends with it (contract 0152 §2.3)
		return false
	}
	if p.TokenID != 0 {
		res, err := s.DB.Query(ctx, "select 1 from rk_tokens where id = $1 and (expires_at is null or expires_at > $2)", p.TokenID, s.now())
		if err != nil {
			return true
		}
		if len(res.Rows) == 0 {
			return false
		}
	}
	if p.User != nil && p.Via != "dev" && !p.Chat {
		var na *ErrIPNotAllowed
		if err := s.CheckAddress(ctx, p.User, ip); errors.As(err, &na) {
			return false
		}
	}
	return true
}

// ParseUserAgent names the browser and the system of a User-Agent header (contract 0114 §1): browser is Edge, Opera,
// Samsung Internet, Firefox, Chrome, Safari, curl or ""; system Android, iPhone, iPad, Windows, ChromeOS, macOS,
// Linux or "". The order matters: Edge, Opera and Samsung Internet also say Chrome and Safari; Android says Linux; an
// iPhone says Mac OS X.
func ParseUserAgent(ua string) (browser, os string) {
	has := func(xs ...string) bool {
		for _, x := range xs {
			if strings.Contains(ua, x) {
				return true
			}
		}
		return false
	}
	switch {
	case has("Edg/", "EdgA/", "EdgiOS/"):
		browser = "Edge"
	case has("OPR/", "Opera"):
		browser = "Opera"
	case has("SamsungBrowser/"):
		browser = "Samsung Internet"
	case has("Firefox/", "FxiOS/"):
		browser = "Firefox"
	case has("Chrome/", "CriOS/", "Chromium/"):
		browser = "Chrome"
	case has("Safari/"):
		browser = "Safari"
	case strings.HasPrefix(ua, "curl/"):
		browser = "curl"
	}
	switch {
	case has("Android"):
		os = "Android"
	case has("iPhone", "iPod"):
		os = "iPhone"
	case has("iPad"):
		os = "iPad"
	case has("Windows"):
		os = "Windows"
	case has("CrOS"):
		os = "ChromeOS"
	case has("Macintosh", "Mac OS X"):
		os = "macOS"
	case has("Linux", "X11"):
		os = "Linux"
	}
	return browser, os
}
