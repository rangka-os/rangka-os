package auth

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// CookieName is the session cookie.
const CookieName = "rk_session"

// Client is an OAuth client from system.rk auth.clients.
type Client struct {
	ID           string   `json:"id"`
	Label        string   `json:"label"`
	RedirectURIs []string `json:"redirect_uris"`
	Public       bool     `json:"public"`
	Scopes       []string `json:"scopes"`
}

// Service is Rangka ID.
type Service struct {
	DB         *pg.Pool
	Issuer     string
	SessionTTL time.Duration
	Clients    func() []Client
	DevOpen    bool
	DefaultOrg string
	Now        func() time.Time
	// Upstreams are the external OpenID Providers of system.rk auth.upstream, ${ENV} resolved at start (contract 0042).
	Upstreams []Upstream
	// Password reads system.rk auth.password (true, false or "owners"); nil means true.
	Password func() any
	// UpstreamHTTP supplies the transport for calls to upstream providers (tests); nil uses the default transport.
	UpstreamHTTP *http.Client
	// Log receives operator messages; it never gets a token, code, secret or claim value.
	Log func(format string, args ...any)
	// TwoFactor reads system.rk auth.two_factor (contract 0100 §1); nil means off (the server always sets it, and an
	// absent key reads as owners). TwoFactorRoles reads auth.two_factor_roles.
	TwoFactor      func() any
	TwoFactorRoles func() []string
	// PasswordMin reads auth.password_min_length (0 = DefaultPasswordMinLength); Breach builds the check of
	// auth.breached_passwords (nil or a nil result = no check). Contract 0099 §1.
	PasswordMin func() int
	Breach      func() *BreachCheck
	// Passkeys reads system.rk auth.passkeys (contract 0127; the schema default is true); nil means off.
	// PasskeyOrigins are the extra page origins of RANGKA_PASSKEY_ORIGINS a passkey ceremony may run at.
	Passkeys       func() bool
	PasskeyOrigins []string
	// Sealer encrypts TOTP secrets at rest (secrets.Service); nil keeps them unsealed.
	Sealer Sealer
	// Notify sends a kernel notice to one person in every organisation they belong to (contract 0066); nil = none.
	Notify func(ctx context.Context, n Notice)
	// MailCode mails a short message to one address, now (the kernel's notify.email SMTP); nil when the kernel does
	// not mail. Contract 0100 §3: the proof before a first enrolment.
	MailCode func(ctx context.Context, to, subject, body string) error
	// CanMail reports whether MailCode can send now (nil: whenever MailCode is set).
	CanMail func() bool
	// ClientIP is the client address of a request (RANGKA_TRUSTED_PROXIES aware); nil uses the connection's.
	ClientIP func(r *http.Request) string
	// OnFirstSignIn runs after the account's first session set rk_users.signed_in_at (contract 0056 §2: the member
	// record turns active). nil = nothing to do.
	OnFirstSignIn func(ctx context.Context, userID int64)

	upMu    sync.Mutex
	upCache map[string]*issuerCache // discovery and JWKS per issuer (upstream.go)

	allowMu    sync.Mutex
	allowCache map[string]allowEntry // IP allowlists per organisation (ipallow.go, contract 0114 §5)

	keyOnce sync.Once
	key     *rsa.PrivateKey
	kid     string
	keyErr  error
}

// Principal is an authenticated caller.
type Principal struct {
	User  *User
	Via   string // session, token, oidc, dev, ai (assistant token minted by MintAssistantToken), device, pin (contract 0058 §2)
	Scope string // OAuth scopes for oidc and ai tokens; for API tokens the scopes they were minted with (secrets:write, members:write)
	// Chat marks the token the chat relay minted for one chat (MintAssistantToken, contract 0020 §2): the kernel
	// admitted that chat and counted its credit. An API token with the assistant scope is Via "ai" too, but not Chat.
	Chat bool
	// System marks a system session (contract 0055 §2): nothing it does counts as the member's activity.
	System bool
	// TokenID is the rk_tokens.id of an API token (Via "token" or "ai"), else 0; the record history names it
	// (contract 0101 §5).
	TokenID int64
	// Device is the paired device the request came from (contract 0058 §2): set with Via "device" (the device
	// alone, no User) and on a person's session sent from a paired browser.
	Device *Device
	// Session is the rk_sessions id (sha256 of the cookie) for Via "session" and "pin". Push devices are tied to it or
	// to TokenID (contract 0098 §2).
	Session string
	// Impersonation is set while the session views the app as User (contract 0152): User is the member viewed as, and
	// Impersonation says who is behind it. Every guard reads User; the API refuses writes unless Impersonation.Writes.
	Impersonation *Impersonation
	// Reach is what an app key reaches (contract 0164), set where the kernel resolves the caller; nil for others.
	Reach *KeyReach
}

