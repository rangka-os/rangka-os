package sso

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"net"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/go-ldap/ldap/v3"
)

// Directory sign-in (contract 0153 §2, §3): TLS (LDAPS or StartTLS) to the organisation's directory, a bind as the
// service account, a search for the person with the typed user name escaped, their groups, then a bind as the
// person. This file holds no HTTP and no database: the api package throttles, resolves and opens the session.

// LDAPEnv is what the operator decides about directory connections, never the owner.
type LDAPEnv struct {
	// Control is the platform's egress check on every dialled address (contract 0153 §6); nil allows any address.
	Control func(network, address string, c syscall.RawConn) error
	// AllowPlaintext is RANGKA_LDAP_PLAINTEXT=dev: ldap:// without StartTLS, for a development directory.
	AllowPlaintext bool
	// Timeout bounds the connection and each operation; 0 means LDAPTimeout.
	Timeout time.Duration
}

// LDAPTimeout bounds the connection and each directory operation.
const LDAPTimeout = 10 * time.Second

// Bounds of the group search (contract 0153 §3).
const (
	maxGroupDepth = 5
	maxGroups     = 200
)

// ErrLDAPBadLogin is a sign-in the directory refused: no such user, more than one entry, or a wrong password. One
// error for all, so the answer never says which.
var ErrLDAPBadLogin = errors.New("sso: directory refused the user name or password")

// LDAPError is a directory that could not answer (network, TLS, service account, search). Step names what failed for
// the operator's log and the owner's test; it never carries a value from the request.
type LDAPError struct {
	Step string
	Err  error
}

func (e *LDAPError) Error() string { return "sso: ldap " + e.Step }
func (e *LDAPError) Unwrap() error { return e.Err }

// LDAPDisabled is a person whose directory account is disabled (Active Directory ACCOUNTDISABLE): the sign-in is
// refused like a wrong password, and the caller may deprovision the linked member (contract 0153 §5).
type LDAPDisabled struct{ Entry *LDAPEntry }

func (e *LDAPDisabled) Error() string { return "sso: directory account disabled" }

// LDAPGroup is a group the person is in: its DN and its cn.
type LDAPGroup struct {
	DN   string `json:"dn"`
	Name string `json:"name"`
}

// LDAPEntry is the person the directory found.
type LDAPEntry struct {
	DN       string      `json:"dn"`
	Subject  string      `json:"-"`
	Email    string      `json:"email"`
	Name     string      `json:"name"`
	Groups   []LDAPGroup `json:"groups"`
	Disabled bool        `json:"disabled"`
}

// adAccountDisable is the ACCOUNTDISABLE bit of Active Directory's userAccountControl.
const adAccountDisable = 0x2

func (env LDAPEnv) timeout() time.Duration {
	if env.Timeout > 0 {
		return env.Timeout
	}
	return LDAPTimeout
}

// Connect opens a TLS connection to the directory and binds as the service account (s.BindPassword must be filled).
func (s *LDAPSettings) Connect(ctx context.Context, env LDAPEnv) (*ldap.Conn, error) {
	u, err := ParseLDAPURL(s.URL)
	if err != nil {
		return nil, &LDAPError{"url", err}
	}
	if u.Scheme == "ldap" && !s.StartTLS && !env.AllowPlaintext {
		return nil, &LDAPError{"plaintext refused (use ldaps:// or StartTLS)", errors.New("plaintext")}
	}
	tc := &tls.Config{ServerName: u.Hostname(), MinVersion: tls.VersionTLS12}
	if s.CACert != "" {
		pool, err := certPool(s.CACert)
		if err != nil {
			return nil, &LDAPError{"CA certificate", err}
		}
		tc.RootCAs = pool
	}
	d := &net.Dialer{Timeout: env.timeout(), Control: env.Control}
	if dl, ok := ctx.Deadline(); ok {
		d.Deadline = dl
	}
	target := u.Scheme + "://" + hostPort(u)
	var conn *ldap.Conn
	if u.Scheme == "ldaps" {
		conn, err = ldap.DialURL(target, ldap.DialWithDialer(d), ldap.DialWithTLSConfig(tc))
	} else {
		conn, err = ldap.DialURL(target, ldap.DialWithDialer(d))
	}
	if err != nil {
		return nil, &LDAPError{connectStep(err), err}
	}
	conn.SetTimeout(env.timeout())
	if u.Scheme == "ldap" && s.StartTLS {
		if err := conn.StartTLS(tc); err != nil {
			conn.Close()
			return nil, &LDAPError{connectStep(err), err}
		}
	}
	if s.BindDN == "" || s.BindPassword == "" {
		conn.Close()
		return nil, &LDAPError{"service account not set", errors.New("no service account")}
	}
	if err := conn.Bind(s.BindDN, s.BindPassword); err != nil {
		conn.Close()
		return nil, &LDAPError{"service account bind refused", err}
	}
	return conn, nil
}

