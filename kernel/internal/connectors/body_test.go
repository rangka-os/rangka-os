package connectors

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/rk"
)

// Contract 0083: request bodies other than JSON.

func bodyResolver(t *testing.T, actions string, files map[string]*File) *Resolver {
	t.Helper()
	text := "name: c\nlabel: {id: C}\nversion: 1.0.0\nactions:\n" + actions
	d, err := rk.LoadBytes("c/connector.rk", []byte(text))
	if err != nil {
		t.Fatal(err)
	}
	reg := &meta.Registry{Connectors: map[string]*rk.Doc{"c": d}}
	r := &Resolver{Reg: func() *meta.Registry { return reg }}
	if files != nil {
		r.Attachments = func(_ context.Context, org, id string) (*File, error) {
			if f := files[org+"/"+id]; f != nil {
				return f, nil
			}
			return nil, fmt.Errorf("%w: attachment %s not found", ErrRequestFile, id)
		}
	}
	return r
}

func renderAction(t *testing.T, r *Resolver, action string, input map[string]any) *Rendered {
	t.Helper()
	out, err := r.Render(context.Background(), "org1", "c", action, input)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func sentBody(t *testing.T, out *Rendered) string {
	t.Helper()
	rc := out.OpenBody()
	if rc == nil {
		t.Fatal("no body")
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(b)) != out.BodyLength() {
		t.Fatalf("body length %d, BodyLength %d", len(b), out.BodyLength())
	}
	return string(b)
}

// memFile is an attachment held in memory; opens counts how often its bytes were read.
type memFile struct {
	data  []byte
	opens int
}

func (m *memFile) file(id, name, ct string) *File {
	return &File{ID: id, Name: name, ContentType: ct, Size: int64(len(m.data)), Open: func() (io.ReadCloser, error) {
		m.opens++
		return io.NopCloser(bytes.NewReader(m.data)), nil
	}}
}

// Stripe's create_payment_intent as the catalogue writes it (literal bracket keys), plus a nested map, a list of
// maps and a list of scalars: one deterministic text, the one Stripe's docs show with curl -d.
func TestFormBodyStripe(t *testing.T) {
	r := bodyResolver(t, `
  - name: create_payment_intent
    request:
      method: POST
      url: https://api.stripe.com/v1/payment_intents
      encoding: form
      arrays: brackets
      headers: {Content-Type: application/x-www-form-urlencoded, Idempotency-Key: '{input.idem}'}
      body:
        amount: '{input.amount}'
        currency: '{input.currency}'
        'automatic_payment_methods[enabled]': 'true'
        'metadata[external_id]': '{input.external_id}'
        metadata: {order note: '{input.note}'}
        description: '{input.description}'
        receipt_email: '{input.receipt_email}'
        expand: [latest_charge, customer]
        items: [{price: price_1, quantity: 2}]
        capture: '{input.capture}'
    input:
      - {name: amount, type: int}
      - {name: currency, type: data}
      - {name: external_id, type: data}
      - {name: note, type: data}
      - {name: description, type: data}
      - {name: receipt_email, type: data}
      - {name: idem, type: data}
      - {name: capture, type: data}
`, nil)
	// a job's input comes back from JSON: 2500 is a float64, capture a bool
	out := renderAction(t, r, "create_payment_intent", map[string]any{"amount": 2500.0, "currency": "usd", "external_id": "INV-2026-00007",
		"note": "Meja 4 & teras", "description": "", "idem": "k1", "capture": true})
	want := "amount=2500&automatic_payment_methods%5Benabled%5D=true&capture=true&currency=usd&description=" +
		"&expand%5B%5D=latest_charge&expand%5B%5D=customer&items%5B0%5D%5Bprice%5D=price_1&items%5B0%5D%5Bquantity%5D=2" +
		"&metadata%5Border+note%5D=Meja+4+%26+teras&metadata%5Bexternal_id%5D=INV-2026-00007"
	if got := sentBody(t, out); got != want {
		t.Fatalf("form body\n got %s\nwant %s", got, want)
	}
	if out.ContentType != "application/x-www-form-urlencoded" {
		t.Fatalf("content type %q", out.ContentType)
	}
	// what Stripe parses back
	v, err := url.ParseQuery(want)
	if err != nil || v.Get("metadata[external_id]") != "INV-2026-00007" || v.Get("metadata[order note]") != "Meja 4 & teras" ||
		strings.Join(v["expand[]"], ",") != "latest_charge,customer" || v.Get("amount") != "2500" {
		t.Fatalf("parsed back %v %v", v, err)
	}
	// the same input gives the same bytes
	if again := sentBody(t, renderAction(t, r, "create_payment_intent", map[string]any{"amount": 2500.0, "currency": "usd", "external_id": "INV-2026-00007",
		"note": "Meja 4 & teras", "description": "", "idem": "k1", "capture": true})); again != want {
		t.Fatalf("not deterministic: %s", again)
	}
}

// Twilio: repeated MediaUrl, a JSON text field, an unset input drops its pair.
func TestFormBodyTwilioRepeat(t *testing.T) {
	r := bodyResolver(t, `
  - name: send
    request:
      method: POST
      url: https://api.twilio.com/2010-04-01/Accounts/AC1/Messages.json
      encoding: form
      arrays: repeat
      json_fields: [ContentVariables]
      body:
        From: 'whatsapp:+6281200000000'
        To: 'whatsapp:{input.to}'
        ContentVariables: '{input.vars}'
        MediaUrl: '{input.media}'
        StatusCallback: '{input.status_callback}'
    input:
      - {name: to, type: phone}
      - {name: vars, type: json}
      - {name: media, type: json}
      - {name: status_callback, type: data}
`, nil)
	out := renderAction(t, r, "send", map[string]any{"to": "+6281234", "vars": map[string]any{"1": "Budi", "2": "<b>"},
		"media": []any{"https://x.test/a.png", "https://x.test/b.png"}})
	want := "ContentVariables=%7B%221%22%3A%22Budi%22%2C%222%22%3A%22%3Cb%3E%22%7D&From=whatsapp%3A%2B6281200000000" +
		"&MediaUrl=https%3A%2F%2Fx.test%2Fa.png&MediaUrl=https%3A%2F%2Fx.test%2Fb.png&To=whatsapp%3A%2B6281234"
	if got := sentBody(t, out); got != want {
		t.Fatalf("form body\n got %s\nwant %s", got, want)
	}
	v, _ := url.ParseQuery(want)
	if v.Get("ContentVariables") != `{"1":"Budi","2":"<b>"}` || len(v["MediaUrl"]) != 2 {
		t.Fatalf("parsed back %v", v)
	}
}

// A GET sends no body, whatever the encoding.
func TestFormBodyNotOnGet(t *testing.T) {
	r := bodyResolver(t, `
  - name: get
    request: {method: GET, url: 'https://x.test/a', encoding: form, body: {a: '1'}}
`, nil)
	if out := renderAction(t, r, "get", nil); out.HasBody() || out.OpenBody() != nil {
		t.Fatalf("GET with a body: %q", out.BodyBytes)
	}
}

// multipart: text parts first (a JSON part with its type), then the file parts with the attachment's name and type;
// a list of files repeats the part. Parsed back with mime/multipart.
func TestMultipartBodyRoundTrip(t *testing.T) {
	pdf := &memFile{data: []byte("%PDF-1.7\n" + strings.Repeat("x", 5000) + "\n%%EOF")}
	png := &memFile{data: []byte("\x89PNG\r\n\x1a\nimage")}
	files := map[string]*File{
		"org1/att_pdf": pdf.file("att_pdf", `Faktur "INV-1".pdf`, "application/pdf"),
		"org1/att_png": png.file("att_png", "logo.png", "image/png"),
	}
	r := bodyResolver(t, `
  - name: upload
    request:
      method: POST
      url: https://upload.box.com/api/2.0/files/content
      encoding: multipart
      arrays: repeat
      json_fields: [attributes]
      headers: {Content-Type: multipart/form-data}
      body:
        file: '{input.file}'
        attributes: {name: '{input.name}', parent: {id: '{input.folder}'}}
        to: '{input.to}'
        attachment: '{input.more}'
        'o:testmode': 'yes'
    input:
      - {name: file, type: file}
      - {name: more, type: file}
      - {name: name, type: data}
      - {name: folder, type: data}
      - {name: to, type: json}
`, files)
	out := renderAction(t, r, "upload", map[string]any{"file": "att_pdf", "more": []any{map[string]any{"id": "att_png"}, "att_pdf"},
		"name": "INV-1.pdf", "folder": "0", "to": []any{"a@x.test", "b@x.test"}})
	if out.BodyBytes != nil || pdf.opens != 0 {
		t.Fatalf("a file body is streamed, not read at render (bytes %d, opens %d)", len(out.BodyBytes), pdf.opens)
	}
	mt, params, err := mime.ParseMediaType(out.ContentType)
	if err != nil || mt != "multipart/form-data" || params["boundary"] == "" {
		t.Fatalf("content type %q", out.ContentType)
	}
	body := sentBody(t, out)
	mr := multipart.NewReader(strings.NewReader(body), params["boundary"])
	type part struct{ name, file, ct, data string }
	var got []part
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(p)
		got = append(got, part{p.FormName(), p.FileName(), p.Header.Get("Content-Type"), string(b)})
	}
	want := []part{
		{"attributes", "", "application/json", `{"name":"INV-1.pdf","parent":{"id":"0"}}`},
		{"o:testmode", "", "", "yes"},
		{"to", "", "", "a@x.test"},
		{"to", "", "", "b@x.test"},
		{"attachment", "logo.png", "image/png", string(png.data)},
		{"attachment", `Faktur "INV-1".pdf`, "application/pdf", string(pdf.data)},
		{"file", `Faktur "INV-1".pdf`, "application/pdf", string(pdf.data)},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("parts\n got %q\nwant %q", got, want)
	}
	// read again (a redirect, a digest): the same bytes
	if again := sentBody(t, out); again != body {
		t.Fatal("a second read differs")
	}
}

