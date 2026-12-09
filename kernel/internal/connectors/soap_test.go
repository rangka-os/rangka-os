package connectors

import (
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"
)

func lookupOf(vals map[string]any) func(name string, inURL, inQuery bool) (any, bool) {
	return func(name string, _, _ bool) (any, bool) {
		v, ok := vals[name]
		return v, ok && v != nil
	}
}

// Contract 0093 §3: the envelope, SOAPAction, escaping of values, and a template that is not well-formed refused.
func TestBuildSOAP11(t *testing.T) {
	spec := map[string]any{
		"action":     "urn:post",
		"namespaces": map[string]any{"sfin": "http://sap.com/xi/SAPSCORE/SFIN"},
		"body":       `<sfin:Post><Ref>{input.ref}</Ref><Amount>{input.amount}</Amount><Note>{input.missing}</Note></sfin:Post>`,
	}
	got, err := buildSOAP(spec, lookupOf(map[string]any{"input.ref": `A1</Ref><Evil/><Ref>"x"`, "input.amount": float64(2500)}), nil)
	if err != nil {
		t.Fatal(err)
	}
	want := `<?xml version="1.0" encoding="utf-8"?><soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/" xmlns:sfin="http://sap.com/xi/SAPSCORE/SFIN">` +
		`<soap:Body><sfin:Post><Ref>A1&lt;/Ref&gt;&lt;Evil/&gt;&lt;Ref&gt;&#34;x&#34;</Ref><Amount>2500</Amount><Note></Note></sfin:Post></soap:Body></soap:Envelope>`
	if string(got.body) != want {
		t.Fatalf("envelope:\n%s\nwant\n%s", got.body, want)
	}
	if got.contentType != "text/xml; charset=utf-8" || got.soapAction != `"urn:post"` {
		t.Fatalf("headers: %q %q", got.contentType, got.soapAction)
	}
	// the escaped value reads back as the text that was put in
	body, fault, err := readSOAP(got.body, soap11NS)
	if err != nil || fault != nil {
		t.Fatal(err, fault)
	}
	if ref := body["Post"].(map[string]any)["Ref"]; ref != `A1</Ref><Evil/><Ref>"x"` {
		t.Fatalf("round trip: %q", ref)
	}
}