// connectStep names a connection failure without its text: TLS or network.
func connectStep(err error) string {
	var ce *tls.CertificateVerificationError
	var he x509.HostnameError
	switch {
	case errors.As(err, &ce):
		return "server certificate not trusted"
	case errors.As(err, &he):
		return "server certificate for another host"
	case strings.Contains(err.Error(), "tls:") || strings.Contains(err.Error(), "x509:"):
		return "TLS handshake failed"
	}
	return "cannot connect"
}

// Authenticate finds username in the directory and binds as them with password (contract 0153 §2 steps 5–7).
// Refusals: ErrLDAPBadLogin, *LDAPDisabled; a directory that cannot answer: *LDAPError. An empty password is
// ErrLDAPBadLogin before anything is sent (an empty simple bind is anonymous on many servers).
func (s *LDAPSettings) Authenticate(ctx context.Context, env LDAPEnv, username, password string) (*LDAPEntry, error) {
	if password == "" || strings.TrimSpace(username) == "" {
		return nil, ErrLDAPBadLogin
	}
	conn, err := s.Connect(ctx, env)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	e, err := s.find(conn, username)
	if err != nil {
		return nil, err
	}
	if e.Disabled {
		return nil, &LDAPDisabled{Entry: e}
	}
	if err := conn.Bind(e.DN, password); err != nil {
		if ldap.IsErrorWithCode(err, ldap.LDAPResultInvalidCredentials) {
			return nil, ErrLDAPBadLogin
		}
		return nil, &LDAPError{"user bind failed", err}
	}
	return e, nil
}

// Lookup finds username and their groups with the service account only (the owner's test, contract 0153 §1).
func (s *LDAPSettings) Lookup(ctx context.Context, env LDAPEnv, username string) (*LDAPEntry, error) {
	conn, err := s.Connect(ctx, env)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if strings.TrimSpace(username) == "" {
		return nil, nil
	}
	return s.find(conn, username)
}

// UserFilterFor is the search for username: the owner's filter ANDed with user_attr = the escaped user name.
func (s *LDAPSettings) UserFilterFor(username string) string {
	f := "(" + s.UserAttr + "=" + ldap.EscapeFilter(username) + ")"
	if s.UserFilter != "" {
		f = "(&" + s.UserFilter + f + ")"
	}
	return f
}

func (s *LDAPSettings) attrs() []string {
	out := []string{"cn", "userAccountControl"}
	for _, a := range []string{s.AttrID, s.AttrEmail, s.AttrName, s.AttrGroups} {
		if a != "" {
			out = append(out, a)
		}
	}
	if s.AttrName == "" {
		out = append(out, "displayName")
	}
	return out
}

// find searches the person and reads their attributes and groups. No entry, or more than one: ErrLDAPBadLogin.
func (s *LDAPSettings) find(conn *ldap.Conn, username string) (*LDAPEntry, error) {
	req := ldap.NewSearchRequest(s.UserBase, ldap.ScopeWholeSubtree, ldap.NeverDerefAliases, 2, int(LDAPTimeout/time.Second), false,
		s.UserFilterFor(username), s.attrs(), nil)
	res, err := conn.Search(req)
	if err != nil {
		if ldap.IsErrorWithCode(err, ldap.LDAPResultSizeLimitExceeded) {
			return nil, ErrLDAPBadLogin
		}
		if ldap.IsErrorWithCode(err, ldap.LDAPResultNoSuchObject) {
			return nil, &LDAPError{"user base not found", err}
		}
		return nil, &LDAPError{"user search failed", err}
	}
	if len(res.Entries) != 1 {
		return nil, ErrLDAPBadLogin
	}
	en := res.Entries[0]
	e := &LDAPEntry{DN: en.DN, Groups: []LDAPGroup{}}
	e.Subject = strings.ToLower(en.DN)
	if s.AttrID != "" {
		raw := en.GetEqualFoldRawAttributeValue(s.AttrID)
		if len(raw) == 0 {
			return nil, &LDAPError{"entry has no " + s.AttrID, errors.New("no id")}
		}
		if utf8.Valid(raw) && !strings.EqualFold(s.AttrID, "objectGUID") && !strings.EqualFold(s.AttrID, "objectSid") {
			e.Subject = strings.TrimSpace(string(raw))
		} else {
			e.Subject = hex.EncodeToString(raw)
		}
	}
	e.Email = strings.ToLower(strings.TrimSpace(en.GetEqualFoldAttributeValue(s.AttrEmail)))
	if !looksEmail(e.Email) {
		e.Email = ""
	}
	if s.AttrName != "" {
		e.Name = strings.TrimSpace(en.GetEqualFoldAttributeValue(s.AttrName))
	} else {
		e.Name = strings.TrimSpace(en.GetEqualFoldAttributeValue("displayName"))
		if e.Name == "" {
			e.Name = strings.TrimSpace(en.GetEqualFoldAttributeValue("cn"))
		}
		if e.Name == "" {
			e.Name = cnOf(en.DN)
		}
	}
	if uac := en.GetEqualFoldAttributeValue("userAccountControl"); uac != "" {
		if n, err := strconv.ParseInt(strings.TrimSpace(uac), 10, 64); err == nil && n&adAccountDisable != 0 {
			e.Disabled = true
		}
	}
	groups, err := s.groups(conn, en, username)
	if err != nil {
		return nil, err
	}
	e.Groups = groups
	return e, nil
}

