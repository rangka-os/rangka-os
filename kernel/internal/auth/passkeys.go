package auth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/rangka-os/rangka-os/kernel/internal/locale"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Passkeys (contract 0127): WebAuthn credentials of a Rangka ID account. A passkey signs a person in without a
// password (discoverable credential, user verification required: something they have and their fingerprint, face or
// device PIN), and counts as the second factor of contract 0100 after a password. The relying party is the kernel:
// its id is the host of auth.issuer, its origin the issuer's.

// SessionPasskey is rk_sessions.method for a session opened with a passkey.
const SessionPasskey = "passkey"

// Limits of contract 0127 §6.
const (
	PasskeyChallengeTTL = 5 * time.Minute // a ceremony's challenge waits this long, and is used once
	MaxPasskeys         = 20              // per account
	passkeyNameMax      = 60              // characters
	passkeyBodyMax      = 64 << 10        // bytes of one credential answer
)

// Ceremony kinds (rk_passkey_challenges.kind).
const (
	ceremonyRegister   = "register"
	ceremonySignIn     = "sign_in"
	ceremonySecondStep = "second_step"
)

// Passkey errors; their text is what the person reads.
var (
	ErrPasskeysOff         = errors.New("Passkey tidak dipakai di sini.")
	ErrPasskeysUnavailable = errors.New("Passkey butuh alamat server dengan nama domain (auth.issuer), bukan alamat IP. Hubungi operator server.")
	ErrPasskeyOrigin       = errors.New("Passkey hanya bisa dipakai dari alamat Rangka yang resmi.")
	ErrPasskeyInvalid      = errors.New("Passkey tidak dikenali atau tidak cocok. Coba lagi, atau masuk dengan kata sandi.")
	ErrPasskeyChallenge    = errors.New("Waktu untuk memakai passkey sudah habis. Coba lagi.")
	ErrPasskeyLimit        = errors.New("Akunmu sudah punya 20 passkey. Hapus yang tidak dipakai lagi dulu.")
	ErrPasskeyExists       = errors.New("Passkey ini sudah terdaftar di akunmu.")
	ErrPasskeyNotFound     = errors.New("Passkey tidak ditemukan.")
	ErrPasskeyCloned       = errors.New("Passkey ini terdeteksi dipakai dari salinan lain, jadi Rangka menolaknya. Masuk dengan cara lain, lalu hapus passkey ini.")
	ErrNoPasskeys          = errors.New("Akunmu belum punya passkey.")
)

// PasskeysOn reports system.rk auth.passkeys (the schema default true); a service without a reader (tests) is off.
func (s *Service) PasskeysOn() bool { return s.Passkeys != nil && s.Passkeys() }

// PasskeyRPID is the relying party id: the host of auth.issuer. ErrPasskeysUnavailable when it is an IP address or
// empty: browsers refuse WebAuthn for those.
func (s *Service) PasskeyRPID() (string, error) {
	u, err := url.Parse(s.Issuer)
	if err != nil || u.Hostname() == "" {
		return "", ErrPasskeysUnavailable
	}
	host := strings.ToLower(u.Hostname())
	if net.ParseIP(host) != nil {
		return "", ErrPasskeysUnavailable
	}
	return host, nil
}

// PasskeysAvailable reports whether passkeys can be used here: on, and an issuer with a host name.
func (s *Service) PasskeysAvailable() bool {
	if !s.PasskeysOn() {
		return false
	}
	_, err := s.PasskeyRPID()
	return err == nil
}

// passkeyCheck is the gate of every ceremony: ErrPasskeysOff or ErrPasskeysUnavailable.
func (s *Service) passkeyCheck() error {
	if !s.PasskeysOn() {
		return ErrPasskeysOff
	}
	_, err := s.PasskeyRPID()
	return err
}

// originOf is raw as a browser serialises an origin (lower-case scheme://host[:port], no default port), "" when it is
// not an http(s) origin.
func originOf(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	scheme, host, port := strings.ToLower(u.Scheme), strings.ToLower(u.Hostname()), u.Port()
	if scheme != "http" && scheme != "https" {
		return ""
	}
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		return scheme + "://" + host + ":" + port
	}
	return scheme + "://" + host
}

// PasskeyOriginAllowed reports whether a ceremony may run for a page at origin (the request's Origin header): the
// issuer's origin, one of RANGKA_PASSKEY_ORIGINS (PasskeyOrigins) on the relying party's host or below it, or, when
// the issuer is localhost, any localhost port (a development or test kernel listens elsewhere than its issuer says).
func (s *Service) PasskeyOriginAllowed(origin string) bool {
	o := originOf(origin)
	if o == "" {
		return false
	}
	if o == originOf(s.Issuer) {
		return true
	}
	rp, err := s.PasskeyRPID()
	if err != nil {
		return false
	}
	host := strings.ToLower(mustURL(o).Hostname())
	for _, extra := range s.PasskeyOrigins {
		if originOf(extra) == o && (host == rp || strings.HasSuffix(host, "."+rp)) {
			return true
		}
	}
	return rp == "localhost" && host == "localhost"
}

func mustURL(s string) *url.URL {
	u, _ := url.Parse(s)
	if u == nil {
		return &url.URL{}
	}
	return u
}

