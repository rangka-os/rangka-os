package server

import (
	"os"
	"strings"
	"testing"
)

// mintAppKey creates an app key as the owner and returns a client that sends it.
func mintAppKey(t *testing.T, e *env, scopes ...string) *env {
	t.Helper()
	r := e.must(201, "POST", "/api/v1/integration-keys", map[string]any{"name": "asisten", "scopes": scopes})
	if r.JSON["role"] != nil {
		t.Fatalf("an app key has no role: %s", r.Body)
	}
	return &env{t: t, ts: e.ts, token: r.JSON["token"].(string)}
}

// kopi-senja: customer is in core's menu, deal in crm's, sales_invoice in sales'.
func TestAppKeyLimitedPerApp(t *testing.T) {
	e := keyEnv(t, nil)
	key := mintAppKey(t, e, "api:read:app:core", "api:write:app:core", "api:read:app:crm")
	key.must(200, "GET", "/api/v1/r/customer", nil)
	key.must(201, "POST", "/api/v1/r/customer", map[string]any{"customer_name": "Dari kunci"})
	key.must(200, "GET", "/api/v1/r/deal", nil)
	for _, c := range []struct{ method, path string }{
		// an app without a grant, and one with only read
		{"GET", "/api/v1/r/sales_invoice"}, {"POST", "/api/v1/r/sales_invoice"}, {"PATCH", "/api/v1/r/sales_invoice/INV-2026-00043"},
		{"GET", "/api/v1/aggregate/sales_invoice"}, {"POST", "/api/v1/compute/sales_invoice"}, {"POST", "/api/v1/r/deal"},
		{"POST", "/api/v1/r/customer/CUST-0001/submit"}, {"DELETE", "/api/v1/r/customer/CUST-0001"},
		// administration
		{"GET", "/api/v1/changesets"}, {"POST", "/api/v1/changesets"}, {"GET", "/api/v1/approvals"},
		{"GET", "/api/v1/team"}, {"POST", "/api/v1/team"}, {"GET", "/api/v1/members/options"}, {"GET", "/api/v1/orgs/kopi-senja/members"},
		{"GET", "/api/v1/connectors/whatsapp_business/auth"}, {"PUT", "/api/v1/connectors/whatsapp_business/auth/access_token"},
		{"POST", "/api/v1/tokens"}, {"GET", "/api/v1/integration-keys"}, {"POST", "/api/v1/integration-keys"},
		{"GET", "/api/v1/export/r/customer"}, {"GET", "/api/v1/openapi.json"}, {"POST", "/mcp"},
	} {
		if r := key.do(c.method, c.path, map[string]any{}); r.Status != 403 || !strings.Contains(string(r.Body), "scope_limited") {
			t.Fatalf("%s %s: %d %s", c.method, c.path, r.Status, r.Body)
		}
	}

	m := key.must(200, "GET", "/api/v1/meta", nil).JSON
	models := m["models"].(map[string]any)
	if len(m["apps"].([]any)) != 2 || models["sales_invoice"] != nil || m["theme"] != nil || m["today"] == nil {
		t.Fatalf("meta: %d apps, invoice %v", len(m["apps"].([]any)), models["sales_invoice"])
	}
	if get(models, "customer", "can", "write") != true || get(models, "customer", "can", "delete") != false ||
		get(models, "deal", "can", "read") != true || get(models, "deal", "can", "write") != false {
		t.Fatalf("can: customer %v, deal %v", get(models, "customer", "can"), get(models, "deal", "can"))
	}
	if n := countRows(e, "select 1 from rk_members m join rk_users u on u.id = m.user_id where u.service and m.role = 'owner'"); n != 0 {
		t.Fatal("a key is an owner")
	}
}

func TestAppKeyEveryAppAndSubmit(t *testing.T) {
	e := keyEnv(t, nil)
	draft := mintAppKey(t, e, "api:read:app:*", "api:write:app:*")
	draft.must(200, "GET", "/api/v1/r/sales_invoice", nil)
	const submit = "/api/v1/r/sales_invoice/INV-2026-00043/submit"
	for _, path := range []string{submit, "/api/v1/r/sales_invoice/INV-2026-00043/cancel", "/api/v1/r/sales_invoice/submit"} {
		if r := draft.do("POST", path, map[string]any{}); r.Status != 403 || errCode(r) != "scope_limited" {
			t.Fatalf("%s without its own right: %d %s", path, r.Status, r.Body)
		}
	}
	full := mintAppKey(t, e, "api:read:app:*", "api:write:app:*", "api:submit:app:*")
	if r := full.do("POST", submit, map[string]any{}); r.Status == 401 || strings.Contains(string(r.Body), "scope_limited") {
		t.Fatalf("submit right: %d %s", r.Status, r.Body)
	}
}

