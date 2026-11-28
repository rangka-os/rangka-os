package sso

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"net/mail"
	"net/url"
	"strings"
	"time"

	"github.com/crewjam/saml"
	dsig "github.com/russellhaering/goxmldsig"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// The organisation's SP endpoints (contract 0096 §2). base is the kernel's issuer.
func EntityID(base, org string) string {
	return trim(base) + "/auth/saml/" + url.PathEscape(org) + "/metadata"
}
func ACSURL(base, org string) string {
	return trim(base) + "/auth/saml/" + url.PathEscape(org) + "/acs"
}
func LoginURL(base, org string) string {
	return trim(base) + "/auth/saml/" + url.PathEscape(org) + "/login"
}
func SCIMURL(base string) string { return trim(base) + "/scim/v2" }

func trim(base string) string { return strings.TrimSuffix(base, "/") }

// Issuer is the rk_identities issuer of a SAML identity (contract 0096 §3.1): the organisation and the provider's
// entityID, so a link made through one organisation or one provider is never found through another.
func Issuer(org, idpEntityID string) string { return "saml:" + org + ":" + idpEntityID }

// ServiceProvider builds the organisation's SP for one request at now. replay may be nil (metadata, start).
func (s *Settings) ServiceProvider(base string, now time.Time, replay saml.AssertionReplayCache) (*saml.ServiceProvider, error) {
	key, cert, err := s.spKey()
	if err != nil {
		return nil, err
	}
	acs, err := url.Parse(ACSURL(base, s.Org))
	if err != nil {
		return nil, err
	}
	md, err := url.Parse(EntityID(base, s.Org))
	if err != nil {
		return nil, err
	}
	sp := &saml.ServiceProvider{
		EntityID:                         md.String(),
		Key:                              key,
		Certificate:                      cert,
		MetadataURL:                      *md,
		AcsURL:                           *acs,
		IDPMetadata:                      s.idpMetadata(),
		AuthnNameIDFormat:                saml.UnspecifiedNameIDFormat,
		SignatureMethod:                  dsig.RSASHA256SignatureMethod,
		AssertionConsumerServiceBindings: []string{saml.HTTPPostBinding},
		Clock:                            dsig.NewFakeClockAt(now),
		RejectSHA1Signatures:             true,
		// an AES-CBC EncryptedAssertion is decrypted only inside a Response the IdP signed (padding oracles); GCM is
		// authenticated and always accepted
		RequireSignedResponseForCBC: true,
		ReplayCache:                 replay,
		AllowIDPInitiated:           false,
	}
	return sp, nil
}

// idpMetadata is the provider as the settings describe it: entityID, the HTTP-Redirect SSO location and the
// signing certificates. Nothing else of the provider's metadata is trusted.
func (s *Settings) idpMetadata() *saml.EntityDescriptor {
	var kds []saml.KeyDescriptor
	for _, c := range s.IDPCerts {
		pc, err := ParseCert(c)
		if err != nil {
			continue
		}
		kds = append(kds, saml.KeyDescriptor{Use: "signing", KeyInfo: saml.KeyInfo{X509Data: saml.X509Data{
			X509Certificates: []saml.X509Certificate{{Data: base64.StdEncoding.EncodeToString(pc.Raw)}}}}})
	}
	return &saml.EntityDescriptor{EntityID: s.IDPEntityID, IDPSSODescriptors: []saml.IDPSSODescriptor{{
		SSODescriptor: saml.SSODescriptor{RoleDescriptor: saml.RoleDescriptor{
			ProtocolSupportEnumeration: "urn:oasis:names:tc:SAML:2.0:protocol", KeyDescriptors: kds}},
		SingleSignOnServices: []saml.Endpoint{{Binding: saml.HTTPRedirectBinding, Location: s.IDPSSOURL}},
	}}}
}

// Metadata is the organisation's SP metadata XML.
func (s *Settings) Metadata(base string, now time.Time) ([]byte, error) {
	sp, err := s.ServiceProvider(base, now, nil)
	if err != nil {
		return nil, err
	}
	b, err := xml.MarshalIndent(sp.Metadata(), "", "  ")
	if err != nil {
		return nil, err
	}
	return append([]byte(xml.Header), b...), nil
}