// Kind names the principal for a client that must know what it was given (MCP _meta "rangka/principal"): chat
// (the relay's per-chat token), assistant (an API token with the assistant scope), else Via (session, token,
// oidc, dev).
func (p *Principal) Kind() string {
	switch {
	case p.Chat:
		return "chat"
	case p.Via == "ai":
		return "assistant"
	}
	return p.Via
}

// AIForbiddenMessage is the message of the ai_forbidden error: an assistant asked for something only a
// person may do (approve, apply, revert, write records).
const AIForbiddenMessage = "Zafdoz tidak boleh melakukan ini; minta orang yang berwenang."

// Human reports a person signed in fully with a browser session (or the dev-open demo user). A device alone is not,
// and neither is a PIN session (contract 0058 §2): it mints no token, manages no device or PIN, approves no change
// set and switches no organisation.
func (p *Principal) Human() bool { return p.Via == "session" || p.Via == "dev" }

// Person reports a person at the keyboard: a full session or a PIN session on a paired device. Record work (create,
// submit, actions, document approvals) treats both as that person.
func (p *Principal) Person() bool { return p.Human() || p.Via == "pin" }

// Clock is the service's time (Now, else the wall clock).
func (s *Service) Clock() time.Time { return s.now() }

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Login checks credentials and opens a session; it returns the cookie value. A sign-in that needs its second step
// (contract 0100) answers *ErrSecondStep with the pending session's cookie value.
func (s *Service) Login(ctx context.Context, email, password, org string) (string, *User, error) {
	return s.LoginAs(ctx, email, password, org, false)
}

// LoginAs is Login that may open a system session (contract 0055 §2): the same session, except that nothing it does
// counts as activity. Signing in with a person's session counts as their activity. It is SignIn without a client
// address (only the account key of the throttle counts).
func (s *Service) LoginAs(ctx context.Context, email, password, org string, system bool) (string, *User, error) {
	res, err := s.SignIn(ctx, SignIn{Email: email, Password: password, Org: org, System: system})
	if err != nil {
		return "", nil, err
	}
	if res.Step != "" {
		return res.Token, nil, &ErrSecondStep{Step: res.Step, Token: res.Token}
	}
	return res.Token, res.User, nil
}

// SignIn checks a password under the throttle (contract 0099 §3) and opens a session: full, or pending when the
// account needs its second step (contract 0100 §4). Refusals: *ErrTooManyAttempts, ErrBadLogin, ErrNoMembership,
// *ErrPasswordDisabled.
func (s *Service) SignIn(ctx context.Context, in SignIn) (*SignInResult, error) {
	email := strings.ToLower(strings.TrimSpace(in.Email))
	att := attempt{email: email, ip: in.IP}
	if in.KnownUser != 0 { // only a request with a verified rk_known cookie reads the account here
		if r, err := s.DB.Query(ctx, "select known_gen from rk_users where id = $1 and email = $2", in.KnownUser, email); err == nil && len(r.Rows) > 0 {
			att.known = true
			att.knownKey = "k:" + strconv.FormatInt(in.KnownUser, 10) + ":" + strconv.FormatInt(toInt64(r.Rows[0][0]), 10)
		}
	}
	res, err := s.reserve(ctx, att)
	if err != nil {
		return nil, err
	}
	id, err := Authenticate(ctx, s.DB, email, in.Password)
	if errors.Is(err, ErrBadLogin) {
		store.Audit(ctx, s.DB, in.Org, email, "auth.login_failed", "user/"+email, "wrong email or password", nil)
		s.failed(ctx, res)
		return nil, err
	}
	if err != nil {
		s.giveBack(ctx, res)
		return nil, err
	}
	if err := s.giveBack(ctx, res); err != nil {
		return nil, err
	}
	u, err := LoadUser(ctx, s.DB, id, in.Org)
	if errors.Is(err, ErrNoMembership) && in.Org != "" {
		u, err = LoadUser(ctx, s.DB, id, "")
	}
	if err != nil {
		return nil, err
	}
	if err := s.checkPasswordPolicy(ctx, u); err != nil {
		// an organisation that requires SSO (contract 0096 §4) refuses this member there; another of their
		// organisations that allows a password is entered instead
		var pd *ErrPasswordDisabled
		if !errors.As(err, &pd) || !pd.SSO {
			return nil, err
		}
		alt, aerr := s.passwordOrg(ctx, u)
		if aerr != nil {
			return nil, aerr
		}
		if alt == nil {
			store.Audit(ctx, s.DB, u.Org, u.Email, "auth.login_failed", "user/"+u.Email, "password sign-in refused: the organisation requires SSO", nil)
			return nil, err
		}
		u = alt
	}
	return s.openSignIn(ctx, u, SessionPassword, in.System, att)
}

