package connectors

import (
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// SOAP (contract 0093 §3): request.soap builds the envelope around an XML body template, sets SOAPAction or the SOAP
// 1.2 action parameter, and may add a WS-Security UsernameToken whose password the kernel puts in, never a template.
// The answer is read as an envelope; a Fault fails the call.

// errSOAPBody is a SOAP request the kernel will not send (contract 0093 §3). It reports request_body, as 0083's
// ErrRequestBody does: when both branches have merged, ErrRequestBody replaces it (contract 0093 §8).
var errSOAPBody = errors.New("request_body")

const (
	soap11NS      = "http://schemas.xmlsoap.org/soap/envelope/"
	soap12NS      = "http://www.w3.org/2003/05/soap-envelope"
	wsseNS        = "http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-secext-1.0.xsd"
	wsuNS         = "http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-wssecurity-utility-1.0.xsd"
	wssPassText   = "http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-username-token-profile-1.0#PasswordText"
	wssPassDigest = "http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-username-token-profile-1.0#PasswordDigest"
	wssBase64     = "http://docs.oasis-open.org/wss/2004/01/oasis-200401-wss-soap-message-security-1.0#Base64Binary"
)

// soapNow and soapNonce are the clock and the randomness of a digest token (tests fix them).
var (
	soapNow   = time.Now
	soapNonce = func(b []byte) { rand.Read(b) }
)

var nsPrefix = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)

// xmlEscape escapes a placeholder value for XML text or an attribute (0083 §5; the same escaper as 0083's xmlText).
func xmlEscape(s string) string {
	var b strings.Builder
	xml.EscapeText(&b, []byte(s))
	return strings.ReplaceAll(strings.ReplaceAll(b.String(), `"`, "&#34;"), `'`, "&#39;")
}

// fillXML fills an XML text template: every value is XML-escaped, a placeholder without a value is empty text, a map
// or a list is refused (text has no shape for it).
func fillXML(tmpl string, lookup func(name string, inURL, inQuery bool) (any, bool)) (string, error) {
	var bad error
	out := placeholder.ReplaceAllStringFunc(tmpl, func(s string) string {
		v, ok := lookup(s[1:len(s)-1], false, false)
		if !ok || v == nil {
			return ""
		}
		switch v.(type) {
		case map[string]any, []any:
			if bad == nil {
				bad = fmt.Errorf("%w: %s is a map or a list, not text", errSOAPBody, s)
			}
			return ""
		}
		return xmlEscape(scalarText(v))
	})
	return out, bad
}

// soapRequest is a rendered envelope.
type soapRequest struct {
	body        []byte
	contentType string
	soapAction  string // SOAP 1.1 only ("" for 1.2)
	accept      string
}

// soapCreds is the WS-Security UsernameToken of an action, rendered.
type soapCreds struct {
	username, password, kind string
}

