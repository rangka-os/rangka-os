package auth

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rangka-os/rangka-os/kernel/internal/locale"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Impersonation for support (contract 0152): an owner, or the host's support team under a grant the owner approved,
// views the app as one member of the organisation. The principal is that member (their roles, outlets and row scope:
// nothing more), read only unless writes were asked for, and the impersonation ends by itself at ExpiresAt.

// SessionSupport is the method of a session the host's support team opened with a one-time code (contract 0152 §3):
// its user is the member viewed as, and it lives only as long as its impersonation.
const SessionSupport = "support"

// Limits of contract 0152 §6.
const (
	ImpersonationDefault = 30 * time.Minute
	ImpersonationMin     = 5 * time.Minute
	ImpersonationMax     = 2 * time.Hour
	SupportGrantDefault  = 24 * time.Hour
	SupportGrantMin      = time.Hour
	SupportGrantMax      = 7 * 24 * time.Hour
	SupportCodeTTL       = 5 * time.Minute
	ImpersonationReason  = 500 // characters
	SupportGrantNote     = 500 // characters
)

// Impersonation kinds: who is behind it.
const (
	ImpersonatorOwner   = "owner"
	ImpersonatorSupport = "support"
)

// Impersonation is one row of rk_impersonations as the API shows it.
type Impersonation struct {
	ID         string     `json:"id"`
	Org        string     `json:"org"`
	UserID     int64      `json:"user_id"`
	UserEmail  string     `json:"user_email"`
	UserName   string     `json:"user_name"`
	ByKind     string     `json:"by_kind"`
	ByUserID   int64      `json:"-"`
	ByEmail    string     `json:"by_email"`
	ByName     string     `json:"by_name"`
	Reason     string     `json:"reason"`
	Writes     bool       `json:"writes"`
	GrantID    string     `json:"grant_id,omitempty"`
	StartedAt  time.Time  `json:"started_at"`
	ExpiresAt  time.Time  `json:"expires_at"`
	EndedAt    *time.Time `json:"ended_at"`
	EndedBy    string     `json:"ended_by,omitempty"`
	EndReason  string     `json:"end_reason,omitempty"`
	WriteCount int        `json:"writes_made"`
	Refused    int        `json:"refused"`
	Active     bool       `json:"active"`
	session    string
}

// Tag is what the request's context carries for the audit log, the record history and the engine (contract 0152 §5).
func (im *Impersonation) Tag() store.Impersonation {
	return store.Impersonation{ID: im.ID, By: im.ByEmail, Kind: im.ByKind, ReadOnly: !im.Writes}
}

// ImpersonationError is a refusal of contract 0152 with its HTTP status and code.
type ImpersonationError struct {
	Status int
	Code   string
	Msg    string
}

func (e *ImpersonationError) Error() string { return e.Msg }

func impErr(status int, code, msg string) *ImpersonationError {
	return &ImpersonationError{Status: status, Code: code, Msg: msg}
}

var (
	errImpOwnerOnly   = impErr(http.StatusForbidden, "owner_only", "Hanya pemilik usaha yang bisa melakukan ini.")
	errImpSession     = impErr(http.StatusForbidden, "impersonation_needs_session", "Masuk dengan browser dulu. Token API, PIN, dan sesi sistem tidak bisa melihat sebagai anggota.")
	errImpChain       = impErr(http.StatusConflict, "impersonation_chain", "Kamu sedang melihat sebagai anggota lain. Selesaikan dulu sebelum memulai yang baru.")
	errImpSelf        = impErr(http.StatusForbidden, "impersonation_target", "Kamu tidak bisa melihat sebagai dirimu sendiri.")
	errImpOwnerTarget = impErr(http.StatusForbidden, "impersonation_target", "Pemilik usaha tidak bisa dilihat sebagai. Pilih anggota yang bukan pemilik.")
	errImpNotMember   = impErr(http.StatusNotFound, "not_found", "Anggota ini tidak ada di usaha ini.")
	errImpReason      = impErr(http.StatusBadRequest, "invalid", "Tulis alasannya (paling banyak 500 karakter).")
	errImpMinutes     = impErr(http.StatusBadRequest, "invalid", "Lama melihat antara 5 dan 120 menit.")
	errImpNotFound    = impErr(http.StatusNotFound, "not_found", "Sesi lihat sebagai ini tidak ada.")
	errGrantHours     = impErr(http.StatusBadRequest, "invalid", "Lama akses dukungan antara 1 jam dan 7 hari.")
	errGrantNote      = impErr(http.StatusBadRequest, "invalid", "Catatan paling banyak 500 karakter.")
	errGrantMissing   = impErr(http.StatusForbidden, "support_not_granted", "Pemilik usaha belum memberi akses dukungan, atau aksesnya sudah berakhir.")
	errGrantWrites    = impErr(http.StatusForbidden, "support_writes_not_granted", "Akses dukungan dari pemilik usaha hanya untuk melihat.")
	errSupportBy      = impErr(http.StatusBadRequest, "invalid", "by_email must name the support person (an email address).")
	errCodeInvalid    = impErr(http.StatusUnauthorized, "impersonation_code_invalid", "Kode ini tidak berlaku lagi. Minta kode baru dari konsol dukungan.")
)