// RequestIP is the client address of r: ClientIP when set, else the connection's host.
func (s *Service) RequestIP(r *http.Request) string {
	if s.ClientIP != nil {
		return s.ClientIP(r)
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// How a session was opened (rk_sessions.method).
const (
	SessionPassword = "password"
	SessionUpstream = "upstream"
	SessionPin      = "pin"  // a cashier PIN on a paired device (contract 0058 §2)
	SessionSAML     = "saml" // an organisation's SAML provider (contract 0096 §3.5): pinned to that organisation
	SessionLDAP     = "ldap" // an organisation's directory (contract 0153 §2): pinned to that organisation
)

// SAMLSessionTTL is the longest a SAML session lasts (contract 0096 §3.5); the assertion's SessionNotOnOrAfter may
// shorten it.
const SAMLSessionTTL = 12 * time.Hour

// ErrSSOSessionPinned refuses moving a SAML session to another organisation (contract 0096 §3.5).
var ErrSSOSessionPinned = errors.New("Sesi SSO hanya berlaku di usaha tempatmu masuk. Masuk lagi di usaha lain.")

// OpenSAMLSession opens a session for u in u.Org after a verified SAML sign-in (contract 0096 §3.5). ttl is capped
// at SAMLSessionTTL.
func (s *Service) OpenSAMLSession(ctx context.Context, u *User, ttl time.Duration) (string, error) {
	if ttl <= 0 || ttl > SAMLSessionTTL {
		ttl = SAMLSessionTTL
	}
	return s.openSession(ctx, u, ttl, SessionSAML, false, "")
}

// passwordOrg is another membership of u where a password sign-in is allowed (contract 0096 §4); nil when none.
func (s *Service) passwordOrg(ctx context.Context, u *User) (*User, error) {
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
		if s.checkPasswordPolicy(ctx, alt) == nil {
			return alt, nil
		}
	}
	return nil, nil
}

// openSession stores a session for u in its organisation and returns the cookie value. Password sessions last
// auth.session_ttl; upstream sessions UpstreamSessionTTL; PIN sessions at most PinSessionTTL. method is SessionPassword,
// SessionUpstream, SessionLink or SessionPin; deviceID is the paired device of a PIN session ("" otherwise). A session
// that is not a system one counts as the member's activity (contract 0055 §1) and as the person signing in (contract
// 0056 §2, §4); a PIN session is one too: the person unlocked with their own PIN (contract 0058 §2). A system session
// (contract 0055 §2) is Cloud acting on its own: it is not the person signing in, so it neither ends their sign-in
// links nor marks them signed in.
func (s *Service) openSession(ctx context.Context, u *User, ttl time.Duration, method string, system bool, deviceID string) (string, error) {
	return s.startSession(ctx, u, ttl, method, system, deviceID, false)
}

// startSession is openSession with twoFactor: the session passed a second step (contract 0100 §4).
func (s *Service) startSession(ctx context.Context, u *User, ttl time.Duration, method string, system bool, deviceID string, twoFactor bool) (string, error) {
	tok := RandomToken("", 32)
	now := s.now()
	if _, err := s.DB.Query(ctx, "insert into rk_sessions (id, user_id, org_id, created_at, expires_at, method, system, device_id, two_factor) values ($1, $2, $3, $4, $5, $6, $7, $8, $9)",
		HashToken(tok), u.ID, u.Org, now, now.Add(ttl), method, system, nullIf(deviceID), twoFactor); err != nil {
		return "", err
	}
	if system {
		return tok, nil
	}
	s.touch(ctx, u.ID, u.Org)
	// a session is a way in: the account's unused sign-in links end (contract 0056 §4)
	if err := dropUnusedLinks(ctx, s.DB, u.ID); err != nil {
		return "", err
	}
	// the first sign-in of the account (contract 0056 §2): pending → active on its member records
	res, err := s.DB.Query(ctx, "update rk_users set signed_in_at = $2 where id = $1 and signed_in_at is null returning id", u.ID, s.now())
	if err != nil {
		return "", err
	}
	if len(res.Rows) > 0 && s.OnFirstSignIn != nil {
		s.OnFirstSignIn(ctx, u.ID)
	}
	return tok, nil
}

// activityEvery is how stale rk_members.last_active_at must be before a request writes it again (contract 0055 §1).
const activityEvery = 5 * time.Minute

// touch records that the member used the organisation now (contract 0055 §1). It writes only when the stored value
// is older than activityEvery, and a failure never fails the request.
func (s *Service) touch(ctx context.Context, userID int64, org string) {
	if userID == 0 || org == "" {
		return
	}
	now := s.now()
	s.DB.Query(ctx, `update rk_members set last_active_at = $3 where org_id = $1 and user_id = $2
		and (last_active_at is null or last_active_at < $4)`, org, userID, now, now.Add(-activityEvery))
}

// SwitchOrg moves a live session to another organisation the user belongs to. A session opened with a password
// moves only into an organisation where auth.password lets this member sign in with one (*ErrPasswordDisabled
// otherwise); an upstream session is not limited.
func (s *Service) SwitchOrg(ctx context.Context, cookie, org string) (*User, error) {
	return s.SwitchOrgFrom(ctx, cookie, org, "")
}

// SwitchOrgFrom is SwitchOrg for a request from ip: an organisation whose IP allowlist refuses ip for the member's
// role there is *ErrIPNotAllowed (contract 0114 §5.2). ip "" skips that check.
func (s *Service) SwitchOrgFrom(ctx context.Context, cookie, org, ip string) (*User, error) {
	id := HashToken(cookie)
	res, err := s.DB.Query(ctx, "select user_id, method, two_factor, impersonation_id from rk_sessions where id = $1 and expires_at > $2 and stage = ''", id, s.now())
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		return nil, ErrUnauthenticated
	}
	if res.Rows[0][1].(string) == SessionPin { // a PIN session belongs to its device's organisation (contract 0058 §2)
		return nil, ErrNoMembership
	}
	if m := res.Rows[0][1].(string); m == SessionSAML || m == SessionLDAP { // one organisation's provider vouches for nobody elsewhere (contract 0096 §3.5, 0153 §2)
		return nil, ErrSSOSessionPinned
	}
	if res.Rows[0][1].(string) == SessionSupport || res.Rows[0][3].(string) != "" { // contract 0152 §4: one organisation, one member
		return nil, ErrNoMembership
	}
	u, err := LoadUser(ctx, s.DB, res.Rows[0][0].(int64), org)
	if err != nil {
		return nil, err
	}
	if org == "" || u.Org != org {
		return nil, ErrNoMembership
	}
	if m := res.Rows[0][1].(string); m == SessionPasskey {
		// a passkey session passed its second step; auth.password does not apply to it (contract 0127 §4)
		if err := s.checkPasskeyPolicy(ctx, u); err != nil {
			return nil, err
		}
	} else if m != SessionUpstream {
		if err := s.checkPasswordPolicy(ctx, u); err != nil {
			return nil, err
		}
		// a password session without the second step does not enter an organisation where the role must have it
		if passed, _ := res.Rows[0][2].(bool); !passed && len(u.Roles) > 0 && s.RoleMustUseTwoFactor(u.Roles[0]) {
			return nil, ErrSwitchNeedsTwoFactor
		}
	}
	if ip != "" {
		if err := s.CheckAddress(ctx, u, ip); err != nil {
			return nil, err
		}
	}
	if _, err := s.DB.Query(ctx, "update rk_sessions set org_id = $1 where id = $2", u.Org, id); err != nil {
		return nil, err
	}
	store.Audit(ctx, s.DB, u.Org, u.Email, "auth.org_switched", "org/"+u.Org, "switched organisation", nil)
	return u, nil
}

