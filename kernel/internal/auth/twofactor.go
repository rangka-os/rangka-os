package auth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"github.com/rangka-os/rangka-os/kernel/internal/locale"
	"net/http"
	"strconv"
	"strings"
	"time"

	"rsc.io/qr"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Two-factor sign-in (contract 0100). A password sign-in of a person who has turned TOTP on, or who must use it
// (system.rk auth.two_factor and auth.two_factor_roles), opens a pending session (rk_sessions.stage two_factor or
// enrol, PendingTTL) that nothing but the second step accepts; the right code replaces it by a full session.

// auth.two_factor values.
const (
	TwoFactorOff      = "off"
	TwoFactorOptional = "optional"
	TwoFactorOwners   = "owners"
	TwoFactorEveryone = "everyone"
)

// What a password sign-in asks next (SignInResult.Step, the "step" of POST /auth/login).
const (
	StepTwoFactor = "two_factor"       // type a code (TOTP or recovery)
	StepEnrol     = "two_factor_enrol" // turn two-factor on first
)

// rk_sessions.stage of a pending session.
const (
	stageTwoFactor = "two_factor"
	stageEnrol     = "enrol"
)

// PendingTTL is how long a pending session waits for its second step; pendingMaxTries wrong codes end it.
const (
	PendingTTL      = 10 * time.Minute
	pendingMaxTries = 5
)

// Two-factor errors; their text is what the person reads.
var (
	ErrTwoFactorInvalid  = errors.New("Kode salah atau sudah dipakai. Coba kode yang baru.")
	ErrPendingInvalid    = errors.New("Waktu untuk memasukkan kode sudah habis. Masuk lagi dengan kata sandimu.")
	ErrTwoFactorOff      = errors.New("Verifikasi dua langkah tidak dipakai di sini.")
	ErrTwoFactorEnabled  = errors.New("Verifikasi dua langkah sudah aktif.")
	ErrTwoFactorNotSet   = errors.New("Verifikasi dua langkah belum aktif.")
	ErrTwoFactorRequired = errors.New("Peranmu wajib memakai verifikasi dua langkah.")
	ErrNoEnrolment       = errors.New("Mulai aktivasi verifikasi dua langkah dulu.")
)

// Sealer keeps TOTP secrets encrypted at rest: the secrets store's envelope encryption under the kernel data key
// (secrets.Service, contract 0017 §2, 0100 §3).
type Sealer interface {
	SealKernel(ctx context.Context, aad string, plain []byte) (ct, nonce []byte, keyID string, err error)
	OpenKernel(ctx context.Context, keyID string, ct, nonce []byte, aad string) ([]byte, error)
	CanSeal() bool
}

// TwoFactorMode is auth.two_factor: off when the service has no reader (tests), owners when system.rk leaves it out
// (the schema default), else the value (an unknown value reads as owners).
func (s *Service) TwoFactorMode() string {
	if s.TwoFactor == nil {
		return TwoFactorOff
	}
	switch v, _ := s.TwoFactor().(string); v {
	case TwoFactorOff, TwoFactorOptional, TwoFactorOwners, TwoFactorEveryone:
		return v
	}
	return TwoFactorOwners
}

// RoleMustUseTwoFactor reports whether a member with role must use two-factor under the current setting.
func (s *Service) RoleMustUseTwoFactor(role string) bool {
	switch s.TwoFactorMode() {
	case TwoFactorOff:
		return false
	case TwoFactorEveryone:
		return true
	case TwoFactorOwners:
		if role == "owner" {
			return true
		}
	}
	if s.TwoFactorRoles != nil {
		for _, r := range s.TwoFactorRoles() {
			if r == role {
				return true
			}
		}
	}
	return false
}

// MustUseTwoFactor reports whether the account must use two-factor: one of its memberships has such a role.
func (s *Service) MustUseTwoFactor(ctx context.Context, q pg.Querier, userID int64) (bool, error) {
	if s.TwoFactorMode() == TwoFactorOff {
		return false, nil
	}
	res, err := q.Query(ctx, "select role from rk_members where user_id = $1", userID)
	if err != nil {
		return false, err
	}
	for _, r := range res.Rows {
		if s.RoleMustUseTwoFactor(r[0].(string)) {
			return true, nil
		}
	}
	return false, nil
}

// TwoFactorEnabled reports whether the account has a confirmed enrolment.
func TwoFactorEnabled(ctx context.Context, q pg.Querier, userID int64) (bool, error) {
	res, err := q.Query(ctx, "select 1 from rk_two_factor where user_id = $1 and confirmed_at is not null", userID)
	if err != nil {
		return false, err
	}
	return len(res.Rows) > 0, nil
}

// EnabledUsers is TwoFactorEnabled for many accounts.
func EnabledUsers(ctx context.Context, q pg.Querier, ids []int64) (map[int64]bool, error) {
	out := map[int64]bool{}
	if len(ids) == 0 {
		return out, nil
	}
	list := make(pg.Array, len(ids))
	for i, id := range ids {
		list[i] = strconv.FormatInt(id, 10)
	}
	res, err := q.Query(ctx, "select user_id from rk_two_factor where confirmed_at is not null and user_id::text = any($1)", list)
	if err != nil {
		return nil, err
	}
	for _, r := range res.Rows {
		out[r[0].(int64)] = true
	}
	return out, nil
}

// secondStep decides what a password sign-in of u needs after the password: "" (nothing), StepTwoFactor or
// StepEnrol. This is the one decision every path that ends in a password session goes through (contract 0100 §2).
func (s *Service) secondStep(ctx context.Context, u *User) (string, error) {
	if s.TwoFactorMode() == TwoFactorOff {
		return "", nil
	}
	// a TOTP enrolment or a passkey (contract 0127 §3) answers the second step
	on, err := s.HasSecondFactor(ctx, u.ID)
	if err != nil {
		return "", err
	}
	if on {
		return StepTwoFactor, nil
	}
	must, err := s.MustUseTwoFactor(ctx, s.DB, u.ID)
	if err != nil || !must {
		return "", err
	}
	return StepEnrol, nil
}

// SignIn is a password sign-in (POST /auth/login, the OAuth form). IP is the client address ("" for an internal
// call: only the account key counts); KnownUser is the account of the request's rk_known cookie (0 = none).
type SignIn struct {
	Email, Password, Org string
	System               bool
	IP                   string
	KnownUser            int64
}

// SignInResult is a session: full (Step "", User set) or pending (Step set, User nil).
type SignInResult struct {
	Token string
	User  *User
	Step  string
	// Methods answers a pending StepTwoFactor: what the account can answer it with (SecondStepMethods).
	Methods []string
	// RecoveryLeft is the number of unused recovery codes after a sign-in with one (else -1).
	RecoveryLeft int
}