// StartImpersonation is what an owner asks for (contract 0152 §2).
type StartImpersonation struct {
	UserID  int64
	Reason  string
	Minutes int // 0 = ImpersonationDefault
	Writes  bool
}

func impDuration(minutes int) (time.Duration, error) {
	if minutes == 0 {
		return ImpersonationDefault, nil
	}
	d := time.Duration(minutes) * time.Minute
	if d < ImpersonationMin || d > ImpersonationMax {
		return 0, errImpMinutes
	}
	return d, nil
}

func cleanReason(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" || utf8.RuneCountInString(s) > ImpersonationReason || !utf8.ValidString(s) {
		return "", errImpReason
	}
	return s, nil
}

// impersonationTarget loads the member viewed as: a member of org, not byUserID, never an owner (contract 0152 §2.2).
func (s *Service) impersonationTarget(ctx context.Context, org string, userID, byUserID int64) (*User, error) {
	if userID <= 0 {
		return nil, errImpNotMember
	}
	if userID == byUserID {
		return nil, errImpSelf
	}
	u, err := LoadUser(ctx, s.DB, userID, org)
	if errors.Is(err, ErrNoMembership) || errors.Is(err, ErrBadLogin) {
		return nil, errImpNotMember
	}
	if err != nil {
		return nil, err
	}
	if u.Org != org {
		return nil, errImpNotMember
	}
	if u.HasRole("owner") {
		return nil, errImpOwnerTarget
	}
	return u, nil
}

// StartImpersonation turns the owner's own browser session p into a view as one member (contract 0152 §2). Only an
// owner with a full browser session that is not impersonating already may.
func (s *Service) StartImpersonation(ctx context.Context, p *Principal, in StartImpersonation) (*Impersonation, error) {
	if p == nil || p.User == nil || p.Via != "session" || p.System || p.Session == "" {
		return nil, errImpSession
	}
	if p.Impersonation != nil {
		return nil, errImpChain
	}
	if !p.User.HasRole("owner") {
		return nil, errImpOwnerOnly
	}
	reason, err := cleanReason(in.Reason)
	if err != nil {
		return nil, err
	}
	d, err := impDuration(in.Minutes)
	if err != nil {
		return nil, err
	}
	target, err := s.impersonationTarget(ctx, p.User.Org, in.UserID, p.User.ID)
	if err != nil {
		return nil, err
	}
	now := s.now()
	res, err := s.DB.Query(ctx, "select expires_at from rk_sessions where id = $1 and stage = '' and impersonation_id = ''", p.Session)
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		return nil, errImpChain
	}
	exp := now.Add(d)
	if se, ok := res.Rows[0][0].(time.Time); ok && se.Before(exp) {
		exp = se // never past the owner's own session
	}
	im := &Impersonation{ID: RandomToken("imp_", 12), Org: p.User.Org, UserID: target.ID, UserEmail: target.Email, UserName: target.FullName,
		ByKind: ImpersonatorOwner, ByUserID: p.User.ID, ByEmail: p.User.Email, ByName: p.User.FullName, Reason: reason, Writes: in.Writes,
		StartedAt: now, ExpiresAt: exp, Active: true, session: p.Session}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Query(ctx, `insert into rk_impersonations (id, org_id, user_id, by_kind, by_user_id, by_email, by_name, reason, writes, session_id, started_at, expires_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`, im.ID, im.Org, im.UserID, im.ByKind, im.ByUserID, im.ByEmail, im.ByName, im.Reason, im.Writes, p.Session, now, exp); err != nil {
		return nil, err
	}
	// the session takes it only while it acts as nobody else: two tabs starting at once cannot chain
	up, err := tx.Query(ctx, "update rk_sessions set impersonation_id = $2 where id = $1 and impersonation_id = '' returning id", p.Session, im.ID)
	if err != nil {
		return nil, err
	}
	if len(up.Rows) == 0 {
		return nil, errImpChain
	}
	if err := store.Audit(ctx, tx, im.Org, im.ByEmail, "impersonation.started", "user/"+target.Email, "viewing the app as "+target.Email, im.auditData()); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	s.noticeImpersonation(ctx, im, true)
	return im, nil
}

