package server

import (
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Contract 0083: request bodies other than JSON, end to end through the call job: a signed form body, a multipart
// upload and a raw upload of a record's attachment, and an unknown attachment refused before anything is sent.

const bodyConnector = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/connector.json
name: body_test
label: {id: Body test}
summary: {id: 'Penghubung uji dengan badan form, multipart dan mentah.'}
version: 1.0.0
auth:
  type: hmac
  fields:
    - {name: client_id, label: {id: Client ID}}
    - {name: secret_key, label: {id: Secret key}, secret: true}
  sign:
    alg: hmac-sha256
    key: secret_key
    encoding: base64
    header: Signature
    prefix: HMACSHA256=
    headers: {Client-Id: '{auth.client_id}', Request-Id: '{request.id}', Request-Timestamp: '{request.timestamp}'}
    lines:
      - 'Client-Id:{auth.client_id}'
      - 'Request-Id:{request.id}'
      - 'Request-Timestamp:{request.timestamp}'
      - 'Request-Target:{request.target}'
      - 'Digest:{request.digest}'
actions:
  - name: pay
    request:
      method: POST
      url: https://api.example.com/v1/payment_intents
      encoding: form
      body:
        amount: '{input.amount}'
        currency: idr
        'metadata[external_id]': '{input.invoice}'
        automatic_payment_methods: {enabled: true}
    input:
      - {name: amount, type: int, required: true}
      - {name: invoice, type: data, required: true}
  - name: upload
    request:
      method: POST
      url: https://upload.example.com/api/2.0/files/content
      encoding: multipart
      json_fields: [attributes]
      body:
        attributes: {name: '{input.name}', parent: {id: '0'}}
        file: '{input.file}'
    input:
      - {name: file, type: file, required: true}
      - {name: name, type: data, required: true}
  - name: put_object
    request:
      method: POST
      url: https://upload.example.com/upload/storage/v1/b/bkt/o
      query: {uploadType: media, name: '{input.name}'}
      encoding: raw
      body: '{input.file}'
    input:
      - {name: file, type: file, required: true}
      - {name: name, type: data, required: true}
`

func TestConnectorRequestBodies(t *testing.T) {
	t.Setenv("RANGKA_MASTER_KEY", testKEK(t))
	t.Setenv("RANGKA_MASTER_KEY_FILE", "")
	e := newEnv(t, false, func(apps, site string) {
		p := filepath.Join(site, "system.rk")
		b, _ := os.ReadFile(p)
		os.WriteFile(p, []byte(strings.Replace(string(b), "secrets: {driver: env}", "secrets: {driver: db}", 1)), 0o644)
		dir := filepath.Join(filepath.Dir(apps), "rangka-connectors", "body_test")
		os.MkdirAll(dir, 0o755)
		if err := os.WriteFile(filepath.Join(dir, "connector.rk"), []byte(bodyConnector), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	v := &vendor{status: 200, answer: `{"id":"x1"}`}
	e.s.Connectors.HTTP = &http.Client{Transport: v, Timeout: 5 * time.Second}
	e.login()
	e.must(204, "PUT", "/api/v1/connectors/body_test/auth/client_id", map[string]any{"value": signClient})
	e.must(204, "PUT", "/api/v1/connectors/body_test/auth/secret_key", map[string]any{"value": signSecret})

	// form: the vendor gets the form text, and the signature's digest is over exactly those bytes
	if st, errs := waitJob(t, e, callJob(t, e, "body_test", "pay", map[string]any{"amount": 150000, "invoice": "INV-1"})); st != "completed" {
		t.Fatalf("form call: %s %s", st, errs)
	}
	r, body := v.sent()[0], v.bodies[0]
	if body != "amount=150000&automatic_payment_methods%5Benabled%5D=true&currency=idr&metadata%5Bexternal_id%5D=INV-1" ||
		r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" || r.Header.Get("Accept") != "application/json" {
		t.Fatalf("form request: %v %s", r.Header, body)
	}
	h := r.Header
	want := dokuMAC("Client-Id:"+signClient, "Request-Id:"+h.Get("Request-Id"), "Request-Timestamp:"+h.Get("Request-Timestamp"),
		"Request-Target:/v1/payment_intents", "Digest:"+digestOf([]byte(body)))
	if h.Get("Signature") != "HMACSHA256="+want {
		t.Fatalf("signature %q, want %q over %s", h.Get("Signature"), want, body)
	}

	// an attachment of a record, sent as a multipart file part and as a raw body
	inv := e.newInvoice()
	up := e.upload("/api/v1/r/sales_invoice/"+inv+"/attachments", "bast.pdf", pdfBytes)
	if up.Status != 201 {
		t.Fatalf("upload: %d %s", up.Status, up.Body)
	}
	att := up.JSON["id"].(string)
	if st, errs := waitJob(t, e, callJob(t, e, "body_test", "upload", map[string]any{"file": att, "name": "BAST.pdf"})); st != "completed" {
		t.Fatalf("multipart call: %s %s", st, errs)
	}
	r, body = v.sent()[1], v.bodies[1]
	mt, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "multipart/form-data" || r.ContentLength != int64(len(body)) {
		t.Fatalf("multipart request: %v %d/%d", r.Header, r.ContentLength, len(body))
	}
	mr := multipart.NewReader(strings.NewReader(body), params["boundary"])
	var parts []string
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(p)
		parts = append(parts, p.FormName()+"|"+p.FileName()+"|"+p.Header.Get("Content-Type")+"|"+string(b))
	}
	if len(parts) != 2 || parts[0] != `attributes||application/json|{"name":"BAST.pdf","parent":{"id":"0"}}` ||
		parts[1] != "file|bast.pdf|application/pdf|"+string(pdfBytes) {
		t.Fatalf("parts %q", parts)
	}
	if r.Header.Get("Signature") != "HMACSHA256="+dokuMAC("Client-Id:"+signClient, "Request-Id:"+r.Header.Get("Request-Id"),
		"Request-Timestamp:"+r.Header.Get("Request-Timestamp"), "Request-Target:/api/2.0/files/content", "Digest:"+digestOf([]byte(body))) {
		t.Fatal("multipart signature is not over the bytes sent")
	}

	if st, errs := waitJob(t, e, callJob(t, e, "body_test", "put_object", map[string]any{"file": map[string]any{"id": att}, "name": "arsip/bast.pdf"})); st != "completed" {
		t.Fatalf("raw call: %s %s", st, errs)
	}
	r, body = v.sent()[2], v.bodies[2]
	if body != string(pdfBytes) || r.Header.Get("Content-Type") != "application/pdf" || r.ContentLength != int64(len(pdfBytes)) ||
		r.URL.Query().Get("name") != "arsip/bast.pdf" {
		t.Fatalf("raw request: %v %v %q", r.URL, r.Header, body)
	}

	// an unknown attachment: request_file, not retried, nothing sent; the audit never holds file bytes
	st, errs := waitJob(t, e, callJob(t, e, "body_test", "put_object", map[string]any{"file": "att_00000000000000000000", "name": "x"}))
	if st != "discarded" || !strings.Contains(errs, "request_file") || len(v.sent()) != 3 {
		t.Fatalf("unknown attachment: %s %s, %d requests", st, errs, len(v.sent()))
	}
	// a blob missing from the store (a restore without the files): request_file, not retried, nothing sent
	if err := os.Remove(e.blobPath("kopi-senja", pdfBytes)); err != nil {
		t.Fatal(err)
	}
	st, errs = waitJob(t, e, callJob(t, e, "body_test", "put_object", map[string]any{"file": att, "name": "y"}))
	if st != "discarded" || !strings.Contains(errs, "request_file") || len(v.sent()) != 3 {
		t.Fatalf("missing blob: %s %s, %d requests", st, errs, len(v.sent()))
	}
	if all := dump(t, e, "select kind, summary, coalesce(data::text, '') from rk_audit") + dump(t, e, "select args::text, coalesce(errors::text, '') from rk_jobs"); strings.Contains(all, "PDF-1.4") || strings.Contains(all, signSecret) {
		t.Fatal("file bytes or the key reached the audit or a job")
	}
}
