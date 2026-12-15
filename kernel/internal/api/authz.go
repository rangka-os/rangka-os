package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/changeset"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email, Password, Org string
		System               bool // a system session (contract 0055 §2)
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, 400, "bad_json", err.Error())
		return
	}
	org := body.Org
	if org == "" {
		// the cookie is a preference; the session row is the authority
		// a cookie never signs anyone in to the ruang coba (contract 0052 §3)
		if c, err := r.Cookie(orgCookie); err == nil {
			if sb, err := store.IsSandbox(r.Context(), s.DB, c.Value); err == nil && !sb {
				org = c.Value
			}
		}
	}
	res, err := s.Auth.SignIn(r.Context(), auth.SignIn{Email: body.Email, Password: body.Password, Org: org, System: body.System,
		IP: s.ClientIP(r), KnownUser: s.Auth.KnownUser(r)})
	if signInError(w, err) {
		return
	}
	writeSignIn(w, r, s.Auth, res, nil)
}

// signInError answers the refusals of a password sign-in or its second step; false when err is nil.
func signInError(w http.ResponseWriter, err error) bool {
	var pd *auth.ErrPasswordDisabled
	var tm *auth.ErrTooManyAttempts
	var na *auth.ErrIPNotAllowed
	switch {
	case err == nil:
		return false
	case errors.As(err, &tm): // contract 0099 §4: one answer for every key, real account or not
		w.Header().Set("Retry-After", strconv.Itoa(tm.RetrySeconds()))
		writeError(w, http.StatusTooManyRequests, "too_many_attempts", err.Error())
	case errors.Is(err, auth.ErrBadLogin):
		writeError(w, 401, "bad_login", err.Error())
	case errors.As(err, &na): // contract 0114 §5.2
		writeIPNotAllowed(w, na)
	case errors.Is(err, auth.ErrNoMembership):
		writeError(w, 403, "no_membership", err.Error())
	case errors.As(err, &pd):
		writeError(w, 403, "password_disabled", pd.Message)
	case errors.Is(err, auth.ErrTwoFactorInvalid):
		writeError(w, 401, "two_factor_invalid", err.Error())
	case errors.Is(err, auth.ErrPendingInvalid):
		writeError(w, 401, "two_factor_expired", err.Error())
	case errors.Is(err, auth.ErrSecretKeyMissing): // contract 0100 §9: the operator's fix, not a bare 500
		writeError(w, 503, "two_factor_key_missing", auth.ErrSecretKeyMissing.Error())
	default:
		fail(w, err)
	}
	return true
}

// writeSignIn answers a sign-in: a full session sets its cookie (and rk_known) and answers {user}; a pending one
// (contract 0100 §4) sets the pending cookie and answers {step}. extra is merged into a full answer.
func writeSignIn(w http.ResponseWriter, r *http.Request, a *auth.Service, res *auth.SignInResult, extra map[string]any) {
	// where the session was opened from, also a pending one (contract 0114 §1)
	a.NoteSession(r.Context(), res.Token, a.RequestIP(r), r.UserAgent())
	if res.Step != "" {
		http.SetCookie(w, a.SessionCookie(res.Token, int(auth.PendingTTL.Seconds())))
		out := map[string]any{"step": res.Step, "expires_in": int(auth.PendingTTL.Seconds())}
		if res.Methods != nil { // contract 0127 §3
			out["methods"] = res.Methods
		}
		writeJSON(w, 200, out)
		return
	}
	a.SetSignedIn(w, r, res)
	out := map[string]any{"user": res.User}
	for k, v := range extra {
		out[k] = v
	}
	writeJSON(w, 200, out)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(auth.CookieName); err == nil {
		s.Auth.Logout(r.Context(), c.Value)
	}
	http.SetCookie(w, s.Auth.SessionCookie("", -1))
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) me(w http.ResponseWriter, r *http.Request, c *caller) {
	approver := s.isApprover(c.p.User)
	writeJSON(w, 200, s.meBody(r.Context(), c, approver))
}

// orgCookie remembers the last org a browser used; the web app reads it, the server only prefers it at login.
const orgCookie = "rk_org"

// memberships lists the caller's orgs. The dev-open demo user has no row, so it is an owner of the default org.
func (s *Server) memberships(ctx context.Context, c *caller) ([]auth.Membership, error) {
	if c.p.User.ID != 0 {
		return auth.Memberships(ctx, s.DB, c.p.User.ID)
	}
	m := auth.Membership{ID: c.p.User.Org, Name: c.p.User.Org, Code: strings.ToUpper(c.p.User.Org), Roles: []string{"owner"}}
	m.Sandbox, _ = store.IsSandbox(ctx, s.DB, m.ID)
	if res, err := s.DB.Query(ctx, "select name from rk_orgs where id = $1", m.ID); err == nil && len(res.Rows) > 0 {
		m.Name = res.Rows[0][0].(string)
	}
	if code, err := auth.OrgCode(ctx, s.DB, m.ID); err == nil && code != "" {
		m.Code = code
	}
	return []auth.Membership{m}, nil
}