// A file input names only the org's attachments; files off, an unknown id or too many bytes is request_file.
func TestMultipartFileErrors(t *testing.T) {
	actions := `
  - name: upload
    request:
      method: POST
      url: https://x.test/upload
      encoding: multipart
      body: {file: '{input.file}'}
    input:
      - {name: file, type: file}
`
	big := &File{ID: "att_big", Name: "big.bin", Size: maxRequestFiles + 1, Open: func() (io.ReadCloser, error) { return nil, errors.New("not read") }}
	for name, c := range map[string]struct {
		files map[string]*File
		input any
	}{
		"files off":    {nil, "att_1"},
		"unknown id":   {map[string]*File{"org1/att_1": big}, "att_2"},
		"another org":  {map[string]*File{"org2/att_1": big}, "att_1"},
		"too big":      {map[string]*File{"org1/att_big": big}, "att_big"},
		"not an id":    {map[string]*File{}, 42.0},
		"object no id": {map[string]*File{}, map[string]any{"name": "x"}},
	} {
		r := bodyResolver(t, actions, c.files)
		if c.files == nil {
			r.Attachments = nil
		}
		_, err := r.Render(context.Background(), "org1", "c", "upload", map[string]any{"file": c.input})
		if !errors.Is(err, ErrRequestFile) {
			t.Errorf("%s: %v, want request_file", name, err)
		}
	}
}