func (im *Impersonation) auditData() map[string]any {
	d := map[string]any{"impersonation": im.ID, "kind": im.ByKind, "by": im.ByEmail, "member": im.UserEmail, "reason": im.Reason,
		"writes": im.Writes, "expires_at": im.ExpiresAt.UTC().Format(time.RFC3339)}
	if im.GrantID != "" {
		d["grant"] = im.GrantID
	}
	return d
}

const impCols = `i.id, i.org_id, i.user_id, coalesce(u.email, ''), coalesce(u.full_name, ''), i.by_kind, coalesce(i.by_user_id, 0), i.by_email, i.by_name,
	i.reason, i.writes, i.grant_id, i.session_id, i.started_at, i.expires_at, i.ended_at, i.ended_by, i.end_reason, i.write_count, i.refused,
	exists (select 1 from rk_sessions x where x.id = i.session_id and x.impersonation_id = i.id)`

func (s *Service) scanImp(r []any) *Impersonation {
	im := &Impersonation{ID: r[0].(string), Org: r[1].(string), UserID: toInt64(r[2]), UserEmail: r[3].(string), UserName: r[4].(string),
		ByKind: r[5].(string), ByUserID: toInt64(r[6]), ByEmail: r[7].(string), ByName: r[8].(string), Reason: r[9].(string), Writes: r[10].(bool),
		GrantID: r[11].(string), session: r[12].(string), EndedAt: timePtr(r[15]), EndedBy: r[16].(string), EndReason: r[17].(string),
		WriteCount: int(toInt64(r[18])), Refused: int(toInt64(r[19]))}
	im.StartedAt, _ = r[13].(time.Time)
	im.ExpiresAt, _ = r[14].(time.Time)
	// a session that was signed out or ended elsewhere took its impersonation with it
	live, _ := r[20].(bool)
	im.Active = im.EndedAt == nil && im.ExpiresAt.After(s.now()) && (im.session == "" || live)
	return im
}

func (s *Service) loadImp(ctx context.Context, q pg.Querier, where string, args ...any) (*Impersonation, error) {
	res, err := q.Query(ctx, "select "+impCols+" from rk_impersonations i left join rk_users u on u.id = i.user_id where "+where, args...)
	if err != nil || len(res.Rows) == 0 {
		return nil, err
	}
	return s.scanImp(res.Rows[0]), nil
}

// Impersonation is one impersonation of org by id (nil, nil when there is none).
func (s *Service) Impersonation(ctx context.Context, org, id string) (*Impersonation, error) {
	return s.loadImp(ctx, s.DB, "i.org_id = $1 and i.id = $2", org, id)
}

// Impersonations lists org's impersonations newest first: of one member when userID is not 0, only the active ones when
// active is set (contract 0152 §2.4).
func (s *Service) Impersonations(ctx context.Context, org string, userID int64, active bool, limit int) ([]*Impersonation, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	res, err := s.DB.Query(ctx, "select "+impCols+` from rk_impersonations i left join rk_users u on u.id = i.user_id
		where i.org_id = $1 and ($2::bigint = 0 or i.user_id = $2) and (not $3 or (i.ended_at is null and i.expires_at > $4))
		and (i.code_hash = '' or i.session_id <> '')
		order by i.started_at desc, i.id limit $5`, org, userID, active, s.now(), limit)
	if err != nil {
		return nil, err
	}
	out := make([]*Impersonation, 0, len(res.Rows))
	for _, r := range res.Rows {
		if im := s.scanImp(r); im.Active || !active {
			out = append(out, im)
		}
	}
	return out, nil
}