// relyingParty is the WebAuthn relying party for a ceremony at origin (already allowed).
func (s *Service) relyingParty(origin string) (*webauthn.WebAuthn, error) {
	rp, err := s.PasskeyRPID()
	if err != nil {
		return nil, err
	}
	return webauthn.New(&webauthn.Config{
		RPID:          rp,
		RPDisplayName: "Rangka",
		RPOrigins:     []string{originOf(origin)},
		// "none": the kernel does not judge authenticator makers (no metadata service); the public key and the
		// user-verification flag are what it checks
		AttestationPreference: protocol.PreferNoAttestation,
		Timeouts: webauthn.TimeoutsConfig{
			Login:        webauthn.TimeoutConfig{Enforce: true, Timeout: PasskeyChallengeTTL, TimeoutUVD: PasskeyChallengeTTL},
			Registration: webauthn.TimeoutConfig{Enforce: true, Timeout: PasskeyChallengeTTL, TimeoutUVD: PasskeyChallengeTTL},
		},
	})
}

// passkeyUser is a Rangka ID account as the WebAuthn library sees it.
type passkeyUser struct {
	id     int64
	handle []byte
	email  string
	name   string
	creds  []webauthn.Credential
	names  map[string]string // credential id (base64url) → its name
}

func (u *passkeyUser) WebAuthnID() []byte                         { return u.handle }
func (u *passkeyUser) WebAuthnName() string                       { return u.email }
func (u *passkeyUser) WebAuthnCredentials() []webauthn.Credential { return u.creds }
func (u *passkeyUser) WebAuthnDisplayName() string {
	if strings.TrimSpace(u.name) != "" {
		return strings.TrimSpace(u.name)
	}
	return u.email
}

// PasskeyID is how a credential id is written in the API: unpadded base64url, as browsers write it.
func PasskeyID(raw []byte) string { return base64.RawURLEncoding.EncodeToString(raw) }

// passkeyHandle is the account's WebAuthn user handle: 32 random bytes made with its first passkey (never the
// account id or the email, which the authenticator would keep and show).
func passkeyHandle(ctx context.Context, q pg.Querier, userID int64, create bool) ([]byte, error) {
	res, err := q.Query(ctx, "select passkey_handle from rk_users where id = $1", userID)
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		return nil, ErrBadLogin
	}
	if h, ok := res.Rows[0][0].([]byte); ok && len(h) > 0 {
		return h, nil
	}
	if !create {
		return nil, nil
	}
	h := make([]byte, 32)
	if _, err := rand.Read(h); err != nil {
		return nil, err
	}
	if _, err := q.Query(ctx, "update rk_users set passkey_handle = $2 where id = $1 and passkey_handle is null", userID, h); err != nil {
		return nil, err
	}
	return passkeyHandle(ctx, q, userID, false) // a racing first registration may have set another one
}

// loadPasskeyUser loads the account with its passkeys; create makes the user handle when it has none yet.
func (s *Service) loadPasskeyUser(ctx context.Context, userID int64, create bool) (*passkeyUser, error) {
	res, err := s.DB.Query(ctx, "select email, full_name from rk_users where id = $1", userID)
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		return nil, ErrBadLogin
	}
	h, err := passkeyHandle(ctx, s.DB, userID, create)
	if err != nil {
		return nil, err
	}
	u := &passkeyUser{id: userID, handle: h, email: res.Rows[0][0].(string), name: res.Rows[0][1].(string), names: map[string]string{}}
	rows, err := s.DB.Query(ctx, "select id, name, credential::text, sign_count from rk_passkeys where user_id = $1 order by created_at, id", userID)
	if err != nil {
		return nil, err
	}
	for _, r := range rows.Rows {
		var c webauthn.Credential
		if err := json.Unmarshal([]byte(r[2].(string)), &c); err != nil {
			return nil, err
		}
		c.Authenticator.SignCount = uint32(toInt64(r[3])) // the column is the authority: it moves with a conditional update
		u.creds = append(u.creds, c)
		u.names[r[0].(string)] = r[1].(string)
	}
	return u, nil
}

// userByHandle is the account of a WebAuthn user handle (a discoverable sign-in).
func (s *Service) userByHandle(ctx context.Context, handle []byte) (*passkeyUser, error) {
	res, err := s.DB.Query(ctx, "select id from rk_users where passkey_handle = $1", handle)
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		return nil, ErrPasskeyInvalid
	}
	return s.loadPasskeyUser(ctx, res.Rows[0][0].(int64), false)
}

// saveChallenge keeps a ceremony's session data server-side and returns the token the browser sends back with its
// answer. sessionID binds it to the rk_sessions row that began it ("" for a sign-in without a session).
func (s *Service) saveChallenge(ctx context.Context, kind string, userID int64, sessionID string, data *webauthn.SessionData) (string, error) {
	raw, err := json.Marshal(data)
	if err != nil {
		return "", err
	}
	now := s.now()
	s.DB.Query(ctx, "delete from rk_passkey_challenges where expires_at < $1", now) // stale ones go as new ones come
	tok := RandomToken("", 24)
	var uid any
	if userID != 0 {
		uid = userID
	}
	if _, err := s.DB.Query(ctx, `insert into rk_passkey_challenges (id, kind, user_id, session_id, data, expires_at) values ($1, $2, $3, $4, $5::jsonb, $6)`,
		HashToken(tok), kind, uid, sessionID, string(raw), now.Add(PasskeyChallengeTTL)); err != nil {
		return "", err
	}
	return tok, nil
}

