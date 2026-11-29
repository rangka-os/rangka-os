package auth

import (
	"context"
	"encoding/base64"
	"errors"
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
	on, err := TwoFactorEnabled(ctx, s.DB, u.ID)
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
	// RecoveryLeft is the number of unused recovery codes after a sign-in with one (else -1).
	RecoveryLeft int
}

// ErrSecondStep is what Login and LoginAs answer when the sign-in needs its second step: Token is the pending
// session's cookie value.
type ErrSecondStep struct{ Step, Token string }

func (e *ErrSecondStep) Error() string { return "second step needed: " + e.Step }

// openSignIn ends a sign-in that has checked the password (method password or link): a full session, or a pending
// one when secondStep asks for it. att's pair and account keys are cleared only by a full session.
func (s *Service) openSignIn(ctx context.Context, u *User, method string, system bool, att attempt) (*SignInResult, error) {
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
	return &SignInResult{Token: tok, Step: step, RecoveryLeft: -1}, nil
}

func (s *Service) ttl() time.Duration {
	if s.SessionTTL > 0 {
		return s.SessionTTL
	}
	return 24 * time.Hour
}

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
	if s.Sealer == nil {
		return nil, 0, "", errors.New("two-factor secret is sealed and this kernel has no key to open it")
	}
	secret, err = s.Sealer.OpenKernel(ctx, keyID, ct, nonce, secretAAD(userID))
	return secret, last, keyID, err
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

// ConfirmEnrol turns two-factor on with the first valid code of the waiting secret and returns the recovery codes.
func (s *Service) ConfirmEnrol(ctx context.Context, userID int64, email, code string) ([]string, error) {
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
	if err := store.Audit(ctx, tx, "", email, "auth.two_factor_enabled", "user/"+email, "two-factor sign-in turned on", nil); err != nil {
		return nil, err
	}
	return codes, tx.Commit(ctx)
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
	codes, err := s.ConfirmEnrol(ctx, p.UserID, email, code)
	if err != nil {
		return nil, nil, err
	}
	out, err := s.promote(ctx, p, "enrol", attempt{email: email, ip: ip})
	return out, codes, err
}

// DisableTwoFactor turns two-factor off for a person who need not use it, with a current TOTP code.
func (s *Service) DisableTwoFactor(ctx context.Context, u *User, code, ip string) error {
	if must, err := s.MustUseTwoFactor(ctx, s.DB, u.ID); err != nil || must {
		if err != nil {
			return err
		}
		return ErrTwoFactorRequired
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

// ResetTwoFactor removes an account's TOTP secret and recovery codes and ends all its sessions (contract 0100 §7):
// the person signs in again and, if they must use it, enrols again. It reports whether there was an enrolment. The
// caller audits and tells the person (NoticeTwoFactorReset).
func ResetTwoFactor(ctx context.Context, q pg.Querier, userID int64) (bool, error) {
	res, err := q.Query(ctx, "select 1 from rk_two_factor where user_id = $1", userID)
	if err != nil {
		return false, err
	}
	if err := deleteTwoFactor(ctx, q, userID); err != nil {
		return false, err
	}
	if _, err := q.Query(ctx, "delete from rk_sessions where user_id = $1", userID); err != nil {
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
		Text:  "Verifikasi dua langkahmu direset oleh " + by + ". Kalau kamu tidak memintanya, hubungi pemilik usaha."})
}

// TwoFactorStatus is what Pengaturan → Keamanan shows (GET /api/v1/me/security).
type TwoFactorStatus struct {
	Mode         string  `json:"mode"`
	Available    bool    `json:"available"`
	Enabled      bool    `json:"enabled"`
	Required     bool    `json:"required"`
	ConfirmedAt  *string `json:"confirmed_at"`
	RecoveryLeft int     `json:"recovery_left"`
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
	if err := store.Audit(ctx, tx, u.Org, u.Email, "auth.password_changed", "user/"+u.Email, "password changed; other sessions ended", nil); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Known browsers (contract 0099 §3): after a full password sign-in the browser keeps rk_known, a token the kernel
// signs (typ known, the account id). A try from it skips the account key, so a spread attack cannot keep the
// person out of their usual browser.
const (
	KnownCookieName = "rk_known"
	KnownTTL        = 180 * 24 * time.Hour
)

// KnownCookie is the rk_known cookie for u.
func (s *Service) KnownCookie(ctx context.Context, u *User) *http.Cookie {
	now := s.now()
	tok, err := s.SignJWT(ctx, map[string]any{"iss": s.Issuer, "typ": "known", "uid": u.ID, "iat": now.Unix(), "exp": now.Add(KnownTTL).Unix()})
	if err != nil {
		return nil
	}
	return &http.Cookie{Name: KnownCookieName, Value: tok, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: strings.HasPrefix(s.Issuer, "https://"), MaxAge: int(KnownTTL.Seconds())}
}

// KnownUser is the account of the request's rk_known cookie, 0 when there is none or it does not verify.
func (s *Service) KnownUser(r *http.Request) int64 {
	c, err := r.Cookie(KnownCookieName)
	if err != nil || c.Value == "" {
		return 0
	}
	claims, err := s.verifyJWT(c.Value, "known")
	if err != nil {
		return 0
	}
	uid, _ := claims["uid"].(float64)
	return int64(uid)
}
