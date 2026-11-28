package server

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Contract 0095 §5: an EDI interchange posted as the raw body (body: edi). The signature is over the raw bytes; the
// tree is what for_each and emit read, one event per message.
const ediConnector = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/connector.json
name: edi_test
label: {id: EDI test}
summary: {id: Penghubung uji EDI.}
version: 1.0.0
auth:
  type: basic
  fields:
    - {name: hook_secret, label: {id: Hook secret}, secret: true}
triggers:
  - name: order_received
    via: webhook
    body: edi
    verify:
      signature: {header: X-Signature, alg: sha256, key: hook_secret}
    for_each: 'messages[]'
    emit:
      order_ref: edi_value(edi_segments(item, 'BGM')[0], 2)
      buyer_gln: "edi_segments(item, 'NAD').filter(s, edi_value(s, 1) == 'BY').map(s, edi_value(s, 2, 1))[0]"
      sender: interchange.sender
      lines: "edi_loops(item, 'LIN').map(l, {'gtin': edi_value(edi_segments(l, 'LIN')[0], 3, 1), 'qty': edi_value(edi_segments(l, 'QTY')[0], 1, 2)})"
`

const ediHookSecret = "edi-hook-secret-0095-test"

func TestEDIWebhook(t *testing.T) {
	t.Setenv("RANGKA_MASTER_KEY", testKEK(t))
	t.Setenv("RANGKA_MASTER_KEY_FILE", "")
	e := newEnv(t, false, func(apps, site string) {
		p := filepath.Join(site, "system.rk")
		b, _ := os.ReadFile(p)
		os.WriteFile(p, []byte(strings.Replace(string(b), "secrets: {driver: env}", "secrets: {driver: db}", 1)), 0o644)
		dir := filepath.Join(filepath.Dir(apps), "rangka-connectors", "edi_test")
		os.MkdirAll(dir, 0o755)
		if err := os.WriteFile(filepath.Join(dir, "connector.rk"), []byte(ediConnector), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	e.login()
	e.must(204, "PUT", "/api/v1/connectors/edi_test/auth/hook_secret", map[string]any{"value": ediHookSecret})
	const path = "/hooks/kopi-senja/edi_test/order_received"
	send := func(body []byte, signed bool) (int, string) {
		req, _ := http.NewRequest("POST", e.ts.URL+path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/EDIFACT")
		if signed {
			m := hmac.New(sha256.New, []byte(ediHookSecret))
			m.Write(body)
			req.Header.Set("X-Signature", hex.EncodeToString(m.Sum(nil)))
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	orders, err := os.ReadFile(filepath.Join("..", "edi", "testdata", "bol_orders.edi"))
	if err != nil {
		t.Fatal(err)
	}
	if st, _ := send(orders, false); st != 401 {
		t.Fatalf("unsigned: %d", st)
	}
	bad := bytes.Replace(orders, []byte("UNT+20+1"), []byte("UNT+19+1"), 1)
	if st, body := send(bad, true); st != 400 || !strings.Contains(body, "edi_envelope: segment 22 (UNT)") || strings.Contains(body, "BOL.COM") {
		t.Fatalf("bad count: %d %s", st, body)
	}
	if st, body := send([]byte(`{"order":"json"}`), true); st != 400 || !strings.Contains(body, "edi_syntax") {
		t.Fatalf("JSON on an EDI trigger: %d %s", st, body)
	}
	if st, body := send(orders, true); st != 200 {
		t.Fatalf("good interchange: %d %s", st, body)
	}
	// the same message again is a duplicate
	if st, _ := send(orders, true); st != 200 {
		t.Fatalf("resent: %d", st)
	}
	ev := dump(t, e, "select data::text from rk_audit where kind = 'connector.event'")
	for _, want := range []string{`"order_ref": "2050194"`, `"buyer_gln": "8712423020597"`, `"sender": "8712423020597"`, `"gtin": "8710103647232"`, `"qty": "2"`} {
		if !strings.Contains(ev, want) {
			t.Fatalf("event lacks %s: %s", want, ev)
		}
	}
	if strings.Count(ev, `"order_ref": "2050194"`) != 1 {
		t.Fatalf("duplicate not dropped: %s", ev)
	}
}
