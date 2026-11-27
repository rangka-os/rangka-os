package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
