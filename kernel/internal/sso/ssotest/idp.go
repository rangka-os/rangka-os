// Package ssotest is a test identity provider for contract 0096: it makes SAML Responses, signs the Assertion, the
// Response or both with its own key, encrypts assertions, and builds the known signature-wrapping shapes. Tests
// only.
package ssotest

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"html"
	"math/big"
	"strings"
	"time"

	"github.com/beevik/etree"
	"github.com/crewjam/saml/xmlenc"
	dsig "github.com/russellhaering/goxmldsig"
)

// IdP is a provider with an RSA key and a self-signed certificate valid around now.
type IdP struct {
	EntityID string
	SSOURL   string
	Key      *rsa.PrivateKey
	Cert     *x509.Certificate
	CertPEM  string
}

// New makes a provider whose certificate is valid from a day before now for a year.
func New(entityID string, now time.Time) *IdP {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(now.UnixNano()), Subject: pkix.Name{CommonName: "test idp"},
		NotBefore: now.Add(-24 * time.Hour), NotAfter: now.AddDate(1, 0, 0), KeyUsage: x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		panic(err)
	}
	c, _ := x509.ParseCertificate(der)
	return &IdP{EntityID: entityID, SSOURL: "https://idp.example/sso", Key: k, Cert: c,
		CertPEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))}
}

// Opts describes one Response. Zero values take the defaults Response fills in.
type Opts struct {
	ResponseID, AssertionID string
	Issuer                  string // both Response and Assertion; default the provider's entityID
	Destination             string // Response Destination
	Recipient               string // SubjectConfirmationData Recipient; default Destination
	Audience                string
	InResponseTo            string
	NameID, NameIDFormat    string
	Attrs                   map[string][]string
	IssueInstant            time.Time
	NotOnOrAfter            time.Time // Conditions and SubjectConfirmationData; default IssueInstant + 5 minutes
	SessionNotOnOrAfter     time.Time
	Status                  string
	NoResponseIssuer        bool
}

func (o *Opts) defaults(i *IdP) {
	if o.ResponseID == "" {
		o.ResponseID = "_r" + randHex()
	}
	if o.AssertionID == "" {
		o.AssertionID = "_a" + randHex()
	}
	if o.Issuer == "" {
		o.Issuer = i.EntityID
	}
	if o.Recipient == "" {
		o.Recipient = o.Destination
	}
	if o.NameIDFormat == "" {
		o.NameIDFormat = "urn:oasis:names:tc:SAML:1.1:nameid-format:emailAddress"
	}
	if o.NotOnOrAfter.IsZero() {
		o.NotOnOrAfter = o.IssueInstant.Add(5 * time.Minute)
	}
	if o.Status == "" {
		o.Status = "urn:oasis:names:tc:SAML:2.0:status:Success"
	}
}

func randHex() string {
	b := make([]byte, 16)
	rand.Read(b)
	return fmt.Sprintf("%x", b)
}