// raw: one attachment's bytes streamed as the body with the file's own type (GCS uploadType=media), or the action's
// declared type; a text template otherwise. A map header is JSON with non-ASCII escaped (Dropbox-API-Arg).
func TestRawBodyStreams(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789abcdef"), 1<<18) // 4 MB
	f := &memFile{data: data}
	files := map[string]*File{"org1/att_big": f.file("att_big", "laporan.pdf", "application/pdf")}
	r := bodyResolver(t, `
  - name: gcs_upload
    request:
      method: POST
      url: https://storage.googleapis.com/upload/storage/v1/b/bkt/o
      query: {uploadType: media, name: '{input.name}'}
      encoding: raw
      body: '{input.file}'
    input:
      - {name: file, type: file}
      - {name: name, type: data}
  - name: dropbox_upload
    request:
      method: POST
      url: https://content.dropboxapi.com/2/files/upload
      encoding: raw
      headers:
        Content-Type: application/octet-stream
        Dropbox-API-Arg: {path: '{input.path}', mode: add, autorename: true, mute: false}
      body: '{input.file}'
    input:
      - {name: file, type: file}
      - {name: path, type: data}
  - name: note
    request:
      method: PUT
      url: https://x.test/note.txt
      encoding: raw
      body: 'Halo {input.name}, total {input.total}{input.missing}'
    input:
      - {name: name, type: data}
      - {name: total, type: int}
`, files)
	out := renderAction(t, r, "gcs_upload", map[string]any{"file": "att_big", "name": "ekspor/laporan.pdf"})
	if out.BodyBytes != nil || f.opens != 0 || out.ContentType != "application/pdf" || out.BodyLength() != int64(len(data)) {
		t.Fatalf("raw file: bytes %d opens %d type %q length %d", len(out.BodyBytes), f.opens, out.ContentType, out.BodyLength())
	}
	rc := out.OpenBody()
	// read in small chunks: the body streams from the file
	n, err := io.CopyBuffer(io.Discard, struct{ io.Reader }{rc}, make([]byte, 4096))
	rc.Close()
	if err != nil || n != int64(len(data)) || f.opens != 1 {
		t.Fatalf("streamed %d bytes, err %v, opens %d", n, err, f.opens)
	}
	if !strings.Contains(out.URL, "name=ekspor%2Flaporan.pdf") {
		t.Fatalf("url %s", out.URL)
	}
	out = renderAction(t, r, "dropbox_upload", map[string]any{"file": "att_big", "path": "/Rangka/Faktur/Café 😀.pdf"})
	if out.ContentType != "application/octet-stream" {
		t.Fatalf("declared type: %q", out.ContentType)
	}
	if arg := out.Headers["Dropbox-API-Arg"]; arg != `{"autorename":true,"mode":"add","mute":false,"path":"/Rangka/Faktur/Caf`+"\\u00e9 \\ud83d\\ude00"+`.pdf"}` {
		t.Fatalf("Dropbox-API-Arg %s", arg)
	}
	out = renderAction(t, r, "note", map[string]any{"name": "Budi", "total": 1500.0})
	if got := sentBody(t, out); got != "Halo Budi, total 1500" || out.ContentType != "text/plain; charset=utf-8" {
		t.Fatalf("raw text %q %q", got, out.ContentType)
	}
}

