package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Contract 0081 §5: the mapping routes, for people who may propose change sets.

const siteHubspotDeal = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/mapping.json
name: hubspot_deal
label: {id: Deal HubSpot ke peluang}
source: {connector: hubspot, trigger: deal_modified}
target: deal
key: contact_person
fields:
  contact_person: source.hubspot_id
  deal_name: source.deal_name
  customer: "'CUST-0012'"
  value: source.amount
  stage:
    from: source.stage
    values: {appointmentscheduled: qualified, closedlost: lost}
    default: prospect
`

func mappingEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t, false, func(apps, site string) {
		if err := os.MkdirAll(filepath.Join(site, "mappings"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(site, "mappings", "hubspot_deal.rk"), []byte(siteHubspotDeal), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	e.login()
	return e
}

func dealCount(e *env, filter string) int {
	r := e.must(200, "GET", "/api/v1/r/deal?filter="+strings.ReplaceAll(filter, " ", "%20"), nil)
	return int(r.JSON["total"].(float64))
}

func TestMappingRoutes(t *testing.T) {
	e := mappingEnv(t)
	list := e.must(200, "GET", "/api/v1/mappings", nil).JSON["data"].([]any)
	if len(list) != 1 || get(list[0], "name") != "hubspot_deal" || get(list[0], "app") != "site" || get(list[0], "file") != "mappings/hubspot_deal.rk" ||
		get(list[0], "source", "trigger") != "deal_modified" || get(list[0], "target") != "deal" {
		t.Fatalf("list: %v", list)
	}
	if l := e.must(200, "GET", "/api/v1/mappings?connector=moka", nil).JSON["data"].([]any); len(l) != 0 {
		t.Fatalf("filter: %v", l)
	}
	d := e.must(200, "GET", "/api/v1/mappings/hubspot_deal", nil).JSON
	if !strings.Contains(strings.Join(anyStrings(d["source_fields"]), ","), "deal_name") || d["source_declared"] != true || d["site_file"] != true ||
		d["site_path"] != "mappings/hubspot_deal.rk" || d["sha"] == "" || !strings.Contains(d["text"].(string), "hubspot_deal") || d["sample"] != nil {
		t.Fatalf("detail: %v", d)
	}
	var stage map[string]any
	for _, f := range d["target_fields"].([]any) {
		switch get(f, "name") {
		case "stage":
			stage = f.(map[string]any)
		case "probability", "weighted_value":
			t.Fatalf("computed field offered: %v", f)
		}
	}
	if stage == nil || len(stage["options"].([]any)) != 6 {
		t.Fatalf("stage: %v", stage)
	}
	e.must(404, "GET", "/api/v1/mappings/nope", nil)

	// a sample in the body: the record that would be saved, nothing written
	before := dealCount(e, "contact_person == 'H-1'")
	p := e.must(200, "POST", "/api/v1/mappings/preview", map[string]any{"name": "hubspot_deal",
		"sample": map[string]any{"hubspot_id": "H-1", "deal_name": "Kopi Kenangan", "amount": 900000, "stage": "appointmentscheduled"}}).JSON
	if p["sample_from"] != "body" || p["action"] != "create" || get(p, "record", "deal_name") != "Kopi Kenangan" || get(p, "record", "stage") != "qualified" ||
		len(p["errors"].([]any)) != 0 || len(p["problems"].([]any)) != 0 {
		t.Fatalf("preview: %v", p)
	}
	if dealCount(e, "contact_person == 'H-1'") != before {
		t.Fatal("preview wrote a deal")
	}

	// the last event the org received from the trigger is the sample
	ctx := context.Background()
	if err := store.Audit(ctx, e.s.DB, "kopi-senja", "connector:hubspot", "connector.event", "connector/hubspot", "deal_modified",
		map[string]any{"trigger": "deal_modified", "event": map[string]any{"hubspot_id": "H-2", "deal_name": "Dari HubSpot", "stage": "closedlost"}}); err != nil {
		t.Fatal(err)
	}
	d = e.must(200, "GET", "/api/v1/mappings/hubspot_deal", nil).JSON
	if get(d, "sample", "event", "hubspot_id") != "H-2" {
		t.Fatalf("sample: %v", d["sample"])
	}
	p = e.must(200, "POST", "/api/v1/mappings/preview", map[string]any{"name": "hubspot_deal"}).JSON
	// a lost deal needs a reason (rule lost_needs_reason): no record, the issue
	if p["sample_from"] != "last_event" || p["record"] != nil || get(p, "values", "stage") != "lost" || get(p, "errors", 0, "rule") != "lost_needs_reason" {
		t.Fatalf("preview of the last event: %v", p)
	}

	// a draft with a validator error answers its problems and runs nothing
	draft := map[string]any{"name": "hubspot_deal", "source": map[string]any{"connector": "hubspot", "trigger": "deal_modified"}, "target": "deal",
		"fields": map[string]any{"deal_name": "source.dealname", "customer": "'CUST-0012'", "tidak_ada": "1"}}
	p = e.must(200, "POST", "/api/v1/mappings/preview", map[string]any{"mapping": draft, "sample": map[string]any{"deal_name": "x"}}).JSON
	codes := []string{}
	for _, it := range p["problems"].([]any) {
		codes = append(codes, get(it, "code").(string))
	}
	if strings.Join(codes, ",") != "mapping_source_field,unknown_field" || p["record"] != nil || get(p, "problems", 0, "file") != "mappings/hubspot_deal.rk" {
		t.Fatalf("draft problems: %v", p)
	}
	// a valid draft runs
	draft["fields"] = map[string]any{"deal_name": "source.deal_name + ' (draf)'", "customer": "'CUST-0012'"}
	p = e.must(200, "POST", "/api/v1/mappings/preview", map[string]any{"mapping": draft, "sample": map[string]any{"deal_name": "Teh"}}).JSON
	if get(p, "record", "deal_name") != "Teh (draf)" || len(p["problems"].([]any)) != 0 {
		t.Fatalf("draft preview: %v", p)
	}

	// the Console's change: replace the site file through a change set (layer 4, medium: no money field)
	text := strings.Replace(siteHubspotDeal, "default: prospect", "default: qualified", 1)
	text = strings.Replace(text, "  value: source.amount\n", "", 1)
	cs := e.must(201, "POST", "/api/v1/changesets", map[string]any{"title": "Ubah pemetaan deal HubSpot", "reason": "tahap bawaan",
		"ops": []any{map[string]any{"op": "replace", "path": "mappings/hubspot_deal.rk", "content": text, "base": d["sha"]}}}).JSON
	if cs["risk"] != "medium" || get(cs, "layers", 0) != float64(4) {
		t.Fatalf("change set: %v", cs)
	}
	v := e.must(200, "POST", "/api/v1/changesets/"+cs["id"].(string)+"/validate", nil).JSON
	if v["status"] != "validated" {
		t.Fatalf("validate: %v", v)
	}
}

// A sales_rep and a plain API token may not read or preview mappings.
func TestMappingRoutesNeedPropose(t *testing.T) {
	e := mappingEnv(t)
	rep := repEnv(t, e)
	for _, r := range []*resp{rep.do("GET", "/api/v1/mappings", nil), rep.do("GET", "/api/v1/mappings/hubspot_deal", nil),
		rep.do("POST", "/api/v1/mappings/preview", map[string]any{"name": "hubspot_deal", "sample": map[string]any{}})} {
		if r.Status != 403 || get(r.JSON, "error", "code") != "permission_denied" {
			t.Fatalf("sales_rep: %d %s", r.Status, r.Body)
		}
	}
	tok := e.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "cli"}).JSON["token"].(string)
	if r := (&env{t: t, ts: e.ts, token: tok}).do("GET", "/api/v1/mappings", nil); r.Status != 403 {
		t.Fatalf("api token: %d %s", r.Status, r.Body)
	}
}

// A proposer who is not the owner sees the preview as the records API shows records to them (review I3): fields
// hidden from their role are left out, and a record outside what they may read is never matched or shown.
func TestMappingPreviewAsProposer(t *testing.T) {
	e := newEnv(t, false, func(apps, site string) {
		p := filepath.Join(site, "config.rk")
		b, _ := os.ReadFile(p)
		txt := strings.Replace(string(b), "schema/0.4/config.json", "schema/0.5/config.json", 1)
		txt = strings.Replace(txt, "approvers: [owner, sales_manager]}", "approvers: [owner, sales_manager], proposers: [sales_rep]}", 1)
		if err := os.WriteFile(p, []byte(txt), 0o644); err != nil {
			t.Fatal(err)
		}
		dp := filepath.Join(apps, "crm", "models", "deal.rk")
		d, _ := os.ReadFile(dp)
		d = []byte(strings.Replace(string(d), "  - name: source\n    type: data\n", "  - name: source\n    type: data\n    hidden_for: [sales_manager, sales_rep]\n", 1))
		if err := os.WriteFile(dp, d, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(site, "mappings"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(site, "mappings", "hubspot_deal.rk"), []byte(siteHubspotDeal), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	e.login()
	mine := e.must(201, "POST", "/api/v1/r/deal", map[string]any{"deal_name": "Milik saya", "customer": "CUST-0012", "contact_person": "H-7",
		"source": "rahasia", "owner": "USR-001", "expected_close": "2026-12-01"}).JSON["name"].(string)
	theirs := e.must(201, "POST", "/api/v1/r/deal", map[string]any{"deal_name": "Milik Rina", "customer": "CUST-0012", "contact_person": "H-8",
		"source": "rahasia", "owner": "USR-002", "expected_close": "2026-12-01"}).JSON["name"].(string)
	// the owner sees the hidden field (so the check below is not vacuous)
	p := e.must(200, "POST", "/api/v1/mappings/preview", map[string]any{"name": "hubspot_deal", "sample": map[string]any{"hubspot_id": "H-7", "deal_name": "Ganti"}}).JSON
	if p["match"] != mine || get(p, "record", "source") != "rahasia" {
		t.Fatalf("owner preview: %v", p)
	}
	mgr := proposerEnv(t, e, "manager@example.test", "sales_manager") // reads every deal; source is hidden from the role
	p = mgr.must(200, "POST", "/api/v1/mappings/preview", map[string]any{"name": "hubspot_deal", "sample": map[string]any{"hubspot_id": "H-7", "deal_name": "Ganti"}}).JSON
	if p["match"] != mine || get(p, "record", "deal_name") != "Ganti" {
		t.Fatalf("proposer preview: %v", p)
	}
	if _, has := p["record"].(map[string]any)["source"]; has {
		t.Fatalf("a field hidden from the proposer is shown: %v", p["record"])
	}
	// a sales_rep proposer reads only their own deals (permission if: owner == user.name): the key lookup never
	// matches another person's deal, and nothing of it comes back
	rep := proposerEnv(t, e, "rep2@example.test", "sales_rep")
	r := rep.do("POST", "/api/v1/mappings/preview", map[string]any{"name": "hubspot_deal", "sample": map[string]any{"hubspot_id": "H-8", "deal_name": "Ganti"}})
	if strings.Contains(string(r.Body), theirs) || strings.Contains(string(r.Body), "rahasia") || strings.Contains(string(r.Body), "Milik Rina") {
		t.Fatalf("a record the proposer may not read leaks through the preview: %d %s", r.Status, r.Body)
	}
}

// proposerEnv signs in a new member of kopi-senja with role.
func proposerEnv(t *testing.T, e *env, email, role string) *env {
	t.Helper()
	if _, err := auth.EnsureUser(context.Background(), e.s.DB, email, role, "rangka-demo", "kopi-senja", role, ""); err != nil {
		t.Fatal(err)
	}
	x := &env{t: t, ts: e.ts, jar: newJar()}
	x.must(200, "POST", "/auth/login", map[string]any{"email": email, "password": "rangka-demo"})
	return x
}

// The preview's caller-supplied CEL and sample are bounded (review I4): a deep expression is an issue, not a crash; a
// costly one stops at its budget; an oversized request is 413.
func TestMappingPreviewLimits(t *testing.T) {
	e := mappingEnv(t)
	draft := func(expr string) map[string]any {
		return map[string]any{"name": "hubspot_deal", "source": map[string]any{"connector": "hubspot", "trigger": "deal_modified"}, "target": "deal",
			"fields": map[string]any{"deal_name": expr, "customer": "'CUST-0012'"}}
	}
	deep := strings.Repeat("(", 600) + "source.deal_name" + strings.Repeat(")", 600)
	p := e.must(200, "POST", "/api/v1/mappings/preview", map[string]any{"mapping": draft(deep), "sample": map[string]any{"deal_name": "x"}}).JSON
	if msg, _ := get(p, "errors", 0, "message").(string); get(p, "errors", 0, "code") != "mapping_eval" || !strings.Contains(msg, "nested deeper") {
		t.Fatalf("deep expression: %v", p)
	}
	// an action source whose output declares a list (hubspot upsert_objects: results)
	costly := draft("string(source.results.map(a, source.results.map(b, source.results.map(c, 1))).size())")
	costly["source"] = map[string]any{"connector": "hubspot", "action": "upsert_objects"}
	p = e.must(200, "POST", "/api/v1/mappings/preview", map[string]any{"mapping": costly, "sample": map[string]any{"results": make([]any, 300)}}).JSON
	if msg, _ := get(p, "errors", 0, "message").(string); get(p, "errors", 0, "code") != "mapping_eval" || !strings.Contains(msg, "too much work") {
		t.Fatalf("costly expression: %v", p)
	}
	long := draft("'" + strings.Repeat("a", 2100) + "'")
	p = e.must(200, "POST", "/api/v1/mappings/preview", map[string]any{"mapping": long, "sample": map[string]any{}}).JSON
	if probs, _ := p["problems"].([]any); len(probs) == 0 || get(probs[0], "code") != "schema" || p["record"] != nil {
		t.Fatalf("an expression over 2000 characters: %v", p)
	}
	r := e.do("POST", "/api/v1/mappings/preview", map[string]any{"name": "hubspot_deal", "sample": map[string]any{"pad": strings.Repeat("x", 300<<10)}})
	if r.Status != 413 || get(r.JSON, "error", "code") != "body_too_large" {
		t.Fatalf("oversized request: %d %s", r.Status, r.Body)
	}
}

// Re-review R1: a preview sample with a list over 1,000 items is refused before anything runs.
func TestMappingPreviewSampleCap(t *testing.T) {
	e := mappingEnv(t)
	r := e.do("POST", "/api/v1/mappings/preview", map[string]any{"name": "hubspot_deal", "sample": map[string]any{"l": make([]any, 1001)}})
	if r.Status != 422 || get(r.JSON, "error", "code") != "sample_too_large" {
		t.Fatalf("1001 items: %d %s", r.Status, r.Body)
	}
}
