package sso

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/sso/ldaptest"
)

// Contract 0153: directory sign-in against an in-process LDAP server (ldaptest) with a test CA.

const (
	ldBase   = ldaptest.Base
	ldPeople = ldaptest.People
	ldGroups = ldaptest.Groups
	ldSvc    = ldaptest.Service
)

func ldapSettings(srv *ldaptest.Server) *LDAPSettings {
	return &LDAPSettings{Org: "kopi-senja", Enabled: true, URL: srv.URL, CACert: srv.CAPEM, BindDN: ldSvc, BindPassword: "svc-secret",
		UserBase: ldPeople, UserAttr: "uid", UserFilter: "(objectClass=person)", AttrEmail: "mail", AttrGroups: "memberOf"}
}

func groupNames(gs []LDAPGroup) string {
	var n []string
	for _, g := range gs {
		n = append(n, g.Name)
	}
	return strings.Join(n, ",")
}

func TestLDAPAuthenticateLDAPS(t *testing.T) {
	srv := ldaptest.New(t, ldaptest.LDAPS, ldaptest.Corp()...)
	s := ldapSettings(srv)
	e, err := s.Authenticate(context.Background(), LDAPEnv{}, "sari", "sari-pw")
	if err != nil {
		t.Fatal(err)
	}
	if e.DN != "uid=sari,"+ldPeople || e.Subject != "uid=sari,"+ldPeople || e.Email != "sari@corp.example" || e.Name != "Sari Dewi" || groupNames(e.Groups) != "kasir" {
		t.Fatalf("entry %+v", e)
	}
	binds := srv.Binds()
	if len(binds) != 2 || binds[0] != ldSvc || binds[1] != e.DN {
		t.Fatalf("search-then-bind: %v", binds)
	}
	// group search and nested groups under group_base, with a cycle
	s.GroupBase, s.Nested = ldGroups, true
	e, err = s.Authenticate(context.Background(), LDAPEnv{}, "SARI", "sari-pw")
	if err != nil {
		t.Fatal(err)
	}
	if got := groupNames(e.Groups); got != "kasir,staf,lingkar-a,lingkar-b" {
		t.Fatalf("nested groups: %s", got)
	}
	s.Nested = false
	e, _ = s.Authenticate(context.Background(), LDAPEnv{}, "budi", "budi-pw")
	if got := groupNames(e.Groups); got != "manajer,gudang" {
		t.Fatalf("uniqueMember and memberUid groups: %s", got)
	}
	if e.Name != "Budi" {
		t.Fatalf("name falls back to cn: %q", e.Name)
	}
}