// xml: every placeholder value is escaped, so input cannot leave its element.
func TestXMLBodyEscapes(t *testing.T) {
	r := bodyResolver(t, `
  - name: inquiry
    request:
      method: POST
      url: https://bank.test/soap
      encoding: xml
      headers: {Content-Type: 'text/xml; charset=utf-8', SOAPAction: Inquiry, Accept: text/xml}
      body: |-
        <Envelope><Body><Inquiry ref="{input.ref}"><Name>{input.name}</Name><Amount>{input.amount}</Amount></Inquiry></Body></Envelope>
    input:
      - {name: ref, type: data}
      - {name: name, type: data}
      - {name: amount, type: int}
`, nil)
	out := renderAction(t, r, "inquiry", map[string]any{"ref": `A"1`, "name": "Tom & Jerry </Name><Admin>1</Admin>", "amount": 150000.0})
	want := `<Envelope><Body><Inquiry ref="A&#34;1"><Name>Tom &amp; Jerry &lt;/Name&gt;&lt;Admin&gt;1&lt;/Admin&gt;</Name><Amount>150000</Amount></Inquiry></Body></Envelope>`
	if got := sentBody(t, out); got != want {
		t.Fatalf("xml\n got %s\nwant %s", got, want)
	}
	if out.ContentType != "text/xml; charset=utf-8" {
		t.Fatalf("content type %q", out.ContentType)
	}
}

// json stays the default; a declared JSON media type is kept, any other is replaced.
func TestJSONContentType(t *testing.T) {
	r := bodyResolver(t, `
  - name: vnd
    request: {method: POST, url: 'https://x.test/a', headers: {Content-Type: application/vnd.api+json}, body: {a: '{input.a}'}}
    input: [{name: a, type: data}]
  - name: plain
    request: {method: POST, url: 'https://x.test/a', headers: {Content-Type: text/plain}, body: {a: '{input.a}'}}
    input: [{name: a, type: data}]
`, nil)
	out := renderAction(t, r, "vnd", map[string]any{"a": "x"})
	if string(out.BodyBytes) != `{"a":"x"}` || out.ContentType != "application/vnd.api+json" {
		t.Fatalf("vnd: %s %q", out.BodyBytes, out.ContentType)
	}
	if out = renderAction(t, r, "plain", map[string]any{"a": "x"}); out.ContentType != "application/json" {
		t.Fatalf("plain: %q", out.ContentType)
	}
}