// takeChallenge spends a ceremony's challenge (once): ErrPasskeyChallenge when it is unknown, of another kind, of
// another session, or past PasskeyChallengeTTL.
func (s *Service) takeChallenge(ctx context.Context, token, kind, sessionID string) (*webauthn.SessionData, int64, error) {
	if token == "" {
		return nil, 0, ErrPasskeyChallenge
	}
	res, err := s.DB.Query(ctx, `delete from rk_passkey_challenges where id = $1 returning kind, coalesce(user_id, 0), session_id, data::text, expires_at`, HashToken(token))
	if err != nil {
		return nil, 0, err
	}
	if len(res.Rows) == 0 {
		return nil, 0, ErrPasskeyChallenge
	}
	r := res.Rows[0]
	if r[0].(string) != kind || r[2].(string) != sessionID {
		return nil, 0, ErrPasskeyChallenge
	}
	if exp := timePtr(r[4]); exp == nil || !exp.After(s.now()) {
		return nil, 0, ErrPasskeyChallenge
	}
	var data webauthn.SessionData
	if err := json.Unmarshal([]byte(r[3].(string)), &data); err != nil {
		return nil, 0, err
	}
	return &data, toInt64(r[1]), nil
}

// PasskeyOptions is what a ceremony's first call answers: the token to send back with the browser's answer, and the
// options for navigator.credentials.create or .get ({publicKey: …}).
type PasskeyOptions struct {
	Challenge string `json:"challenge_id"`
	Options   any    `json:"options"`
}

// BeginPasskeyRegistration starts adding a passkey to the account for the session sessionID (hashed cookie) at origin.
// The caller has checked who asks (a full browser session with its password, or a pending enrolment with its proof).
// The new credential must be discoverable and verify its user; existing ones are excluded, so the authenticator says
// it already holds one instead of making a second.
func (s *Service) BeginPasskeyRegistration(ctx context.Context, userID int64, sessionID, origin string) (*PasskeyOptions, error) {
	if err := s.passkeyCheck(); err != nil {
		return nil, err
	}
	if !s.PasskeyOriginAllowed(origin) {
		return nil, ErrPasskeyOrigin
	}
	u, err := s.loadPasskeyUser(ctx, userID, true)
	if err != nil {
		return nil, err
	}
	if len(u.creds) >= MaxPasskeys {
		return nil, ErrPasskeyLimit
	}
	w, err := s.relyingParty(origin)
	if err != nil {
		return nil, err
	}
	rk := true
	creation, data, err := w.BeginRegistration(u,
		webauthn.WithAuthenticatorSelection(protocol.AuthenticatorSelection{RequireResidentKey: &rk,
			ResidentKey: protocol.ResidentKeyRequirementRequired, UserVerification: protocol.VerificationRequired}),
		webauthn.WithConveyancePreference(protocol.PreferNoAttestation),
		webauthn.WithExclusions(webauthn.Credentials(u.creds).CredentialDescriptors()),
		webauthn.WithRegistrationOrigin(originOf(origin)))
	if err != nil {
		return nil, err
	}
	tok, err := s.saveChallenge(ctx, ceremonyRegister, userID, sessionID, data)
	if err != nil {
		return nil, err
	}
	return &PasskeyOptions{Challenge: tok, Options: creation}, nil
}

// PasskeyInfo is one passkey in GET /api/v1/me/passkeys.
type PasskeyInfo struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	CreatedAt  string  `json:"created_at"`
	LastUsedAt *string `json:"last_used_at"`
	// Synced: the authenticator says the passkey may be copied to the person's other devices (backup eligible).
	Synced bool `json:"synced"`
}

// PasskeyName is the name a person gave a passkey: trimmed, control characters dropped, at most passkeyNameMax
// characters; "" becomes "Passkey".
func PasskeyName(name string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(name) {
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	n := strings.TrimSpace(b.String())
	if utf8.RuneCountInString(n) > passkeyNameMax {
		n = string([]rune(n)[:passkeyNameMax])
	}
	if n == "" {
		return "Passkey"
	}
	return n
}

// FinishPasskeyRegistration checks the browser's answer to a registration (the challenge of token, the origin and
// relying party id, the user-verification flag, the attestation statement) and stores the passkey (at most
// MaxPasskeys per account, under a row lock of the account). It returns the stored passkey.
func (s *Service) FinishPasskeyRegistration(ctx context.Context, userID int64, sessionID, token string, answer []byte, name, ip string) (*PasskeyInfo, error) {
	if err := s.passkeyCheck(); err != nil {
		return nil, err
	}
	data, uid, err := s.takeChallenge(ctx, token, ceremonyRegister, sessionID)
	if err != nil {
		return nil, err
	}
	if uid != userID {
		return nil, ErrPasskeyChallenge
	}
	if len(answer) == 0 || len(answer) > passkeyBodyMax {
		return nil, ErrPasskeyInvalid
	}
	parsed, err := protocol.ParseCredentialCreationResponseBytes(answer)
	if err != nil {
		s.logf("auth: a passkey registration answer does not parse: %v", passkeyErrDetail(err))
		return nil, ErrPasskeyInvalid
	}
	u, err := s.loadPasskeyUser(ctx, userID, false)
	if err != nil {
		return nil, err
	}
	w, err := s.relyingParty(data.Origin)
	if err != nil {
		return nil, err
	}
	cred, err := w.CreateCredential(u, *data, parsed)
	if err != nil {
		s.logf("auth: a passkey registration was refused: %v", passkeyErrDetail(err))
		return nil, ErrPasskeyInvalid
	}
	if !cred.Flags.UserVerified { // the library checks it for a "required" ceremony; this keeps the rule here
		return nil, ErrPasskeyInvalid
	}
	raw, err := json.Marshal(cred)
	if err != nil {
		return nil, err
	}
	id := PasskeyID(cred.ID)
	name = PasskeyName(name)
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	// one at a time per account, so the limit holds when two registrations race
	if _, err := tx.Query(ctx, "select 1 from rk_users where id = $1 for update", userID); err != nil {
		return nil, err
	}
	n, err := tx.Query(ctx, "select count(*) from rk_passkeys where user_id = $1", userID)
	if err != nil {
		return nil, err
	}
	if toInt64(n.Rows[0][0]) >= MaxPasskeys {
		return nil, ErrPasskeyLimit
	}
	now := s.now()
	res, err := tx.Query(ctx, `insert into rk_passkeys (id, user_id, name, credential, sign_count, created_at) values ($1, $2, $3, $4::jsonb, $5, $6)
		on conflict (id) do nothing returning id`, id, userID, name, string(raw), int64(cred.Authenticator.SignCount), now)
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		return nil, ErrPasskeyExists
	}
	if err := store.Audit(ctx, tx, "", u.email, "auth.passkey_added", "user/"+u.email, "passkey added",
		map[string]any{"passkey": name, "address": ip, "attestation": cred.AttestationFormat, "synced": cred.Flags.BackupEligible}); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	s.noticePasskeyAdded(ctx, userID, u.email, name, ip)
	return &PasskeyInfo{ID: id, Name: name, CreatedAt: now.UTC().Format(time.RFC3339), Synced: cred.Flags.BackupEligible}, nil
}