func TestAppKeyProposes(t *testing.T) {
	e := keyEnv(t, nil)
	key := mintAppKey(t, e, "api:changes:propose")
	if n := len(rpc(key, 1, "tools/list", nil)["tools"].([]any)); n != 6 {
		t.Fatalf("%d tools", n)
	}
	call(key, "rangka_catalogue", nil)
	call(key, "rangka_get_file", map[string]any{"path": "apps/sales/app.rk"})
	ops := []any{map[string]any{"op": "patch", "path": "config.rk", "patch": []any{map[string]any{"op": "remove", "path": "/apps/2"}}}}
	cs := call(key, "rangka_changeset_propose", map[string]any{"title": "Lepas penjualan", "ops": ops, "author": map[string]any{"kind": "user", "id": "someone@example.com"}})
	if id, _ := get(cs, "author", "id").(string); !strings.HasSuffix(id, "@integration.invalid") || cs["status"] != "proposed" {
		t.Fatalf("proposed: %v", cs)
	}
	call(key, "rangka_changeset_validate", map[string]any{"id": cs["id"]})
	call(key, "rangka_changeset_status", map[string]any{"id": cs["id"]})

	own := e.must(201, "POST", "/api/v1/changesets", addRegion()).JSON
	for name, args := range map[string]map[string]any{
		"rangka_query":              {"model": "customer"},
		"rangka_approve":            {"id": "x", "decision": "approve"},
		"rangka_get_file":           {"path": "system.rk"},
		"rangka_changeset_propose":  addRegion(),
		"rangka_changeset_status":   {"id": own["id"]},
		"rangka_changeset_validate": {"id": own["id"]},
	} {
		res := rpc(key, 2, "tools/call", map[string]any{"name": name, "arguments": args})
		if text, _ := get(res, "content", 0, "text").(string); res["isError"] != true || !strings.Contains(text, "scope_limited") {
			t.Fatalf("%s: %v", name, res)
		}
	}
	// a person decides: the change set routes stay closed, and the right to propose reads no records
	id := cs["id"].(string)
	for _, path := range []string{"/api/v1/changesets/" + id + "/approve", "/api/v1/changesets/" + id + "/apply"} {
		if r := key.do("POST", path, map[string]any{}); r.Status != 403 {
			t.Fatalf("%s: %d %s", path, r.Status, r.Body)
		}
	}
	if r := key.do("GET", "/api/v1/r/customer", nil); r.Status != 403 {
		t.Fatalf("records: %d", r.Status)
	}
}

func TestAppKeyMinting(t *testing.T) {
	e := keyEnv(t, nil)
	for name, c := range map[string]struct {
		body map[string]any
		code string
	}{
		"with a role":      {map[string]any{"name": "k", "role": "sales_rep", "scopes": []any{"api:read:app:core"}}, "bad_request"},
		"with an outlet":   {map[string]any{"name": "k", "outlets": []any{"OUT-01"}, "scopes": []any{"api:read:app:core"}}, "bad_request"},
		"mixed scopes":     {map[string]any{"name": "k", "scopes": []any{"api:read:app:core", "api:read:customer"}}, "unknown_scope"},
		"unknown app":      {map[string]any{"name": "k", "scopes": []any{"api:read:app:nope"}}, "unknown_scope"},
		"the stored role":  {map[string]any{"name": "k", "role": "_app_key", "scopes": []any{"api:read:customer"}}, "unknown_role"},
		"no role no scope": {map[string]any{"name": "k", "scopes": []any{}}, "unknown_role"},
	} {
		if r := e.do("POST", "/api/v1/integration-keys", c.body); r.Status != 422 || errCode(r) != c.code {
			t.Fatalf("%s: %d %s", name, r.Status, r.Body)
		}
	}
	mintAppKey(t, e, "api:read:app:*")
	rows := e.must(200, "GET", "/api/v1/integration-keys", nil).JSON["data"].([]any)
	if len(rows) != 1 || get(rows, 0, "role") != nil {
		t.Fatalf("list: %v", rows)
	}
}