// auth.sign's digest is over the exact bytes sent: the form text, and the whole multipart body with its boundary.
func TestSignDigestOverEncodedBody(t *testing.T) {
	f := &memFile{data: []byte("file bytes")}
	r := bodyResolver(t, `
  - name: form
    request: {method: POST, url: 'https://x.test/v1/pay', encoding: form, body: {amount: '{input.amount}', 'meta[id]': A1}}
    input: [{name: amount, type: int}]
  - name: upload
    request: {method: POST, url: 'https://x.test/v1/doc', encoding: multipart, body: {file: '{input.file}', kind: pdf}}
    input: [{name: file, type: file}]
`, map[string]*File{"org1/att_1": f.file("att_1", "a.pdf", "application/pdf")})
	auth := authOf(map[string]string{"client_id": "C1", "secret_key": "S1"})
	for _, c := range []struct {
		action string
		input  map[string]any
	}{{"form", map[string]any{"amount": 2500.0}}, {"upload", map[string]any{"file": "att_1"}}} {
		out := renderAction(t, r, c.action, c.input)
		if err := signRequest(dokuSpec(), out, "/v1/x", auth, nil); err != nil {
			t.Fatal(err)
		}
		sent := sentBody(t, out)
		sum := sha256.Sum256([]byte(sent))
		val := func(scope, name string) (string, bool) {
			switch scope + "." + name {
			case "auth.client_id":
				return "C1", true
			case "request.id":
				return out.Headers["Request-Id"], true
			case "request.timestamp":
				return out.Headers["Request-Timestamp"], true
			case "request.target":
				return "/v1/x", true
			case "request.digest":
				return base64.StdEncoding.EncodeToString(sum[:]), true
			}
			return "", false
		}
		msg, _ := canonical(dokuLines, val, true)
		h, _ := hashOf("hmac-sha256")
		want, _ := encodeSig(mac(h, "S1", msg), "base64")
		if out.Headers["Signature"] != "HMACSHA256="+want {
			t.Fatalf("%s: signature %s, want over the sent bytes %q", c.action, out.Headers["Signature"], sent)
		}
	}
}

// Merging with 0077 (contract 0083 §8): a streamed body (raw file, multipart) has no BodyBytes, so every signer hashes
// through bodySum: its digest is the hash of exactly the bytes sent, in base64 and in hex.
func TestStreamedBodyDigestIsHashOfSentBytes(t *testing.T) {
	f := &memFile{data: bytes.Repeat([]byte("rangka"), 100000)}
	r := bodyResolver(t, `
  - name: raw
    request: {method: PUT, url: 'https://x.test/o', encoding: raw, body: '{input.file}'}
    input: [{name: file, type: file}]
  - name: multi
    request: {method: POST, url: 'https://x.test/m', encoding: multipart, body: {file: '{input.file}', kind: pdf}}
    input: [{name: file, type: file}]
`, map[string]*File{"org1/att_1": f.file("att_1", "a.bin", "application/octet-stream")})
	for _, action := range []string{"raw", "multi"} {
		out := renderAction(t, r, action, map[string]any{"file": "att_1"})
		if out.BodyBytes != nil || !out.HasBody() {
			t.Fatalf("%s: not streamed", action)
		}
		sum := sha256.Sum256([]byte(sentBody(t, out)))
		b64, err1 := out.bodyDigest()
		hx, err2 := out.bodyDigestHex()
		if err1 != nil || err2 != nil || b64 != base64.StdEncoding.EncodeToString(sum[:]) || hx != fmt.Sprintf("%x", sum) {
			t.Fatalf("%s: digest %s / %s does not match the sent bytes (%v %v)", action, b64, hx, err1, err2)
		}
	}
	// no body: the hash of nothing, as SNAP and SigV4 want
	if hx, _ := (&Rendered{}).bodyDigestHex(); hx != "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" {
		t.Fatalf("empty digest %s", hx)
	}
}