func TestLDAPRefusals(t *testing.T) {
	srv := ldaptest.New(t, ldaptest.LDAPS, ldaptest.Corp()...)
	s := ldapSettings(srv)
	ctx := context.Background()
	for name, c := range map[string][2]string{
		"wrong password":  {"sari", "salah"},
		"unknown user":    {"tidak-ada", "x"},
		"ambiguous user":  {"kembar", "x-pw"},
		"wildcard":        {"*", "sari-pw"},
		"filter break-in": {"sari)(uid=*", "sari-pw"},
		"filtered out":    {"svc", "svc-secret"}, // not objectClass=person
	} {
		if _, err := s.Authenticate(ctx, LDAPEnv{}, c[0], c[1]); !errors.Is(err, ErrLDAPBadLogin) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	for _, f := range srv.Filters() {
		if strings.Contains(f, "uid=*") {
			t.Fatalf("user name reached the filter unescaped: %s", f)
		}
	}
	// an empty password never reaches the directory (an empty simple bind is anonymous there and "succeeds")
	before := len(srv.Binds())
	if _, err := s.Authenticate(ctx, LDAPEnv{}, "sari", ""); !errors.Is(err, ErrLDAPBadLogin) {
		t.Fatalf("empty password: %v", err)
	}
	if len(srv.Binds()) != before {
		t.Fatal("empty password contacted the directory")
	}
	// a wrong service password is the directory's failure, not the person's
	bad := *s
	bad.BindPassword = "salah"
	var le *LDAPError
	if _, err := bad.Authenticate(ctx, LDAPEnv{}, "sari", "sari-pw"); !errors.As(err, &le) || le.Step != "service account bind refused" {
		t.Fatalf("service bind: %v", err)
	}
	// a server certificate from another CA, or the system roots, is not trusted
	other := ldaptest.New(t, ldaptest.LDAPS)
	for name, ca := range map[string]string{"other CA": other.CAPEM, "system roots": ""} {
		c := *s
		c.CACert = ca
		if _, err := c.Authenticate(ctx, LDAPEnv{}, "sari", "sari-pw"); !errors.As(err, &le) || le.Step != "server certificate not trusted" {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// a missing search base is the directory's failure
	nb := *s
	nb.UserBase = "ou=hilang," + ldBase
	if _, err := nb.Authenticate(ctx, LDAPEnv{}, "sari", "sari-pw"); !errors.As(err, &le) {
		t.Fatalf("missing base: %v", err)
	}
}

func TestLDAPStartTLSAndPlaintext(t *testing.T) {
	srv := ldaptest.New(t, ldaptest.StartTLS, ldaptest.Corp()...)
	srv.RequireTLS = true
	s := ldapSettings(srv)
	s.StartTLS = true
	ctx := context.Background()
	if _, err := s.Authenticate(ctx, LDAPEnv{}, "sari", "sari-pw"); err != nil {
		t.Fatalf("StartTLS: %v", err)
	}
	// plaintext is refused before anything is sent, unless the operator allows it for development
	s.StartTLS = false
	before := len(srv.Binds())
	var le *LDAPError
	if _, err := s.Authenticate(ctx, LDAPEnv{}, "sari", "sari-pw"); !errors.As(err, &le) || !strings.Contains(le.Step, "plaintext") {
		t.Fatalf("plaintext: %v", err)
	}
	if len(srv.Binds()) != before {
		t.Fatal("plaintext refusal still bound")
	}
	if _, err := s.Authenticate(ctx, LDAPEnv{AllowPlaintext: true}, "sari", "sari-pw"); !errors.As(err, &le) {
		t.Fatalf("server requiring TLS refuses the plaintext bind: %v", err)
	}
	plain := ldaptest.New(t, ldaptest.Plain, ldaptest.Corp()...)
	ps := ldapSettings(plain)
	if _, err := ps.Authenticate(ctx, LDAPEnv{AllowPlaintext: true}, "sari", "sari-pw"); err != nil {
		t.Fatalf("development plaintext: %v", err)
	}
	ps.StartTLS = true
	if _, err := ps.Authenticate(ctx, LDAPEnv{}, "sari", "sari-pw"); !errors.As(err, &le) {
		t.Fatalf("server without StartTLS: %v", err)
	}
}

func TestLDAPActiveDirectory(t *testing.T) {
	srv := ldaptest.New(t, ldaptest.LDAPS, ldaptest.Corp()...)
	s := ldapSettings(srv)
	s.UserAttr, s.AttrID = "sAMAccountName", "objectGUID"
	var dis *LDAPDisabled
	_, err := s.Authenticate(context.Background(), LDAPEnv{}, "ani", "ani-pw")
	if !errors.As(err, &dis) || dis.Entry.Subject != "01ff00109abcdef01122334455667788" || dis.Entry.Email != "ani@corp.example" {
		t.Fatalf("disabled account: %v", err)
	}
	for _, b := range srv.Binds() {
		if strings.HasPrefix(b, "cn=Ani") {
			t.Fatal("a disabled account was bound")
		}
	}
	srv.Set("cn=Ani Rahma,"+ldPeople, "userAccountControl", "512")
	e, err := s.Authenticate(context.Background(), LDAPEnv{}, "ani", "ani-pw")
	if err != nil || e.Subject != "01ff00109abcdef01122334455667788" || e.Name != "Ani Rahma" {
		t.Fatalf("enabled account: %v %+v", err, e)
	}
	// an entry without the id attribute is the directory's misconfiguration
	s.AttrID = "entryUUID"
	var le *LDAPError
	if _, err := s.Authenticate(context.Background(), LDAPEnv{}, "ani", "ani-pw"); !errors.As(err, &le) {
		t.Fatalf("missing id: %v", err)
	}
}

func TestLDAPLookup(t *testing.T) {
	srv := ldaptest.New(t, ldaptest.LDAPS, ldaptest.Corp()...)
	s := ldapSettings(srv)
	e, err := s.Lookup(context.Background(), LDAPEnv{}, "sari")
	if err != nil || e.DN != "uid=sari,"+ldPeople {
		t.Fatalf("lookup: %v %+v", err, e)
	}
	for _, b := range srv.Binds() {
		if b != ldSvc {
			t.Fatalf("lookup bound as %s", b)
		}
	}
	if e, err := s.Lookup(context.Background(), LDAPEnv{}, ""); err != nil || e != nil {
		t.Fatalf("connection test: %v %v", e, err)
	}
}

func TestLDAPRoleFor(t *testing.T) {
	s := &LDAPSettings{RoleMap: []RoleRule{{Group: "CN=Manajer,OU=Groups,DC=corp,DC=example", Role: "manager"}, {Group: "Kasir", Role: "cashier"}}}
	gs := []LDAPGroup{{DN: "cn=kasir," + ldGroups, Name: "kasir"}, {DN: "cn=manajer, ou=groups, dc=corp, dc=example", Name: "manajer"}}
	if r := s.RoleFor(gs); r != "manager" {
		t.Fatalf("DN match first: %q", r)
	}
	if r := s.RoleFor(gs[:1]); r != "cashier" {
		t.Fatalf("cn match: %q", r)
	}
	if r := s.RoleFor(nil); r != "" {
		t.Fatalf("no group: %q", r)
	}
}

func TestLDAPNormalize(t *testing.T) {
	roleOK := func(r string) bool { return r == "cashier" || r == "owner" }
	ok := func() *LDAPSettings {
		return &LDAPSettings{Enabled: true, URL: "ldaps://dc1.corp.example", BindDN: ldSvc, BindPasswordSet: true, UserBase: ldPeople}
	}
	s := ok()
	if err := s.Normalize(roleOK, false); err != nil {
		t.Fatal(err)
	}
	if s.UserAttr != "uid" || s.AttrEmail != "mail" || s.URL != "ldaps://dc1.corp.example" {
		t.Fatalf("defaults: %+v", s)
	}
	cases := map[string]struct {
		f     func(*LDAPSettings)
		field string
	}{
		"plaintext":           {func(s *LDAPSettings) { s.URL = "ldap://dc1.corp.example" }, "url"},
		"http":                {func(s *LDAPSettings) { s.URL = "https://dc1.corp.example" }, "url"},
		"path":                {func(s *LDAPSettings) { s.URL = "ldaps://dc1.corp.example/dc=x" }, "url"},
		"user in url":         {func(s *LDAPSettings) { s.URL = "ldaps://a:b@dc1.corp.example" }, "url"},
		"bad port":            {func(s *LDAPSettings) { s.URL = "ldaps://dc1.corp.example:99999" }, "url"},
		"bad CA":              {func(s *LDAPSettings) { s.CACert = "not a cert" }, "ca_cert"},
		"bad bind DN":         {func(s *LDAPSettings) { s.BindDN = "svc" }, "bind_dn"},
		"bad base":            {func(s *LDAPSettings) { s.UserBase = "people" }, "user_base"},
		"bad attribute":       {func(s *LDAPSettings) { s.UserAttr = "uid)(x" }, "user_attr"},
		"bad filter":          {func(s *LDAPSettings) { s.UserFilter = "(objectClass=person" }, "user_filter"},
		"filter without (":    {func(s *LDAPSettings) { s.UserFilter = "objectClass=person" }, "user_filter"},
		"nested without base": {func(s *LDAPSettings) { s.Nested = true }, "nested"},
		"owner role":          {func(s *LDAPSettings) { s.RoleMap = []RoleRule{{Group: "x", Role: "owner"}} }, "role_map"},
		"unknown role":        {func(s *LDAPSettings) { s.RoleMap = []RoleRule{{Group: "x", Role: "ghost"}} }, "role_map"},
		"group without name":  {func(s *LDAPSettings) { s.RoleMap = []RoleRule{{Role: "cashier"}} }, "role_map"},
		"gate without rows":   {func(s *LDAPSettings) { s.RequireGroup = true }, "require_group"},
		"jit without domain":  {func(s *LDAPSettings) { s.JIT, s.JITRole = true, "cashier" }, "domains"},
		"jit without role":    {func(s *LDAPSettings) { s.JIT, s.Domains = true, []string{"corp.example"} }, "jit_role"},
		"no password":         {func(s *LDAPSettings) { s.BindPasswordSet = false }, "bind_password"},
		"no base":             {func(s *LDAPSettings) { s.UserBase = "" }, "user_base"},
		"required while off":  {func(s *LDAPSettings) { s.Enabled, s.Required = false, true }, "required"},
		"long label":          {func(s *LDAPSettings) { s.Label = strings.Repeat("x", 61) }, "label"},
		"bad domain":          {func(s *LDAPSettings) { s.Domains = []string{"bukan domain"} }, "domains"},
	}
	for name, c := range cases {
		s := ok()
		c.f(s)
		var fe *FieldError
		if err := s.Normalize(roleOK, false); !errors.As(err, &fe) || fe.Field != c.field {
			t.Fatalf("%s: %v", name, err)
		}
	}
	rows := make([]RoleRule, MaxLDAPRoleRules+1)
	for i := range rows {
		rows[i] = RoleRule{Group: "g", Role: "cashier"}
	}
	s = ok()
	s.RoleMap = rows
	if err := s.Normalize(roleOK, false); err == nil {
		t.Fatal("too many role rows")
	}
	// the operator's development flag allows plaintext; StartTLS always does; ldaps:// drops StartTLS
	s = ok()
	s.URL = "ldap://dc1.corp.example"
	if err := s.Normalize(roleOK, true); err != nil {
		t.Fatalf("dev plaintext: %v", err)
	}
	s = ok()
	s.URL, s.StartTLS = "ldap://dc1.corp.example:3389", true
	if err := s.Normalize(roleOK, false); err != nil {
		t.Fatalf("StartTLS: %v", err)
	}
	s = ok()
	s.StartTLS = true
	if s.Normalize(roleOK, false); s.StartTLS {
		t.Fatal("ldaps:// keeps StartTLS")
	}
	if got := LDAPIssuer("kopi-senja", " OU=People,DC=corp "); got != "ldap:kopi-senja:ou=people,dc=corp" {
		t.Fatalf("issuer %s", got)
	}
}

func TestLDAPUserFilterEscapes(t *testing.T) {
	s := &LDAPSettings{UserAttr: "uid", UserFilter: "(objectClass=person)"}
	if f := s.UserFilterFor(`a*b(c)\d` + "\x00"); f != `(&(objectClass=person)(uid=a\2ab\28c\29\5cd\00))` {
		t.Fatalf("filter %s", f)
	}
}