// ErrSecondStep is what Login and LoginAs answer when the sign-in needs its second step: Token is the pending
// session's cookie value.
type ErrSecondStep struct{ Step, Token string }

func (e *ErrSecondStep) Error() string { return "second step needed: " + e.Step }

// openSignIn ends a sign-in that has checked the password (method password, link or ldap): a full session, or a pending
// one when secondStep asks for it. att's pair and account keys are cleared only by a full session.
func (s *Service) openSignIn(ctx context.Context, u *User, method string, system bool, att attempt) (*SignInResult, error) {
	// an organisation that limits the role to other addresses opens no session from here (contract 0114 §5.2)
	if att.ip != "" {
		if err := s.CheckAddress(ctx, u, att.ip); err != nil {
			if _, refused := err.(*ErrIPNotAllowed); refused {
				store.Audit(ctx, s.DB, u.Org, u.Email, "auth.login_failed", "user/"+u.Email, "address not in the organisation's IP allowlist", map[string]any{"ip": att.ip})
			}
			return nil, err
		}
	}
	step, err := s.secondStep(ctx, u)
	if err != nil {
		return nil, err
	}
	if step == "" {
		tok, err := s.startSession(ctx, u, s.ttl(), method, system, "", false)
		if err != nil {
			return nil, err
		}
		s.clearThrottle(ctx, att)
		var data map[string]any
		if system {
			data = map[string]any{"system": true}
		} else if method == SessionLDAP {
			data = map[string]any{"via": "ldap"} // contract 0153 §2
		}
		store.Audit(ctx, s.DB, u.Org, u.Email, "auth.login", "user/"+u.Email, "signed in", data)
		return &SignInResult{Token: tok, User: u, RecoveryLeft: -1}, nil
	}
	stage := stageTwoFactor
	if step == StepEnrol {
		stage = stageEnrol
	}
	tok := RandomToken("", 32)
	now := s.now()
	if _, err := s.DB.Query(ctx, `insert into rk_sessions (id, user_id, org_id, created_at, expires_at, method, system, stage)
		values ($1, $2, $3, $4, $5, $6, $7, $8)`, HashToken(tok), u.ID, u.Org, now, now.Add(PendingTTL), method, system, stage); err != nil {
		return nil, err
	}
	out := &SignInResult{Token: tok, Step: step, RecoveryLeft: -1}
	if step == StepTwoFactor {
		out.Methods = s.SecondStepMethods(ctx, u.ID)
	}
	return out, nil
}

func (s *Service) ttl() time.Duration {
	if s.SessionTTL > 0 {
		return s.SessionTTL
	}
	return 24 * time.Hour
}

// ErrNeedsSecondStep is a full session that never passed the second step while its person now must use two-factor:
// opened before the setting arrived, before a promotion to owner, or before the role joined auth.two_factor_roles
// (contract 0100 §4). The session has just been turned into a pending one of Step, so it can only enrol or verify.
// errors.Is(err, ErrUnauthenticated) holds: every reader treats it as no session.
type ErrNeedsSecondStep struct {
	Step    string
	Methods []string // for StepTwoFactor: SecondStepMethods
}

func (e *ErrNeedsSecondStep) Error() string {
	if e.Step == StepEnrol {
		return "Peranmu wajib memakai verifikasi dua langkah. Aktifkan dulu untuk melanjutkan."
	}
	return "Masukkan kode verifikasi dua langkah untuk melanjutkan."
}

func (e *ErrNeedsSecondStep) Is(target error) bool { return target == ErrUnauthenticated }

// holdStaleSession checks a full session (id: the hashed cookie) against the rule now in force. A password or link
// session that did not pass the second step, of a person who must use two-factor, becomes a pending session (stage
// enrol, or two_factor when the person has enrolled meanwhile) lasting at most PendingTTL, and *ErrNeedsSecondStep is
// returned. Upstream, PIN and system-less checks are untouched: only methods that the second step covers.
func (s *Service) holdStaleSession(ctx context.Context, id string, userID int64, method string, passed bool) error {
	if passed || (method != SessionPassword && method != SessionLink && method != SessionLDAP) || s.TwoFactorMode() == TwoFactorOff {
		return nil
	}
	must, err := s.MustUseTwoFactor(ctx, s.DB, userID)
	if err != nil || !must {
		return err
	}
	on, err := s.HasSecondFactor(ctx, userID)
	if err != nil {
		return err
	}
	stage, step := stageEnrol, StepEnrol
	var methods []string
	if on {
		stage, step, methods = stageTwoFactor, StepTwoFactor, s.SecondStepMethods(ctx, userID)
	}
	now := s.now()
	if _, err := s.DB.Query(ctx, `update rk_sessions set stage = $2, tries = 0, held = true, expires_at = least(expires_at, $3) where id = $1 and stage = ''`,
		id, stage, now.Add(PendingTTL)); err != nil {
		return err
	}
	return &ErrNeedsSecondStep{Step: step, Methods: methods}
}

// Proof before a first enrolment from a pending session (contract 0100 §3). Without it, whoever holds the password
// of a person who has not enrolled binds their own phone. An enrolment code handed over by an owner or the operator
// after a reset comes first; else, when the kernel can mail, a code mailed to the account.
const (
	EnrolCodeTTL  = 72 * time.Hour
	mailCodeTTL   = 10 * time.Minute
	mailCodeAgain = time.Minute
)

// Enrolment proof errors.
var (
	ErrEnrolCodeRequired = errors.New("Masukkan kode aktivasi yang diberikan pemilik usaha atau operator.")
	ErrEnrolCodeInvalid  = errors.New("Kode aktivasi salah atau sudah tidak berlaku.")
	ErrEmailCodeInvalid  = errors.New("Kode dari email salah atau sudah tidak berlaku.")
	ErrEnrolCodeExpired  = errors.New("Kode aktivasi sudah kedaluwarsa. Minta pemilik usaha mereset lagi untuk kode baru.")
	ErrPasswordRequired  = errors.New("Masukkan kata sandimu untuk mulai.")
	ErrMailUnavailable   = errors.New("Email kode aktivasi belum bisa dikirim. Coba lagi, atau minta kode aktivasi ke pemilik usaha.")
)

// ProofSent is EnrolProof's answer when it mailed a code: the person types it to go on. To is the masked address.
type ProofSent struct{ To string }

// MaskEmail shows an address as c***@saga.co.id.
func MaskEmail(e string) string {
	at := strings.LastIndex(e, "@")
	if at < 1 {
		return "***"
	}
	return e[:1] + "***" + e[at:]
}