// passkeyErrDetail is the library's explanation of a refusal, for the log (never shown: it may name values).
func passkeyErrDetail(err error) string {
	var pe *protocol.Error
	if errors.As(err, &pe) {
		return pe.Type + ": " + pe.Details + " " + pe.DevInfo
	}
	return err.Error()
}

// noticePasskeyAdded raises kernel.auth.passkey_added (high): to the person, and to the other owners when the person
// is an owner (contract 0127 §5). A passkey is a way in without the password, so a stolen session that adds one must
// not go unseen.
func (s *Service) noticePasskeyAdded(ctx context.Context, userID int64, email, name, ip string) {
	if s.Notify == nil {
		return
	}
	at := s.now().UTC().Format("2006-01-02 15:04") + " UTC"
	where := ""
	if ip != "" {
		where = " dari alamat " + ip
	}
	id := "kernel.auth.passkey_added:" + strconv.FormatInt(userID, 10) + ":" + strconv.FormatInt(s.now().UnixNano(), 10)
	ctx = context.WithoutCancel(ctx)
	now := s.now()
	who := email
	if res, err := s.DB.Query(ctx, "select full_name from rk_users where id = $1", userID); err == nil && len(res.Rows) > 0 && strings.TrimSpace(res.Rows[0][0].(string)) != "" {
		who = strings.TrimSpace(res.Rows[0][0].(string))
	}
	// contract 0125 §3: the words in the reader's language, the time in their zone
	added := func(owners bool) func(locale.Locale) (string, string) {
		return func(l locale.Locale) (string, string) {
			lang := l.Language()
			a := map[string]string{"at": locale.DateTime(lang, now, l.Zone()), "name": name, "who": who, "ip": ip}
			title, text := "Passkey baru ditambahkan", "Passkey \"{name}\" ditambahkan ke akunmu pada {at}. Kalau bukan kamu, hapus passkey itu di Keamanan dan hubungi pemilik usaha sekarang."
			if ip != "" {
				text = "Passkey \"{name}\" ditambahkan ke akunmu pada {at} dari alamat {ip}. Kalau bukan kamu, hapus passkey itu di Keamanan dan hubungi pemilik usaha sekarang."
			}
			if owners {
				title, text = "Pemilik lain menambahkan passkey", "{who} menambahkan passkey pada {at}. Kalau ini tidak wajar, reset verifikasi dua langkahnya di Tim."
				if ip != "" {
					text = "{who} menambahkan passkey pada {at} dari alamat {ip}. Kalau ini tidak wajar, reset verifikasi dua langkahnya di Tim."
				}
			}
			return locale.T(lang, title, a), locale.T(lang, text, a)
		}
	}
	s.Notify(ctx, Notice{UserID: userID, Kind: "kernel.auth.passkey_added", ID: id, Title: "Passkey baru ditambahkan",
		Text:  "Passkey \"" + name + "\" ditambahkan ke akunmu pada " + at + where + ". Kalau bukan kamu, hapus passkey itu di Keamanan dan hubungi pemilik usaha sekarang.",
		Local: added(false)})
	s.Notify(ctx, Notice{UserID: userID, Owners: true, Kind: "kernel.auth.passkey_added", ID: id + ":owners", Title: "Pemilik lain menambahkan passkey",
		Text: who + " menambahkan passkey pada " + at + where + ". Kalau ini tidak wajar, reset verifikasi dua langkahnya di Tim.",
		Link: "/app/#/pengaturan/tim", Local: added(true)})
}