// End reasons (rk_impersonations.end_reason).
const (
	EndedByPerson  = "ended"          // the impersonator, an owner or the host ended it
	EndedExpired   = "expired"        // its time was up
	EndedSignedOut = "signed_out"     // its session signed out or was ended
	EndedChanged   = "member_changed" // the member left, became an owner, or the owner is no owner any more
	EndedRevoked   = "grant_revoked"  // the owner revoked the support grant
)

// EndImpersonation ends the active impersonation id of org: by is who ended it (an email, or "system"), reason one of
// the End reasons. The owner's session goes back to the owner; a support session is deleted. nil, nil when it was not
// active (already ended, or never there).
func (s *Service) EndImpersonation(ctx context.Context, org, id, by, reason string) (*Impersonation, error) {
	now := s.now()
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	res, err := tx.Query(ctx, `update rk_impersonations set ended_at = $3, ended_by = $4, end_reason = $5, code_hash = '', code_until = null
		where org_id = $1 and id = $2 and ended_at is null returning id`, org, id, now, by, reason)
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		return nil, nil
	}
	im, err := s.loadImp(ctx, tx, "i.id = $1", id)
	if err != nil || im == nil {
		return nil, err
	}
	if im.session != "" {
		if im.ByKind == ImpersonatorSupport {
			_, err = tx.Query(ctx, "delete from rk_sessions where id = $1 and impersonation_id = $2", im.session, id)
		} else {
			_, err = tx.Query(ctx, "update rk_sessions set impersonation_id = '' where id = $1 and impersonation_id = $2", im.session, id)
		}
		if err != nil {
			return nil, err
		}
	}
	data := im.auditData()
	data["end_reason"], data["writes_made"], data["refused"] = reason, im.WriteCount, im.Refused
	if err := store.Audit(ctx, tx, org, by, "impersonation.ended", "user/"+im.UserEmail, "stopped viewing the app as "+im.UserEmail, data); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	if im.session != "" { // a code never used opened nothing: the member was never told it started
		s.noticeImpersonation(ctx, im, false)
	}
	return im, nil
}

// EndSessionImpersonation ends the impersonation the session sessionID (an rk_sessions id) acts under, if any: a sign
// out or an ended session ends it (contract 0152 §2.3).
func (s *Service) EndSessionImpersonation(ctx context.Context, sessionID, reason string) {
	res, err := s.DB.Query(ctx, "select id, org_id, by_email from rk_impersonations where session_id = $1 and ended_at is null", sessionID)
	if err != nil {
		return
	}
	for _, r := range res.Rows {
		s.EndImpersonation(ctx, r[1].(string), r[0].(string), r[2].(string), reason)
	}
}

// endStale ends an impersonation found expired or no longer allowed while a request resolved its session.
func (s *Service) endStale(ctx context.Context, im *Impersonation, reason string) {
	if _, err := s.EndImpersonation(context.WithoutCancel(ctx), im.Org, im.ID, "system", reason); err != nil && s.Log != nil {
		s.Log("impersonation %s: end (%s): %v", im.ID, reason, err)
	}
}