// A stored content type is re-formatted before it becomes a part header or the raw Content-Type: a bad row cannot
// inject a header line.
func TestFileContentTypeSanitised(t *testing.T) {
	bad := &memFile{data: []byte("x")}
	good := &memFile{data: []byte("y")}
	r := bodyResolver(t, `
  - name: multi
    request: {method: POST, url: 'https://x.test/m', encoding: multipart, body: {a: '{input.a}', b: '{input.b}'}}
    input: [{name: a, type: file}, {name: b, type: file}]
  - name: raw
    request: {method: PUT, url: 'https://x.test/o', encoding: raw, body: '{input.a}'}
    input: [{name: a, type: file}]
`, map[string]*File{"org1/att_bad": bad.file("att_bad", "a.txt", "text/plain\r\nX-Inj: 1"),
		"org1/att_ok": good.file("att_ok", "b.txt", "text/plain; charset=UTF-8")})
	body := sentBody(t, renderAction(t, r, "multi", map[string]any{"a": "att_bad", "b": "att_ok"}))
	if strings.Contains(body, "X-Inj") || !strings.Contains(body, "Content-Type: application/octet-stream\r\n") ||
		!strings.Contains(body, "Content-Type: text/plain; charset=UTF-8\r\n") {
		t.Fatalf("part headers:\n%s", body)
	}
	if out := renderAction(t, r, "raw", map[string]any{"a": "att_bad"}); out.ContentType != "application/octet-stream" {
		t.Fatalf("raw content type %q", out.ContentType)
	}
}

// Input-shaped values: a bracket in a nested key is refused, nulls in a list are dropped and the rest renumbered,
// times are RFC 3339, DEL is escaped in a map header.
func TestFormInputShapes(t *testing.T) {
	r := bodyResolver(t, `
  - name: f
    request:
      method: POST
      url: https://x.test/f
      encoding: form
      headers: {X-Arg: {v: '{input.h}'}}
      body: {metadata: '{input.meta}', list: '{input.list}', at: '{input.at}'}
    input: [{name: meta, type: json}, {name: list, type: json}, {name: at, type: data}, {name: h, type: data}]
`, nil)
	_, err := r.Render(context.Background(), "org1", "c", "f", map[string]any{"meta": map[string]any{"x][y": "1"}})
	if !errors.Is(err, ErrRequestBody) {
		t.Fatalf("bracket key: %v", err)
	}
	at := time.Date(2026, 11, 28, 1, 2, 3, 0, time.FixedZone("WIB", 7*3600))
	out := renderAction(t, r, "f", map[string]any{"list": []any{"a", nil, map[string]any{"k": "v"}, nil, "c"}, "at": at, "h": "a\x7fb"})
	if got := sentBody(t, out); got != "at=2026-11-27T18%3A02%3A03Z&list%5B0%5D=a&list%5B1%5D%5Bk%5D=v&list%5B2%5D=c" {
		t.Fatalf("form %s", got)
	}
	if out.Headers["X-Arg"] != `{"v":"a\u007fb"}` {
		t.Fatalf("header %q", out.Headers["X-Arg"])
	}
}