// ErrSwitchNeedsTwoFactor refuses moving a session without the second step into an organisation where the role must
// use it (contract 0100 §4).
var ErrSwitchNeedsTwoFactor = errors.New("Peranmu di organisasi ini wajib memakai verifikasi dua langkah. Keluar, lalu masuk lagi.")

// Logout ends a session, and the impersonation it acts under (contract 0152 §2.3).
func (s *Service) Logout(ctx context.Context, cookie string) error {
	s.EndSessionImpersonation(ctx, HashToken(cookie), EndedSignedOut)
	_, err := s.DB.Query(ctx, "delete from rk_sessions where id = $1", HashToken(cookie))
	return err
}

// SessionCookie builds the cookie for a session token.
func (s *Service) SessionCookie(tok string, maxAge int) *http.Cookie {
	return &http.Cookie{Name: CookieName, Value: tok, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: strings.HasPrefix(s.Issuer, "https://"), MaxAge: maxAge}
}

// CreateToken issues an API token (rk_…) for a user in an org.
func (s *Service) CreateToken(ctx context.Context, u *User, name string, ttl time.Duration, scopes ...string) (string, int64, error) {
	tok := RandomToken("rk_", 32)
	var exp any
	if ttl > 0 {
		exp = s.now().Add(ttl)
	}
	if scopes == nil {
		scopes = []string{}
	}
	res, err := s.DB.Query(ctx, "insert into rk_tokens (user_id, org_id, name, token_hash, expires_at, scopes) values ($1, $2, $3, $4, $5, $6) returning id",
		u.ID, u.Org, name, HashToken(tok), exp, scopes)
	if err != nil {
		return "", 0, err
	}
	var data any
	if len(scopes) > 0 {
		data = map[string]any{"scopes": scopes}
	}
	store.Audit(ctx, s.DB, u.Org, u.Email, "auth.token_created", "token/"+name, "API token created", data)
	return tok, res.Rows[0][0].(int64), nil
}

