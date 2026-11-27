package server

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// Contract 0002, refinement of 28 Nov 2026: a verify: block with no usable check fails closed. The validator refuses
// such a connector at load, so the test loads a valid one and then breaks its triggers in the loaded registry, the
// way a connector checked by an older validator would reach the runtime.
const verifyClosedConnector = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/connector.json
name: verifyclosed_test
label: {id: Verify closed test}
summary: {id: Penghubung uji untuk verify yang tertutup.}
version: 1.0.0
auth:
  type: basic
  fields:
    - {name: token, label: {id: Token}, secret: true}
triggers:
  - name: empty
    via: webhook
    verify: {header: X-Token, equals: token}
    emit: {ref: id}
  - name: typo
    via: webhook
    verify: {header: X-Token, equals: token}
    emit: {ref: id}
  - name: header_alone
    via: webhook
    verify: {header: X-Token, equals: token}
    emit: {ref: id}
  - name: sig_string
    via: webhook
    verify: {header: X-Token, equals: token}
    emit: {ref: id}
  - name: open
    via: webhook
    emit: {ref: id}
`

func TestWebhookVerifyFailsClosed(t *testing.T) {
	e := newEnv(t, false, func(apps, site string) {
		dir := filepath.Join(filepath.Dir(apps), "rangka-connectors", "verifyclosed_test")
		os.MkdirAll(dir, 0o755)
		if err := os.WriteFile(filepath.Join(dir, "connector.rk"), []byte(verifyClosedConnector), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	broken := map[string]map[string]any{
		"empty":        {},
		"typo":         {"signatur": map[string]any{"header": "X-Sig", "key": "token"}},
		"header_alone": {"header": "X-Token"},
		"sig_string":   {"signature": "X-Sig"},
	}
	for _, x := range meta.AsList(meta.AsMap(e.s.Engine.Reg().Connectors["verifyclosed_test"].Data)["triggers"]) {
		tr := meta.AsMap(x)
		if v, ok := broken[meta.Str(tr, "name")]; ok {
			tr["verify"] = v
		}
	}
	send := func(trigger, body string) int {
		req, _ := http.NewRequest("POST", e.ts.URL+"/hooks/kopi-senja/verifyclosed_test/"+trigger, bytes.NewReader([]byte(body)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Token", "anything")
		req.Header.Set("X-Sig", "anything")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	for name := range broken {
		if st := send(name, `{"id":"`+name+`"}`); st != 401 {
			t.Fatalf("%s: %d, want 401", name, st)
		}
	}
	// a trigger with no verify: key at all stays unverified (the confirm: connectors rely on it)
	if st := send("open", `{"id":"open-1"}`); st != 200 {
		t.Fatalf("no verify key: %d", st)
	}
	errs := dump(t, e, "select summary from rk_audit where kind = 'connector.error'")
	for name := range broken {
		if !strings.Contains(errs, name+": webhook refused (") {
			t.Fatalf("refusal of %s not audited: %s", name, errs)
		}
	}
	ev := dump(t, e, "select data::text from rk_audit where kind = 'connector.event'")
	for name := range broken {
		if strings.Contains(ev, `"`+name+`"`) {
			t.Fatalf("an event from %s: %s", name, ev)
		}
	}
}