// AuthnRequest makes a signed HTTP-Redirect AuthnRequest and returns its ID and the URL to send the browser to.
func (s *Settings) AuthnRequest(base string, now time.Time, relayState string) (id string, to *url.URL, err error) {
	sp, err := s.ServiceProvider(base, now, nil)
	if err != nil {
		return "", nil, err
	}
	req, err := sp.MakeAuthenticationRequest(s.IDPSSOURL, saml.HTTPRedirectBinding, saml.HTTPPostBinding)
	if err != nil {
		return "", nil, err
	}
	to, err = req.Redirect(relayState, sp)
	if err != nil {
		return "", nil, err
	}
	return req.ID, to, nil
}

// Identity is what the kernel reads from a verified assertion.
type Identity struct {
	NameID, NameIDFormat string
	Email, Name          string
	Groups               []string
	AssertionID          string
	SessionNotOnOrAfter  *time.Time
}

// ErrInvalid is a refused SAML response. Reason is safe for the operator's log: it names the failed check and never
// carries a value from the message.
type ErrInvalid struct{ Reason string }

func (e *ErrInvalid) Error() string { return "sso: " + e.Reason }

// MaxResponse bounds the decoded SAMLResponse.
const MaxResponse = 1 << 20

// ParseResponse decodes the base64 SAMLResponse of an HTTP-POST to the organisation's ACS and validates it for
// requestID (contract 0096 §2.2 step 2–5): signature over what is read, issuer, destination, recipient, audience,
// InResponseTo, time, status, optional decryption and the replay cache.
func (s *Settings) ParseResponse(base string, now time.Time, samlResponse, requestID string, replay saml.AssertionReplayCache) (*Identity, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(samlResponse), ""))
	if err != nil || len(raw) == 0 {
		return nil, &ErrInvalid{"SAMLResponse is not base64"}
	}
	if len(raw) > MaxResponse {
		return nil, &ErrInvalid{"SAMLResponse too large"}
	}
	if bytes.Contains(raw, []byte("<!DOCTYPE")) || bytes.Contains(raw, []byte("<!ENTITY")) {
		return nil, &ErrInvalid{"DTD in SAMLResponse"}
	}
	sp, err := s.ServiceProvider(base, now, replay)
	if err != nil {
		return nil, err
	}
	a, err := sp.ParseXMLResponse(raw, []string{requestID}, sp.AcsURL)
	if err != nil {
		return nil, &ErrInvalid{Reason(err)}
	}
	return s.extract(a)
}

// Reason names the check a crewjam/saml error failed, without its text (which may quote the message).
func Reason(err error) string {
	var ire *saml.InvalidResponseError
	if errors.As(err, &ire) && ire.PrivateErr != nil {
		err = ire.PrivateErr
	}
	var bs saml.ErrBadStatus
	if errors.As(err, &bs) {
		return "provider status is not Success"
	}
	for _, c := range []struct {
		e error
		r string
	}{
		{saml.ErrAssertionReplayed, "assertion already used (replay)"},
		{saml.ErrInvalidSignature, "signature missing or invalid"},
		{saml.ErrUntrustedCertificate, "signed by an untrusted certificate"},
		{saml.ErrCertificateNotValidNow, "signing certificate expired or not yet valid"},
		{saml.ErrAudienceMismatch, "audience does not match"},
		{saml.ErrDestinationMismatch, "destination or recipient does not match"},
		{saml.ErrRequestIDMismatch, "InResponseTo does not match the request"},
		{saml.ErrIssuerMismatch, "issuer does not match"},
		{saml.ErrExpired, "expired"},
		{saml.ErrNotYetValid, "not yet valid"},
		{saml.ErrDecryptionFailed, "cannot decrypt"},
		{saml.ErrUnsupported, "unsupported algorithm or construct"},
		{saml.ErrMissingElement, "required element missing"},
		{saml.ErrMalformedMessage, "malformed message"},
	} {
		if errors.Is(err, c.e) {
			return c.r
		}
	}
	return "response refused"
}