// buildSOAP renders request.soap into an envelope (contract 0093 §3).
func buildSOAP(spec map[string]any, lookup func(name string, inURL, inQuery bool) (any, bool), creds *soapCreds) (*soapRequest, error) {
	version := strings.TrimSpace(fmt.Sprint(orDefaultAny(spec["version"], "1.1")))
	ns, mediaType := soap11NS, "text/xml"
	switch version {
	case "1.1", "1":
	case "1.2":
		ns, mediaType = soap12NS, "application/soap+xml"
	default:
		return nil, fmt.Errorf("%w: soap version %q (use 1.1 or 1.2)", errSOAPBody, version)
	}
	action := ""
	if a, ok := spec["action"].(string); ok {
		v := template(a, false, lookup)
		if v != nil {
			action = fmt.Sprint(v)
		}
	}
	if strings.ContainsAny(action, "\"\r\n") {
		return nil, fmt.Errorf("%w: soap action holds a quote or a line break", errSOAPBody)
	}
	body, err := fillXML(meta.Str(spec, "body"), lookup)
	if err != nil {
		return nil, err
	}
	header, err := fillXML(meta.Str(spec, "header"), lookup)
	if err != nil {
		return nil, err
	}
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="utf-8"?>`)
	b.WriteString(`<soap:Envelope xmlns:soap="` + ns + `"`)
	nss := meta.AsMap(spec["namespaces"])
	keys := make([]string, 0, len(nss))
	for k := range nss {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		low := strings.ToLower(k)
		if !nsPrefix.MatchString(k) || k == "soap" || k == "wsse" || k == "wsu" || strings.HasPrefix(low, "xml") {
			return nil, fmt.Errorf("%w: namespace prefix %q is reserved or malformed", errSOAPBody, k)
		}
		b.WriteString(` xmlns:` + k + `="` + xmlEscape(fmt.Sprint(nss[k])) + `"`)
	}
	b.WriteString(`>`)
	sec := ""
	if creds != nil {
		sec = wsSecurity(creds)
	}
	if sec != "" || strings.TrimSpace(header) != "" {
		b.WriteString(`<soap:Header>` + sec + header + `</soap:Header>`)
	}
	b.WriteString(`<soap:Body>` + body + `</soap:Body></soap:Envelope>`)
	out := &soapRequest{body: []byte(b.String()), accept: mediaType}
	if _, err := readXMLTree(out.body); err != nil {
		return nil, fmt.Errorf("%w: the soap body or header is not well-formed XML: %v", errSOAPBody, strings.TrimPrefix(err.Error(), "response_xml: "))
	}
	if version == "1.2" {
		out.contentType = mediaType + `; charset=utf-8`
		if action != "" {
			out.contentType += `; action="` + action + `"`
		}
	} else {
		out.contentType = mediaType + "; charset=utf-8"
		out.soapAction = `"` + action + `"`
	}
	return out, nil
}

// wsSecurity is the WS-Security header with a UsernameToken (OASIS UsernameToken Profile 1.0).
func wsSecurity(c *soapCreds) string {
	var b strings.Builder
	b.WriteString(`<wsse:Security xmlns:wsse="` + wsseNS + `" xmlns:wsu="` + wsuNS + `" soap:mustUnderstand="1">`)
	b.WriteString(`<wsse:UsernameToken><wsse:Username>` + xmlEscape(c.username) + `</wsse:Username>`)
	if c.kind == "digest" {
		nonce := make([]byte, 16)
		soapNonce(nonce)
		created := soapNow().UTC().Format("2006-01-02T15:04:05.000Z")
		h := sha1.New()
		h.Write(nonce)
		h.Write([]byte(created))
		h.Write([]byte(c.password))
		digest := base64.StdEncoding.EncodeToString(h.Sum(nil))
		b.WriteString(`<wsse:Password Type="` + wssPassDigest + `">` + digest + `</wsse:Password>`)
		b.WriteString(`<wsse:Nonce EncodingType="` + wssBase64 + `">` + base64.StdEncoding.EncodeToString(nonce) + `</wsse:Nonce>`)
		b.WriteString(`<wsu:Created>` + created + `</wsu:Created>`)
	} else {
		b.WriteString(`<wsse:Password Type="` + wssPassText + `">` + xmlEscape(c.password) + `</wsse:Password>`)
	}
	b.WriteString(`</wsse:UsernameToken></wsse:Security>`)
	return b.String()
}

func orDefaultAny(v any, d string) any {
	if v == nil || fmt.Sprint(v) == "" {
		return d
	}
	return v
}

// soapFault is a Fault read from an answer.
type soapFault struct {
	Code   string   // the fault code as sent (env:Server, soap:Sender/app:Busy)
	Locals []string // the local names of the code and its subcodes
	Reason string
	Detail string
}

func (f *soapFault) message() string {
	m := "soap_fault: " + f.Code + ": " + f.Reason
	if f.Detail != "" {
		m += "; detail: " + f.Detail
	}
	return cut(m)
}

// readSOAP reads an envelope: the map of Body's child elements, or its Fault (contract 0093 §3). Envelope, Body and
// Fault must be in a SOAP envelope namespace (want, when the action declares its version, else 1.1 or 1.2); there is
// exactly one Body, and a Fault counts only as a direct child of it.
func readSOAP(raw []byte, want string) (map[string]any, *soapFault, error) {
	root, err := readXMLTree(raw)
	if err != nil {
		return nil, nil, err
	}
	if root.name != "Envelope" || (root.space != soap11NS && root.space != soap12NS) {
		return nil, nil, xmlErr("the answer is not a SOAP envelope (root %s in %q)", root.name, root.space)
	}
	if want != "" && root.space != want {
		return nil, nil, xmlErr("the answer is a SOAP envelope of another version (%s)", root.space)
	}
	ns := root.space
	var body *xmlNode
	for _, c := range root.children {
		if c.name == "Body" && c.space == ns {
			if body != nil {
				return nil, nil, xmlErr("the SOAP envelope has more than one Body")
			}
			body = c
		}
	}
	if body == nil {
		return nil, nil, xmlErr("the SOAP envelope has no Body")
	}
	for _, c := range body.children {
		if c.name == "Fault" && c.space == ns {
			return nil, faultOf(c), nil
		}
	}
	out := map[string]any{}
	if v, ok := (&xmlNode{children: body.children}).value().(map[string]any); ok {
		out = v
	}
	return out, nil, nil
}

// soapNS is the envelope namespace an action declares (request.soap.version), "" when it only says response: soap.
func soapNS(a map[string]any) string {
	sp := meta.AsMap(meta.AsMap(a["request"])["soap"])
	if sp == nil {
		return ""
	}
	if v := strings.TrimSpace(fmt.Sprint(orDefaultAny(sp["version"], "1.1"))); v == "1.2" {
		return soap12NS
	}
	return soap11NS
}

func child(n *xmlNode, name string) *xmlNode {
	if n == nil {
		return nil
	}
	for _, c := range n.children {
		if c.name == name {
			return c
		}
	}
	return nil
}

func nodeText(n *xmlNode) string {
	if n == nil {
		return ""
	}
	return strings.TrimSpace(n.text.String())
}

// allText is every text under n, joined with spaces.
func allText(n *xmlNode) string {
	if n == nil {
		return ""
	}
	parts := []string{}
	var walk func(x *xmlNode)
	walk = func(x *xmlNode) {
		if t := strings.TrimSpace(x.text.String()); t != "" {
			parts = append(parts, t)
		}
		for _, c := range x.children {
			walk(c)
		}
	}
	walk(n)
	return strings.Join(parts, " ")
}

func localName(code string) string {
	if i := strings.LastIndex(code, ":"); i >= 0 {
		return code[i+1:]
	}
	return code
}

// faultOf reads a SOAP 1.1 (faultcode, faultstring, detail) or SOAP 1.2 (Code/Value, Subcode, Reason/Text, Detail)
// fault.
func faultOf(n *xmlNode) *soapFault {
	f := &soapFault{}
	if fc := child(n, "faultcode"); fc != nil {
		f.Code = nodeText(fc)
		f.Locals = []string{localName(f.Code)}
		f.Reason = nodeText(child(n, "faultstring"))
		f.Detail = allText(child(n, "detail"))
	} else {
		codes := []string{}
		for c := child(n, "Code"); c != nil; c = child(c, "Subcode") {
			if v := nodeText(child(c, "Value")); v != "" {
				codes = append(codes, v)
				f.Locals = append(f.Locals, localName(v))
			}
		}
		f.Code = strings.Join(codes, "/")
		f.Reason = nodeText(child(child(n, "Reason"), "Text"))
		f.Detail = allText(child(n, "Detail"))
	}
	if r := []rune(f.Detail); len(r) > 500 {
		f.Detail = string(r[:500]) + "…"
	}
	return f
}

// retryCodes is retry.codes (contract 0093 §5).
func retryCodes(a map[string]any) []string {
	var out []string
	for _, x := range meta.AsList(meta.AsMap(a["retry"])["codes"]) {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// retryable reports whether a fault is retried: Server or Receiver when the action has no retry.codes, else a code or
// subcode named in retry.codes.
func (f *soapFault) retryable(a map[string]any) bool {
	codes := retryCodes(a)
	if len(codes) == 0 {
		return len(f.Locals) > 0 && (f.Locals[0] == "Server" || f.Locals[0] == "Receiver")
	}
	for _, l := range f.Locals {
		for _, c := range codes {
			if l == c {
				return true
			}
		}
	}
	return false
}