// An app installed while keys are in use is covered by a key for every app, and by no other.
func TestAppKeyAppInstalledLater(t *testing.T) {
	e := keyEnv(t, func(_, site string) {
		p := site + "/config.rk"
		b, _ := os.ReadFile(p)
		os.WriteFile(p, []byte(strings.Replace(string(b), "apps: [core, crm, sales]", "apps: [core, crm]", 1)), 0o644)
	})
	named := mintAppKey(t, e, "api:read:app:core", "api:read:app:crm")
	every := mintAppKey(t, e, "api:read:app:*")
	if r := every.do("GET", "/api/v1/r/sales_invoice", nil); r.Status != 403 {
		t.Fatalf("before the install: %d %s", r.Status, r.Body)
	}
	// the key proposes, the owner decides
	proposer := mintAppKey(t, e, "api:changes:propose")
	cs := call(proposer, "rangka_changeset_propose", map[string]any{"title": "Pasang penjualan", "ops": []any{map[string]any{"op": "patch",
		"path": "config.rk", "patch": []any{map[string]any{"op": "add", "path": "/apps/-", "value": "sales"}}}}})
	id := cs["id"].(string)
	call(proposer, "rangka_changeset_validate", map[string]any{"id": id})
	if p := call(proposer, "rangka_changeset_preview", map[string]any{"id": id}); p["status"] != "previewed" {
		t.Fatalf("preview: %v %v", p["status"], p["validation"])
	}
	for _, verb := range []string{"approve", "apply"} {
		if r := proposer.do("POST", "/api/v1/changesets/"+id+"/"+verb, nil); r.Status != 403 || errCode(r) != "scope_limited" {
			t.Fatalf("key %s: %d %s", verb, r.Status, r.Body)
		}
		e.must(200, "POST", "/api/v1/changesets/"+id+"/"+verb, nil)
	}
	every.must(200, "GET", "/api/v1/r/sales_invoice", nil)
	if r := named.do("GET", "/api/v1/r/sales_invoice", nil); r.Status != 403 || errCode(r) != "scope_limited" {
		t.Fatalf("key for two apps: %d %s", r.Status, r.Body)
	}
}

