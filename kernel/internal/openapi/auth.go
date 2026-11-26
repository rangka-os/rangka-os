package openapi

import (
	"fmt"
	"net/url"
	"strings"
)

// authPlan is the connector's auth block and what every authenticated action sends (contract 0078 §5).
type authPlan struct {
	typ         string // token, basic, oauth2, none
	tokenURL    string
	fields      []any // *Obj settings
	headers     *Obj  // name → template, on every authenticated action (token type)
	query       *Obj  // name → template (apiKey in query)
	cookies     []string
	cookieNames []string
	tokenHost   string // host of an oauth2 token_url, added to hosts
	exp         *Obj   // experimental.openapi.auth: a scheme the kernel cannot run
	secret      bool   // the actions carry a secret
	names       map[string]bool
	auto        bool // the kernel adds the credential itself (basic, oauth2): security: [] cannot remove it
}

func (a *authPlan) block() *Obj {
	b := newObj().Set("type", a.typ)
	if a.tokenURL != "" {
		b.Set("token_url", a.tokenURL)
	}
	if len(a.fields) > 0 {
		b.Set("fields", a.fields)
	}
	return b
}

// field adds a secret auth field and returns its name; a name another scheme already took gets a number, so two
// schemes never share one secret.
func (a *authPlan) field(name, lbl, help string) string {
	base := name
	for i := 2; a.hasField(name); i++ {
		name = fmt.Sprintf("%s_%d", base, i)
	}
	f := newObj().Set("name", name).Set("label", label(lbl)).Set("secret", true)
	if help != "" {
		f.Set("help", label(help))
	}
	a.fields = append(a.fields, f)
	a.secret = true
	return name
}

func (a *authPlan) hasField(name string) bool {
	for _, f := range a.fields {
		if f.(*Obj).Str("name") == name {
			return true
		}
	}
	return false
}

// isHeader, isQueryKey and isCookie say whether a parameter is where the credential goes: such a parameter stays an
// auth field and never becomes a flow input.
func (a *authPlan) isHeader(name string) bool {
	for _, k := range a.headers.keys() {
		if strings.EqualFold(k, name) {
			return true
		}
	}
	return false
}

func (a *authPlan) isQueryKey(name string) bool {
	for _, k := range a.query.keys() {
		if strings.EqualFold(k, name) {
			return true
		}
	}
	return false
}

func (a *authPlan) isCookie(name string) bool {
	for _, k := range a.cookieNames {
		if strings.EqualFold(k, name) {
			return true
		}
	}
	return false
}

func (a *authPlan) unsupported(name string, s *Obj) {
	if a.exp == nil {
		a.exp = newObj()
	}
	d := newObj().Set("type", s.Str("type"))
	if v := s.Str("scheme"); v != "" {
		d.Set("scheme", v)
	}
	if fl := s.Obj("flows"); fl != nil {
		l := make([]any, len(fl.Keys))
		for i, k := range fl.Keys {
			l[i] = k
		}
		d.Set("flows", l)
	}
	if v := s.Str("openIdConnectUrl"); v != "" {
		d.Set("open_id_connect_url", v)
	}
	a.exp.Set(name, d)
}

// planAuth reads the first security requirement of the document (else of the selected operations) and applies its
// schemes together where the kernel allows it.
func (g *gen) planAuth(ops []Operation) {
	a := &g.auth
	a.typ, a.headers, a.query, a.names = "none", newObj(), newObj(), map[string]bool{}
	req := firstRequirement(g.d.Root.List("security"))
	if req == nil {
		for _, op := range ops {
			if req = firstRequirement(op.node.List("security")); req != nil {
				break
			}
		}
	}
	if req == nil {
		return
	}
	schemes := g.d.Root.Obj("components").Obj("securitySchemes")
	for _, name := range req.Keys {
		s, why := g.d.resolve(schemes.Get(name))
		if s == nil {
			if why == "" {
				why = "it is not in components.securitySchemes"
			}
			g.note("auth_unknown", "", "security scheme %s is left out: %s", name, why)
			continue
		}
		a.names[name] = true
		g.scheme(name, s)
	}
	if len(a.cookies) > 0 {
		a.headers.Set("Cookie", strings.Join(a.cookies, "; "))
	}
}

func firstRequirement(l []any) *Obj {
	for _, x := range l {
		if o, ok := x.(*Obj); ok && len(o.Keys) > 0 {
			return o
		}
	}
	return nil
}

