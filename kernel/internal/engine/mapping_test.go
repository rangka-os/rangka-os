package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/cel"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

// hubspotDeal is a mapping of a HubSpot deal onto a crm deal, keyed by contact_person (the deal id in this test),
// and a flow that applies it (contract 0081 §1, §2).
var hubspotDeal = map[string]string{
	"crm/mappings/hubspot_deal.rk": `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/mapping.json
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
  expected_close: "'2026-12-01'"
  stage:
    from: source.stage
    values: {appointmentscheduled: qualified, closedlost: lost, '3': proposal}
`,
	"crm/flows/deal_from_hubspot.rk": `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/flow.json
name: deal_from_hubspot
label: {id: Deal HubSpot jadi peluang}
on: hubspot.deal_modified
steps:
  - {map: hubspot_deal, as: deal}
  - {update: deal, set: {notes: "'dari HubSpot ' + deal.name"}}
`}

func dealsNamed(t *testing.T, e *Engine, a Actor, contact string) []map[string]any {
	t.Helper()
	recs, _, err := e.List(context.Background(), a, "deal", ListOpts{Filter: "contact_person == '" + contact + "'", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, r := range recs {
		out = append(out, map[string]any(r))
	}
	return out
}

// A map: step creates the record, then updates the one its key finds; value maps translate, an unmatched value is
// left out (the stored stage stays) and named in the run.
func TestMapStepCreatesThenUpdatesByKey(t *testing.T) {
	e, a := approvalSetupFiles(t, hubspotDeal, "")
	ctx := context.Background()
	res, err := e.RunFlow(ctx, a, "deal_from_hubspot", map[string]any{"hubspot_id": "H-1", "deal_name": "Toko A", "amount": 500000, "stage": "appointmentscheduled"})
	if err != nil {
		t.Fatal(err)
	}
	got := dealsNamed(t, e, a, "H-1")
	if len(got) != 1 || str(got[0]["deal_name"]) != "Toko A" || str(got[0]["stage"]) != "qualified" || toInt(got[0]["value"]) != 500000 || !strings.HasPrefix(str(got[0]["notes"]), "dari HubSpot ") {
		t.Fatalf("created deal: %v (steps %v)", got, res.Steps)
	}
	if len(res.Created) != 1 || !strings.Contains(res.Steps[0], "map hubspot_deal: create deal") {
		t.Fatalf("run: %+v", res)
	}
	name := str(got[0]["name"])
	res, err = e.RunFlow(ctx, a, "deal_from_hubspot", map[string]any{"hubspot_id": "H-1", "deal_name": "Toko A (besar)", "amount": 750000, "stage": "contractsent"})
	if err != nil {
		t.Fatal(err)
	}
	got = dealsNamed(t, e, a, "H-1")
	if len(got) != 1 || str(got[0]["name"]) != name || str(got[0]["deal_name"]) != "Toko A (besar)" || str(got[0]["stage"]) != "qualified" || toInt(got[0]["value"]) != 750000 {
		t.Fatalf("updated deal: %v", got)
	}
	if len(res.Created) != 0 || len(res.Updated) < 1 || !strings.Contains(res.Steps[0], "map hubspot_deal: update deal "+name) || !strings.Contains(res.Steps[0], `stage "contractsent" has no match`) {
		t.Fatalf("run: %+v", res)
	}
	// a number from the vendor matches its text key ('3'), whole floats included
	if _, err := e.RunFlow(ctx, a, "deal_from_hubspot", map[string]any{"hubspot_id": "H-1", "deal_name": "Toko A (besar)", "stage": 3.0}); err != nil {
		t.Fatal(err)
	}
	if got = dealsNamed(t, e, a, "H-1"); str(got[0]["stage"]) != "proposal" || toInt(got[0]["value"]) != 750000 {
		t.Fatalf("numeric stage / null amount left out: %v", got)
	}
}

// An empty key fails the step (fail closed), and the run writes nothing.
func TestMapStepEmptyKeyRefused(t *testing.T) {
	e, a := approvalSetupFiles(t, hubspotDeal, "")
	_, err := e.RunFlow(context.Background(), a, "deal_from_hubspot", map[string]any{"hubspot_id": "", "deal_name": "Tanpa id", "amount": 1})
	var se *StatusError
	if !errors.As(err, &se) || se.Code != "mapping_key_empty" {
		t.Fatalf("want mapping_key_empty, got %v", err)
	}
	if got := dealsNamed(t, e, a, ""); len(got) != 0 {
		for _, d := range got {
			if str(d["deal_name"]) == "Tanpa id" {
				t.Fatalf("nothing may be written: %v", d)
			}
		}
	}
}

// The preview runs the mapping and rolls back: the record that would be saved, the issues that would refuse it,
// and an update when the key matches.
func TestPreviewMappingWritesNothing(t *testing.T) {
	e, a := approvalSetupFiles(t, hubspotDeal, "")
	ctx := context.Background()
	m := e.Reg().Mapping("hubspot_deal")
	if m == nil {
		t.Fatal("mapping not installed")
	}
	p, err := e.PreviewMapping(ctx, a, m, map[string]any{"hubspot_id": "H-9", "deal_name": "Coba", "amount": 100, "stage": "appointmentscheduled"})
	if err != nil {
		t.Fatal(err)
	}
	if p.Action != "create" || p.Record == nil || str(p.Record["deal_name"]) != "Coba" || toInt(p.Record["probability"]) != 25 || len(p.Errors) != 0 {
		t.Fatalf("preview: %+v", p)
	}
	if got := dealsNamed(t, e, a, "H-9"); len(got) != 0 {
		t.Fatalf("preview wrote %v", got)
	}
	// a lost deal without a reason is refused by the model's rule: the preview says so and has no record
	p, err = e.PreviewMapping(ctx, a, m, map[string]any{"hubspot_id": "H-9", "deal_name": "Coba", "stage": "closedlost"})
	if err != nil {
		t.Fatal(err)
	}
	if p.Record != nil || len(p.Errors) == 0 || p.Errors[0].Rule != "lost_needs_reason" || p.Values["stage"] != "lost" {
		t.Fatalf("refused preview: %+v", p)
	}
	// an existing key previews an update of that record
	if _, err := e.RunFlow(ctx, a, "deal_from_hubspot", map[string]any{"hubspot_id": "H-9", "deal_name": "Asli", "stage": "appointmentscheduled"}); err != nil {
		t.Fatal(err)
	}
	name := str(dealsNamed(t, e, a, "H-9")[0]["name"])
	p, err = e.PreviewMapping(ctx, a, m, map[string]any{"hubspot_id": "H-9", "deal_name": "Ganti", "stage": "unknown"})
	if err != nil {
		t.Fatal(err)
	}
	if p.Action != "update" || p.Match != name || str(p.Record["deal_name"]) != "Ganti" || len(p.Unmapped) != 1 || p.Unmapped[0].Field != "stage" {
		t.Fatalf("update preview: %+v", p)
	}
	if got := dealsNamed(t, e, a, "H-9"); str(got[0]["deal_name"]) != "Asli" {
		t.Fatalf("preview changed the record: %v", got)
	}
	// an expression that fails is an issue, not an error
	bad := *m
	bad.Fields = map[string]any{"deal_name": "source.deal_name.nope", "contact_person": "source.hubspot_id"}
	p, err = e.PreviewMapping(ctx, a, &bad, map[string]any{"hubspot_id": "H-10", "deal_name": "x"})
	if err != nil || len(p.Errors) != 1 || p.Errors[0].Code != "mapping_eval" || p.Errors[0].Field != "deal_name" {
		t.Fatalf("eval issue: %+v %v", p, err)
	}
}

// Declared source fields a payload lacks are null, so pairs read them without guards (§1); null values are left out.
func TestMappingValuesFillDeclaredFields(t *testing.T) {
	reg, rep := meta.ValidateOpts(meta.Options{AppsDir: "../../testdata/mappings/apps", SiteDir: "../../testdata/mappings/site",
		ConnectorsDir: "../../testdata/mappings/connectors"}, nil, schema.Embedded())
	if rep.Errors() > 0 {
		t.Fatal(rep.All())
	}
	m := reg.Mapping("hubspot_peluang")
	src := MappingSource(reg, m, map[string]any{"hubspot_id": "7", "deal_name": "Kopi", "stage": "onhold"})
	if _, ok := src["close_date"]; !ok {
		t.Fatalf("declared field not filled: %v", src)
	}
	vals, unmapped, err := MappingValues(m, src, &cel.Env{})
	if err != nil {
		t.Fatal(err)
	}
	if vals["tahap"] != "ditunda" || vals["judul"] != "Kopi" || len(unmapped) != 0 {
		t.Fatalf("values %v %v", vals, unmapped)
	}
	if _, has := vals["nilai"]; has {
		t.Fatalf("a null amount must be left out: %v", vals)
	}
	vals, _, _ = MappingValues(m, MappingSource(reg, m, map[string]any{"hubspot_id": "7", "stage": "x"}), &cel.Env{})
	if vals["tahap"] != "baru" {
		t.Fatalf("default: %v", vals)
	}
}

// A preview takes no notice rate slot (review M1): the counter is written outside the rolled-back transaction.
func TestPreviewMappingTakesNoNoticeSlot(t *testing.T) {
	files := map[string]string{"crm/flows/deal_told.rk": `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/flow.json
name: deal_told
label: {id: Kabari pemilik}
on: deal.created
steps:
  - {notify: owner, template: {id: 'Peluang baru {event.deal_name}'}}
`}
	for k, v := range hubspotDeal {
		files[k] = v
	}
	e, a := approvalSetupFiles(t, files, "")
	ctx := context.Background()
	if _, err := e.PreviewMapping(ctx, a, e.Reg().Mapping("hubspot_deal"), map[string]any{"hubspot_id": "H-50", "deal_name": "Tanpa jejak"}); err != nil {
		t.Fatal(err)
	}
	res, err := e.DB.Query(ctx, "select coalesce(sum(n), 0) from rk_notice_rate")
	if err != nil {
		t.Fatal(err)
	}
	if n := toInt(res.Rows[0][0]); n != 0 {
		t.Fatalf("a preview took %d notice slot(s)", n)
	}
	// the same create outside a preview does take one (the check above is not vacuous)
	if _, err := e.Create(ctx, a, "deal", map[string]any{"deal_name": "Dengan jejak", "customer": "CUST-0012", "expected_close": "2026-12-01"}); err != nil {
		t.Fatal(err)
	}
	res, _ = e.DB.Query(ctx, "select coalesce(sum(n), 0) from rk_notice_rate")
	if toInt(res.Rows[0][0]) == 0 {
		t.Fatal("a real run must take a notice slot")
	}
}

// A mapping reads source and the globals only (review M3): a flow variable is not visible to it.
func TestMapStepReadsOnlySource(t *testing.T) {
	files := map[string]string{"crm/mappings/reads_event.rk": `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/mapping.json
name: reads_event
source: {connector: hubspot, trigger: deal_modified}
target: deal
fields:
  deal_name: event.deal_name
  customer: "'CUST-0012'"
`, "crm/flows/deal_reads_event.rk": `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/flow.json
name: deal_reads_event
label: {id: Uji}
on: hubspot.deal_modified
steps:
  - {map: reads_event}
`}
	e, a := approvalSetupFiles(t, files, "")
	_, err := e.RunFlow(context.Background(), a, "deal_reads_event", map[string]any{"deal_name": "x"})
	if err == nil || !strings.Contains(err.Error(), "undeclared reference to 'event'") {
		t.Fatalf("a mapping must not read the flow's event: %v", err)
	}
}

// Re-review R1: a preview that builds large values stops at the budget, fast, whatever the sample's size; the budget
// is shared by every field of the preview.
func TestPreviewMappingBudgetIsAllocationAware(t *testing.T) {
	e, a := approvalSetupFiles(t, hubspotDeal, "")
	m := *e.Reg().Mapping("hubspot_deal")
	m.Fields = map[string]any{"contact_person": "source.hubspot_id", "customer": "'CUST-0012'", "deal_name": "string(source.l.map(x, string(source.l)).size())"}
	start := time.Now()
	p, err := e.PreviewMapping(context.Background(), a, &m, map[string]any{"hubspot_id": "H-90", "l": make([]any, 12_000)})
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 3*time.Second || len(p.Errors) != 1 || p.Errors[0].Code != "mapping_eval" || !strings.Contains(p.Errors[0].Message, "too much work") {
		t.Fatalf("12k-item sample: %+v after %s", p, time.Since(start))
	}
	// each field alone fits, together they pass the one budget of the preview
	m.Fields = map[string]any{"contact_person": "source.hubspot_id", "customer": "'CUST-0012'",
		"deal_name": "string(source.l.map(x, 1).size())", "notes": "string(source.l.map(x, 1).size())", "lost_reason": "string(source.l.map(x, 1).size())"}
	p, err = e.PreviewMapping(context.Background(), a, &m, map[string]any{"hubspot_id": "H-91", "l": make([]any, 200_000)})
	if err != nil || len(p.Errors) != 1 || !strings.Contains(p.Errors[0].Message, "too much work") {
		t.Fatalf("budget per preview: %+v %v", p, err)
	}
}