// What only an outlet role may do, a key may not, though its scope covers the app.
func TestAppKeyGetsNothingFromOutletRoles(t *testing.T) {
	e := keyEnv(t, func(apps, _ string) {
		role := "name: penjaga\nlabel: {id: Penjaga}\nscope: {field: [outlet], from: user.outlets}\n"
		if err := os.WriteFile(apps+"/crm/roles/penjaga.rk", []byte(role), 0o644); err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(apps+"/crm/models/activity.rk", os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteString("permissions:\n  - {role: penjaga, read: true, create: true, write: true}\n"); err != nil {
			t.Fatal(err)
		}
	})
	e.must(200, "GET", "/api/v1/r/activity", nil)
	key := mintAppKey(t, e, "api:read:app:*", "api:write:app:*")
	if r := key.do("GET", "/api/v1/r/activity", nil); r.Status != 403 || errCode(r) != "permission_denied" {
		t.Fatalf("outlet role's model: %d %s", r.Status, r.Body)
	}
	if get(key.must(200, "GET", "/api/v1/meta", nil).JSON, "models", "activity", "can", "read") != false {
		t.Fatal("meta offers the outlet role's model")
	}
	key.must(200, "GET", "/api/v1/r/deal", nil) // and the outlet role does not narrow the rest
}

// crm stands in for an app that is not about pay but carries it: a pay slip in its menu, pay in a table and a field of
// its deals, and a stock figure that is really kept in sales' invoices.
func payInCRM(t *testing.T) func(apps, site string) {
	return func(apps, _ string) {
		put := func(file, text string) {
			if err := os.WriteFile(apps+"/crm/models/"+file, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		put("payslip.rk", "name: payslip\nlabel: {id: Slip gaji}\nnaming: SLIP-{####}\ntitle_field: person\nsensitive: true\nfields:\n"+
			"  - {name: person, type: data, label: {id: Nama}}\n  - {name: net_pay, type: int, label: {id: Gaji bersih}}\n")
		put("deal_hour.rk", "name: deal_hour\nlabel: {id: Jam kerja}\nis_child: true\nfields:\n"+
			"  - {name: hours, type: int, label: {id: Jam}}\n  - {name: wage, type: int, label: {id: Upah}, sensitive: true}\n")
		edit := func(file, old, new string) {
			b, err := os.ReadFile(apps + "/crm/" + file)
			if err != nil || !strings.Contains(string(b), old) {
				t.Fatalf("%s: %v", file, err)
			}
			if err := os.WriteFile(apps+"/crm/"+file, []byte(strings.Replace(string(b), old, new, 1)), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		edit("app.rk", "items: [", "items: [payslip, ")
		edit("models/deal.rk", "fields:\n", "fields:\n  - {name: slip, type: link, to: payslip, label: {id: Slip}}\n"+
			"  - {name: day_wage, type: int, label: {id: Upah per hari}, sensitive: true}\n"+
			"  - {name: on_hand, type: int, label: {id: Stok}, in_list: true, kept_in: sales_invoice}\n"+
			"  - {name: work, type: table, of: deal_hour, label: {id: Jam}}\n")
	}
}

func TestAppKeySensitiveDataNeedsItsOwnRight(t *testing.T) {
	e := keyEnv(t, payInCRM(t))
	e.must(201, "POST", "/api/v1/r/payslip", map[string]any{"person": "Rahasia Budi", "net_pay": 7654321})
	deal := e.must(200, "GET", "/api/v1/r/deal?limit=1", nil).JSON["data"].([]any)[0].(map[string]any)["name"].(string)
	path := "/api/v1/r/deal/" + deal
	e.must(200, "PATCH", path, map[string]any{"slip": "SLIP-0001", "day_wage": 222333, "on_hand": 5, "work": []any{map[string]any{"hours": 8, "wage": 444555}}})

	q := func(s string) string {
		return strings.NewReplacer(" ", "%20", "'", "%27", "=", "%3D", ">", "%3E", "&", "%26").Replace(s)
	}
	rows := func(k *env, query string) int {
		return len(k.must(200, "GET", "/api/v1/r/deal?"+query, nil).JSON["data"].([]any))
	}
	for name, scopes := range map[string][]string{
		"the app that carries it": {"api:read:app:crm", "api:write:app:crm"},
		"every app":               {"api:read:app:*", "api:write:app:*", "api:submit:app:*", "api:changes:propose"},
		"another app's right":     {"api:read:app:crm", "api:write:app:crm", "api:sensitive:app:core"},
	} {
		key := mintAppKey(t, e, scopes...)
		for _, c := range []struct{ method, path string }{
			{"GET", "/api/v1/r/payslip"}, {"GET", "/api/v1/r/payslip/SLIP-0001"}, {"GET", "/api/v1/aggregate/payslip?fn=sum:net_pay"},
			{"POST", "/api/v1/r/payslip"}, {"PATCH", "/api/v1/r/payslip/SLIP-0001"}, {"POST", "/api/v1/compute/payslip"},
			{"GET", "/api/v1/export/r/payslip"}, {"GET", "/api/v1/r/payslip/SLIP-0001/versions"}, {"GET", "/api/v1/openapi.json"},
		} {
			if r := key.do(c.method, c.path, map[string]any{}); r.Status != 403 || errCode(r) != "scope_limited" {
				t.Fatalf("%s: %s %s: %d %s", name, c.method, c.path, r.Status, r.Body)
			}
		}
		// every answer about the deal leaves the pay out
		for _, r := range []*resp{key.must(200, "GET", path, nil), key.must(200, "GET", "/api/v1/r/deal?limit=200", nil),
			key.must(200, "POST", "/api/v1/compute/deal", map[string]any{"slip": "SLIP-0001"}),
			key.must(200, "PATCH", path, map[string]any{"day_wage": 1, "on_hand": 9}),
			key.must(200, "GET", "/api/v1/aggregate/deal?group=slip", nil)} {
			for _, secret := range []string{"222333", "444555", "7654321", "Rahasia", "day_wage", "on_hand"} {
				if strings.Contains(string(r.Body), secret) {
					t.Fatalf("%s: %q in %s", name, secret, r.Body)
				}
			}
		}
		// nor can it be found out by asking
		for _, fn := range []string{"fn=sum:day_wage", "fn=max:on_hand", "group=day_wage"} {
			if r := key.do("GET", "/api/v1/aggregate/deal?"+fn, nil); r.Status != 403 {
				t.Fatalf("%s: aggregate %s: %d %s", name, fn, r.Status, r.Body)
			}
		}
		for _, f := range []string{"day_wage == 222333", "slip.net_pay == 7654321", "slip.net_pay > 1", "work.exists(w, w.wage == 444555)", "on_hand == 5"} {
			if n := rows(key, "filter="+q(f)); n != 0 {
				t.Fatalf("%s: filter %s finds %d", name, f, n)
			}
		}
		if rows(key, "q=Rahasia") != 0 || rows(key, "q=222333") != 0 {
			t.Fatalf("%s: search finds the pay", name)
		}
		described := key.must(200, "GET", "/api/v1/meta", nil)
		models := described.JSON["models"].(map[string]any)
		if !strings.Contains(string(described.Body), `"no_access":[{"label":{"id":"Slip gaji"},"name":"payslip"}]`) {
			t.Fatalf("%s: meta does not say the pay slip is held back", name)
		}
		if models["payslip"] != nil {
			t.Fatalf("%s: meta describes the pay slip", name)
		}
		if f := fieldOf(models, "deal", "day_wage"); f["no_access"] != true || f["label"] == nil {
			t.Fatalf("%s: day_wage in meta: %v", name, f)
		}
		if f := fieldOf(models, "deal_hour", "wage"); f["no_access"] != true {
			t.Fatalf("%s: wage in meta: %v", name, f)
		}
		// a figure kept elsewhere: no access without the app that keeps it, else where to read it
		if f := fieldOf(models, "deal", "on_hand"); f["kept_in"] != "sales_invoice" || (f["no_access"] == true) != (name != "every app") {
			t.Fatalf("%s: on_hand in meta: %v", name, f)
		}
	}
	// what the key sent for closed fields was dropped, not stored
	if r := e.must(200, "GET", path, nil).JSON; r["day_wage"] != float64(222333) || r["on_hand"] != float64(5) || get(r, "work", 0, "wage") != float64(444555) {
		t.Fatalf("stored: %v", r)
	}

	// with the right, and still only in the app it names
	open := mintAppKey(t, e, "api:read:app:crm", "api:sensitive:app:crm", "api:changes:propose")
	open.must(200, "GET", "/api/v1/r/payslip/SLIP-0001", nil)
	if r := open.must(200, "GET", path, nil).JSON; r["day_wage"] != float64(222333) || get(r, "work", 0, "wage") != float64(444555) || r["on_hand"] != nil {
		t.Fatalf("with the right: %v", r)
	}
	if rows(open, "filter="+q("slip.net_pay == 7654321")) != 1 {
		t.Fatal("with the right the link opens")
	}
	if r := open.do("POST", "/api/v1/r/payslip", map[string]any{}); r.Status != 403 {
		t.Fatalf("the right to see is no right to write: %d", r.Status)
	}
	closed := mintAppKey(t, e, "api:read:app:*", "api:changes:propose")
	for k, want := range map[*env]bool{open: false, closed: true} {
		for _, x := range call(k, "rangka_catalogue", nil)["apps"].([]any) {
			if a := x.(map[string]any); a["name"] == "crm" && (a["sensitive"] != true || (a["sensitive_closed"] == true) != want) || a["name"] == "core" && a["sensitive_closed"] != nil {
				t.Fatalf("catalogue: %v %v, want %v", a["name"], a["sensitive_closed"], want)
			}
		}
	}
	// never for every app at once
	if r := e.do("POST", "/api/v1/integration-keys", map[string]any{"name": "k", "scopes": []any{"api:read:app:*", "api:sensitive:app:*"}}); r.Status != 422 || errCode(r) != "unknown_scope" {
		t.Fatalf("sensitive for every app: %d %s", r.Status, r.Body)
	}
	// people keep what their roles give them
	if r := e.must(200, "GET", "/api/v1/openapi.json", nil); !strings.Contains(string(r.Body), `"x-rangka-kept-in":"sales_invoice"`) {
		t.Fatal("openapi does not say where the figure is kept")
	}
}

func fieldOf(models map[string]any, model, field string) map[string]any {
	l, _ := get(models, model, "fields").([]any)
	for _, x := range l {
		if f := x.(map[string]any); f["name"] == field {
			return f
		}
	}
	return nil
}