// groups collects the person's groups (contract 0153 §3): attr_groups on the entry, the group search under
// group_base, then nested groups level by level, within maxGroupDepth and maxGroups.
func (s *LDAPSettings) groups(conn *ldap.Conn, en *ldap.Entry, username string) ([]LDAPGroup, error) {
	out := []LDAPGroup{}
	seen := map[string]bool{}
	add := func(dn, name string) bool {
		key := normDN(dn)
		if key == "" || seen[key] || len(out) >= maxGroups {
			return false
		}
		seen[key] = true
		if name == "" {
			name = cnOf(dn)
		}
		out = append(out, LDAPGroup{DN: dn, Name: name})
		return true
	}
	if s.AttrGroups != "" {
		for _, dn := range en.GetEqualFoldAttributeValues(s.AttrGroups) {
			add(strings.TrimSpace(dn), "")
		}
	}
	if s.GroupBase == "" {
		return out, nil
	}
	dn := ldap.EscapeFilter(en.DN)
	found, err := s.searchGroups(conn, "(|(member="+dn+")(uniqueMember="+dn+")(memberUid="+ldap.EscapeFilter(username)+"))")
	if err != nil {
		return nil, err
	}
	for _, g := range found {
		add(g.DN, g.Name)
	}
	if !s.Nested {
		return out, nil
	}
	frontier := append([]LDAPGroup(nil), out...)
	for depth := 0; depth < maxGroupDepth && len(frontier) > 0 && len(out) < maxGroups; depth++ {
		var next []LDAPGroup
		for i := 0; i < len(frontier); i += 20 {
			end := min(i+20, len(frontier))
			var f strings.Builder
			f.WriteString("(|")
			for _, g := range frontier[i:end] {
				d := ldap.EscapeFilter(g.DN)
				f.WriteString("(member=" + d + ")(uniqueMember=" + d + ")")
			}
			f.WriteString(")")
			found, err := s.searchGroups(conn, f.String())
			if err != nil {
				return nil, err
			}
			for _, g := range found {
				if add(g.DN, g.Name) {
					next = append(next, g)
				}
			}
		}
		frontier = next
	}
	return out, nil
}

func (s *LDAPSettings) searchGroups(conn *ldap.Conn, filter string) ([]LDAPGroup, error) {
	req := ldap.NewSearchRequest(s.GroupBase, ldap.ScopeWholeSubtree, ldap.NeverDerefAliases, maxGroups, int(LDAPTimeout/time.Second), false,
		filter, []string{"cn"}, nil)
	res, err := conn.Search(req)
	if err != nil && !ldap.IsErrorWithCode(err, ldap.LDAPResultSizeLimitExceeded) {
		if ldap.IsErrorWithCode(err, ldap.LDAPResultNoSuchObject) {
			return nil, &LDAPError{"group base not found", err}
		}
		return nil, &LDAPError{"group search failed", err}
	}
	var out []LDAPGroup
	if res != nil {
		for _, e := range res.Entries {
			out = append(out, LDAPGroup{DN: e.DN, Name: strings.TrimSpace(e.GetEqualFoldAttributeValue("cn"))})
		}
	}
	return out, nil
}

// normDN is a DN compared case-insensitively, in its parsed form when it parses.
func normDN(dn string) string {
	dn = strings.TrimSpace(dn)
	if p, err := ldap.ParseDN(dn); err == nil && len(p.RDNs) > 0 {
		return strings.ToLower(p.String())
	}
	return strings.ToLower(dn)
}

// cnOf is the value of a DN's first RDN when it is cn=, else "".
func cnOf(dn string) string {
	p, err := ldap.ParseDN(dn)
	if err != nil || len(p.RDNs) == 0 {
		return ""
	}
	for _, a := range p.RDNs[0].Attributes {
		if strings.EqualFold(a.Type, "cn") {
			return a.Value
		}
	}
	return ""
}

// RoleFor is the role of the first role_map row that names one of groups by DN or cn, case-insensitively; "" when
// none matches.
func (s *LDAPSettings) RoleFor(groups []LDAPGroup) string {
	for _, rr := range s.RoleMap {
		want := strings.TrimSpace(rr.Group)
		for _, g := range groups {
			if strings.EqualFold(want, g.Name) || normDN(want) == normDN(g.DN) {
				return rr.Role
			}
		}
	}
	return ""
}
