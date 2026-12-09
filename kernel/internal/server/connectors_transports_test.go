package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/connectors/sftptest"
	"github.com/rangka-os/rangka-os/kernel/internal/jobs"
)

// Contract 0093: connector transports beyond JSON. The vendor is a fake transport for SOAP, XML and GraphQL, and an
// in-process SSH server for SFTP.

const transportConnector = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/connector.json
name: transport_test
label: {id: Transport test}
summary: {id: "Penghubung uji SOAP, XML dan GraphQL."}
version: 1.0.0
hosts: [erp.example.com, shop.example.com]
auth:
  type: token
  fields:
    - {name: username, label: {id: User}}
    - {name: password, label: {id: Password}, secret: true}
    - {name: access_token, label: {id: Token}, secret: true}
triggers:
  - name: order_changed
    via: poll
    action: list_orders
    input: {after: page}
    next: end_cursor
    for_each: 'orders[]'
    emit: {order_id: item.id, customer: item.name, phone: item.phone}
actions:
  - name: post_entry
    request:
      method: POST
      url: https://erp.example.com/sap/bc/srt/scs_ext/sap/journalentry
      soap:
        action: urn:post
        namespaces: {sfin: 'http://sap.com/xi/SAPSCORE/SFIN'}
        body: '<sfin:Post><Ref>{input.ref}</Ref></sfin:Post>'
        security: {username: '{auth.username}', password: '{auth.password}', password_type: digest}
    input:
      - {name: ref, type: data, required: true}
    output:
      document: response.Confirmation.Document
  - name: list_blobs
    request:
      method: GET
      url: https://erp.example.com/docs
      headers: {Authorization: 'Bearer {auth.access_token}'}
    response: {format: xml, lists: [EnumerationResults.Blobs.Blob]}
    output:
      names: response.EnumerationResults.Blobs.Blob.map(b, b.Name)
      container: "response.EnumerationResults['@ContainerName']"
  - name: list_orders
    request:
      method: POST
      url: https://shop.example.com/graphql.json
      headers: {X-Shopify-Access-Token: '{auth.access_token}'}
      graphql:
        query: 'query Orders($after: String) {orders(first: 2, after: $after) {nodes {id name phone} pageInfo {hasNextPage endCursor}}}'
        variables: {after: '{input.after}'}
    input:
      - {name: after, type: data}
    output:
      orders: data.orders.nodes
      end_cursor: "data.orders.pageInfo.hasNextPage ? data.orders.pageInfo.endCursor : null"
    retry: {max: 2, codes: [THROTTLED]}