// extract reads the NameID and the mapped attributes.
func (s *Settings) extract(a *saml.Assertion) (*Identity, error) {
	if a.Subject == nil || a.Subject.NameID == nil || strings.TrimSpace(a.Subject.NameID.Value) == "" {
		return nil, &ErrInvalid{"no NameID"}
	}
	id := &Identity{NameID: strings.TrimSpace(a.Subject.NameID.Value), NameIDFormat: a.Subject.NameID.Format, AssertionID: a.ID}
	if id.NameIDFormat == string(saml.TransientNameIDFormat) {
		return nil, &ErrInvalid{"transient NameID cannot identify a person"}
	}
	for _, st := range a.AuthnStatements {
		if st.SessionNotOnOrAfter != nil && (id.SessionNotOnOrAfter == nil || st.SessionNotOnOrAfter.Before(*id.SessionNotOnOrAfter)) {
			t := *st.SessionNotOnOrAfter
			id.SessionNotOnOrAfter = &t
		}
	}
	attr := func(names ...string) []string {
		for _, n := range names {
			if n == "" {
				continue
			}
			for _, st := range a.AttributeStatements {
				for _, at := range st.Attributes {
					if strings.EqualFold(at.Name, n) || (at.FriendlyName != "" && strings.EqualFold(at.FriendlyName, n)) {
						var vals []string
						for _, v := range at.Values {
							if t := strings.TrimSpace(v.Value); t != "" {
								vals = append(vals, t)
							}
						}
						return vals
					}
				}
			}
		}
		return nil
	}
	first := func(v []string) string {
		if len(v) > 0 {
			return v[0]
		}
		return ""
	}
	if s.AttrEmail != "" {
		id.Email = first(attr(s.AttrEmail))
	} else if looksEmail(id.NameID) {
		id.Email = id.NameID
	} else {
		id.Email = first(attr("email", "mail", "emailaddress", "http://schemas.xmlsoap.org/ws/2005/05/identity/claims/emailaddress", "urn:oid:0.9.2342.19200300.100.1.3"))
	}
	id.Email = strings.ToLower(strings.TrimSpace(id.Email))
	if !looksEmail(id.Email) {
		id.Email = ""
	}
	names := []string{s.AttrName}
	if s.AttrName == "" {
		names = []string{"displayName", "name", "http://schemas.microsoft.com/identity/claims/displayname", "cn"}
	}
	id.Name = first(attr(names...))
	if s.AttrGroups != "" {
		id.Groups = attr(s.AttrGroups)
	}
	return id, nil
}

func looksEmail(v string) bool {
	a, err := mail.ParseAddress(v)
	return err == nil && strings.EqualFold(a.Address, v) && strings.Contains(v, "@")
}

// RoleFor is the role the first role_map entry whose group the person is in gives; "" when none matches.
func (s *Settings) RoleFor(groups []string) string {
	for _, rr := range s.RoleMap {
		for _, g := range groups {
			if g == rr.Group {
				return rr.Role
			}
		}
	}
	return ""
}

// DomainOK reports whether email's domain is one of the settings' domains (none configured: false).
func (s *Settings) DomainOK(email string) bool {
	at := strings.LastIndexByte(email, '@')
	if at < 0 {
		return false
	}
	d := strings.ToLower(email[at+1:])
	for _, x := range s.Domains {
		if d == x {
			return true
		}
	}
	return false
}

// ButtonLabel is the sign-in button text after "Masuk dengan ": the owner's label, else "SSO". The organisation's
// name is never part of the default, because /auth/providers answers anyone who guesses an organisation id
// (contract 0096 §7).
func (s *Settings) ButtonLabel() string {
	if s.Label != "" {
		return s.Label
	}
	return "SSO"
}

// ReplayCache is the assertion ID cache of one organisation (rk_saml_assertions): an ID is accepted once until it
// expires.
type ReplayCache struct {
	Ctx context.Context
	Q   pg.Querier
	Org string
	Now time.Time
}

// Consume records id until exp; saml.ErrAssertionReplayed when the organisation already accepted it.
func (c *ReplayCache) Consume(id string, exp time.Time) error {
	if _, err := c.Q.Query(c.Ctx, "delete from rk_saml_assertions where expires_at < $1", c.Now); err != nil {
		return err
	}
	if !exp.After(c.Now) {
		exp = c.Now.Add(10 * time.Minute)
	}
	res, err := c.Q.Query(c.Ctx, `insert into rk_saml_assertions (org_id, assertion_id, expires_at) values ($1, $2, $3)
		on conflict (org_id, assertion_id) do nothing returning 1`, c.Org, id, exp)
	if err != nil {
		return err
	}
	if len(res.Rows) == 0 {
		return saml.ErrAssertionReplayed
	}
	return nil
}

// sanity: the cache satisfies the library's interface.
var _ saml.AssertionReplayCache = (*ReplayCache)(nil)

// String is for logs.
func (id *Identity) String() string { return fmt.Sprintf("nameid format %q", id.NameIDFormat) }