// BeginPasskeySignIn starts a sign-in without a password at origin: no account is named (the authenticator offers the
// passkeys it holds for this relying party), and user verification is required.
func (s *Service) BeginPasskeySignIn(ctx context.Context, origin string) (*PasskeyOptions, error) {
	if err := s.passkeyCheck(); err != nil {
		return nil, err
	}
	if !s.PasskeyOriginAllowed(origin) {
		return nil, ErrPasskeyOrigin
	}
	w, err := s.relyingParty(origin)
	if err != nil {
		return nil, err
	}
	assertion, data, err := w.BeginDiscoverableLogin(webauthn.WithUserVerification(protocol.VerificationRequired),
		webauthn.WithLoginOrigin(originOf(origin)))
	if err != nil {
		return nil, err
	}
	tok, err := s.saveChallenge(ctx, ceremonySignIn, 0, "", data)
	if err != nil {
		return nil, err
	}
	return &PasskeyOptions{Challenge: tok, Options: assertion}, nil
}

// PasskeySignIn is the second call of a sign-in without a password: the token of BeginPasskeySignIn, the browser's
// answer, the organisation to enter ("" = the account's first) and the client address.
type PasskeySignIn struct {
	Token  string
	Answer []byte
	Org    string
	IP     string
}

// verifiedPasskey is a passkey that has just verified, with its account.
type verifiedPasskey struct {
	user *passkeyUser
	id   string
	name string
}

// checkAssertion verifies an assertion against the session data and spends the passkey's use: the signature over
// the challenge, the origin and relying party id, user presence (and verification when the ceremony required it),
// the backup flags, and the sign counter, which must move forward unless the authenticator keeps none (both zero).
// A counter that went back is a cloned authenticator: ErrPasskeyCloned, audited, the person told.
func (s *Service) checkAssertion(ctx context.Context, data *webauthn.SessionData, answer []byte, user *passkeyUser) (*verifiedPasskey, error) {
	if len(answer) == 0 || len(answer) > passkeyBodyMax {
		return nil, ErrPasskeyInvalid
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes(answer)
	if err != nil {
		s.logf("auth: a passkey answer does not parse: %v", passkeyErrDetail(err))
		return nil, ErrPasskeyInvalid
	}
	w, err := s.relyingParty(data.Origin)
	if err != nil {
		return nil, err
	}
	var cred *webauthn.Credential
	if user == nil { // discoverable: the user handle names the account
		var found webauthn.User
		found, cred, err = w.ValidatePasskeyLogin(func(rawID, handle []byte) (webauthn.User, error) {
			u, err := s.userByHandle(ctx, handle)
			if err != nil {
				return nil, err
			}
			user = u
			return u, nil
		}, *data, parsed)
		if err == nil {
			user = found.(*passkeyUser)
		}
	} else {
		cred, err = w.ValidateLogin(user, *data, parsed)
	}
	if err != nil {
		s.logf("auth: a passkey was refused: %v", passkeyErrDetail(err))
		return &verifiedPasskey{user: user}, ErrPasskeyInvalid
	}
	id := PasskeyID(cred.ID)
	v := &verifiedPasskey{user: user, id: id, name: user.names[id]}
	if cred.Authenticator.CloneWarning {
		s.passkeyCloned(ctx, v)
		return v, ErrPasskeyCloned
	}
	raw, err := json.Marshal(cred)
	if err != nil {
		return nil, err
	}
	// the counter moves only forward, also when two answers race; an authenticator without one stays at 0
	newCount := int64(cred.Authenticator.SignCount)
	res, err := s.DB.Query(ctx, `update rk_passkeys set sign_count = $3, credential = $4::jsonb, last_used_at = $5
		where id = $1 and user_id = $2 and (sign_count < $3 or (sign_count = 0 and $3 = 0)) returning id`,
		id, user.id, newCount, string(raw), s.now())
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		gone, qerr := s.DB.Query(ctx, "select 1 from rk_passkeys where id = $1 and user_id = $2", id, user.id)
		if qerr == nil && len(gone.Rows) == 0 {
			return v, ErrPasskeyInvalid // removed meanwhile
		}
		s.passkeyCloned(ctx, v)
		return v, ErrPasskeyCloned
	}
	return v, nil
}

// passkeyCloned audits a sign counter that went back and tells the person (kernel.auth.passkey_cloned, high).
func (s *Service) passkeyCloned(ctx context.Context, v *verifiedPasskey) {
	store.Audit(ctx, s.DB, "", v.user.email, "auth.passkey_cloned", "user/"+v.user.email, "passkey refused: its sign counter went back",
		map[string]any{"passkey": v.name})
	if s.Notify == nil {
		return
	}
	s.Notify(context.WithoutCancel(ctx), Notice{UserID: v.user.id, Kind: "kernel.auth.passkey_cloned",
		ID:    "kernel.auth.passkey_cloned:" + strconv.FormatInt(v.user.id, 10) + ":" + strconv.FormatInt(s.now().Unix()/3600, 10),
		Title: "Passkey ditolak",
		Text:  "Passkey \"" + v.name + "\" ditolak karena terlihat dipakai dari salinan lain. Hapus passkey itu di Keamanan, lalu buat yang baru. Kalau perlu, akhiri sesi lain.",
		Local: fixedNotice("Passkey ditolak", "Passkey \"{name}\" ditolak karena terlihat dipakai dari salinan lain. Hapus passkey itu di Keamanan, lalu buat yang baru. Kalau perlu, akhiri sesi lain.", map[string]string{"name": v.name})})
}