`

// EgressExempt: an in-process fake, it never dials (connectors.EgressExempt).
func (*transportVendor) EgressExempt() {}

type transportVendor struct {
	mu     sync.Mutex
	reqs   []*http.Request
	bodies []string
	soap   string // the next SOAP answer
	status int
	gqlErr bool
}

func (v *transportVendor) RoundTrip(r *http.Request) (*http.Response, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	var b []byte
	if r.Body != nil {
		b, _ = io.ReadAll(r.Body)
	}
	v.reqs = append(v.reqs, r)
	v.bodies = append(v.bodies, string(b))
	status, body, ct := 200, "", "text/xml"
	switch r.URL.Path {
	case "/sap/bc/srt/scs_ext/sap/journalentry":
		body = v.soap
		if v.status != 0 {
			status = v.status
		}
	case "/docs":
		body = `<?xml version="1.0" encoding="utf-8"?><EnumerationResults ContainerName="docs"><Blobs><Blob><Name>a.pdf</Name></Blob></Blobs></EnumerationResults>`
		ct = "application/xml"
	case "/graphql.json":
		ct = "application/json"
		var req struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		json.Unmarshal(b, &req)
		switch {
		case v.gqlErr:
			body = `{"data": null, "errors": [{"message": "Throttled", "extensions": {"code": "THROTTLED"}}]}`
		case req.Variables["after"] == nil:
			body = `{"data": {"orders": {"nodes": [{"id": "gid://o/1", "name": "Ani", "phone": "62814000001"}], "pageInfo": {"hasNextPage": true, "endCursor": "/eyJsYXN0IjoxfQ=="}}}}`
		case req.Variables["after"] == "/eyJsYXN0IjoxfQ==":
			body = `{"data": {"orders": {"nodes": [{"id": "gid://o/2", "name": "Budi", "phone": "62814000002"}], "pageInfo": {"hasNextPage": false, "endCursor": "12"}}}}`
		default:
			body = `{"data": {"orders": {"nodes": [], "pageInfo": {"hasNextPage": false, "endCursor": null}}}}`
		}
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {ct}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

const soapPassword = "erp-pass-0093-zzzz"

func TestConnectorSOAPXMLGraphQL(t *testing.T) {
	t.Setenv("RANGKA_MASTER_KEY", testKEK(t))
	t.Setenv("RANGKA_MASTER_KEY_FILE", "")
	e := newEnv(t, false, func(apps, site string) {
		p := filepath.Join(site, "system.rk")
		b, _ := os.ReadFile(p)
		os.WriteFile(p, []byte(strings.Replace(string(b), "secrets: {driver: env}", "secrets: {driver: db}", 1)), 0o644)
		dir := filepath.Join(filepath.Dir(apps), "rangka-connectors", "transport_test")
		os.MkdirAll(dir, 0o755)
		if err := os.WriteFile(filepath.Join(dir, "connector.rk"), []byte(transportConnector), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(apps, "crm", "flows", "gql_order_to_lead.rk"), []byte(pagerFlow("gql_order_to_lead", "transport_test.order_changed")), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	v := &transportVendor{}
	e.s.Connectors.HTTP = &http.Client{Transport: v, Timeout: 5 * time.Second}
	e.login()
	stopScheduledPolls(t, e)
	ctx := context.Background()
	for f, val := range map[string]string{"username": "hotel-1", "password": soapPassword, "access_token": "shpat-0093-zzzz"} {
		e.must(204, "PUT", "/api/v1/connectors/transport_test/auth/"+f, map[string]any{"value": val})
	}

	// SOAP: the envelope with a digest token, SOAPAction, the input escaped; the answer read from Body
	v.soap = `<soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/"><soap:Body><n:Confirmation xmlns:n="urn:n"><Document>1900000001</Document></n:Confirmation></soap:Body></soap:Envelope>`
	out, err := e.s.Connectors.Call(ctx, "kopi-senja", "transport_test", "post_entry", map[string]any{"ref": "A&1"})
	if err != nil || out["document"] != "1900000001" {
		t.Fatalf("soap call: %v %v", out, err)
	}
	r, body := v.reqs[0], v.bodies[0]
	if r.Header.Get("Content-Type") != "text/xml; charset=utf-8" || r.Header.Get("SOAPAction") != `"urn:post"` || !strings.Contains(r.Header.Get("Accept"), "text/xml") ||
		!strings.Contains(body, "<Ref>A&amp;1</Ref>") || !strings.Contains(body, "<wsse:Username>hotel-1</wsse:Username>") || !strings.Contains(body, "#PasswordDigest") {
		t.Fatalf("soap request: %v %s", r.Header, body)
	}
	if strings.Contains(body, soapPassword) {
		t.Fatal("a digest token must not carry the password")
	}
	// a Client fault that echoes the password: not retried, soap_fault, scrubbed everywhere
	v.status = 500
	v.soap = `<soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/"><soap:Body><soap:Fault><faultcode>soap:Client</faultcode><faultstring>bad password ` + soapPassword + `</faultstring></soap:Fault></soap:Body></soap:Envelope>`
	id := callJob(t, e, "transport_test", "post_entry", map[string]any{"ref": "A2"})
	st, errs := waitJob(t, e, id)
	if st != "discarded" || !strings.Contains(errs, "soap_fault") || !strings.Contains(errs, "[redacted:password]") {
		t.Fatalf("soap fault: %s %s", st, errs)
	}
	all := dump(t, e, "select args::text, coalesce(errors::text, ''), coalesce(result::text, '') from rk_jobs") +
		dump(t, e, "select kind, summary, coalesce(data::text, '') from rk_audit")
	noLeak(t, "jobs and audit", []byte(all), soapPassword)
	if n := strings.TrimSpace(dump(t, e, "select count(*) from rk_audit where data->>'code' = 'soap_fault'")); n != "1" {
		t.Fatalf("soap_fault audited %s times", n)
	}

	// XML: the answer parsed, a one-item list kept a list
	out, err = e.s.Connectors.Call(ctx, "kopi-senja", "transport_test", "list_blobs", nil)
	if err != nil || out["container"] != "docs" || len(out["names"].([]any)) != 1 || out["names"].([]any)[0] != "a.pdf" {
		t.Fatalf("xml call: %v %v", out, err)
	}
	if got := v.reqs[len(v.reqs)-1].Header.Get("Accept"); got != "application/xml" {
		t.Fatalf("xml accept: %q", got)
	}

	// GraphQL: a poll follows endCursor as a page value (never as a path, never as a number)
	n := len(v.reqs)
	res, err := e.s.Connectors.Poll(ctx, "kopi-senja", "transport_test", "order_changed")
	if err != nil || res.Events != 2 || res.Pages != 2 {
		t.Fatalf("graphql poll: %+v %v", res, err)
	}
	gq := v.bodies[n:]
	if len(gq) != 2 || !strings.Contains(gq[0], `"query":"query Orders($after: String) {orders(first: 2`) || strings.Contains(gq[0], `"after"`) ||
		!strings.Contains(gq[1], `"variables":{"after":"/eyJsYXN0IjoxfQ=="}`) || v.reqs[n].URL.Path != "/graphql.json" || v.reqs[n+1].URL.Path != "/graphql.json" {
		t.Fatalf("graphql requests: %v", gq)
	}
	if ct := v.reqs[n].Header.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("graphql content type: %q", ct)
	}
	waitFor(t, func() bool { return leadsByPhone(t, e, "62814000002") == 1 })
	// errors at HTTP 200 fail the call; THROTTLED in retry.codes is retried
	v.gqlErr = true
	_, err = e.s.Connectors.Call(ctx, "kopi-senja", "transport_test", "list_orders", nil)
	if err == nil || !strings.Contains(err.Error(), "graphql_error: Throttled [THROTTLED]") || isPermanent(err) {
		t.Fatalf("graphql errors: %v", err)
	}
}

