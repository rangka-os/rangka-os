package sso

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewjam/saml"

	"github.com/rangka-os/rangka-os/kernel/internal/sso/ssotest"
)

const base = "https://kernel.example"

var now = time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)

type memReplay struct {
	mu   sync.Mutex
	seen map[string]bool
}

func (m *memReplay) Consume(id string, _ time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.seen == nil {
		m.seen = map[string]bool{}
	}
	if m.seen[id] {
		return saml.ErrAssertionReplayed
	}
	m.seen[id] = true
	return nil
}

func setup(t *testing.T) (*Settings, *ssotest.IdP, ssotest.Opts) {
	t.Helper()
	idp := ssotest.New("https://idp.example/entity", now)
	k, c, err := NewSPKey("kopi-senja", now)
	if err != nil {
		t.Fatal(err)
	}
	s := &Settings{Org: "kopi-senja", Enabled: true, IDPEntityID: idp.EntityID, IDPSSOURL: idp.SSOURL, IDPCerts: []string{idp.CertPEM},
		SPKeyPEM: k, SPCertPEM: c, AttrGroups: "groups", Domains: []string{"corp.example"}}
	o := ssotest.Opts{Destination: ACSURL(base, "kopi-senja"), Audience: EntityID(base, "kopi-senja"), InResponseTo: "id-req1",
		NameID: "sari@corp.example", IssueInstant: now.Add(-10 * time.Second), Attrs: map[string][]string{"groups": {"kasir", "staf"}, "displayName": {"Sari"}}}
	return s, idp, o
}

func parse(s *Settings, x string, r saml.AssertionReplayCache) (*Identity, error) {
	return s.ParseResponse(base, now, ssotest.Encode(x), "id-req1", r)
}

func wantInvalid(t *testing.T, name string, id *Identity, err error) {
	t.Helper()
	var ie *ErrInvalid
	if !errors.As(err, &ie) {
		t.Fatalf("%s: accepted (%v, %v)", name, id, err)
	}
}