// FinishPasskeySignIn checks a sign-in without a password and opens a full session (method passkey) that counts as
// having passed the second step: the passkey verified its user. Failures count on the address key of the throttle
// only (contract 0127 §4). The organisation follows the rules of a password sign-in, except auth.password: an
// organisation that requires SSO (contract 0096 §4) refuses a member who is not an owner, and the IP allowlist of
// contract 0114 applies.
func (s *Service) FinishPasskeySignIn(ctx context.Context, in PasskeySignIn) (*SignInResult, error) {
	if err := s.passkeyCheck(); err != nil {
		return nil, err
	}
	att := attempt{ip: in.IP, addressOnly: true}
	taken, err := s.reserve(ctx, att)
	if err != nil {
		return nil, err
	}
	data, _, err := s.takeChallenge(ctx, in.Token, ceremonySignIn, "")
	if err != nil {
		s.giveBack(ctx, taken)
		return nil, err
	}
	v, err := s.checkAssertion(ctx, data, in.Answer, nil)
	if err != nil {
		if errors.Is(err, ErrPasskeyInvalid) || errors.Is(err, ErrPasskeyCloned) {
			s.failed(ctx, taken)
			if v != nil && v.user != nil {
				store.Audit(ctx, s.DB, in.Org, v.user.email, "auth.login_failed", "user/"+v.user.email, "passkey refused", nil)
			}
		} else {
			s.giveBack(ctx, taken)
		}
		return nil, err
	}
	s.giveBack(ctx, taken)
	u, err := LoadUser(ctx, s.DB, v.user.id, in.Org)
	if errors.Is(err, ErrNoMembership) && in.Org != "" {
		u, err = LoadUser(ctx, s.DB, v.user.id, "")
	}
	if err != nil {
		return nil, err
	}
	if err := s.checkPasskeyPolicy(ctx, u); err != nil {
		alt, aerr := s.passkeyOrg(ctx, u)
		if aerr != nil {
			return nil, aerr
		}
		if alt == nil {
			store.Audit(ctx, s.DB, u.Org, u.Email, "auth.login_failed", "user/"+u.Email, "passkey sign-in refused: the organisation requires SSO", nil)
			return nil, err
		}
		u = alt
	}
	if in.IP != "" {
		if err := s.CheckAddress(ctx, u, in.IP); err != nil {
			if _, refused := err.(*ErrIPNotAllowed); refused {
				store.Audit(ctx, s.DB, u.Org, u.Email, "auth.login_failed", "user/"+u.Email, "address not in the organisation's IP allowlist", map[string]any{"ip": in.IP})
			}
			return nil, err
		}
	}
	tok, err := s.startSession(ctx, u, s.ttl(), SessionPasskey, false, "", true)
	if err != nil {
		return nil, err
	}
	s.DB.Query(ctx, "update rk_sessions set passkey_id = $2 where id = $1", HashToken(tok), v.id)
	// a person who signed in is no guesser: the pair and account keys of their email clear as after a password
	s.clearThrottle(ctx, attempt{email: u.Email, ip: in.IP})
	store.Audit(ctx, s.DB, u.Org, u.Email, "auth.login", "user/"+u.Email, "signed in with a passkey", map[string]any{"passkey": v.name})
	return &SignInResult{Token: tok, User: u, RecoveryLeft: -1}, nil
}

// checkPasskeyPolicy is checkPasswordPolicy without auth.password (contract 0042 §6 leaves passkeys alone): an
// organisation that requires SSO refuses its members who are not owners (contract 0096 §4).
func (s *Service) checkPasskeyPolicy(ctx context.Context, u *User) error {
	if u.Org == "" || u.HasRole("owner") {
		return nil
	}
	err := s.checkPasswordPolicy(ctx, u)
	var pd *ErrPasswordDisabled
	if errors.As(err, &pd) && !pd.SSO {
		return nil // auth.password alone: not a rule for passkeys
	}
	return err
}

// passkeyOrg is another membership of u where a passkey sign-in is allowed; nil when none.
func (s *Service) passkeyOrg(ctx context.Context, u *User) (*User, error) {
	ms, err := Memberships(ctx, s.DB, u.ID)
	if err != nil {
		return nil, err
	}
	for _, m := range ms {
		if m.ID == u.Org || m.Sandbox {
			continue
		}
		alt, err := LoadUser(ctx, s.DB, u.ID, m.ID)
		if err != nil {
			continue
		}
		if s.checkPasskeyPolicy(ctx, alt) == nil {
			return alt, nil
		}
	}
	return nil, nil
}

// HasPasskeys reports whether the account has a passkey (whatever auth.passkeys says).
func HasPasskeys(ctx context.Context, q pg.Querier, userID int64) (bool, error) {
	res, err := q.Query(ctx, "select 1 from rk_passkeys where user_id = $1 limit 1", userID)
	if err != nil {
		return false, err
	}
	return len(res.Rows) > 0, nil
}

// PasskeyUsers is HasPasskeys for many accounts.
func PasskeyUsers(ctx context.Context, q pg.Querier, ids []int64) (map[int64]bool, error) {
	out := map[int64]bool{}
	if len(ids) == 0 {
		return out, nil
	}
	list := make(pg.Array, len(ids))
	for i, id := range ids {
		list[i] = strconv.FormatInt(id, 10)
	}
	res, err := q.Query(ctx, "select distinct user_id from rk_passkeys where user_id::text = any($1)", list)
	if err != nil {
		return nil, err
	}
	for _, r := range res.Rows {
		out[r[0].(int64)] = true
	}
	return out, nil
}

// passkeySecondFactor reports whether the account's passkeys count as its second factor now: passkeys are available
// and it has one.
func (s *Service) passkeySecondFactor(ctx context.Context, userID int64) (bool, error) {
	if !s.PasskeysAvailable() {
		return false, nil
	}
	return HasPasskeys(ctx, s.DB, userID)
}