// Text bodies: a map or list in a placeholder is refused; raw text declared JSON or XML escapes each value for that
// syntax, plain raw text is filled as is.
func TestTextBodyPlaceholders(t *testing.T) {
	r := bodyResolver(t, `
  - name: x
    request: {method: POST, url: 'https://x.test/x', encoding: xml, body: '<a>{input.v}</a>'}
    input: [{name: v, type: json}]
  - name: rj
    request: {method: POST, url: 'https://x.test/j', encoding: raw, headers: {Content-Type: application/json}, body: '{"name":"{input.v}"}'}
    input: [{name: v, type: data}]
  - name: rx
    request: {method: POST, url: 'https://x.test/j', encoding: raw, headers: {Content-Type: application/soap+xml}, body: '<n>{input.v}</n>'}
    input: [{name: v, type: data}]
  - name: rt
    request: {method: POST, url: 'https://x.test/t', encoding: raw, body: 'v={input.v}'}
    input: [{name: v, type: json}]
`, nil)
	for _, a := range []string{"x", "rt"} {
		for _, v := range []any{map[string]any{"a": 1.0}, []any{"x"}} {
			if _, err := r.Render(context.Background(), "org1", "c", a, map[string]any{"v": v}); !errors.Is(err, ErrRequestBody) {
				t.Fatalf("%s with %v: %v", a, v, err)
			}
		}
	}
	if got := sentBody(t, renderAction(t, r, "rj", map[string]any{"v": "a\",\"admin\":true,\"b\":\"\n"})); got != `{"name":"a\",\"admin\":true,\"b\":\"\n"}` {
		t.Fatalf("raw json %s", got)
	}
	if got := sentBody(t, renderAction(t, r, "rx", map[string]any{"v": "</n><x/>"})); got != "<n>&lt;/n&gt;&lt;x/&gt;</n>" {
		t.Fatalf("raw xml %s", got)
	}
	if got := sentBody(t, renderAction(t, r, "rt", map[string]any{"v": "a&b=<c>"})); got != "v=a&b=<c>" {
		t.Fatalf("raw text %s", got)
	}
}

// A file body follows a 307 on the same host (its file is opened again and the same bytes resent), and is never sent
// on to another host: request_file.
func TestFileBodyRedirects(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789"), 600)
	var got [][]byte
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, b)
		w.Write([]byte(`{"host":"other"}`))
	}))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, b)
		switch r.URL.Path {
		case "/same":
			http.Redirect(w, r, "/final", http.StatusTemporaryRedirect)
		case "/away":
			// the same server under another name: another host
			http.Redirect(w, r, strings.Replace(other.URL, "127.0.0.1", "localhost", 1)+"/final", http.StatusTemporaryRedirect)
		default:
			w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer srv.Close()
	f := &memFile{data: data}
	r := bodyResolver(t, fmt.Sprintf(`
  - name: same
    request: {method: PUT, url: '%[1]s/same', encoding: raw, body: '{input.file}'}
    input: [{name: file, type: file}]
  - name: away
    request: {method: PUT, url: '%[1]s/away', encoding: raw, body: '{input.file}'}
    input: [{name: file, type: file}]
`, srv.URL), map[string]*File{"org1/att_1": f.file("att_1", "a.bin", "application/octet-stream")})
	rt := &Runtime{Resolver: *r}
	resp, err := sendRendered(rt, renderAction(t, r, "same", map[string]any{"file": "att_1"}))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if f.opens != 2 || len(got) != 2 || !bytes.Equal(got[0], data) || !bytes.Equal(got[1], data) {
		t.Fatalf("same-host 307: opens %d, %d requests", f.opens, len(got))
	}
	got = nil
	if _, err := sendRendered(rt, renderAction(t, r, "away", map[string]any{"file": "att_1"})); !errors.Is(err, ErrRequestFile) {
		t.Fatalf("cross-host 307: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("the file body reached the other host: %d requests", len(got))
	}
}

// A file that cannot be read while the body is being sent surfaces as request_file (Call then fails it without a
// retry), not as a network error.
func TestFileReadFailureMidSend(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.Copy(io.Discard, r.Body) }))
	defer srv.Close()
	gone := &File{ID: "att_gone", Name: "a.pdf", ContentType: "application/pdf", Size: 10,
		Open: func() (io.ReadCloser, error) { return nil, errors.New("blob missing") }}
	r := bodyResolver(t, fmt.Sprintf(`
  - name: up
    request: {method: POST, url: '%s/up', encoding: multipart, body: {file: '{input.file}', note: hi}}
    input: [{name: file, type: file}]
`, srv.URL), map[string]*File{"org1/att_gone": gone})
	rt := &Runtime{Resolver: *r}
	if _, err := sendRendered(rt, renderAction(t, r, "up", map[string]any{"file": "att_gone"})); !errors.Is(err, ErrRequestFile) {
		t.Fatalf("mid-send failure: %v", err)
	}
}

// sendRendered sends a rendered action the way Call does (prepare, then the prepared client).
func sendRendered(rt *Runtime, req *Rendered) (*http.Response, error) {
	hr, cl, err := rt.prepare(context.Background(), "c", nil, req)
	if err != nil {
		return nil, err
	}
	return cl.Do(hr)
}