// actAs resolves the impersonation impID that a session of own (its rk_sessions user, in its org) carries: the member
// viewed as and the impersonation, or nil, nil when it is over (it is ended then, contract 0152 §2.3). For an owner's
// session own is the owner, who must still be an owner of the org; for a support session own is the member.
func (s *Service) actAs(ctx context.Context, sessionID string, own *User, impID string) (*User, *Impersonation, error) {
	im, err := s.loadImp(ctx, s.DB, "i.id = $1", impID)
	if err != nil {
		return nil, nil, err
	}
	if im == nil || im.session != sessionID || im.Org != own.Org {
		return nil, nil, nil
	}
	if im.EndedAt != nil {
		return nil, nil, nil
	}
	if !im.Active {
		s.endStale(ctx, im, EndedExpired)
		return nil, nil, nil
	}
	target := own
	if im.ByKind == ImpersonatorOwner {
		if own.ID != im.ByUserID || !own.HasRole("owner") {
			s.endStale(ctx, im, EndedChanged)
			return nil, nil, nil
		}
		target, err = LoadUser(ctx, s.DB, im.UserID, im.Org)
		if errors.Is(err, ErrNoMembership) || errors.Is(err, ErrBadLogin) {
			s.endStale(ctx, im, EndedChanged)
			return nil, nil, nil
		}
		if err != nil {
			return nil, nil, err
		}
	} else if own.ID != im.UserID {
		return nil, nil, nil
	}
	if target.HasRole("owner") || target.Org != im.Org {
		s.endStale(ctx, im, EndedChanged)
		return nil, nil, nil
	}
	if im.GrantID != "" {
		ok, err := s.grantActive(ctx, im.Org, im.GrantID)
		if err != nil {
			return nil, nil, err
		}
		if !ok {
			s.endStale(ctx, im, EndedRevoked)
			return nil, nil, nil
		}
	}
	return target, im, nil
}

// ImpersonationActive reports whether the impersonation of p still holds, for an open event stream (contract 0152
// §2.3). A database error decides nothing.
func (s *Service) ImpersonationActive(ctx context.Context, p *Principal) bool {
	if p == nil || p.Impersonation == nil {
		return true
	}
	res, err := s.DB.Query(ctx, "select 1 from rk_impersonations where id = $1 and ended_at is null and expires_at > $2", p.Impersonation.ID, s.now())
	if err != nil {
		return true
	}
	return len(res.Rows) > 0
}

// NoteImpersonatedWrite counts a write let through (refused false) or refused while impersonating.
func (s *Service) NoteImpersonatedWrite(ctx context.Context, id string, refused bool) {
	col := "write_count"
	if refused {
		col = "refused"
	}
	s.DB.Query(context.WithoutCancel(ctx), "update rk_impersonations set "+col+" = "+col+" + 1 where id = $1", id)
}

// noticeImpersonation tells the member that someone views the app as them (started) or stopped (contract 0152 §7);
// for support, the owner who approved the grant is told too.
func (s *Service) noticeImpersonation(ctx context.Context, im *Impersonation, started bool) {
	if s.Notify == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	who, whoArgs := im.ByName, map[string]string{"email": im.ByEmail}
	if who == "" {
		who = im.ByEmail
	}
	if im.ByKind == ImpersonatorSupport {
		who = "Tim dukungan ({email})"
	}
	mode := "hanya melihat"
	if im.Writes {
		mode = "boleh mengubah data atas namamu"
	}
	argsIn := func(lang string) map[string]string {
		return map[string]string{"by": locale.T(lang, who, whoArgs), "until": im.ExpiresAt.UTC().Format("2006-01-02 15:04") + " UTC",
			"mode": locale.T(lang, mode, nil), "reason": im.Reason, "member": im.UserEmail, "n": strconv.Itoa(im.WriteCount)}
	}
	args := argsIn(locale.ID)
	local := func(title, text string) func(locale.Locale) (string, string) {
		return func(l locale.Locale) (string, string) {
			a := argsIn(l.Language())
			return locale.T(l.Language(), title, a), locale.T(l.Language(), text, a)
		}
	}
	kind, title, text := "kernel.auth.impersonation_started", "{by} melihat aplikasi sebagai kamu",
		"{by} melihat aplikasi sebagai kamu sampai {until} ({mode}). Alasan: {reason}. Semua yang dilakukan dicatat di log audit."
	if !started {
		kind, title, text = "kernel.auth.impersonation_ended", "{by} selesai melihat sebagai kamu",
			"{by} selesai melihat aplikasi sebagai kamu. Perubahan yang disimpan atas namamu: {n}. Rinciannya ada di log audit."
	}
	fill := func(t string) string {
		for k, v := range args {
			t = strings.ReplaceAll(t, "{"+k+"}", v)
		}
		return t
	}
	link := "/app/#/pengaturan/keamanan"
	s.Notify(ctx, Notice{UserID: im.UserID, Kind: kind, ID: kind + ":" + im.ID, Title: fill(title), Text: fill(text), Link: link, Local: local(title, text)})
	if im.ByKind != ImpersonatorSupport || im.GrantID == "" {
		return
	}
	res, err := s.DB.Query(ctx, `select u.id from rk_support_grants g join rk_users u on lower(u.email) = lower(g.granted_by) where g.id = $1`, im.GrantID)
	if err != nil || len(res.Rows) == 0 {
		return
	}
	otitle, otext := "Tim dukungan melihat sebagai {member}", "{by} melihat aplikasi sebagai {member} sampai {until} ({mode}). Alasan: {reason}."
	if !started {
		otitle, otext = "Tim dukungan selesai melihat sebagai {member}", "{by} selesai melihat aplikasi sebagai {member}. Perubahan yang disimpan: {n}."
	}
	s.Notify(ctx, Notice{UserID: toInt64(res.Rows[0][0]), Kind: kind, ID: kind + ":" + im.ID + ":owner", Title: fill(otitle), Text: fill(otext),
		Link: "/app/#/pengaturan/tim", Local: local(otitle, otext)})
}