func TestParseResponseAccepts(t *testing.T) {
	s, idp, o := setup(t)
	spCert, _ := ParseCert(s.SPCertPEM)
	for name, x := range map[string]string{
		"signed assertion": idp.SignedAssertionResponse(o),
		"signed response":  idp.SignedResponse(o),
		"encrypted":        idp.EncryptedResponse(o, spCert),
	} {
		id, err := parse(s, x, nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if id.NameID != "sari@corp.example" || id.Email != "sari@corp.example" || id.Name != "Sari" || strings.Join(id.Groups, ",") != "kasir,staf" {
			t.Fatalf("%s: identity %+v", name, id)
		}
	}
}

func TestParseResponseRefuses(t *testing.T) {
	s, idp, o := setup(t)
	other := ssotest.New(idp.EntityID, now) // same entityID, a key the settings do not trust
	mod := func(f func(*ssotest.Opts)) ssotest.Opts { c := o; f(&c); return c }
	unsigned := idp.ResponseXML(o, idp.AssertionXML(o))
	cases := map[string]string{
		"unsigned":              unsigned,
		"untrusted key":         other.SignedAssertionResponse(o),
		"wrong audience":        idp.SignedAssertionResponse(mod(func(c *ssotest.Opts) { c.Audience = EntityID(base, "toko-lain") })),
		"wrong recipient":       idp.SignedAssertionResponse(mod(func(c *ssotest.Opts) { c.Recipient = ACSURL(base, "toko-lain") })),
		"wrong destination":     idp.SignedResponse(mod(func(c *ssotest.Opts) { c.Destination = ACSURL(base, "toko-lain") })),
		"wrong InResponseTo":    idp.SignedAssertionResponse(mod(func(c *ssotest.Opts) { c.InResponseTo = "id-other" })),
		"no InResponseTo (idp)": idp.SignedAssertionResponse(mod(func(c *ssotest.Opts) { c.InResponseTo = "" })),
		"expired":               idp.SignedAssertionResponse(mod(func(c *ssotest.Opts) { c.IssueInstant = now.Add(-time.Hour) })),
		"from the future":       idp.SignedAssertionResponse(mod(func(c *ssotest.Opts) { c.IssueInstant = now.Add(time.Hour) })),
		"wrong issuer":          idp.SignedAssertionResponse(mod(func(c *ssotest.Opts) { c.Issuer = "https://evil.example" })),
		"status failure":        idp.SignedResponse(mod(func(c *ssotest.Opts) { c.Status = "urn:oasis:names:tc:SAML:2.0:status:Requester" })),
		"transient NameID":      idp.SignedAssertionResponse(mod(func(c *ssotest.Opts) { c.NameIDFormat = "urn:oasis:names:tc:SAML:2.0:nameid-format:transient" })),
		"forged after signing":  ssotest.ReSignedResponseForged(idp.SignedResponse(o), "sari@corp.example", "owner@corp.example"),
		"not base64":            "",
	}
	for name, x := range cases {
		var id *Identity
		var err error
		if name == "not base64" {
			id, err = s.ParseResponse(base, now, "%%%", "id-req1", nil)
		} else {
			id, err = parse(s, x, nil)
		}
		wantInvalid(t, name, id, err)
	}
}

// Signature wrapping: whatever the shape, either the message is refused or the only identity read is the signed
// one (never the evil assertion's).
func TestParseResponseWrapping(t *testing.T) {
	s, idp, o := setup(t)
	evilOpts := o
	evilOpts.NameID, evilOpts.AssertionID = "owner@corp.example", "_evil"
	evil := idp.AssertionXML(evilOpts)
	signed := idp.SignElement(idp.AssertionXML(o))
	for name, x := range map[string]string{
		"evil first":     idp.WrapEvilFirst(o, signed, evil),
		"evil after":     idp.WrapEvilAfter(o, signed, evil),
		"in extensions":  idp.WrapInExtensions(o, signed, evil),
		"same ID object": idp.WrapSameID(o, signed, evil),
		// a signed Response whose signature covers the Response, with an evil Assertion pushed in front
		"signed response plus evil": strings.Replace(idp.SignedResponse(o), "<samlp:Status>", evil+"<samlp:Status>", 1),
	} {
		id, err := parse(s, x, nil)
		if err == nil && id.NameID != "sari@corp.example" {
			t.Fatalf("%s: read the evil assertion: %+v", name, id)
		}
		if err == nil {
			t.Fatalf("%s: accepted a wrapped response", name)
		}
	}
}

// A comment inside the NameID is dropped by canonicalisation; the SP reads the whole signed value, never the text
// before the comment.
func TestParseResponseCommentTruncation(t *testing.T) {
	s, idp, o := setup(t)
	o.NameID = "owner@corp.example.evil.test"
	x := ssotest.CommentInNameID(idp.SignedAssertionResponse(o), o.NameID, len("owner@corp.example"))
	id, err := parse(s, x, nil)
	if err == nil && id.NameID != o.NameID {
		t.Fatalf("truncated NameID read: %q", id.NameID)
	}
}

func TestParseResponseReplay(t *testing.T) {
	s, idp, o := setup(t)
	r := &memReplay{}
	x := idp.SignedAssertionResponse(o)
	if _, err := parse(s, x, r); err != nil {
		t.Fatal(err)
	}
	id, err := parse(s, x, r)
	wantInvalid(t, "replay", id, err)
	if !strings.Contains(err.Error(), "replay") {
		t.Fatalf("reason: %v", err)
	}
}

func TestReasonNeverQuotesTheMessage(t *testing.T) {
	s, idp, o := setup(t)
	o.Audience = "https://secret-audience.example"
	_, err := parse(s, idp.SignedAssertionResponse(o), nil)
	if err == nil || strings.Contains(err.Error(), "secret-audience") || strings.Contains(err.Error(), "sari") {
		t.Fatalf("reason: %v", err)
	}
}

func TestAuthnRequestAndMetadata(t *testing.T) {
	s, _, _ := setup(t)
	id, to, err := s.AuthnRequest(base, now, "relay123")
	if err != nil {
		t.Fatal(err)
	}
	q := to.Query()
	if !strings.HasPrefix(to.String(), "https://idp.example/sso?") || q.Get("SAMLRequest") == "" || q.Get("RelayState") != "relay123" ||
		q.Get("Signature") == "" || !strings.Contains(q.Get("SigAlg"), "rsa-sha256") || !strings.HasPrefix(id, "id-") {
		t.Fatalf("redirect %s", to)
	}
	md, err := s.Metadata(base, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{EntityID(base, "kopi-senja"), ACSURL(base, "kopi-senja"), "HTTP-POST", "X509Certificate"} {
		if !strings.Contains(string(md), want) {
			t.Fatalf("metadata lacks %q:\n%s", want, md)
		}
	}
	if strings.Contains(string(md), "HTTP-Artifact") {
		t.Fatal("metadata advertises the artifact binding")
	}
}

func TestNormalize(t *testing.T) {
	roles := func(r string) bool { return r == "kasir" || r == "owner" || r == "sales_rep" }
	s, idp, _ := setup(t)
	s.Domains = []string{" Corp.Example "}
	s.RoleMap = []RoleRule{{"admins", "sales_rep"}, {"", ""}}
	if err := s.Normalize(roles); err != nil {
		t.Fatal(err)
	}
	if s.Domains[0] != "corp.example" || len(s.RoleMap) != 1 || !strings.HasPrefix(s.IDPCerts[0], "-----BEGIN CERTIFICATE") {
		t.Fatalf("normalized %+v", s)
	}
	bad := map[string]func(*Settings){
		"owner role":       func(x *Settings) { x.RoleMap = []RoleRule{{"g", "owner"}} },
		"unknown role":     func(x *Settings) { x.JIT, x.JITRole = true, "nope" },
		"jit no domains":   func(x *Settings) { x.JIT, x.JITRole, x.Domains = true, "kasir", nil },
		"http sso":         func(x *Settings) { x.IDPSSOURL = "http://idp.example/sso" },
		"bad cert":         func(x *Settings) { x.IDPCerts = []string{"nonsense"} },
		"enabled no certs": func(x *Settings) { x.IDPCerts = nil },
		"required off":     func(x *Settings) { x.Enabled, x.SSORequired = false, true },
		"bad domain":       func(x *Settings) { x.Domains = []string{"not a domain"} },
	}
	for name, f := range bad {
		x := &Settings{Org: "o", Enabled: true, IDPEntityID: "e", IDPSSOURL: idp.SSOURL, IDPCerts: []string{idp.CertPEM}}
		f(x)
		var fe *FieldError
		if err := x.Normalize(roles); !errors.As(err, &fe) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func TestParseMetadata(t *testing.T) {
	idp := ssotest.New("https://idp.example/entity", now)
	der := strings.Join(strings.Split(strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(idp.CertPEM), "-----BEGIN CERTIFICATE-----"), "-----END CERTIFICATE-----")), "\n"), "")
	md := `<?xml version="1.0"?><md:EntityDescriptor xmlns:md="urn:oasis:names:tc:SAML:2.0:metadata" entityID="https://idp.example/entity">
<md:IDPSSODescriptor protocolSupportEnumeration="urn:oasis:names:tc:SAML:2.0:protocol">
<md:KeyDescriptor use="signing"><ds:KeyInfo xmlns:ds="http://www.w3.org/2000/09/xmldsig#"><ds:X509Data><ds:X509Certificate>` + der + `</ds:X509Certificate></ds:X509Data></ds:KeyInfo></md:KeyDescriptor>
<md:SingleSignOnService Binding="urn:oasis:names:tc:SAML:2.0:bindings:HTTP-POST" Location="https://idp.example/post"/>
<md:SingleSignOnService Binding="urn:oasis:names:tc:SAML:2.0:bindings:HTTP-Redirect" Location="https://idp.example/redirect"/>
</md:IDPSSODescriptor></md:EntityDescriptor>`
	info, err := ParseMetadata([]byte(md))
	if err != nil {
		t.Fatal(err)
	}
	if info.EntityID != "https://idp.example/entity" || info.SSOURL != "https://idp.example/redirect" || len(info.Certs) != 1 {
		t.Fatalf("info %+v", info)
	}
	wrapped := `<md:EntitiesDescriptor xmlns:md="urn:oasis:names:tc:SAML:2.0:metadata">` + strings.TrimPrefix(md, `<?xml version="1.0"?>`) + `</md:EntitiesDescriptor>`
	if info, err := ParseMetadata([]byte(wrapped)); err != nil || info.EntityID != "https://idp.example/entity" {
		t.Fatalf("one entity in an aggregate: %v %v", info, err)
	}
	for name, x := range map[string]string{
		"two entities": `<md:EntitiesDescriptor xmlns:md="urn:oasis:names:tc:SAML:2.0:metadata">` + strings.TrimPrefix(md, `<?xml version="1.0"?>`) + strings.TrimPrefix(md, `<?xml version="1.0"?>`) + `</md:EntitiesDescriptor>`,
		"dtd":          `<!DOCTYPE x [<!ENTITY e SYSTEM "file:///etc/passwd">]>` + strings.TrimPrefix(md, `<?xml version="1.0"?>`),
		"not saml":     `<html/>`,
		"no redirect":  strings.Replace(md, "HTTP-Redirect", "HTTP-Artifact", 1),
		"not xml":      `{"json": true}`,
	} {
		var me *ErrMetadata
		if _, err := ParseMetadata([]byte(x)); !errors.As(err, &me) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func TestRoleForAndDomain(t *testing.T) {
	s := &Settings{RoleMap: []RoleRule{{"admins", "sales_manager"}, {"kasir", "cashier"}}, Domains: []string{"corp.example"}}
	if s.RoleFor([]string{"kasir", "admins"}) != "sales_manager" || s.RoleFor([]string{"x"}) != "" {
		t.Fatal("role_map order")
	}
	if !s.DomainOK("a@corp.example") || s.DomainOK("a@corp.example.evil") || s.DomainOK("a@sub.corp.example") {
		t.Fatal("domain match")
	}
}

// Fix round 1 (review L2): an AES-CBC EncryptedAssertion is decrypted only inside a signed Response; GCM is fine
// unsigned.
func TestParseResponseCBCNeedsSignedResponse(t *testing.T) {
	s, idp, o := setup(t)
	spCert, _ := ParseCert(s.SPCertPEM)
	id, err := parse(s, idp.EncryptedResponseWith(o, spCert, true), nil)
	wantInvalid(t, "CBC in an unsigned response", id, err)
	if id, err := parse(s, idp.SignElement(idp.EncryptedResponseWith(o, spCert, true)), nil); err != nil || id.NameID != "sari@corp.example" {
		t.Fatalf("CBC in a signed response: %v %v", id, err)
	}
	if _, err := parse(s, idp.EncryptedResponseWith(o, spCert, false), nil); err != nil {
		t.Fatalf("GCM unsigned: %v", err)
	}
}

// Fix round 1 (review I1, probe TestProbeDTD): any DTD in a SAMLResponse is refused, used or not.
func TestParseResponseRefusesDTD(t *testing.T) {
	s, idp, o := setup(t)
	sr := idp.SignedAssertionResponse(o)
	lol := `<!DOCTYPE r [<!ENTITY a "aaaaaaaaaa"><!ENTITY b "&a;&a;&a;&a;&a;&a;&a;&a;&a;&a;">]>`
	for name, x := range map[string]string{
		"entity in NameID": `<!DOCTYPE samlp:Response [<!ENTITY e "sari">]>` + strings.Replace(sr, ">sari@corp.example<", ">&e;@corp.example<", 1),
		"unused laughs":    lol + sr,
		"external entity":  `<!DOCTYPE r [<!ENTITY x SYSTEM "file:///etc/passwd">]>` + strings.Replace(sr, ">sari@corp.example<", ">&x;<", 1),
	} {
		id, err := parse(s, x, nil)
		wantInvalid(t, name, id, err)
	}
}