func ts(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05Z") }

// AssertionXML is the Assertion element alone (unsigned).
func (i *IdP) AssertionXML(o Opts) string {
	o.defaults(i)
	var attrs strings.Builder
	for name, vals := range o.Attrs {
		attrs.WriteString(`<saml:Attribute Name="` + html.EscapeString(name) + `">`)
		for _, v := range vals {
			attrs.WriteString(`<saml:AttributeValue>` + html.EscapeString(v) + `</saml:AttributeValue>`)
		}
		attrs.WriteString(`</saml:Attribute>`)
	}
	attrStmt := ""
	if attrs.Len() > 0 {
		attrStmt = `<saml:AttributeStatement>` + attrs.String() + `</saml:AttributeStatement>`
	}
	session := ""
	if !o.SessionNotOnOrAfter.IsZero() {
		session = ` SessionNotOnOrAfter="` + ts(o.SessionNotOnOrAfter) + `"`
	}
	irt := ""
	if o.InResponseTo != "" {
		irt = ` InResponseTo="` + html.EscapeString(o.InResponseTo) + `"`
	}
	return `<saml:Assertion xmlns:saml="urn:oasis:names:tc:SAML:2.0:assertion" ID="` + o.AssertionID + `" IssueInstant="` + ts(o.IssueInstant) + `" Version="2.0">` +
		`<saml:Issuer>` + html.EscapeString(o.Issuer) + `</saml:Issuer>` +
		`<saml:Subject><saml:NameID Format="` + o.NameIDFormat + `">` + html.EscapeString(o.NameID) + `</saml:NameID>` +
		`<saml:SubjectConfirmation Method="urn:oasis:names:tc:SAML:2.0:cm:bearer"><saml:SubjectConfirmationData` + irt +
		` NotOnOrAfter="` + ts(o.NotOnOrAfter) + `" Recipient="` + html.EscapeString(o.Recipient) + `"/></saml:SubjectConfirmation></saml:Subject>` +
		`<saml:Conditions NotBefore="` + ts(o.IssueInstant.Add(-time.Minute)) + `" NotOnOrAfter="` + ts(o.NotOnOrAfter) + `">` +
		`<saml:AudienceRestriction><saml:Audience>` + html.EscapeString(o.Audience) + `</saml:Audience></saml:AudienceRestriction></saml:Conditions>` +
		`<saml:AuthnStatement AuthnInstant="` + ts(o.IssueInstant) + `" SessionIndex="_s1"` + session + `><saml:AuthnContext><saml:AuthnContextClassRef>urn:oasis:names:tc:SAML:2.0:ac:classes:PasswordProtectedTransport</saml:AuthnContextClassRef></saml:AuthnContext></saml:AuthnStatement>` +
		attrStmt + `</saml:Assertion>`
}

// ResponseXML wraps body (one or more assertion elements, signed or not) in a Response.
func (i *IdP) ResponseXML(o Opts, body string) string {
	o.defaults(i)
	irt, dest, iss := "", "", ""
	if o.InResponseTo != "" {
		irt = ` InResponseTo="` + html.EscapeString(o.InResponseTo) + `"`
	}
	if o.Destination != "" {
		dest = ` Destination="` + html.EscapeString(o.Destination) + `"`
	}
	if !o.NoResponseIssuer {
		iss = `<saml:Issuer>` + html.EscapeString(o.Issuer) + `</saml:Issuer>`
	}
	return `<samlp:Response xmlns:samlp="urn:oasis:names:tc:SAML:2.0:protocol" xmlns:saml="urn:oasis:names:tc:SAML:2.0:assertion" ID="` + o.ResponseID + `" Version="2.0" IssueInstant="` + ts(o.IssueInstant) + `"` + dest + irt + `>` +
		iss + `<samlp:Status><samlp:StatusCode Value="` + o.Status + `"/></samlp:Status>` + body + `</samlp:Response>`
}

func (i *IdP) signer() *dsig.SigningContext {
	ctx := dsig.NewDefaultSigningContext(dsig.TLSCertKeyStore(tls.Certificate{Certificate: [][]byte{i.Cert.Raw}, PrivateKey: i.Key}))
	ctx.Canonicalizer = dsig.MakeC14N10ExclusiveCanonicalizerWithPrefixList("")
	if err := ctx.SetSignatureMethod(dsig.RSASHA256SignatureMethod); err != nil {
		panic(err)
	}
	return ctx
}

// SignElement signs the root element of x (enveloped) and puts the Signature right after its Issuer, as the SAML
// schema orders it.
func (i *IdP) SignElement(x string) string {
	doc := etree.NewDocument()
	if err := doc.ReadFromString(x); err != nil {
		panic(err)
	}
	signed, err := i.signer().SignEnveloped(doc.Root())
	if err != nil {
		panic(err)
	}
	var sig etree.Token
	rest := []etree.Token{}
	for _, c := range signed.Child {
		if el, ok := c.(*etree.Element); ok && el.Tag == "Signature" {
			sig = c
			continue
		}
		rest = append(rest, c)
	}
	ordered := []etree.Token{}
	for _, c := range rest {
		ordered = append(ordered, c)
		if el, ok := c.(*etree.Element); ok && el.Tag == "Issuer" && sig != nil {
			ordered = append(ordered, sig)
			sig = nil
		}
	}
	if sig != nil {
		ordered = append([]etree.Token{sig}, ordered...)
	}
	signed.Child = ordered
	out := etree.NewDocument()
	out.SetRoot(signed)
	s, err := out.WriteToString()
	if err != nil {
		panic(err)
	}
	return s
}

// SignedAssertionResponse is the usual shape: a Response (unsigned) carrying one signed Assertion.
func (i *IdP) SignedAssertionResponse(o Opts) string {
	return i.ResponseXML(o, i.SignElement(i.AssertionXML(o)))
}

// SignedResponse is a signed Response carrying an unsigned Assertion.
func (i *IdP) SignedResponse(o Opts) string {
	return i.SignElement(i.ResponseXML(o, i.AssertionXML(o)))
}

// EncryptedResponse is a Response carrying the signed Assertion encrypted to spCert (RSA-OAEP, AES-256-GCM).
func (i *IdP) EncryptedResponse(o Opts, spCert *x509.Certificate) string {
	return i.EncryptedResponseWith(o, spCert, false)
}

// EncryptedResponseWith is EncryptedResponse with AES-256-CBC instead of GCM when cbc is set.
func (i *IdP) EncryptedResponseWith(o Opts, spCert *x509.Certificate, cbc bool) string {
	plain := i.SignElement(i.AssertionXML(o))
	enc := xmlenc.OAEP()
	enc.BlockCipher = xmlenc.AES256GCM
	if cbc {
		enc.BlockCipher = xmlenc.AES256CBC
	}
	el, err := enc.Encrypt(spCert, []byte(plain), nil)
	if err != nil {
		panic(err)
	}
	doc := etree.NewDocument()
	doc.SetRoot(el)
	b, _ := doc.WriteToString()
	return i.ResponseXML(o, `<saml:EncryptedAssertion>`+b+`</saml:EncryptedAssertion>`)
}

// Encode is the SAMLResponse form value.
func Encode(x string) string { return base64.StdEncoding.EncodeToString([]byte(x)) }

// Wrapping attacks (XSW): each takes a validly signed Assertion for the victim and an evil unsigned one, and
// returns a Response the SP must refuse or read only the signed one from.

// WrapEvilFirst puts the evil Assertion before the signed one in an unsigned Response.
func (i *IdP) WrapEvilFirst(o Opts, signedAssertion, evilAssertion string) string {
	return i.ResponseXML(o, evilAssertion+signedAssertion)
}

// WrapEvilAfter puts the evil Assertion after the signed one.
func (i *IdP) WrapEvilAfter(o Opts, signedAssertion, evilAssertion string) string {
	return i.ResponseXML(o, signedAssertion+evilAssertion)
}

// WrapInExtensions hides the signed Assertion in samlp:Extensions and leaves the evil one as the Response's
// Assertion.
func (i *IdP) WrapInExtensions(o Opts, signedAssertion, evilAssertion string) string {
	return i.ResponseXML(o, `<samlp:Extensions>`+signedAssertion+`</samlp:Extensions>`+evilAssertion)
}

// WrapSameID gives the evil Assertion the signed one's ID and moves the signed one inside the evil one's Signature
// Object, the classic XSW shape that fools ID-based reference lookups.
func (i *IdP) WrapSameID(o Opts, signedAssertion, evilAssertion string) string {
	sdoc := etree.NewDocument()
	if err := sdoc.ReadFromString(signedAssertion); err != nil {
		panic(err)
	}
	id := sdoc.Root().SelectAttrValue("ID", "")
	sig := sdoc.Root().SelectElement("Signature")
	edoc := etree.NewDocument()
	if err := edoc.ReadFromString(evilAssertion); err != nil {
		panic(err)
	}
	evil := edoc.Root()
	evil.CreateAttr("ID", id)
	if sig != nil {
		sc := sig.Copy()
		obj := sc.CreateElement("ds:Object")
		orig := sdoc.Root().Copy()
		orig.RemoveChild(orig.SelectElement("Signature"))
		obj.AddChild(orig)
		pos := 0
		for idx, c := range evil.Child {
			if el, ok := c.(*etree.Element); ok && el.Tag == "Issuer" {
				pos = idx + 1
			}
		}
		evil.InsertChildAt(pos, sc)
	}
	b, _ := edoc.WriteToString()
	return i.ResponseXML(o, b)
}

// ReSignedResponseForged takes a signed Response and replaces its NameID text, keeping the signature: the digest
// no longer matches.
func ReSignedResponseForged(signedResponse, from, to string) string {
	return strings.Replace(signedResponse, ">"+from+"<", ">"+to+"<", 1)
}

// CommentInNameID inserts an XML comment into a NameID (the 2018 comment-truncation class): canonicalization drops
// the comment, so a parser that reads only the first text node would see a shorter name.
func CommentInNameID(x, nameID string, at int) string {
	return strings.Replace(x, ">"+nameID+"<", ">"+nameID[:at]+"<!---->"+nameID[at:]+"<", 1)
}

// Bytes is for callers that want the raw buffer.
func Bytes(x string) *bytes.Buffer { return bytes.NewBufferString(x) }