// ScopeSecretsWrite lets an API token set and remove connector secrets (contract 0017 §3), for Rangka Cloud
// provisioning. Only a person who may manage secrets can mint it; Omilo helper and Rangka AI tokens never carry it.
const ScopeSecretsWrite = "secrets:write"

// ScopeSecretsHost lets an API token set and remove the auth fields of a host connector (contract 0063 §2,
// provided_by: host) and nothing else under the secrets API: the host (Rangka Cloud) provisions each tenant's values
// with it. Every other caller gets 409 secret_host_provided on such a connector; this scope on any other connector
// gets 403. Only an owner with a browser session can mint it.
const ScopeSecretsHost = "secrets:host"

// ScopeMembersWrite lets an API token create, change and remove the non-owner members of its organisation through
// the member API (contract 0043), for Rangka Cloud. Only an owner with a browser session can mint it.
const ScopeMembersWrite = "members:write"

// ScopeAssistant marks an API token as the assistant's (contract 0045 §3): it resolves with Via "ai", so the kernel
// treats its holder as Zafdoz acting for the person who minted it.
const ScopeAssistant = "assistant"

// ScopeWebhooksWrite lets an API token create, change, rotate and redeliver outbound webhooks (contract 0092 §9).
// Only an owner with a browser session can mint it; a token without it may only read them.
const ScopeWebhooksWrite = "webhooks:write"

// TokenScopes are the scopes an API token may carry.
var TokenScopes = map[string]bool{ScopeSecretsWrite: true, ScopeSecretsHost: true, ScopeMembersWrite: true, ScopeAssistant: true, ScopeWebhooksWrite: true}

// ValidTokenScope reports whether scope is one an API token may carry: a fixed scope of TokenScopes, or an
// integration-key scope (api:read:<model>, api:write:<model>, api:read:*; contract 0106 §3; an app key's, 0164 §2).
func ValidTokenScope(scope string) bool {
	return TokenScopes[scope] || IsAPIScope(scope) || IsAppScope(scope)
}

// RevokeMember deletes a person's sessions and API tokens in one organisation (contract 0043 §4); their sessions and
// tokens for other organisations stay. q may be the transaction that changes the membership.
func (s *Service) RevokeMember(ctx context.Context, q pg.Querier, userID int64, org string) error {
	if _, err := q.Query(ctx, "delete from rk_sessions where user_id = $1 and org_id = $2", userID, org); err != nil {
		return err
	}
	// viewing the app as them ends too (contract 0152 §2.3); an owner's session acting as them goes back to the owner
	if _, err := q.Query(ctx, `with ended as (update rk_impersonations set ended_at = $3, ended_by = 'system', end_reason = $4
		where user_id = $1 and org_id = $2 and ended_at is null returning id, session_id)
		update rk_sessions s set impersonation_id = '' from ended where s.id = ended.session_id and s.impersonation_id = ended.id`, userID, org, s.now(), EndedChanged); err != nil {
		return err
	}
	_, err := q.Query(ctx, "delete from rk_tokens where user_id = $1 and org_id = $2", userID, org)
	return err
}