func (s *Server) meBody(ctx context.Context, c *caller, approver bool) map[string]any {
	orgs, err := s.memberships(ctx, c)
	if err != nil {
		orgs = []auth.Membership{}
	}
	var cur *auth.Membership
	for i := range orgs {
		if orgs[i].ID == c.p.User.Org {
			cur = &orgs[i]
		}
	}
	if c.p.Impersonation != nil { // contract 0152 §4.3: the member's other organisations are not shown, nor switched to
		orgs = []auth.Membership{}
		if cur != nil {
			orgs = append(orgs, *cur)
		}
	}
	return map[string]any{"user": c.p.User, "via": c.p.Via, "approver": approver, "human": c.p.Human(), "orgs": orgs, "org": cur, "impersonation": c.p.Impersonation}
}

func (s *Server) isApprover(u *auth.User) bool {
	for _, role := range u.Roles {
		if s.Changes.Approvers()[role] {
			return true
		}
	}
	return false
}

// switchOrg moves a browser session to another org of the same user.
func (s *Server) switchOrg(w http.ResponseWriter, r *http.Request, c *caller) {
	var body struct {
		Org string `json:"org"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, 400, "bad_json", err.Error())
		return
	}
	if c.p.Via != "session" {
		writeError(w, 400, "org_fixed", "this credential is tied to one organisation; sign in with a browser session to switch")
		return
	}
	ck, err := r.Cookie(auth.CookieName)
	if err != nil {
		writeError(w, 401, "unauthenticated", auth.ErrUnauthenticated.Error())
		return
	}
	u, err := s.Auth.SwitchOrgFrom(r.Context(), ck.Value, body.Org, s.ClientIP(r))
	var pd *auth.ErrPasswordDisabled
	var na *auth.ErrIPNotAllowed
	switch {
	case errors.As(err, &na): // contract 0114 §5.2
		writeIPNotAllowed(w, na)
		return
	case errors.Is(err, auth.ErrNoMembership):
		fail(w, engine.Denied("org", "switch"))
		return
	case errors.As(err, &pd):
		writeError(w, 403, "password_disabled", pd.Message)
		return
	case errors.Is(err, auth.ErrSwitchNeedsTwoFactor): // contract 0100 §4
		writeError(w, 403, "two_factor_required", err.Error())
		return
	case errors.Is(err, auth.ErrSSOSessionPinned):
		writeError(w, 403, "sso_session_pinned", err.Error())
		return
	case errors.Is(err, auth.ErrUnauthenticated):
		writeError(w, 401, "unauthenticated", err.Error())
		return
	case err != nil:
		fail(w, err)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: orgCookie, Value: u.Org, Path: "/", MaxAge: 31536000, SameSite: http.SameSiteLaxMode, Secure: strings.HasPrefix(s.Auth.Issuer, "https://")})
	nc := &caller{p: &auth.Principal{User: u, Via: c.p.Via, Scope: c.p.Scope}}
	nc.actor = Actor(nc.p)
	writeJSON(w, 200, s.meBody(r.Context(), nc, s.isApprover(u)))
}

const msgSecretsHostMintForbidden = "Token secrets:host hanya bisa dibuat oleh pemilik usaha yang masuk lewat browser."

const msgTokenMintForbidden = "Token API hanya bisa dibuat oleh orang yang masuk lewat browser, bukan oleh token."

func (s *Server) createToken(w http.ResponseWriter, r *http.Request, c *caller) {
	var body struct {
		Name          string   `json:"name"`
		ExpiresInDays int      `json:"expires_in_days"`
		Scopes        []string `json:"scopes"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, 400, "bad_json", err.Error())
		return
	}
	if c.p.User.ID == 0 {
		writeError(w, 403, "no_user", "the dev-open demo user cannot create tokens; seed the database first")
		return
	}
	// a token never mints a token (contracts 0017 §3, 0043 §1): minting needs a person with a browser session
	if !c.p.Human() {
		writeError(w, 403, "forbidden", msgTokenMintForbidden)
		return
	}
	if body.Name == "" {
		body.Name = "api"
	}
	for _, sc := range body.Scopes {
		// api: scopes belong to integration keys, minted with their service member (contract 0106 §2)
		if strings.HasPrefix(sc, auth.APIScopePrefix) {
			writeError(w, 403, "forbidden", msgKeyViaToken)
			return
		}
		if !auth.TokenScopes[sc] {
			writeError(w, 400, "unknown_scope", "unknown token scope "+sc+" (known: secrets:write, secrets:host, members:write, webhooks:write, assistant)")
			return
		}
		// members:write (contract 0043 §1): minted only by an owner of the organisation with their own session
		if sc == auth.ScopeMembersWrite && !isOwner(c) {
			writeError(w, 403, "forbidden", msgMembersMintForbidden)
			return
		}
		// secrets:host (contract 0063 §2): minted only by an owner of the organisation with their own session, as the
		// host does at provisioning
		if sc == auth.ScopeSecretsHost && !isOwner(c) {
			writeError(w, 403, "forbidden", msgSecretsHostMintForbidden)
			return
		}
		// webhooks:write (contract 0092 §9): minted only by an owner of the organisation with their own session
		if sc == auth.ScopeWebhooksWrite && !isOwner(c) {
			writeError(w, 403, "forbidden", msgWebhookOwnerOnly)
			return
		}
		// secrets:write (contract 0017 §3): minted only by a person who may manage connector secrets
		if sc == auth.ScopeSecretsWrite && !s.mayManageSecrets(c) {
			writeError(w, 403, "forbidden", msgConnectorAuthForbidden)
			return
		}
	}
	tok, id, err := s.Auth.CreateToken(r.Context(), c.p.User, body.Name, time.Duration(body.ExpiresInDays)*24*time.Hour, body.Scopes...)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": id, "name": body.Name, "scopes": nonNil(body.Scopes), "token": tok, "note": "shown once; send as Authorization: Bearer " + tok[:6] + "…"})
}