// IssueEnrolCode stores a one-time enrolment code for the account (replacing an earlier one) and returns it: the owner
// or operator who reset two-factor hands it over, and the next enrolment from a pending session needs it.
func IssueEnrolCode(ctx context.Context, q pg.Querier, userID int64, by string, now time.Time) (string, error) {
	code := NewRecoveryCode()[:14] // xxxx-xxxx-xxxx, about 59 bits, for 72 hours and one use
	_, err := q.Query(ctx, `insert into rk_two_factor_grants (user_id, code_hash, created_by, expires_at) values ($1, $2, $3, $4)
		on conflict (user_id) do update set code_hash = excluded.code_hash, created_by = excluded.created_by, expires_at = excluded.expires_at`,
		userID, HashToken("rk_grant|"+normaliseCode(code)), by, now.Add(EnrolCodeTTL))
	return code, err
}

// EnrolProof makes a pending enrolment prove more than the password before it may see a secret (contract 0100 §5a).
// In order: the enrolment code an owner or the operator handed over after a reset (ErrEnrolCodeRequired,
// ErrEnrolCodeInvalid, ErrEnrolCodeExpired once its 72 hours are over: the requirement stays until an enrolment is
// confirmed); else, when the kernel can mail, a code mailed to the account (*ProofSent when it was just mailed, at most
// mailCodesPerHour per account; ErrEmailCodeInvalid); else, for a session held by the rule of §4, the current
// password again (ErrPasswordRequired, ErrBadLogin). nil means the session has proven itself, or (a session that
// just passed the password, no code and no mail) nothing more can be asked. Wrong codes count on the throttle's keys
// of the account (contract 0099 §3) and on the session: the pendingMaxTries-th ends it (ErrPendingInvalid).
func (s *Service) EnrolProof(ctx context.Context, p *Pending, enrolCode, emailCode, password, ip string) (*ProofSent, error) {
	res, err := s.DB.Query(ctx, "select proven, proof_hash, proof_until, proof_sent_at, held from rk_sessions where id = $1 and stage = $2", p.id, stageEnrol)
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		return nil, ErrPendingInvalid
	}
	if res.Rows[0][0].(bool) {
		return nil, nil
	}
	email, err := s.emailOf(ctx, p.UserID)
	if err != nil {
		return nil, err
	}
	att := attempt{email: email, ip: ip}
	now := s.now()
	g, err := s.DB.Query(ctx, "select code_hash, expires_at from rk_two_factor_grants where user_id = $1", p.UserID)
	if err != nil {
		return nil, err
	}
	if len(g.Rows) > 0 {
		if exp := timePtr(g.Rows[0][1]); exp == nil || !exp.After(now) {
			return nil, ErrEnrolCodeExpired
		}
		if strings.TrimSpace(enrolCode) == "" {
			return nil, ErrEnrolCodeRequired
		}
		taken, err := s.reserve(ctx, att)
		if err != nil {
			return nil, err
		}
		if g.Rows[0][0].(string) != HashToken("rk_grant|"+normaliseCode(enrolCode)) {
			s.failed(ctx, taken)
			return nil, s.wrongProof(ctx, p, ErrEnrolCodeInvalid)
		}
		s.giveBack(ctx, taken)
		// the code stays until an enrolment is confirmed (ConfirmEnrol deletes it)
		return nil, s.proven(ctx, p, "enrol_code")
	}
	if s.MailCode != nil && (s.CanMail == nil || s.CanMail()) {
		if strings.TrimSpace(emailCode) == "" {
			if sent := timePtr(res.Rows[0][3]); sent != nil && now.Sub(*sent) < mailCodeAgain {
				return &ProofSent{To: MaskEmail(email)}, nil // just sent: no second mail
			}
			if err := s.takeMailSlot(ctx, email); err != nil {
				return nil, err
			}
			code := fmtCode(randomDigits())
			if _, err := s.DB.Query(ctx, "update rk_sessions set proof_hash = $2, proof_until = $3, proof_sent_at = $4 where id = $1",
				p.id, HashToken("rk_mailcode|"+code), now.Add(mailCodeTTL), now); err != nil {
				return nil, err
			}
			body := "Kode untuk mengaktifkan verifikasi dua langkah di Rangka: " + code + "\n\nBerlaku 10 menit. Kalau kamu tidak sedang masuk ke Rangka, " +
				"abaikan email ini dan segera ganti kata sandimu: ada orang lain yang tahu kata sandimu."
			if err := s.MailCode(ctx, email, "Kode aktivasi verifikasi dua langkah", body); err != nil {
				s.logf("auth: enrolment code mail failed: %v", err)
				return nil, ErrMailUnavailable
			}
			return &ProofSent{To: MaskEmail(email)}, nil
		}
		taken, err := s.reserve(ctx, att)
		if err != nil {
			return nil, err
		}
		until := timePtr(res.Rows[0][2])
		if res.Rows[0][1].(string) == "" || until == nil || !until.After(now) ||
			res.Rows[0][1].(string) != HashToken("rk_mailcode|"+normaliseCode(emailCode)) {
			s.failed(ctx, taken)
			return nil, s.wrongProof(ctx, p, ErrEmailCodeInvalid)
		}
		s.giveBack(ctx, taken)
		return nil, s.proven(ctx, p, "email_code")
	}
	if res.Rows[0][4].(bool) { // a held session (§4): its password was checked long ago, if ever by this person
		if password == "" {
			return nil, ErrPasswordRequired
		}
		if err := s.CheckCurrentPassword(ctx, &User{ID: p.UserID, Email: email, Org: p.Org}, password, ip); err != nil {
			if errors.Is(err, ErrBadLogin) {
				return nil, s.wrongProof(ctx, p, err)
			}
			return nil, err
		}
		return nil, s.proven(ctx, p, "password")
	}
	return nil, nil
}

// mailCodesPerHour bounds the enrolment code mails per account (contract 0100 §5a): a new password sign-in makes a new
// pending session, so the per-session minute alone would let a password holder flood the mailbox.
const mailCodesPerHour = 3