// HasScope reports whether the principal's scopes include scope.
func (p *Principal) HasScope(scope string) bool {
	for _, s := range strings.Fields(p.Scope) {
		if s == scope {
			return true
		}
	}
	return false
}

// ErrUnauthenticated means no valid credentials were sent.
var ErrUnauthenticated = errors.New("sign in first (session cookie or Authorization: Bearer token)")

// Resolve authenticates a request from the session cookie or a bearer token (API token or OIDC access
// token). It returns nil, nil for anonymous requests. A real principal that is not a system session counts as the
// member's activity (contract 0055 §1).
//
// A member whose role in the organisation is limited to other addresses (contract 0114 §5) is refused with
// *ErrIPNotAllowed; dev-open's principal and the chat relay's per-chat token are not limited.
func (s *Service) Resolve(r *http.Request) (*Principal, error) {
	p, err := s.resolve(r)
	if err == nil && p != nil && p.User != nil && p.Via != "dev" && !p.Chat {
		// while impersonating, the address limit is the person at the keyboard's: the owner's own role; the host's
		// support team under the owner's grant has none (contract 0152 §2.5)
		if im := p.Impersonation; im == nil {
			if err := s.CheckAddress(r.Context(), p.User, s.RequestIP(r)); err != nil {
				return nil, err
			}
		} else if im.ByKind == ImpersonatorOwner {
			own, lerr := LoadUser(r.Context(), s.DB, im.ByUserID, im.Org)
			if errors.Is(lerr, ErrNoMembership) || errors.Is(lerr, ErrBadLogin) {
				return nil, ErrUnauthenticated
			}
			if lerr != nil {
				return nil, lerr
			}
			if err := s.CheckAddress(r.Context(), own, s.RequestIP(r)); err != nil {
				return nil, err
			}
		}
	}
	// viewing as a member is not the member's activity (contract 0152 §2.5)
	if err == nil && p != nil && !p.System && p.Via != "dev" && p.User != nil && p.Impersonation == nil {
		s.touch(r.Context(), p.User.ID, p.User.Org)
	}
	return p, err
}