func (g *gen) scheme(name string, s *Obj) {
	a := &g.auth
	authz := a.headers.Get("Authorization") != nil || a.typ == "basic" || a.typ == "oauth2"
	conflict := func() {
		g.note("auth_conflict", "", "security scheme %s also uses the Authorization header; only the first is kept", name)
	}
	setType := func(t string) {
		if a.typ == "none" || a.typ == "token" && t != "token" {
			a.typ = t
		}
	}
	help := firstSentence(s.Str("description"), 140)
	switch strings.ToLower(s.Str("type")) {
	case "http":
		switch strings.ToLower(s.Str("scheme")) {
		case "bearer":
			if authz {
				conflict()
				return
			}
			f := a.field("access_token", "Access token", help)
			a.headers.Set("Authorization", "Bearer {auth."+f+"}")
			setType("token")
		case "basic":
			if authz || a.typ == "token" && len(a.headers.Keys) > 0 {
				conflict()
				return
			}
			a.field("username", "User name or API key", firstNonEmpty(help, "Sent as the Basic user name, with an empty password"))
			a.typ, a.auto = "basic", true
			g.note("basic_password", "", "the kernel sends the first secret field as the Basic user name with an empty password; an API that also needs a password is not supported yet")
		default:
			a.unsupported(name, s)
			g.note("auth_unsupported", "", "http %s (scheme %s) is not supported by the kernel; the draft sends no credential for it", s.Str("scheme"), name)
		}
	case "apikey":
		key := s.Str("name")
		f := snake(key)
		if f == "" {
			f = "api_key"
		}
		if !headerToken.MatchString(key) {
			a.unsupported(name, s)
			g.note("auth_unsupported", "", "apiKey %q (scheme %s) is not a valid header, query or cookie name", key, name)
			return
		}
		switch strings.ToLower(s.Str("in")) {
		case "header":
			if strings.EqualFold(key, "Authorization") {
				if authz {
					conflict()
					return
				}
				key = "Authorization"
			}
			a.headers.Set(key, "{auth."+a.field(f, "API key ("+key+")", help)+"}")
		case "query":
			a.query.Set(key, "{auth."+a.field(f, "API key ("+key+")", help)+"}")
			g.note("secret_in_query", "", "the API takes its key in the query (%s): allow_secret_in: [query] is set and the validator warns, as it should", key)
		case "cookie":
			a.cookies = append(a.cookies, key+"={auth."+a.field(f, "API key ("+key+")", help)+"}")
			a.cookieNames = append(a.cookieNames, key)
			g.note("auth_cookie", "", "the API takes its key in the cookie %s; the draft sends it in a Cookie header", key)
		default:
			a.unsupported(name, s)
			g.note("auth_unsupported", "", "apiKey in %q (scheme %s) is not supported", s.Str("in"), name)
			return
		}
		setType("token")
	case "oauth2":
		flows := s.Obj("flows")
		taken := a.hasField("client_id") || a.hasField("client_secret") || a.hasField("access_token") || a.hasField("refresh_token")
		if ac := flows.Obj("authorizationCode"); ac != nil && !authz && !taken {
			tok := firstNonEmpty(ac.Str("refreshUrl"), ac.Str("tokenUrl"))
			if u := g.absolute(tok); strings.HasPrefix(u, "https://") {
				pu, _ := url.Parse(u)
				a.typ, a.tokenURL, a.auto, a.tokenHost = "oauth2", u, true, strings.ToLower(pu.Hostname())
				a.fields = append(a.fields,
					newObj().Set("name", "client_id").Set("label", label("Client ID")),
					newObj().Set("name", "client_secret").Set("label", label("Client secret")).Set("secret", true),
					newObj().Set("name", "access_token").Set("label", label("Access token")).Set("secret", true),
					newObj().Set("name", "refresh_token").Set("label", label("Refresh token")).Set("secret", true))
				a.secret = true
				g.note("oauth2_first_token", "", "OAuth2 authorization code (%s): the kernel refreshes the token at %s but cannot run the sign-in; the owner pastes the first access and refresh token", name, u)
				return
			}
		}
		if authz {
			conflict()
			return
		}
		g.bearerFallback(name, s, "OAuth2 "+strings.Join(flows.keys(), ", "))
	case "openidconnect":
		if authz {
			conflict()
			return
		}
		g.bearerFallback(name, s, "OpenID Connect")
	default:
		a.unsupported(name, s)
		g.note("auth_unsupported", "", "%s (scheme %s) is not supported by the kernel; the draft sends no credential for it", s.Str("type"), name)
	}
}

// bearerFallback sends a pasted access token for a sign-in the kernel cannot run or refresh.
func (g *gen) bearerFallback(name string, s *Obj, what string) {
	a := &g.auth
	a.unsupported(name, s)
	f := a.field("access_token", "Access token", "Pasted by the owner; the kernel cannot obtain or refresh it")
	a.headers.Set("Authorization", "Bearer {auth."+f+"}")
	if a.typ == "none" {
		a.typ = "token"
	}
	g.note("auth_unsupported", "", "%s (scheme %s): the kernel cannot obtain or refresh this token; the draft sends a pasted access token as Bearer", what, name)
}

func (o *Obj) keys() []string {
	if o == nil {
		return nil
	}
	return o.Keys
}

// absolute resolves a token URL against the server base.
func (g *gen) absolute(u string) string {
	if u == "" {
		return ""
	}
	ref, err := url.Parse(u)
	if err != nil {
		return ""
	}
	if ref.IsAbs() {
		return ref.String()
	}
	base, err := url.Parse(g.base + "/")
	if err != nil {
		return ""
	}
	return base.ResolveReference(ref).String()
}

// opAuth says whether the operation sends the connector's credential, noting where the document differs.
func (g *gen) opAuth(op Operation) bool {
	sec, has := op.node.M["security"]
	if !has {
		return true
	}
	l, _ := sec.([]any)
	if len(l) == 0 || (len(l) == 1 && firstRequirement(l) == nil) {
		if g.auth.auto {
			g.note("security_none", op.Ref(), "the operation needs no auth, but the kernel adds the connector's %s credential to every action", g.auth.typ)
		}
		return false
	}
	for _, x := range l {
		if r, ok := x.(*Obj); ok {
			for _, k := range r.Keys {
				if g.auth.names[k] {
					return true
				}
			}
		}
	}
	g.note("security_other", op.Ref(), "the operation asks for another security scheme; the draft sends the connector's")
	return true
}

func firstNonEmpty(s ...string) string {
	for _, x := range s {
		if x != "" {
			return x
		}
	}
	return ""
}