// ---------- change sets

func csFail(w http.ResponseWriter, err error) {
	var ce *changeset.Error
	if errors.As(err, &ce) {
		if ce.Status == 422 {
			if d, ok := ce.Detail.(map[string]any); ok {
				if _, list := d["errors"]; !list {
					// a detail without the validation list (revert_conflicts' conflicts) still names its code
					body := map[string]any{"error": map[string]any{"code": ce.Code, "message": ce.Msg}}
					for k, v := range d {
						body[k] = v
					}
					d = body
				}
				writeJSON(w, 422, d)
				return
			}
		}
		errBody := map[string]any{"code": ce.Code, "message": ce.Msg}
		if d, ok := ce.Detail.(map[string]any); ok { // e.g. ai_forbidden_path's paths, connector_untested's connectors
			for k, v := range d {
				if k != "code" && k != "message" {
					errBody[k] = v
				}
			}
		}
		body := map[string]any{"error": errBody}
		if cs, ok := ce.Detail.(*changeset.ChangeSet); ok {
			body["changeset"] = cs
		}
		writeJSON(w, ce.Status, body)
		return
	}
	fail(w, err)
}

func (s *Server) listChangesets(w http.ResponseWriter, r *http.Request, c *caller) {
	list, err := s.Changes.List(r.Context(), c.actor.Org, r.URL.Query().Get("status"), intParam(r, "limit", 50))
	if err != nil {
		csFail(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"data": list})
}

func (s *Server) proposeChangeset(w http.ResponseWriter, r *http.Request, c *caller) {
	body, ok := readObject(w, r)
	if !ok {
		return
	}
	cs, err := s.Changes.Propose(r.Context(), ChangeActor(c.p), body)
	if err != nil {
		csFail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, cs)
}

func (s *Server) getChangeset(w http.ResponseWriter, r *http.Request, c *caller) {
	cs, err := s.Changes.Get(r.Context(), c.actor.Org, r.PathValue("id"))
	if err != nil {
		csFail(w, err)
		return
	}
	writeJSON(w, 200, cs)
}

func (s *Server) changesetVerb(w http.ResponseWriter, r *http.Request, c *caller) {
	var body struct {
		Note string `json:"note"`
	}
	readJSON(r, &body)
	a := ChangeActor(c.p)
	id := r.PathValue("id")
	var cs *changeset.ChangeSet
	var err error
	switch r.PathValue("verb") {
	case "validate":
		cs, err = s.Changes.Validate(r.Context(), a, id)
	case "preview":
		cs, err = s.Changes.Preview(r.Context(), a, id)
	case "approve":
		cs, err = s.Changes.Approve(r.Context(), a, id, body.Note)
	case "reject":
		cs, err = s.Changes.Reject(r.Context(), a, id, body.Note)
	case "apply":
		cs, err = s.Changes.Apply(r.Context(), a, id)
	case "revert":
		cs, err = s.Changes.Revert(r.Context(), a, id)
	default:
		writeError(w, 404, "not_found", "unknown change set operation "+r.PathValue("verb"))
		return
	}
	if err != nil {
		csFail(w, err)
		return
	}
	writeJSON(w, 200, cs)
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