// HasSecondFactor reports whether the account has a second factor that counts: a confirmed TOTP enrolment, or a
// passkey while passkeys are available (contract 0127 §3).
func (s *Service) HasSecondFactor(ctx context.Context, userID int64) (bool, error) {
	on, err := TwoFactorEnabled(ctx, s.DB, userID)
	if err != nil || on {
		return on, err
	}
	return s.passkeySecondFactor(ctx, userID)
}

// Second-step methods (SecondStepMethods, the "methods" of a pending sign-in).
const (
	MethodTOTP     = "totp"
	MethodRecovery = "recovery"
	MethodPasskey  = "passkey"
)

// SecondStepMethods lists what the account can answer a second step with: totp and recovery with a TOTP enrolment,
// passkey with a passkey that counts.
func (s *Service) SecondStepMethods(ctx context.Context, userID int64) []string {
	out := []string{}
	if on, err := TwoFactorEnabled(ctx, s.DB, userID); err == nil && on {
		out = append(out, MethodTOTP, MethodRecovery)
	}
	if ok, err := s.passkeySecondFactor(ctx, userID); err == nil && ok {
		out = append(out, MethodPasskey)
	}
	return out
}

// BeginPasskeySecondStep starts the second step of the pending session p with a passkey: the account's passkeys are
// allowed, user verification is preferred (the password was the first factor).
func (s *Service) BeginPasskeySecondStep(ctx context.Context, p *Pending, origin string) (*PasskeyOptions, error) {
	if p == nil || p.Stage != stageTwoFactor {
		return nil, ErrPendingInvalid
	}
	if err := s.passkeyCheck(); err != nil {
		return nil, err
	}
	if !s.PasskeyOriginAllowed(origin) {
		return nil, ErrPasskeyOrigin
	}
	u, err := s.loadPasskeyUser(ctx, p.UserID, false)
	if err != nil {
		return nil, err
	}
	if len(u.creds) == 0 || len(u.handle) == 0 {
		return nil, ErrNoPasskeys
	}
	w, err := s.relyingParty(origin)
	if err != nil {
		return nil, err
	}
	assertion, data, err := w.BeginLogin(u, webauthn.WithUserVerification(protocol.VerificationPreferred), webauthn.WithLoginOrigin(originOf(origin)))
	if err != nil {
		return nil, err
	}
	tok, err := s.saveChallenge(ctx, ceremonySecondStep, p.UserID, p.id, data)
	if err != nil {
		return nil, err
	}
	return &PasskeyOptions{Challenge: tok, Options: assertion}, nil
}

// VerifyPasskeySecondStep checks the passkey answer of the pending session p and replaces p by a full session. A
// refused passkey counts like a wrong code: on the throttle's keys of the account, and on p's tries (the
// pendingMaxTries-th ends it).
func (s *Service) VerifyPasskeySecondStep(ctx context.Context, p *Pending, token string, answer []byte, ip string) (*SignInResult, error) {
	if p == nil || p.Stage != stageTwoFactor {
		return nil, ErrPendingInvalid
	}
	if err := s.passkeyCheck(); err != nil {
		return nil, err
	}
	email, err := s.emailOf(ctx, p.UserID)
	if err != nil {
		return nil, err
	}
	att := attempt{email: email, ip: ip}
	taken, err := s.reserve(ctx, att)
	if err != nil {
		return nil, err
	}
	data, _, err := s.takeChallenge(ctx, token, ceremonySecondStep, p.id)
	if err != nil {
		s.giveBack(ctx, taken)
		return nil, err
	}
	u, err := s.loadPasskeyUser(ctx, p.UserID, false)
	if err != nil {
		s.giveBack(ctx, taken)
		return nil, err
	}
	v, err := s.checkAssertion(ctx, data, answer, u)
	if errors.Is(err, ErrPasskeyInvalid) || errors.Is(err, ErrPasskeyCloned) {
		s.failed(ctx, taken)
		store.Audit(ctx, s.DB, p.Org, email, "auth.two_factor_failed", "user/"+email, "passkey refused", nil)
		return nil, s.wrongProof(ctx, p, err)
	}
	if err != nil {
		s.giveBack(ctx, taken)
		return nil, err
	}
	s.giveBack(ctx, taken)
	out, err := s.promote(ctx, p, MethodPasskey, att)
	if err == nil {
		s.DB.Query(ctx, "update rk_sessions set passkey_id = $2 where id = $1", HashToken(out.Token), v.id)
	}
	return out, err
}

// ConfirmPendingPasskey finishes the registration of a passkey from the pending enrolment p (contract 0127 §3: a
// passkey is a second factor, so it answers "must use two-factor" as a TOTP enrolment does) and makes p a full
// session. The enrolment code of a reset is spent, as by a TOTP enrolment.
func (s *Service) ConfirmPendingPasskey(ctx context.Context, p *Pending, token string, answer []byte, name, ip string) (*SignInResult, *PasskeyInfo, error) {
	if p == nil || p.Stage != stageEnrol {
		return nil, nil, ErrPendingInvalid
	}
	email, err := s.emailOf(ctx, p.UserID)
	if err != nil {
		return nil, nil, err
	}
	att := attempt{email: email, ip: ip}
	taken, err := s.reserve(ctx, att)
	if err != nil {
		return nil, nil, err
	}
	info, err := s.FinishPasskeyRegistration(ctx, p.UserID, p.id, token, answer, name, ip)
	if errors.Is(err, ErrPasskeyInvalid) {
		s.failed(ctx, taken)
		return nil, nil, s.wrongProof(ctx, p, err)
	}
	s.giveBack(ctx, taken)
	if err != nil {
		return nil, nil, err
	}
	if _, err := s.DB.Query(ctx, "delete from rk_two_factor_grants where user_id = $1", p.UserID); err != nil {
		return nil, nil, err
	}
	out, err := s.promote(ctx, p, "passkey_enrol", att)
	if err == nil {
		s.DB.Query(ctx, "update rk_sessions set passkey_id = $2 where id = $1", HashToken(out.Token), info.ID)
	}
	return out, info, err
}