// ---------------------------------------------------------------- support grants (contract 0152 §3)

// SupportGrant is the owner's approval for the host's support team.
type SupportGrant struct {
	ID        string     `json:"id"`
	GrantedBy string     `json:"granted_by"`
	Note      string     `json:"note"`
	Writes    bool       `json:"writes"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt time.Time  `json:"expires_at"`
	RevokedAt *time.Time `json:"revoked_at"`
	RevokedBy string     `json:"revoked_by,omitempty"`
	Active    bool       `json:"active"`
}

// CreateSupportGrant records an owner's approval (p: an owner with a browser session, not impersonating) for hours
// (0 = 24) with writes allowed or not.
func (s *Service) CreateSupportGrant(ctx context.Context, p *Principal, hours int, writes bool, note string) (*SupportGrant, error) {
	if p == nil || p.User == nil || p.Via != "session" || p.System {
		return nil, errImpSession
	}
	if p.Impersonation != nil {
		return nil, errImpChain
	}
	if !p.User.HasRole("owner") {
		return nil, errImpOwnerOnly
	}
	d := SupportGrantDefault
	if hours != 0 {
		d = time.Duration(hours) * time.Hour
	}
	if d < SupportGrantMin || d > SupportGrantMax {
		return nil, errGrantHours
	}
	note = strings.TrimSpace(note)
	if utf8.RuneCountInString(note) > SupportGrantNote || !utf8.ValidString(note) {
		return nil, errGrantNote
	}
	now := s.now()
	g := &SupportGrant{ID: RandomToken("sg_", 12), GrantedBy: p.User.Email, Note: note, Writes: writes, CreatedAt: now, ExpiresAt: now.Add(d), Active: true}
	if _, err := s.DB.Query(ctx, `insert into rk_support_grants (id, org_id, granted_by, note, writes, created_at, expires_at) values ($1, $2, $3, $4, $5, $6, $7)`,
		g.ID, p.User.Org, g.GrantedBy, g.Note, g.Writes, now, g.ExpiresAt); err != nil {
		return nil, err
	}
	store.Audit(ctx, s.DB, p.User.Org, p.User.Email, "support.granted", "support/"+g.ID, "gave the support team access",
		map[string]any{"grant": g.ID, "writes": writes, "expires_at": g.ExpiresAt.UTC().Format(time.RFC3339), "note": note})
	return g, nil
}

// SupportGrants lists org's grants newest first (the active ones only when active is set).
func (s *Service) SupportGrants(ctx context.Context, org string, active bool) ([]*SupportGrant, error) {
	res, err := s.DB.Query(ctx, `select id, granted_by, note, writes, created_at, expires_at, revoked_at, revoked_by from rk_support_grants
		where org_id = $1 and (not $2 or (revoked_at is null and expires_at > $3)) order by created_at desc, id limit 50`, org, active, s.now())
	if err != nil {
		return nil, err
	}
	out := make([]*SupportGrant, 0, len(res.Rows))
	for _, r := range res.Rows {
		g := &SupportGrant{ID: r[0].(string), GrantedBy: r[1].(string), Note: r[2].(string), Writes: r[3].(bool), RevokedAt: timePtr(r[6]), RevokedBy: r[7].(string)}
		g.CreatedAt, _ = r[4].(time.Time)
		g.ExpiresAt, _ = r[5].(time.Time)
		g.Active = g.RevokedAt == nil && g.ExpiresAt.After(s.now())
		out = append(out, g)
	}
	return out, nil
}

func (s *Service) grantActive(ctx context.Context, org, id string) (bool, error) {
	g, err := s.grant(ctx, org, id)
	return g != nil && g.Active, err
}

func (s *Service) grant(ctx context.Context, org, id string) (*SupportGrant, error) {
	gs, err := s.DB.Query(ctx, `select writes, expires_at, revoked_at from rk_support_grants where org_id = $1 and id = $2`, org, id)
	if err != nil || len(gs.Rows) == 0 {
		return nil, err
	}
	g := &SupportGrant{ID: id, Writes: gs.Rows[0][0].(bool), RevokedAt: timePtr(gs.Rows[0][2])}
	g.ExpiresAt, _ = gs.Rows[0][1].(time.Time)
	g.Active = g.RevokedAt == nil && g.ExpiresAt.After(s.now())
	return g, nil
}

// RevokeSupportGrant ends grant id of org now (by: the owner's email) and every support impersonation open under it.
// It reports whether the grant was active.
func (s *Service) RevokeSupportGrant(ctx context.Context, org, id, by string) (bool, error) {
	res, err := s.DB.Query(ctx, `update rk_support_grants set revoked_at = $3, revoked_by = $4 where org_id = $1 and id = $2 and revoked_at is null and expires_at > $3 returning id`,
		org, id, s.now(), by)
	if err != nil {
		return false, err
	}
	if len(res.Rows) == 0 {
		return false, nil
	}
	store.Audit(ctx, s.DB, org, by, "support.revoked", "support/"+id, "ended the support team's access", map[string]any{"grant": id})
	open, err := s.DB.Query(ctx, "select id from rk_impersonations where org_id = $1 and grant_id = $2 and ended_at is null", org, id)
	if err != nil {
		return true, err
	}
	for _, r := range open.Rows {
		if _, err := s.EndImpersonation(ctx, org, r[0].(string), by, EndedRevoked); err != nil {
			return true, err
		}
	}
	return true, nil
}

// SupportStart is what the host asks for under an owner's grant (POST /_rangka/impersonations, contract 0152 §3.2).
type SupportStart struct {
	Org     string
	Grant   string
	UserID  int64
	Email   string // the member, when UserID is 0
	ByEmail string // the support person
	ByName  string
	Reason  string
	Minutes int
	Writes  bool
}

// StartSupport opens a support impersonation under an active grant and answers it with the one-time code that turns
// into its session (ExchangeSupportCode) within SupportCodeTTL.
func (s *Service) StartSupport(ctx context.Context, in SupportStart) (*Impersonation, string, time.Time, error) {
	by := strings.TrimSpace(in.ByEmail)
	if by == "" || len(by) > 254 || !strings.Contains(by, "@") || strings.ContainsAny(by, " \t\r\n") {
		return nil, "", time.Time{}, errSupportBy
	}
	name := strings.TrimSpace(in.ByName)
	if utf8.RuneCountInString(name) > 200 {
		name = string([]rune(name)[:200])
	}
	reason, err := cleanReason(in.Reason)
	if err != nil {
		return nil, "", time.Time{}, err
	}
	d, err := impDuration(in.Minutes)
	if err != nil {
		return nil, "", time.Time{}, err
	}
	ctx = pg.WithOrg(ctx, in.Org)
	g, err := s.grant(ctx, in.Org, in.Grant)
	if err != nil {
		return nil, "", time.Time{}, err
	}
	if g == nil || !g.Active {
		return nil, "", time.Time{}, errGrantMissing
	}
	if in.Writes && !g.Writes {
		return nil, "", time.Time{}, errGrantWrites
	}
	uid := in.UserID
	if uid == 0 && in.Email != "" {
		res, err := s.DB.Query(ctx, `select m.user_id from rk_members m join rk_users u on u.id = m.user_id where m.org_id = $1 and lower(u.email) = lower($2)`, in.Org, strings.TrimSpace(in.Email))
		if err != nil {
			return nil, "", time.Time{}, err
		}
		if len(res.Rows) > 0 {
			uid = toInt64(res.Rows[0][0])
		}
	}
	target, err := s.impersonationTarget(ctx, in.Org, uid, 0)
	if err != nil {
		return nil, "", time.Time{}, err
	}
	now := s.now()
	exp := now.Add(d)
	if g.ExpiresAt.Before(exp) {
		exp = g.ExpiresAt // never past the owner's grant
	}
	code := RandomToken("", 32)
	codeUntil := now.Add(SupportCodeTTL)
	im := &Impersonation{ID: RandomToken("imp_", 12), Org: in.Org, UserID: target.ID, UserEmail: target.Email, UserName: target.FullName,
		ByKind: ImpersonatorSupport, ByEmail: by, ByName: name, Reason: reason, Writes: in.Writes, GrantID: g.ID, StartedAt: now, ExpiresAt: exp, Active: true}
	if _, err := s.DB.Query(ctx, `insert into rk_impersonations (id, org_id, user_id, by_kind, by_email, by_name, reason, writes, grant_id, code_hash, code_until, started_at, expires_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`, im.ID, im.Org, im.UserID, im.ByKind, im.ByEmail, im.ByName, im.Reason, im.Writes, im.GrantID,
		HashToken(code), codeUntil, now, exp); err != nil {
		return nil, "", time.Time{}, err
	}
	store.Audit(ctx, s.DB, in.Org, by, "impersonation.issued", "user/"+target.Email, "support code issued to view the app as "+target.Email, im.auditData())
	return im, code, codeUntil, nil
}

// ExchangeSupportCode turns a support code into its session, once (contract 0152 §3.3): the session token, the member
// it acts as and the impersonation.
func (s *Service) ExchangeSupportCode(ctx context.Context, code string) (string, *User, *Impersonation, error) {
	code = strings.TrimSpace(code)
	if code == "" || len(code) > 128 {
		return "", nil, nil, errCodeInvalid
	}
	now := s.now()
	res, err := s.DB.Query(ctx, `update rk_impersonations set code_hash = '', code_until = null
		where code_hash = $1 and code_until > $2 and ended_at is null and expires_at > $2 and session_id = '' returning id`, HashToken(code), now)
	if err != nil {
		return "", nil, nil, err
	}
	if len(res.Rows) == 0 {
		return "", nil, nil, errCodeInvalid
	}
	im, err := s.loadImp(ctx, s.DB, "i.id = $1", res.Rows[0][0].(string))
	if err != nil {
		return "", nil, nil, err
	}
	ctx = pg.WithOrg(ctx, im.Org)
	if ok, err := s.grantActive(ctx, im.Org, im.GrantID); err != nil || !ok {
		s.endStale(ctx, im, EndedRevoked)
		if err == nil {
			err = errCodeInvalid
		}
		return "", nil, nil, err
	}
	target, err := s.impersonationTarget(ctx, im.Org, im.UserID, 0)
	if err != nil {
		s.endStale(ctx, im, EndedChanged)
		return "", nil, nil, errCodeInvalid
	}
	tok := RandomToken("", 32)
	sid := HashToken(tok)
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return "", nil, nil, err
	}
	defer tx.Rollback(ctx)
	// a support session is not the member signing in: no activity, no first sign-in, their links stay (contract 0152 §3.3)
	if _, err := tx.Query(ctx, `insert into rk_sessions (id, user_id, org_id, created_at, expires_at, method, system, impersonation_id) values ($1, $2, $3, $4, $5, $6, false, $7)`,
		sid, target.ID, im.Org, now, im.ExpiresAt, SessionSupport, im.ID); err != nil {
		return "", nil, nil, err
	}
	if _, err := tx.Query(ctx, "update rk_impersonations set session_id = $2, started_at = $3 where id = $1", im.ID, sid, now); err != nil {
		return "", nil, nil, err
	}
	im.session, im.StartedAt = sid, now
	if err := store.Audit(ctx, tx, im.Org, im.ByEmail, "impersonation.started", "user/"+target.Email, "support viewing the app as "+target.Email, im.auditData()); err != nil {
		return "", nil, nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", nil, nil, err
	}
	s.noticeImpersonation(ctx, im, true)
	return tok, target, im, nil
}