// takeMailSlot counts one enrolment code mail on the account's m: key; past mailCodesPerHour in the last hour it
// answers *ErrTooManyAttempts.
func (s *Service) takeMailSlot(ctx context.Context, email string) error {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	key := "m:" + emailKey(email)
	if _, err := tx.Query(ctx, "insert into rk_auth_throttle (key) values ($1) on conflict (key) do nothing", key); err != nil {
		return err
	}
	r, err := readThrottle(ctx, tx, key, true)
	if err != nil {
		return err
	}
	now := s.now()
	r.normalise(now)
	if r.fails >= mailCodesPerHour && r.lastFail != nil {
		return &ErrTooManyAttempts{RetryAfter: r.lastFail.Add(mailWindow).Sub(now)}
	}
	if r.fails == 0 {
		r.lastFail = &now // the window starts with the first mail
	}
	if _, err := tx.Query(ctx, "update rk_auth_throttle set fails = $2, last_fail_at = $3 where key = $1", key, r.fails+1, tsArg(r.lastFail)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

const mailWindow = time.Hour

func (s *Service) proven(ctx context.Context, p *Pending, how string) error {
	_, err := s.DB.Query(ctx, "update rk_sessions set proven = true, proof_hash = '' where id = $1", p.id)
	if err == nil {
		if email, e := s.emailOf(ctx, p.UserID); e == nil {
			store.Audit(ctx, s.DB, p.Org, email, "auth.enrol_proven", "user/"+email, "enrolment proof accepted ("+how+")", nil)
		}
	}
	return err
}

func (s *Service) wrongProof(ctx context.Context, p *Pending, ret error) error {
	res, err := s.DB.Query(ctx, "update rk_sessions set tries = tries + 1 where id = $1 returning tries", p.id)
	if err == nil && len(res.Rows) > 0 && toInt64(res.Rows[0][0]) >= pendingMaxTries {
		s.DB.Query(ctx, "delete from rk_sessions where id = $1", p.id)
		return ErrPendingInvalid
	}
	return ret
}

func randomDigits() uint32 {
	var b [4]byte
	rand.Read(b[:])
	return binary.BigEndian.Uint32(b[:]) % 1000000
}

func fmtCode(n uint32) string { return fmt.Sprintf("%06d", n) }

// Pending is a session waiting for its second step.
type Pending struct {
	id     string
	UserID int64
	Org    string
	Stage  string // two_factor or enrol
	method string
	system bool
	tries  int64
}

// SessionID is the rk_sessions id of the pending session (the hashed cookie).
func (p *Pending) SessionID() string { return p.id }

// PendingSession is the pending session of cookie, nil when the cookie names none (or it expired).
func (s *Service) PendingSession(ctx context.Context, cookie string) (*Pending, error) {
	if cookie == "" {
		return nil, nil
	}
	res, err := s.DB.Query(ctx, `select user_id, org_id, stage, method, system, tries from rk_sessions
		where id = $1 and stage <> '' and expires_at > $2`, HashToken(cookie), s.now())
	if err != nil || len(res.Rows) == 0 {
		return nil, err
	}
	r := res.Rows[0]
	return &Pending{id: HashToken(cookie), UserID: r[0].(int64), Org: r[1].(string), Stage: r[2].(string), method: r[3].(string),
		system: r[4].(bool), tries: toInt64(r[5])}, nil
}

// PendingFromRequest is the pending session of the request's rk_session cookie.
func (s *Service) PendingFromRequest(r *http.Request) (*Pending, error) {
	c, err := r.Cookie(CookieName)
	if err != nil {
		return nil, nil
	}
	return s.PendingSession(r.Context(), c.Value)
}

func (s *Service) emailOf(ctx context.Context, userID int64) (string, error) {
	res, err := s.DB.Query(ctx, "select email from rk_users where id = $1", userID)
	if err != nil {
		return "", err
	}
	if len(res.Rows) == 0 {
		return "", ErrPendingInvalid
	}
	return res.Rows[0][0].(string), nil
}

// VerifySecondStep checks a code for the pending session p (stage two_factor): a TOTP code or a recovery code. Right,
// it replaces p by a full session (a new token). Wrong, it counts on the throttle (pair, address and account keys of
// p's account) and the pendingMaxTries-th wrong code ends p.
func (s *Service) VerifySecondStep(ctx context.Context, p *Pending, code, ip string) (*SignInResult, error) {
	if p == nil || p.Stage != stageTwoFactor {
		return nil, ErrPendingInvalid
	}
	email, err := s.emailOf(ctx, p.UserID)
	if err != nil {
		return nil, err
	}
	how, left, err := s.checkCode(ctx, p.UserID, email, code, ip, true)
	if errors.Is(err, ErrTwoFactorInvalid) {
		res, qerr := s.DB.Query(ctx, "update rk_sessions set tries = tries + 1 where id = $1 returning tries", p.id)
		if qerr == nil && len(res.Rows) > 0 && toInt64(res.Rows[0][0]) >= pendingMaxTries {
			s.DB.Query(ctx, "delete from rk_sessions where id = $1", p.id)
			store.Audit(ctx, s.DB, p.Org, email, "auth.two_factor_failed", "user/"+email, "too many wrong codes: sign-in ended", nil)
			return nil, ErrPendingInvalid
		}
		store.Audit(ctx, s.DB, p.Org, email, "auth.two_factor_failed", "user/"+email, "wrong two-factor code", nil)
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	out, err := s.promote(ctx, p, how, attempt{email: email, ip: ip})
	if out != nil {
		out.RecoveryLeft = left
	}
	return out, err
}

// promote replaces the pending session p by a full one that passed the second step (how: totp, recovery, enrol).
func (s *Service) promote(ctx context.Context, p *Pending, how string, att attempt) (*SignInResult, error) {
	res, err := s.DB.Query(ctx, "delete from rk_sessions where id = $1 and stage <> '' returning id", p.id)
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 { // promoted or ended meanwhile
		return nil, ErrPendingInvalid
	}
	u, err := LoadUser(ctx, s.DB, p.UserID, p.Org)
	if errors.Is(err, ErrNoMembership) {
		u, err = LoadUser(ctx, s.DB, p.UserID, "")
	}
	if err != nil {
		return nil, err
	}
	tok, err := s.startSession(ctx, u, s.ttl(), p.method, p.system, "", true)
	if err != nil {
		return nil, err
	}
	s.clearThrottle(ctx, att)
	data := map[string]any{"two_factor": how}
	if p.system {
		data["system"] = true
	}
	store.Audit(ctx, s.DB, u.Org, u.Email, "auth.login", "user/"+u.Email, "signed in", data)
	return &SignInResult{Token: tok, User: u, RecoveryLeft: -1}, nil
}

// checkCode checks a TOTP code (or, with recovery, a recovery code) of a confirmed enrolment under the throttle of
// contract 0099. It answers how ("totp" or "recovery") and, after a recovery code, how many are left.
func (s *Service) checkCode(ctx context.Context, userID int64, email, code, ip string, recovery bool) (string, int, error) {
	att := attempt{email: email, ip: ip}
	res, err := s.reserve(ctx, att)
	if err != nil {
		return "", -1, err
	}
	c := normaliseCode(code)
	how, left := "totp", -1
	var ok bool
	if isTOTPCode(c) {
		ok, err = s.useTOTP(ctx, userID, c)
	} else if recovery {
		how = "recovery"
		ok, left, err = s.useRecovery(ctx, userID, c)
	}
	if err != nil {
		s.giveBack(ctx, res)
		return "", -1, err
	}
	if !ok {
		s.failed(ctx, res)
		return "", -1, ErrTwoFactorInvalid
	}
	s.giveBack(ctx, res)
	return how, left, nil
}

func secretAAD(userID int64) string { return "rk_two_factor|" + strconv.FormatInt(userID, 10) }

// sealSecret seals a TOTP secret when the kernel has a KEK; without one it is kept as is (an empty key_id).
func (s *Service) sealSecret(ctx context.Context, userID int64, secret []byte) (ct, nonce []byte, keyID string, err error) {
	if s.Sealer == nil || !s.Sealer.CanSeal() {
		return secret, []byte{}, "", nil
	}
	return s.Sealer.SealKernel(ctx, secretAAD(userID), secret)
}

// loadSecret opens the account's TOTP secret: the confirmed one, or with pending the one waiting for confirmation.
func (s *Service) loadSecret(ctx context.Context, userID int64, pending bool) (secret []byte, last int64, keyID string, err error) {
	cond := "confirmed_at is not null"
	if pending {
		cond = "confirmed_at is null"
	}
	res, err := s.DB.Query(ctx, "select secret, nonce, key_id, last_step from rk_two_factor where user_id = $1 and "+cond, userID)
	if err != nil {
		return nil, 0, "", err
	}
	if len(res.Rows) == 0 {
		if pending {
			return nil, 0, "", ErrNoEnrolment
		}
		return nil, 0, "", ErrTwoFactorNotSet
	}
	r := res.Rows[0]
	ct, nonce, keyID := r[0].([]byte), r[1].([]byte), r[2].(string)
	last = toInt64(r[3])
	if keyID == "" {
		return ct, last, "", nil
	}
	if s.Sealer == nil || !s.Sealer.CanSeal() {
		s.logf("auth: a two-factor secret is sealed and this kernel has no key-encryption key (RANGKA_MASTER_KEY) to open it")
		return nil, 0, "", ErrSecretKeyMissing
	}
	secret, err = s.Sealer.OpenKernel(ctx, keyID, ct, nonce, secretAAD(userID))
	if err != nil {
		s.logf("auth: a two-factor secret does not open with this kernel's key-encryption key: %v", err)
		return nil, 0, "", fmt.Errorf("%w: %v", ErrSecretKeyMissing, err)
	}
	return secret, last, keyID, nil
}

// ErrSecretKeyMissing is a sealed TOTP secret this kernel cannot open: no key-encryption key, or another one (a
// whole-database archive restored without RANGKA_MASTER_KEY). The answer names the operator's fix, not a bare 500.
var ErrSecretKeyMissing = errors.New("Server belum bisa membaca verifikasi dua langkah: kunci server (RANGKA_MASTER_KEY) belum dipasang atau berbeda. Hubungi operator server.")

func (s *Service) logf(format string, args ...any) {
	if s.Log != nil {
		s.Log(format, args...)
	}
}

// useTOTP accepts code once: the step it matches must come after the last accepted one, and the conditional update
// makes a racing second use fail. A secret stored unsealed is sealed now when the kernel has a KEK.
func (s *Service) useTOTP(ctx context.Context, userID int64, code string) (bool, error) {
	secret, last, keyID, err := s.loadSecret(ctx, userID, false)
	if errors.Is(err, ErrTwoFactorNotSet) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	step := totpMatch(secret, code, s.now(), last)
	if step == 0 {
		return false, nil
	}
	res, err := s.DB.Query(ctx, "update rk_two_factor set last_step = $2 where user_id = $1 and confirmed_at is not null and last_step < $2 returning user_id", userID, step)
	if err != nil || len(res.Rows) == 0 {
		return false, err
	}
	if keyID == "" && s.Sealer != nil && s.Sealer.CanSeal() {
		if ct, nonce, kid, err := s.sealSecret(ctx, userID, secret); err == nil {
			s.DB.Query(ctx, "update rk_two_factor set secret = $2, nonce = $3, key_id = $4 where user_id = $1 and key_id = ''", userID, ct, nonce, kid)
		}
	}
	return true, nil
}

// useRecovery spends one recovery code (once, under a conditional update) and counts the ones left.
func (s *Service) useRecovery(ctx context.Context, userID int64, code string) (bool, int, error) {
	on, err := TwoFactorEnabled(ctx, s.DB, userID)
	if err != nil || !on {
		return false, -1, err
	}
	res, err := s.DB.Query(ctx, "update rk_two_factor_recovery set used_at = $3 where user_id = $1 and code_hash = $2 and used_at is null returning user_id",
		userID, recoveryHash(code), s.now())
	if err != nil || len(res.Rows) == 0 {
		return false, -1, err
	}
	left, err := s.recoveryLeft(ctx, userID)
	return true, left, err
}

func (s *Service) recoveryLeft(ctx context.Context, userID int64) (int, error) {
	res, err := s.DB.Query(ctx, "select count(*) from rk_two_factor_recovery where user_id = $1 and used_at is null", userID)
	if err != nil {
		return 0, err
	}
	return int(toInt64(res.Rows[0][0])), nil
}

// newRecoveryCodes replaces the account's recovery codes by RecoveryCodes new ones and returns them (shown once).
func (s *Service) newRecoveryCodes(ctx context.Context, q pg.Querier, userID int64) ([]string, error) {
	if _, err := q.Query(ctx, "delete from rk_two_factor_recovery where user_id = $1", userID); err != nil {
		return nil, err
	}
	codes := make([]string, 0, RecoveryCodes)
	for len(codes) < RecoveryCodes {
		c := NewRecoveryCode()
		res, err := q.Query(ctx, "insert into rk_two_factor_recovery (user_id, code_hash) values ($1, $2) on conflict do nothing returning user_id", userID, recoveryHash(c))
		if err != nil {
			return nil, err
		}
		if len(res.Rows) > 0 {
			codes = append(codes, c)
		}
	}
	return codes, nil
}

// Enrolment is a TOTP secret waiting for its first code: Secret (base32, to type by hand), URI (otpauth://) and QR
// (a PNG data URI of URI).
type Enrolment struct {
	Secret string `json:"secret"`
	URI    string `json:"uri"`
	QR     string `json:"qr"`
}

// BeginEnrol stores a new unconfirmed secret for the account (replacing an unconfirmed one) and returns it.
// ErrTwoFactorOff under off, ErrTwoFactorEnabled when a confirmed one exists.
func (s *Service) BeginEnrol(ctx context.Context, userID int64, email string) (*Enrolment, error) {
	if s.TwoFactorMode() == TwoFactorOff {
		return nil, ErrTwoFactorOff
	}
	secret := NewTOTPSecret()
	ct, nonce, keyID, err := s.sealSecret(ctx, userID, secret)
	if err != nil {
		return nil, err
	}
	res, err := s.DB.Query(ctx, `insert into rk_two_factor (user_id, secret, nonce, key_id, created_at) values ($1, $2, $3, $4, $5)
		on conflict (user_id) do update set secret = excluded.secret, nonce = excluded.nonce, key_id = excluded.key_id,
			created_at = excluded.created_at, last_step = 0
		where rk_two_factor.confirmed_at is null returning user_id`, userID, ct, nonce, keyID, s.now())
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		return nil, ErrTwoFactorEnabled
	}
	uri := TOTPURI(secret, email)
	e := &Enrolment{Secret: TOTPBase32(secret), URI: uri}
	if c, err := qr.Encode(uri, qr.M); err == nil {
		c.Scale = 5
		e.QR = "data:image/png;base64," + base64.StdEncoding.EncodeToString(c.PNG())
	}
	return e, nil
}

// ConfirmEnrol turns two-factor on with the first valid code of the waiting secret and returns the recovery codes. The
// person is told (kernel.auth.two_factor_enabled, high) with the time and the address ip, and so are the other
// owners when the person is an owner (contract 0100 §3): a takeover with a stolen password does not go unseen.
func (s *Service) ConfirmEnrol(ctx context.Context, userID int64, email, code, ip string) ([]string, error) {
	if s.TwoFactorMode() == TwoFactorOff {
		return nil, ErrTwoFactorOff
	}
	secret, _, _, err := s.loadSecret(ctx, userID, true)
	if err != nil {
		if on, _ := TwoFactorEnabled(ctx, s.DB, userID); on {
			return nil, ErrTwoFactorEnabled
		}
		return nil, err
	}
	step := totpMatch(secret, normaliseCode(code), s.now(), 0)
	if step == 0 {
		return nil, ErrTwoFactorInvalid
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	res, err := tx.Query(ctx, "update rk_two_factor set confirmed_at = $2, last_step = $3 where user_id = $1 and confirmed_at is null returning user_id",
		userID, s.now(), step)
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		return nil, ErrTwoFactorEnabled
	}
	codes, err := s.newRecoveryCodes(ctx, tx, userID)
	if err != nil {
		return nil, err
	}
	// the enrolment code of a reset is spent by the enrolment it allowed, not before (contract 0100 §5a)
	if _, err := tx.Query(ctx, "delete from rk_two_factor_grants where user_id = $1", userID); err != nil {
		return nil, err
	}
	if err := store.Audit(ctx, tx, "", email, "auth.two_factor_enabled", "user/"+email, "two-factor sign-in turned on",
		map[string]any{"address": ip}); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	s.noticeEnabled(ctx, userID, email, ip)
	return codes, nil
}

// noticeEnabled raises kernel.auth.two_factor_enabled: to the person, and to the other owners of every organisation
// where the person is an owner. It names the time and the address, never a secret.
func (s *Service) noticeEnabled(ctx context.Context, userID int64, email, ip string) {
	if s.Notify == nil {
		return
	}
	now := s.now()
	at := now.UTC().Format("2006-01-02 15:04") + " UTC"
	where := ""
	if ip != "" {
		where = " dari alamat " + ip
	}
	id := "kernel.auth.two_factor_enabled:" + strconv.FormatInt(userID, 10) + ":" + strconv.FormatInt(s.now().Unix(), 10)
	ctx = context.WithoutCancel(ctx)
	// contract 0125 §3: the time in the reader's zone and language
	args := func(l locale.Locale, name string) map[string]string {
		a := map[string]string{"at": locale.DateTime(l.Language(), now, l.Zone()), "name": name, "ip": ip}
		return a
	}
	enabled := func(owners bool, name string) func(locale.Locale) (string, string) {
		return func(l locale.Locale) (string, string) {
			lang, a := l.Language(), args(l, name)
			text := "Verifikasi dua langkah untuk akunmu diaktifkan pada {at}. Kalau bukan kamu, hubungi pemilik usaha sekarang."
			if ip != "" {
				text = "Verifikasi dua langkah untuk akunmu diaktifkan pada {at} dari alamat {ip}. Kalau bukan kamu, hubungi pemilik usaha sekarang."
			}
			title := "Verifikasi dua langkah diaktifkan"
			if owners {
				title, text = "Pemilik lain mengaktifkan verifikasi dua langkah", "{name} mengaktifkan verifikasi dua langkah pada {at}. Kalau ini tidak wajar, reset verifikasi dua langkahnya di Tim."
				if ip != "" {
					text = "{name} mengaktifkan verifikasi dua langkah pada {at} dari alamat {ip}. Kalau ini tidak wajar, reset verifikasi dua langkahnya di Tim."
				}
			}
			return locale.T(lang, title, a), locale.T(lang, text, a)
		}
	}
	s.Notify(ctx, Notice{UserID: userID, Kind: "kernel.auth.two_factor_enabled", ID: id, Title: "Verifikasi dua langkah diaktifkan",
		Text:  "Verifikasi dua langkah untuk akunmu diaktifkan pada " + at + where + ". Kalau bukan kamu, hubungi pemilik usaha sekarang.",
		Local: enabled(false, "")})
	name := email
	if res, err := s.DB.Query(ctx, "select full_name from rk_users where id = $1", userID); err == nil && len(res.Rows) > 0 && strings.TrimSpace(res.Rows[0][0].(string)) != "" {
		name = strings.TrimSpace(res.Rows[0][0].(string))
	}
	s.Notify(ctx, Notice{UserID: userID, Owners: true, Kind: "kernel.auth.two_factor_enabled", ID: id + ":owners", Title: "Pemilik lain mengaktifkan verifikasi dua langkah",
		Text: name + " mengaktifkan verifikasi dua langkah pada " + at + where + ". Kalau ini tidak wajar, reset verifikasi dua langkahnya di Tim.",
		Link: "/app/#/pengaturan/tim", Local: enabled(true, name)})
}

// MarkSessionTwoFactor records on the full session of cookie that it passed a second step: its person just confirmed
// an enrolment (contract 0100 §4), so it may move into an organisation where the role must use two-factor.
func (s *Service) MarkSessionTwoFactor(ctx context.Context, cookie string) error {
	_, err := s.DB.Query(ctx, "update rk_sessions set two_factor = true where id = $1 and stage = ''", HashToken(cookie))
	return err
}

// ConfirmPendingEnrol confirms the enrolment of a pending session (stage enrol) and makes it a full session.
func (s *Service) ConfirmPendingEnrol(ctx context.Context, p *Pending, code, ip string) (*SignInResult, []string, error) {
	if p == nil || p.Stage != stageEnrol {
		return nil, nil, ErrPendingInvalid
	}
	email, err := s.emailOf(ctx, p.UserID)
	if err != nil {
		return nil, nil, err
	}
	// a wrong first code counts on the account's keys and on the session, like any second-step code (contract 0099 §3)
	taken, err := s.reserve(ctx, attempt{email: email, ip: ip})
	if err != nil {
		return nil, nil, err
	}
	codes, err := s.ConfirmEnrol(ctx, p.UserID, email, code, ip)
	if errors.Is(err, ErrTwoFactorInvalid) {
		s.failed(ctx, taken)
		return nil, nil, s.wrongProof(ctx, p, err)
	}
	s.giveBack(ctx, taken)
	if err != nil {
		return nil, nil, err
	}
	out, err := s.promote(ctx, p, "enrol", attempt{email: email, ip: ip})
	return out, codes, err
}

// DisableTwoFactor turns TOTP off, with a current code, for a person who need not use two-factor or who keeps a
// passkey as their second factor.
func (s *Service) DisableTwoFactor(ctx context.Context, u *User, code, ip string) error {
	if must, err := s.MustUseTwoFactor(ctx, s.DB, u.ID); err != nil || must {
		if err != nil {
			return err
		}
		// a passkey that counts stays as the second factor (contract 0127 §3)
		if pk, err := s.passkeySecondFactor(ctx, u.ID); err != nil {
			return err
		} else if !pk {
			return ErrTwoFactorRequired
		}
	}
	if on, err := TwoFactorEnabled(ctx, s.DB, u.ID); err != nil || !on {
		if err != nil {
			return err
		}
		return ErrTwoFactorNotSet
	}
	if _, _, err := s.checkCode(ctx, u.ID, u.Email, code, ip, false); err != nil {
		return err
	}
	if err := deleteTwoFactor(ctx, s.DB, u.ID); err != nil {
		return err
	}
	return store.Audit(ctx, s.DB, u.Org, u.Email, "auth.two_factor_disabled", "user/"+u.Email, "two-factor sign-in turned off", nil)
}

// RenewRecoveryCodes makes new recovery codes, with a current TOTP code; the old ones stop working.
func (s *Service) RenewRecoveryCodes(ctx context.Context, u *User, code, ip string) ([]string, error) {
	if _, _, err := s.checkCode(ctx, u.ID, u.Email, code, ip, false); err != nil {
		return nil, err
	}
	codes, err := s.newRecoveryCodes(ctx, s.DB, u.ID)
	if err != nil {
		return nil, err
	}
	store.Audit(ctx, s.DB, u.Org, u.Email, "auth.recovery_codes_created", "user/"+u.Email, "new recovery codes", nil)
	return codes, nil
}

func deleteTwoFactor(ctx context.Context, q pg.Querier, userID int64) error {
	if _, err := q.Query(ctx, "delete from rk_two_factor_recovery where user_id = $1", userID); err != nil {
		return err
	}
	_, err := q.Query(ctx, "delete from rk_two_factor where user_id = $1", userID)
	return err
}

// ResetTwoFactor removes an account's TOTP secret, recovery codes and passkeys and ends all its sessions (contract 0100 §7):
// the person signs in again and, if they must use it, enrols again. It reports whether there was an enrolment. The
// caller audits and tells the person (NoticeTwoFactorReset).
func ResetTwoFactor(ctx context.Context, q pg.Querier, userID int64) (bool, error) {
	res, err := q.Query(ctx, "select 1 from rk_two_factor where user_id = $1 union all select 1 from rk_passkeys where user_id = $1", userID)
	if err != nil {
		return false, err
	}
	if err := deleteTwoFactor(ctx, q, userID); err != nil {
		return false, err
	}
	// passkeys are second factors too (contract 0127 §3): a reset takes them with the TOTP secret
	if _, err := q.Query(ctx, "delete from rk_passkeys where user_id = $1", userID); err != nil {
		return false, err
	}
	if _, err := q.Query(ctx, "delete from rk_sessions where user_id = $1", userID); err != nil {
		return false, err
	}
	if err := ForgetKnownBrowsers(ctx, q, userID); err != nil {
		return false, err
	}
	return len(res.Rows) > 0, nil
}

// NoticeTwoFactorReset tells the person their two-factor was reset by `by` (kernel.auth.two_factor_reset).
func (s *Service) NoticeTwoFactorReset(ctx context.Context, userID int64, by string) {
	if s.Notify == nil {
		return
	}
	s.Notify(context.WithoutCancel(ctx), Notice{UserID: userID, Kind: "kernel.auth.two_factor_reset",
		ID:    "kernel.auth.two_factor_reset:" + strconv.FormatInt(userID, 10) + ":" + strconv.FormatInt(s.now().Unix(), 10),
		Title: "Verifikasi dua langkahmu direset",
		Text:  "Verifikasi dua langkahmu direset oleh " + by + ". Kalau kamu tidak memintanya, hubungi pemilik usaha.",
		Local: fixedNotice("Verifikasi dua langkahmu direset", "Verifikasi dua langkahmu direset oleh {by}. Kalau kamu tidak memintanya, hubungi pemilik usaha.", map[string]string{"by": by})})
}

// TwoFactorStatus is what Pengaturan → Keamanan shows (GET /api/v1/me/security).
type TwoFactorStatus struct {
	Mode         string  `json:"mode"`
	Available    bool    `json:"available"`
	Enabled      bool    `json:"enabled"`
	Required     bool    `json:"required"`
	ConfirmedAt  *string `json:"confirmed_at"`
	RecoveryLeft int     `json:"recovery_left"`
	// Passkey: a passkey answers the second step (contract 0127 §3), so a person who must use two-factor and has no
	// TOTP enrolment is covered.
	Passkey bool `json:"passkey"`
}

// TwoFactorOf reports the account's two-factor state.
func (s *Service) TwoFactorOf(ctx context.Context, userID int64) (*TwoFactorStatus, error) {
	st := &TwoFactorStatus{Mode: s.TwoFactorMode()}
	st.Available = st.Mode != TwoFactorOff
	res, err := s.DB.Query(ctx, "select confirmed_at from rk_two_factor where user_id = $1 and confirmed_at is not null", userID)
	if err != nil {
		return nil, err
	}
	if len(res.Rows) > 0 {
		st.Enabled = true
		if t := timePtr(res.Rows[0][0]); t != nil {
			v := t.UTC().Format(time.RFC3339)
			st.ConfirmedAt = &v
		}
		if st.RecoveryLeft, err = s.recoveryLeft(ctx, userID); err != nil {
			return nil, err
		}
	}
	if st.Available {
		if st.Passkey, err = s.passkeySecondFactor(ctx, userID); err != nil {
			return nil, err
		}
	}
	st.Required, err = s.MustUseTwoFactor(ctx, s.DB, userID)
	return st, err
}

// CheckCurrentPassword checks the account's password under the throttle (enrolment from a full session, password
// change): ErrBadLogin when wrong, *ErrTooManyAttempts when limited.
func (s *Service) CheckCurrentPassword(ctx context.Context, u *User, password, ip string) error {
	att := attempt{email: u.Email, ip: ip}
	res, err := s.reserve(ctx, att)
	if err != nil {
		return err
	}
	r, err := s.DB.Query(ctx, "select coalesce(password_hash, '') from rk_users where id = $1", u.ID)
	if err != nil {
		s.giveBack(ctx, res)
		return err
	}
	if len(r.Rows) == 0 || !CheckPassword(r.Rows[0][0].(string), password) {
		s.failed(ctx, res)
		store.Audit(ctx, s.DB, u.Org, u.Email, "auth.login_failed", "user/"+u.Email, "wrong current password", nil)
		return ErrBadLogin
	}
	return s.giveBack(ctx, res)
}

// ErrNoPassword is a password change for an account without a password (upstream sign-in only).
var ErrNoPassword = errors.New("Akun ini masuk lewat penyedia akun organisasi dan tidak punya kata sandi.")

// ChangePassword sets a new password for u after checking the current one (contract 0099 §6) and ends every other
// session of the account (keep is the cookie of the session that asked).
func (s *Service) ChangePassword(ctx context.Context, u *User, current, next, ip, keep string) error {
	r, err := s.DB.Query(ctx, "select password_hash is null from rk_users where id = $1", u.ID)
	if err != nil {
		return err
	}
	if len(r.Rows) == 0 || r.Rows[0][0].(bool) {
		return ErrNoPassword
	}
	if err := s.CheckCurrentPassword(ctx, u, current, ip); err != nil {
		return err
	}
	if err := s.CheckNewPassword(ctx, next); err != nil {
		return err
	}
	hash, err := HashPassword(next)
	if err != nil {
		return err
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Query(ctx, "update rk_users set password_hash = $2 where id = $1", u.ID, hash); err != nil {
		return err
	}
	if _, err := tx.Query(ctx, "delete from rk_sessions where user_id = $1 and id <> $2", u.ID, HashToken(keep)); err != nil {
		return err
	}
	if err := ForgetKnownBrowsers(ctx, tx, u.ID); err != nil {
		return err
	}
	// a new password ends the devices of every other credential too, also those of personal tokens (contract 0098)
	if err := store.DeletePushForUserExcept(ctx, tx, u.ID, HashToken(keep), u.Email, "kata sandi diganti: perangkat push lain dihapus"); err != nil {
		return err
	}
	if err := store.Audit(ctx, tx, u.Org, u.Email, "auth.password_changed", "user/"+u.Email, "password changed; other sessions ended", nil); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Known browsers (contract 0099 §3): after a full password sign-in the browser keeps rk_known (__Host-rk_known on an
// https issuer), a token the kernel signs (typ known, the account id, the account's known_gen). A try from it passes
// the locks of the throttle, so nobody can keep the person out of their usual browser. Raising rk_users.known_gen
// (password change, two-factor reset, signing out everywhere) revokes every earlier one.
const (
	KnownCookieName = "rk_known"
	KnownTTL        = 180 * 24 * time.Hour
)

func (s *Service) knownName() string {
	if strings.HasPrefix(s.Issuer, "https://") {
		return "__Host-" + KnownCookieName
	}
	return KnownCookieName
}

// KnownCookie is the rk_known cookie for u (nil when it cannot be signed).
func (s *Service) KnownCookie(ctx context.Context, u *User) *http.Cookie {
	res, err := s.DB.Query(ctx, "select known_gen from rk_users where id = $1", u.ID)
	if err != nil || len(res.Rows) == 0 {
		return nil
	}
	now := s.now()
	tok, err := s.SignJWT(ctx, map[string]any{"iss": s.Issuer, "typ": "known", "uid": u.ID, "gen": toInt64(res.Rows[0][0]),
		"iat": now.Unix(), "exp": now.Add(KnownTTL).Unix()})
	if err != nil {
		return nil
	}
	return &http.Cookie{Name: s.knownName(), Value: tok, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: strings.HasPrefix(s.Issuer, "https://"), MaxAge: int(KnownTTL.Seconds())}
}

// KnownUser is the account of the request's rk_known cookie, 0 when there is none, it does not verify, or the
// account's known_gen moved on since it was signed.
func (s *Service) KnownUser(r *http.Request) int64 {
	c, err := r.Cookie(s.knownName())
	if err != nil || c.Value == "" {
		return 0
	}
	claims, err := s.verifyJWT(c.Value, "known")
	if err != nil {
		return 0
	}
	uid, _ := claims["uid"].(float64)
	gen, _ := claims["gen"].(float64)
	res, err := s.DB.Query(r.Context(), "select known_gen from rk_users where id = $1", int64(uid))
	if err != nil || len(res.Rows) == 0 || toInt64(res.Rows[0][0]) != int64(gen) {
		return 0
	}
	return int64(uid)
}

// ForgetKnownBrowsers revokes every rk_known of the account.
func ForgetKnownBrowsers(ctx context.Context, q pg.Querier, userID int64) error {
	_, err := q.Query(ctx, "update rk_users set known_gen = known_gen + 1 where id = $1", userID)
	return err
}

// SignOutEverywhere ends every session of u, the asking one too, and revokes its known browsers (POST
// /api/v1/me/sign-out-everywhere).
func (s *Service) SignOutEverywhere(ctx context.Context, u *User) error {
	if _, err := s.DB.Query(ctx, "delete from rk_sessions where user_id = $1", u.ID); err != nil {
		return err
	}
	if err := ForgetKnownBrowsers(ctx, s.DB, u.ID); err != nil {
		return err
	}
	return store.Audit(ctx, s.DB, u.Org, u.Email, "auth.signed_out_everywhere", "user/"+u.Email, "every session ended, known browsers forgotten", nil)
}