func (s *Service) resolve(r *http.Request) (*Principal, error) {
	ctx := r.Context()
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		tok := strings.TrimSpace(strings.TrimPrefix(h, "Bearer "))
		if strings.HasPrefix(tok, "rk_") {
			res, err := s.DB.Query(ctx, `update rk_tokens set last_used_at = now(), req_count = case when req_day = current_date then req_count + 1 else 1 end, req_day = current_date where token_hash = $1 and (expires_at is null or expires_at > $2)
				returning user_id, org_id, array_to_string(scopes, ' '), id`, HashToken(tok), s.now())
			if err != nil {
				return nil, err
			}
			if len(res.Rows) == 0 {
				return nil, ErrUnauthenticated
			}
			if res.Rows[0][1].(string) == "" {
				return nil, ErrUnauthenticated
			}
			u, err := LoadUser(ctx, s.DB, res.Rows[0][0].(int64), res.Rows[0][1].(string))
			if errors.Is(err, ErrNoMembership) {
				return nil, ErrUnauthenticated
			}
			if err != nil {
				return nil, err
			}
			scope := res.Rows[0][2].(string)
			p := &Principal{User: u, Via: "token", Scope: scope, TokenID: res.Rows[0][3].(int64)}
			if p.HasScope(ScopeAssistant) {
				p.Via = "ai"
			}
			return p, nil
		}
		if strings.HasPrefix(tok, EdgeTokenPrefix) { // rangka-edge (contract 0058 §2, 0006 §2)
			d, err := s.DeviceFromSecret(ctx, tok)
			if err != nil {
				return nil, err
			}
			return &Principal{Via: "device", Device: d}, nil
		}
		claims, err := s.VerifyJWT(tok)
		if err != nil {
			return nil, ErrUnauthenticated
		}
		uid, _ := claims["uid"].(float64)
		org, _ := claims["org"].(string)
		if org == "" {
			return nil, ErrUnauthenticated
		}
		u, err := LoadUser(ctx, s.DB, int64(uid), org)
		if err != nil {
			return nil, ErrUnauthenticated
		}
		scope, _ := claims["scope"].(string)
		if ai, _ := claims["ai"].(bool); ai {
			return &Principal{User: u, Via: "ai", Scope: scope, Chat: true}, nil
		}
		return &Principal{User: u, Via: "oidc", Scope: scope}, nil
	}
	if c, err := r.Cookie(CookieName); err == nil && c.Value != "" {
		// a pending session (contract 0100 §4) is no session here
		res, err := s.DB.Query(ctx, `select user_id, org_id, system, coalesce(device_id, ''), method, two_factor, ip, user_agent, last_seen_at, impersonation_id
			from rk_sessions where id = $1 and expires_at > $2 and stage = ''`, HashToken(c.Value), s.now())
		if err != nil {
			return nil, err
		}
		if len(res.Rows) > 0 {
			if res.Rows[0][1].(string) == "" {
				return nil, ErrUnauthenticated
			}
			// a session that never passed the second step while its person now must (contract 0100 §4)
			if err := s.holdStaleSession(ctx, HashToken(c.Value), res.Rows[0][0].(int64), res.Rows[0][4].(string), res.Rows[0][5].(bool)); err != nil {
				return nil, err
			}
			// where and when the session was last used (contract 0114 §1)
			s.seen(ctx, HashToken(c.Value), s.RequestIP(r), r.UserAgent(), res.Rows[0][6].(string), res.Rows[0][7].(string), timePtr(res.Rows[0][8]))
			u, err := LoadUser(ctx, s.DB, res.Rows[0][0].(int64), res.Rows[0][1].(string))
			if errors.Is(err, ErrNoMembership) {
				return nil, ErrUnauthenticated
			}
			if err != nil {
				return nil, err
			}
			system, _ := res.Rows[0][2].(bool)
			p := &Principal{User: u, Via: "session", System: system, Session: HashToken(c.Value)}
			// a session that views the app as a member (contract 0152 §2.3): the member is the principal's user
			if imp, _ := res.Rows[0][9].(string); imp != "" || res.Rows[0][4].(string) == SessionSupport {
				target, im, err := s.actAs(ctx, p.Session, u, imp)
				if err != nil {
					return nil, err
				}
				if im != nil {
					p.User, p.Impersonation = target, im
					return p, nil // no paired device rides along: the device is the owner's till, not the member's
				}
				if res.Rows[0][4].(string) == SessionSupport { // a support session lives only as long as its impersonation
					s.DB.Query(ctx, "delete from rk_sessions where id = $1", p.Session)
					return nil, ErrUnauthenticated
				}
			}
			if devID := res.Rows[0][3].(string); devID != "" { // a PIN session: the device's outlet only (contract 0058 §2)
				d, err := s.pinSessionDevice(ctx, devID, u)
				if err != nil {
					return nil, err
				}
				p.Device, p.Via = d, "pin"
				return p, nil
			}
			// a person on a paired browser: the device rides along when it belongs to the session's org; a
			// revoked or stale device cookie leaves the person signed in without it
			if d, err := s.RequestDevice(r); err == nil && d != nil && d.Org == u.Org {
				p.Device = d
			} else if err != nil && !errors.Is(err, ErrDeviceRevoked) {
				return nil, err
			}
			return p, nil
		}
	}
	// a paired browser alone (contract 0058 §2): the device, no person
	if d, err := s.RequestDevice(r); err != nil || d != nil {
		if err != nil {
			return nil, err
		}
		return &Principal{Via: "device", Device: d}, nil
	}
	// a pending session (no device either) answers with its step every time, so the web app keeps the second step
	// open. It comes before dev-open: a person half-way through signing in to one organisation is never served as
	// the dev principal of the default one (contract 0100 §4).
	c, err := r.Cookie(CookieName)
	cookie := ""
	if err == nil {
		cookie = c.Value
	}
	if cookie != "" {
		pend, err := s.PendingSession(ctx, cookie)
		if err != nil {
			return nil, err
		}
		if pend != nil {
			step, methods := StepTwoFactor, s.SecondStepMethods(ctx, pend.UserID)
			if pend.Stage == stageEnrol {
				step, methods = StepEnrol, nil
			}
			return nil, &ErrNeedsSecondStep{Step: step, Methods: methods}
		}
	}
	if s.DevOpen {
		// dev-open stands in for anonymous requests only. A cookie that names a session row the kernel issued
		// (expired, full or pending) belongs to a person who signed in, perhaps to another organisation: it is
		// refused (sign in again), never answered as the default org's owner. A cookie naming no row (signed out,
		// or left over from an earlier demo database) is anonymous and gets the dev principal, as before.
		if cookie != "" {
			res, err := s.DB.Query(ctx, "select 1 from rk_sessions where id = $1", HashToken(cookie))
			if err != nil {
				return nil, err
			}
			if len(res.Rows) > 0 {
				return nil, ErrUnauthenticated
			}
		}
		return s.devPrincipal(ctx)
	}
	return nil, nil
}