const sftpConnector = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/connector.json
name: sftp_test
label: {id: SFTP test}
summary: {id: Penghubung uji SFTP.}
version: 1.0.0
auth:
  type: basic
  fields:
    - {name: host}
    - {name: port}
    - {name: username}
    - {name: password, secret: true}
    - {name: host_key}
sftp:
  host: '{auth.host}'
  port: '{auth.port}'
  username: '{auth.username}'
  password: '{auth.password}'
  host_key: '{auth.host_key}'
  root: h2h
triggers:
  - name: statement_arrived
    via: poll
    action: list_statements
    input: {cursor: cursor}
    cursor: cursor
    for_each: 'files[]'
    emit: {order_id: item.path, customer: item.name, phone: string(item.size)}
actions:
  - {name: list_statements, sftp: list, input: [{name: dir, default: "'outbox'"}, {name: pattern, default: "'*.csv'"}, {name: cursor}]}
  - {name: get_statement, sftp: get, input: [{name: path, required: true}, {name: as}]}
  - {name: send_payment, sftp: put, input: [{name: path, required: true}, {name: text}, {name: file}], retry: {max: 2}}
  - {name: archive, sftp: move, input: [{name: from, required: true}, {name: to, required: true}]}
`

func isPermanent(err error) bool {
	var p *jobs.Permanent
	return errors.As(err, &p)
}

func TestConnectorSFTP(t *testing.T) {
	t.Setenv("RANGKA_MASTER_KEY", testKEK(t))
	t.Setenv("RANGKA_MASTER_KEY_FILE", "")
	const pass = "sftp-pass-0093-zzzz"
	srv := sftptest.Start(t, sftptest.Options{User: "bank", Password: pass})
	os.MkdirAll(filepath.Join(srv.Dir, "h2h", "outbox"), 0o755)
	os.MkdirAll(filepath.Join(srv.Dir, "h2h", "inbox"), 0o755)
	os.MkdirAll(filepath.Join(srv.Dir, "h2h", "done"), 0o755)
	srv.Write(t, "h2h/outbox/stmt-1.csv", []byte("date;amount\n2026-11-28;2500\n"))
	srv.Write(t, "h2h/outbox/readme.txt", []byte("not a statement"))
	e := newEnv(t, false, func(apps, site string) {
		p := filepath.Join(site, "system.rk")
		b, _ := os.ReadFile(p)
		os.WriteFile(p, []byte(strings.Replace(string(b), "secrets: {driver: env}", "secrets: {driver: db}", 1)), 0o644)
		dir := filepath.Join(filepath.Dir(apps), "rangka-connectors", "sftp_test")
		os.MkdirAll(dir, 0o755)
		if err := os.WriteFile(filepath.Join(dir, "connector.rk"), []byte(sftpConnector), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(apps, "crm", "flows", "statement_to_lead.rk"), []byte(pagerFlow("statement_to_lead", "sftp_test.statement_arrived")), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	e.login()
	stopScheduledPolls(t, e)
	ctx := context.Background()
	// without a host key the connector needs its keys: nothing is dialled
	for f, val := range map[string]string{"host": srv.Host, "port": srv.Port, "username": "bank", "password": pass} {
		e.must(204, "PUT", "/api/v1/connectors/sftp_test/auth/"+f, map[string]any{"value": val})
	}
	if _, err := e.s.Connectors.Call(ctx, "kopi-senja", "sftp_test", "list_statements", nil); err == nil || !strings.Contains(err.Error(), "connector_needs_auth") {
		t.Fatalf("no host key: %v", err)
	}
	if len(srv.Requests()) != 0 {
		t.Fatal("dialled without a host key")
	}
	// a wrong pin is refused, not retried, and names the server's fingerprint
	e.must(204, "PUT", "/api/v1/connectors/sftp_test/auth/host_key", map[string]any{"value": "SHA256:" + strings.Repeat("Q", 43)})
	id := callJob(t, e, "sftp_test", "list_statements", nil)
	if st, errs := waitJob(t, e, id); st != "discarded" || !strings.Contains(errs, "sftp_host_key") || !strings.Contains(errs, srv.Fingerprint) {
		t.Fatalf("wrong pin: %s %s", st, errs)
	}
	e.must(204, "PUT", "/api/v1/connectors/sftp_test/auth/host_key", map[string]any{"value": srv.AuthorizedLine})

	// a poll lists the new statement once
	res, err := e.s.Connectors.Poll(ctx, "kopi-senja", "sftp_test", "statement_arrived")
	if err != nil || res.Events != 1 || !res.Cursor {
		t.Fatalf("sftp poll: %+v %v", res, err)
	}
	if res, err = e.s.Connectors.Poll(ctx, "kopi-senja", "sftp_test", "statement_arrived"); err != nil || res.Events != 0 {
		t.Fatalf("second poll: %+v %v", res, err)
	}
	// get as an attachment, then move it away
	out, err := e.s.Connectors.Call(ctx, "kopi-senja", "sftp_test", "get_statement", map[string]any{"path": "outbox/stmt-1.csv"})
	if err != nil {
		t.Fatal(err)
	}
	att, _ := out["attachment"].(map[string]any)
	if att == nil || att["id"] == nil || att["filename"] != "stmt-1.csv" {
		t.Fatalf("get: %v", out)
	}
	if n := strings.TrimSpace(dump(t, e, "select count(*) from rk_attachments where model = '_connector' and filename = 'stmt-1.csv'")); n != "1" {
		t.Fatalf("attachment rows: %s", n)
	}
	if _, err = e.s.Connectors.Call(ctx, "kopi-senja", "sftp_test", "archive", map[string]any{"from": "outbox/stmt-1.csv", "to": "done/"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(srv.Dir, "h2h", "done", "stmt-1.csv")); err != nil {
		t.Fatal("move did not land in done/")
	}
	// put a payment file; traversal refused and not retried
	if _, err = e.s.Connectors.Call(ctx, "kopi-senja", "sftp_test", "send_payment", map[string]any{"path": "inbox/pay-1.txt", "text": "PAY;1;2500"}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(srv.Dir, "h2h", "inbox", "pay-1.txt")); string(b) != "PAY;1;2500" {
		t.Fatalf("put wrote %q", b)
	}
	id = callJob(t, e, "sftp_test", "send_payment", map[string]any{"path": "../../escape.txt", "text": "x"})
	if st, errs := waitJob(t, e, id); st != "discarded" || !strings.Contains(errs, "sftp_path") {
		t.Fatalf("traversal: %s %s", st, errs)
	}
	for _, r := range srv.Requests() {
		if r != "channel:session" && r != "subsystem:sftp" {
			t.Fatalf("the kernel asked for %q", r)
		}
	}
	all := dump(t, e, "select args::text, coalesce(errors::text, ''), coalesce(result::text, '') from rk_jobs") +
		dump(t, e, "select kind, summary, coalesce(data::text, '') from rk_audit")
	noLeak(t, "jobs and audit", []byte(all), pass)
	if !strings.Contains(all, "list_statements → 1 files") || !strings.Contains(all, "send_payment → put inbox/pay-1.txt") {
		t.Fatalf("audit: %s", all)
	}
	// the egress policy applies to the SSH dial
	e.s.Connectors.Egress.Public = true
	defer func() { e.s.Connectors.Egress.Public = false }()
	if _, err = e.s.Connectors.Call(ctx, "kopi-senja", "sftp_test", "list_statements", nil); err == nil || !strings.Contains(err.Error(), "egress_refused") {
		t.Fatalf("public egress: %v", err)
	}
}