func TestBuildSOAP12AndRefusals(t *testing.T) {
	got, err := buildSOAP(map[string]any{"version": "1.2", "action": "urn:x", "body": "<a/>", "header": "<h>{input.h}</h>"},
		lookupOf(map[string]any{"input.h": "v"}), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.contentType != `application/soap+xml; charset=utf-8; action="urn:x"` || got.soapAction != "" {
		t.Fatalf("1.2 headers: %q %q", got.contentType, got.soapAction)
	}
	if !strings.Contains(string(got.body), `xmlns:soap="http://www.w3.org/2003/05/soap-envelope"`) || !strings.Contains(string(got.body), "<soap:Header><h>v</h></soap:Header>") {
		t.Fatalf("1.2 envelope: %s", got.body)
	}
	bad := []map[string]any{
		{"body": "<a><b></a>"},                                        // not well-formed
		{"body": "<a>{input.list}</a>"},                               // a list in text
		{"version": "1.3", "body": "<a/>"},                            // unknown version
		{"body": "<a/>", "namespaces": map[string]any{"soap": "x"}},   // reserved prefix
		{"body": "<a/>", "namespaces": map[string]any{"xmlx": "x"}},   // reserved prefix
		{"body": "<a/>", "action": "{input.act}"},                     // a quote in the action
		{"body": `<!DOCTYPE a [<!ENTITY x "y">]><a/>`},                // a declaration inside the body
		{"body": "<a/>", "namespaces": map[string]any{"1bad": "urn"}}, // malformed prefix
	}
	vals := map[string]any{"input.list": []any{"a"}, "input.act": `x"y`}
	for i, spec := range bad {
		if _, err := buildSOAP(spec, lookupOf(vals), nil); !errors.Is(err, ErrRequestBody) {
			t.Errorf("case %d: want request_body, got %v", i, err)
		}
	}
}

// WS-Security UsernameToken: text, and the digest recomputed from the nonce and created the kernel sent.
func TestWSSecurityUsernameToken(t *testing.T) {
	got, err := buildSOAP(map[string]any{"body": "<a/>"}, lookupOf(nil), &soapCreds{username: "hotel<1>", password: "p&ss", kind: "text"})
	if err != nil {
		t.Fatal(err)
	}
	s := string(got.body)
	for _, want := range []string{`<soap:Header><wsse:Security xmlns:wsse="` + wsseNS, `soap:mustUnderstand="1"`, `<wsse:Username>hotel&lt;1&gt;</wsse:Username>`,
		`<wsse:Password Type="` + wssPassText + `">p&amp;ss</wsse:Password>`} {
		if !strings.Contains(s, want) {
			t.Fatalf("text token: missing %s in %s", want, s)
		}
	}
	defer func(n func() time.Time, r func([]byte)) { soapNow, soapNonce = n, r }(soapNow, soapNonce)
	soapNow = func() time.Time { return time.Date(2026, 11, 28, 1, 2, 3, 4e6, time.UTC) }
	soapNonce = func(b []byte) {
		for i := range b {
			b[i] = byte(i)
		}
	}
	got, err = buildSOAP(map[string]any{"body": "<a/>"}, lookupOf(nil), &soapCreds{username: "u", password: "secret", kind: "digest"})
	if err != nil {
		t.Fatal(err)
	}
	nonce := []byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
	h := sha1.Sum(append(append(append([]byte{}, nonce...), "2026-11-28T01:02:03.004Z"...), "secret"...))
	s = string(got.body)
	for _, want := range []string{`#PasswordDigest">` + base64.StdEncoding.EncodeToString(h[:]) + `</wsse:Password>`,
		`>` + base64.StdEncoding.EncodeToString(nonce) + `</wsse:Nonce>`, `<wsu:Created>2026-11-28T01:02:03.004Z</wsu:Created>`} {
		if !strings.Contains(s, want) {
			t.Fatalf("digest token: missing %s in %s", want, s)
		}
	}
	if strings.Contains(s, "secret") {
		t.Fatal("a digest token must not carry the password")
	}
}

// Faults: SOAP 1.1 and 1.2, retried for Server/Receiver or retry.codes only.
func TestSOAPFaults(t *testing.T) {
	f11 := `<soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/"><soap:Body><soap:Fault>
<faultcode>soap:Client</faultcode><faultstring>Invalid CompanyCode</faultstring><detail><e:Info xmlns:e="urn:e">code 42</e:Info></detail>
</soap:Fault></soap:Body></soap:Envelope>`
	a := map[string]any{"response": "soap"}
	_, cerr := readAnswer(a, 500, []byte(f11), nil, "c.a")
	if cerr == nil || cerr.Code != "soap_fault" || cerr.Retryable || cerr.Message != "soap_fault: soap:Client: Invalid CompanyCode; detail: code 42" {
		t.Fatalf("1.1 client fault: %#v", cerr)
	}
	server := strings.Replace(f11, "soap:Client", "soap:Server", 1)
	if _, cerr = readAnswer(a, 500, []byte(server), nil, "c.a"); cerr == nil || !cerr.Retryable {
		t.Fatalf("1.1 server fault must be retried: %#v", cerr)
	}
	// a fault at HTTP 200 is still a fault
	if _, cerr = readAnswer(a, 200, []byte(server), nil, "c.a"); cerr == nil || cerr.Code != "soap_fault" {
		t.Fatalf("fault at 200: %#v", cerr)
	}
	f12 := `<env:Envelope xmlns:env="http://www.w3.org/2003/05/soap-envelope"><env:Body><env:Fault>
<env:Code><env:Value>env:Sender</env:Value><env:Subcode><env:Value>app:Busy</env:Value></env:Subcode></env:Code>
<env:Reason><env:Text xml:lang="en">Try later</env:Text></env:Reason></env:Fault></env:Body></env:Envelope>`
	_, cerr = readAnswer(a, 500, []byte(f12), nil, "c.a")
	if cerr == nil || cerr.Retryable || cerr.Message != "soap_fault: env:Sender/app:Busy: Try later" {
		t.Fatalf("1.2 fault: %#v", cerr)
	}
	coded := map[string]any{"response": "soap", "retry": map[string]any{"codes": []any{"Busy"}}}
	if _, cerr = readAnswer(coded, 500, []byte(f12), nil, "c.a"); cerr == nil || !cerr.Retryable {
		t.Fatalf("a subcode in retry.codes must be retried: %#v", cerr)
	}
	if _, cerr = readAnswer(coded, 500, []byte(server), nil, "c.a"); cerr == nil || cerr.Retryable {
		t.Fatalf("with retry.codes, Server is retried only when listed: %#v", cerr)
	}
	// a non-2xx answer without a fault is the old HTTP error
	if _, cerr = readAnswer(a, 503, []byte("down"), nil, "c.a"); cerr == nil || cerr.Code != "" || !cerr.Retryable || cerr.Message != "c.a: HTTP 503: down" {
		t.Fatalf("plain 503: %#v", cerr)
	}
}

func TestSOAPAnswer(t *testing.T) {
	ok := `<?xml version="1.0"?><soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/"><soap:Header><x>1</x></soap:Header><soap:Body>
<n:Confirmation xmlns:n="urn:n"><Item><Doc>100</Doc></Item></n:Confirmation></soap:Body></soap:Envelope>`
	a := map[string]any{"response": map[string]any{"format": "soap", "lists": []any{"Confirmation.Item"}}}
	v, cerr := readAnswer(a, 200, []byte(ok), nil, "c.a")
	if cerr != nil {
		t.Fatal(cerr)
	}
	items := v.(map[string]any)["Confirmation"].(map[string]any)["Item"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["Doc"] != "100" {
		t.Fatalf("answer: %#v", v)
	}
	if _, cerr = readAnswer(a, 200, []byte(`<notsoap/>`), nil, "c.a"); cerr == nil || cerr.Code != "response_xml" || cerr.Retryable {
		t.Fatalf("not an envelope: %#v", cerr)
	}
	if _, cerr = readAnswer(map[string]any{"response": "xml"}, 200, []byte(`<!DOCTYPE x [<!ENTITY a "b">]><x>&a;</x>`), nil, "c.a"); cerr == nil || cerr.Code != "response_xml" {
		t.Fatalf("doctype answer: %#v", cerr)
	}
}

// Review L1: Envelope, Body and Fault are matched in the SOAP namespace; one Body; a vendor's own Fault element is data.
func TestSOAPNamespaceAnchoring(t *testing.T) {
	a := map[string]any{"response": "soap"}
	env := func(inner string) string {
		return `<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/">` + inner + `</s:Envelope>`
	}
	// a Fault of another namespace in Body is an answer, not a fault
	v, cerr := readAnswer(a, 200, []byte(env(`<s:Body><v:Fault xmlns:v="urn:vendor"><Why>none</Why></v:Fault></s:Body>`)), nil, "c.a")
	if cerr != nil || v.(map[string]any)["Fault"].(map[string]any)["Why"] != "none" {
		t.Fatalf("vendor Fault element: %v %#v", v, cerr)
	}
	// an Envelope outside the SOAP namespaces is not SOAP
	if _, cerr = readAnswer(a, 200, []byte(`<Envelope xmlns="urn:not-soap"><Body><x/></Body></Envelope>`), nil, "c.a"); cerr == nil || cerr.Code != "response_xml" {
		t.Fatalf("foreign Envelope: %#v", cerr)
	}
	// two Bodies are refused (a fault in the first cannot be hidden by the second)
	two := env(`<s:Body><s:Fault><faultcode>s:Client</faultcode><faultstring>no</faultstring></s:Fault></s:Body><s:Body><ok/></s:Body>`)
	if _, cerr = readAnswer(a, 200, []byte(two), nil, "c.a"); cerr == nil || cerr.Code != "response_xml" {
		t.Fatalf("two Bodies: %#v", cerr)
	}
	// a Body in another namespace does not count
	if _, cerr = readAnswer(a, 200, []byte(env(`<Body><ok/></Body>`)), nil, "c.a"); cerr == nil || cerr.Code != "response_xml" {
		t.Fatalf("unqualified Body: %#v", cerr)
	}
	// a fault nested in data or in the Header is not a fault
	if _, cerr = readAnswer(a, 200, []byte(env(`<s:Header><s:Fault/></s:Header><s:Body><r><s:Fault/></r></s:Body>`)), nil, "c.a"); cerr != nil {
		t.Fatalf("nested Fault: %#v", cerr)
	}
	// an action that declares SOAP 1.1 refuses a 1.2 envelope
	declared := map[string]any{"request": map[string]any{"soap": map[string]any{"body": "<a/>"}}}
	f12 := `<e:Envelope xmlns:e="http://www.w3.org/2003/05/soap-envelope"><e:Body><ok/></e:Body></e:Envelope>`
	if _, cerr = readAnswer(declared, 200, []byte(f12), nil, "c.a"); cerr == nil || cerr.Code != "response_xml" {
		t.Fatalf("1.2 answer to a 1.1 action: %#v", cerr)
	}
	declared["request"].(map[string]any)["soap"].(map[string]any)["version"] = 1.2
	if _, cerr = readAnswer(declared, 200, []byte(f12), nil, "c.a"); cerr != nil {
		t.Fatalf("1.2 answer to a 1.2 action: %#v", cerr)
	}
}