// RequestDevice is the device of the request's rk_device cookie: nil, nil without one.
func (s *Service) RequestDevice(r *http.Request) (*Device, error) {
	c, err := r.Cookie(DeviceCookieName)
	if err != nil || c.Value == "" {
		return nil, nil
	}
	return s.DeviceFromSecret(r.Context(), c.Value)
}

// devPrincipal is the owner of the default org (dev-open demos run as that person).
func (s *Service) devPrincipal(ctx context.Context) (*Principal, error) {
	res, err := s.DB.Query(ctx, `select user_id from rk_members where org_id = $1 order by (role = 'owner') desc, user_id limit 1`, s.DefaultOrg)
	if err == nil && len(res.Rows) > 0 {
		if u, err := LoadUser(ctx, s.DB, res.Rows[0][0].(int64), s.DefaultOrg); err == nil {
			return &Principal{User: u, Via: "dev"}, nil
		}
	}
	return &Principal{User: &User{Email: "dev@localhost", FullName: "Developer", Org: s.DefaultOrg, Roles: []string{"owner"}}, Via: "dev"}, nil
}

// signingKey loads the RS256 key from rk_keys, generating and storing one on first use.
func (s *Service) signingKey(ctx context.Context) (*rsa.PrivateKey, string, error) {
	s.keyOnce.Do(func() {
		res, err := s.DB.Query(ctx, "select kid, private_pem from rk_keys where alg = 'RS256' order by created_at limit 1")
		if err != nil {
			s.keyErr = err
			return
		}
		if len(res.Rows) > 0 {
			blk, _ := pem.Decode([]byte(res.Rows[0][1].(string)))
			if blk == nil {
				s.keyErr = errors.New("rk_keys: bad PEM")
				return
			}
			k, err := x509.ParsePKCS1PrivateKey(blk.Bytes)
			s.key, s.kid, s.keyErr = k, res.Rows[0][0].(string), err
			return
		}
		k, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			s.keyErr = err
			return
		}
		kid := RandomToken("", 9)
		p := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)})
		if _, err := s.DB.Query(ctx, "insert into rk_keys (kid, alg, private_pem) values ($1, 'RS256', $2)", kid, string(p)); err != nil {
			s.keyErr = err
			return
		}
		s.key, s.kid = k, kid
	})
	return s.key, s.kid, s.keyErr
}

// Client returns a configured OAuth client.
func (s *Service) Client(id string) *Client {
	if s.Clients == nil {
		return nil
	}
	for _, c := range s.Clients() {
		if c.ID == id {
			cc := c
			return &cc
		}
	}
	return nil
}

// SessionMethod returns how the session of cookie was opened and when (contract 0096 §3.2 asks for a recent
// non-SAML sign-in before linking); ErrUnauthenticated when the session is gone.
func (s *Service) SessionMethod(ctx context.Context, cookie string) (method string, created time.Time, err error) {
	res, err := s.DB.Query(ctx, "select method, created_at from rk_sessions where id = $1 and expires_at > $2", HashToken(cookie), s.now())
	if err != nil {
		return "", time.Time{}, err
	}
	if len(res.Rows) == 0 {
		return "", time.Time{}, ErrUnauthenticated
	}
	created, _ = res.Rows[0][1].(time.Time)
	return res.Rows[0][0].(string), created, nil
}

// CheckOwnPassword reports whether password is the account's own (a re-authentication; never audited as a sign-in).
func (s *Service) CheckOwnPassword(ctx context.Context, userID int64, password string) (bool, error) {
	res, err := s.DB.Query(ctx, "select coalesce(password_hash, '') from rk_users where id = $1", userID)
	if err != nil || len(res.Rows) == 0 {
		return false, err
	}
	h := res.Rows[0][0].(string)
	return h != "" && password != "" && CheckPassword(h, password), nil
}