// ListPasskeys lists the account's passkeys, oldest first.
func (s *Service) ListPasskeys(ctx context.Context, userID int64) ([]PasskeyInfo, error) {
	res, err := s.DB.Query(ctx, `select id, name, created_at, last_used_at, coalesce((credential->'flags'->>'backupEligible')::boolean, false)
		from rk_passkeys where user_id = $1 order by created_at, id`, userID)
	if err != nil {
		return nil, err
	}
	out := []PasskeyInfo{}
	for _, r := range res.Rows {
		pi := PasskeyInfo{ID: r[0].(string), Name: r[1].(string), Synced: r[4].(bool)}
		if t := timePtr(r[2]); t != nil {
			pi.CreatedAt = t.UTC().Format(time.RFC3339)
		}
		if t := timePtr(r[3]); t != nil {
			v := t.UTC().Format(time.RFC3339)
			pi.LastUsedAt = &v
		}
		out = append(out, pi)
	}
	return out, nil
}

// RemovePasskey removes one of u's passkeys and ends the sessions it opened. The caller has checked who asks.
// ErrTwoFactorRequired when the person must use two-factor and it is their last second factor.
func (s *Service) RemovePasskey(ctx context.Context, u *User, id, ip string) error {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Query(ctx, "select 1 from rk_users where id = $1 for update", u.ID); err != nil {
		return err
	}
	res, err := tx.Query(ctx, "select name from rk_passkeys where id = $1 and user_id = $2", id, u.ID)
	if err != nil {
		return err
	}
	if len(res.Rows) == 0 {
		return ErrPasskeyNotFound
	}
	name := res.Rows[0][0].(string)
	if must, err := s.MustUseTwoFactor(ctx, tx, u.ID); err != nil {
		return err
	} else if must && s.PasskeysAvailable() {
		totp, err := TwoFactorEnabled(ctx, tx, u.ID)
		if err != nil {
			return err
		}
		n, err := tx.Query(ctx, "select count(*) from rk_passkeys where user_id = $1", u.ID)
		if err != nil {
			return err
		}
		if !totp && toInt64(n.Rows[0][0]) <= 1 {
			return ErrTwoFactorRequired
		}
	}
	if _, err := tx.Query(ctx, "delete from rk_passkeys where id = $1 and user_id = $2", id, u.ID); err != nil {
		return err
	}
	ended, err := tx.Query(ctx, "delete from rk_sessions where user_id = $1 and passkey_id = $2 returning id", u.ID, id)
	if err != nil {
		return err
	}
	if err := store.Audit(ctx, tx, u.Org, u.Email, "auth.passkey_removed", "user/"+u.Email, "passkey removed",
		map[string]any{"passkey": name, "address": ip, "sessions_ended": len(ended.Rows)}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if s.Notify != nil {
		s.Notify(context.WithoutCancel(ctx), Notice{UserID: u.ID, Kind: "kernel.auth.passkey_removed",
			ID:    "kernel.auth.passkey_removed:" + strconv.FormatInt(u.ID, 10) + ":" + strconv.FormatInt(s.now().UnixNano(), 10),
			Title: "Passkey dihapus",
			Text:  "Passkey \"" + name + "\" dihapus dari akunmu. Kalau bukan kamu, ganti kata sandimu dan hubungi pemilik usaha.",
			Local: fixedNotice("Passkey dihapus", "Passkey \"{name}\" dihapus dari akunmu. Kalau bukan kamu, ganti kata sandimu dan hubungi pemilik usaha.", map[string]string{"name": name})})
	}
	return nil
}

// CheckRecentOrPassword is the proof a full browser session gives before it adds or removes a passkey: the current
// password for an account that has one (under the throttle), else a session opened in the last PinRecentSignIn
// (an account that signs in only through an identity provider). ErrBadLogin, ErrPasswordRequired.
func (s *Service) CheckRecentOrPassword(ctx context.Context, u *User, password, cookie, ip string) error {
	res, err := s.DB.Query(ctx, "select password_hash is not null from rk_users where id = $1", u.ID)
	if err != nil {
		return err
	}
	if len(res.Rows) > 0 && res.Rows[0][0].(bool) {
		if password == "" {
			return ErrPasswordRequired
		}
		return s.CheckCurrentPassword(ctx, u, password, ip)
	}
	ok, err := s.RecentSignIn(ctx, cookie)
	if err != nil {
		return err
	}
	if !ok {
		return ErrRecentSignInNeeded
	}
	return nil
}

// ErrRecentSignInNeeded is CheckRecentOrPassword for an account without a password whose session is older.
var ErrRecentSignInNeeded = errors.New("Keluar, lalu masuk lagi dulu. Demi keamanan, passkey hanya bisa diubah dalam 15 menit setelah masuk.")
