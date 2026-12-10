package meta

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/schema"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// onlyDeprecations reports whether the report has nothing but the 0.4 layout warnings (contract 0001).
func onlyDeprecations(rep *Report) bool {
	for _, it := range rep.All() {
		if it.Code != "deprecated_layout" && it.Code != "deprecated_template" {
			return false
		}
	}
	return true
}

// withoutDeprecations is the report without the 0.4 layout warnings.
func withoutDeprecations(rep *Report) []Item {
	var out []Item
	for _, it := range rep.All() {
		if it.Code != "deprecated_layout" && it.Code != "deprecated_template" {
			out = append(out, it)
		}
	}
	return out
}

func TestRealAppsValid(t *testing.T) {
	reg, rep := Validate(testdb.Catalogue("apps"), testdb.Catalogue("sites/kopi-senja"), nil, schema.Embedded())
	var buf bytes.Buffer
	if n := rep.Print(&buf); n != 0 || !onlyDeprecations(rep) {
		t.Fatalf("expected no problems but the deprecation warnings:\n%s", buf.String())
	}
	if reg.App["crm"].Kind != KindLegacy {
		t.Errorf("crm kind = %s", reg.App["crm"].Kind)
	}
	if got := strings.Join(reg.AppOrder(), ","); got != "core,crm,sales" {
		t.Errorf("installed apps = %s", got)
	}
	if reg.Model("deal") == nil || reg.Model("sales_invoice_item") == nil || len(reg.Flows) != 2 {
		t.Errorf("registry incomplete: %d models %d flows", len(reg.Models), len(reg.Flows))
	}
}

// golden compares the validator with a golden file made by rangka_validate.py (and with a live run of the
// Python tool when python3 + jsonschema are available). It runs from the kernel root, like make compare-python.
func golden(t *testing.T, goldenFile string, o Options) {
	t.Helper()
	wd, _ := os.Getwd()
	os.Chdir("../..")
	defer os.Chdir(wd)
	_, rep := ValidateOpts(o, nil, schema.Embedded())
	var buf bytes.Buffer
	rep.Print(&buf)
	want, err := os.ReadFile(goldenFile)
	if err != nil {
		t.Fatal(err)
	}
	if buf.String() != string(want) {
		t.Errorf("output differs from %s:\n--- got\n%s\n--- want\n%s", goldenFile, buf.String(), want)
	}
	args := []string{"../tools/rangka_validate.py", o.AppsDir}
	if o.SiteDir != "" {
		args = append(args, "--site", o.SiteDir)
	}
	if o.ConnectorsDir != "" {
		args = append(args, "--connectors", o.ConnectorsDir)
	}
	out, err := exec.Command("python3", args...).Output()
	if len(out) == 0 {
		t.Logf("python reference not run: %v", err)
		return
	}
	if buf.String() != string(out) {
		t.Errorf("output differs from live python:\n--- got\n%s\n--- want\n%s", buf.String(), out)
	}
}

// The Python validator reads directories only (contract 0004): with a rangka.lock in the site it says, in one line on
// stderr, that package units are not checked, and its report is the same as without the lock.
func TestPythonLockNotice(t *testing.T) {
	site := t.TempDir()
	if err := os.WriteFile(filepath.Join(site, "config.rk"), []byte("locale: id-ID\ncurrency: IDR\ntimezone: Asia/Jakarta\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run := func() (string, string) {
		cmd := exec.Command("python3", "../tools/rangka_validate.py", "testdata/modules-apps/apps", "--site", site)
		cmd.Dir = "../.."
		var out, errb bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errb
		cmd.Run()
		return out.String(), errb.String()
	}
	before, beforeErr := run()
	if before == "" {
		t.Skipf("python reference not run: %s", beforeErr)
	}
	if err := os.WriteFile(filepath.Join(site, "rangka.lock"), []byte("lock: 1\nunits: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	after, afterErr := run()
	if after != before {
		t.Errorf("the lock changed the report:\n--- with lock\n%s\n--- without\n%s", after, before)
	}
	if lines := strings.Split(strings.TrimSpace(afterErr), "\n"); len(lines) != 1 || !strings.Contains(lines[0], "rangka.lock") || !strings.Contains(lines[0], "rangka validate") {
		t.Errorf("stderr with a lock: %q", afterErr)
	}
	if strings.Contains(beforeErr, "rangka.lock") {
		t.Errorf("stderr without a lock: %q", beforeErr)
	}
}

func TestBrokenAppsMatchPython(t *testing.T) {
	golden(t, "testdata/broken-apps.expected.txt", Options{AppsDir: "testdata/broken-apps"})
}

func TestBrokenSiteMatchPython(t *testing.T) {
	golden(t, "testdata/broken-site.expected.txt", Options{AppsDir: "testdata/broken-apps", SiteDir: "testdata/broken-site", ConnectorsDir: "testdata/broken-connectors"})
}

// Company connectors (contract 0033 §2, 0062 §5): every connector code once.
func TestBrokenCompanyConnectorMatchPython(t *testing.T) {
	golden(t, "testdata/broken-company-connector.expected.txt", Options{AppsDir: "testdata/modules-apps/apps", SiteDir: "testdata/broken-company-connector/site", ConnectorsDir: "testdata/broken-company-connector/connectors"})
}

// Host connectors (contract 0063 §2): host_connector_company and host_connector_fields.
func TestBrokenHostConnectorMatchPython(t *testing.T) {
	golden(t, "testdata/broken-host-connector.expected.txt", Options{AppsDir: "testdata/modules-apps/apps", SiteDir: "testdata/broken-host-connector/site", ConnectorsDir: "testdata/broken-host-connector/connectors"})
}

// Certification tiers and environments (contract 0079): every certification_* and environment_* code.
func TestBrokenConnectorTiersMatchPython(t *testing.T) {
	golden(t, "testdata/broken-connector-tiers.expected.txt", Options{AppsDir: "testdata/modules-apps/apps", SiteDir: "testdata/broken-connector-tiers/site", ConnectorsDir: "testdata/broken-connector-tiers/connectors"})
}

// The valid tier fixture warns only connector_unofficial.
func TestConnectorTiersValid(t *testing.T) {
	_, rep := ValidateOpts(Options{AppsDir: "../../testdata/modules-apps/apps", SiteDir: "../../testdata/connector-tiers/site", ConnectorsDir: "../../testdata/connector-tiers/connectors"}, nil, schema.Embedded())
	var buf bytes.Buffer
	rep.Print(&buf)
	if all := rep.All(); len(all) != 1 || all[0].Code != "connector_unofficial" {
		t.Fatalf("expected only connector_unofficial:\n%s", buf.String())
	}
}

// Account hosts (contract 0082 §3): every account host code once, and the token_url codes.
func TestBrokenAccountHostsMatchPython(t *testing.T) {
	golden(t, "testdata/broken-account-hosts.expected.txt", Options{AppsDir: "testdata/modules-apps/apps", SiteDir: "testdata/broken-account-hosts/site", ConnectorsDir: "testdata/broken-account-hosts/connectors"})
}

// The valid account host fixture has only the any_domain warning (contract 0082 §4).
func TestAccountHostsValid(t *testing.T) {
	_, rep := ValidateOpts(Options{AppsDir: "../../testdata/modules-apps/apps", SiteDir: "../../testdata/account-hosts/site", ConnectorsDir: "../../testdata/account-hosts/connectors"}, nil, schema.Embedded())
	var buf bytes.Buffer
	rep.Print(&buf)
	all := rep.All()
	if len(all) != 1 || all[0].Code != "account_host_any_domain" || all[0].Level != "warn" {
		t.Fatalf("expected only the any_domain warning:\n%s", buf.String())
	}
}

// The valid host connector fixture has no problems, and its manifest says provided_by: host.
func TestHostConnectorValid(t *testing.T) {
	reg, rep := ValidateOpts(Options{AppsDir: "../../testdata/modules-apps/apps", SiteDir: "../../testdata/host-connector/site", ConnectorsDir: "../../testdata/host-connector/connectors"}, nil, schema.Embedded())
	var buf bytes.Buffer
	if rep.Print(&buf); len(rep.All()) != 0 {
		t.Fatalf("expected no problems:\n%s", buf.String())
	}
	if got := ProvidedBy(AsMap(reg.Connectors["rangka_pay"].Data)); got != "host" {
		t.Fatalf("ProvidedBy(rangka_pay) = %q, want host", got)
	}
	if got := ProvidedBy(map[string]any{"name": "x"}); got != "owner" {
		t.Fatalf("ProvidedBy without the key = %q, want owner", got)
	}
}

// Connector OAuth consent (contract 0090 §7): every consent code, and secret_literal, platform_env and
// unknown_connector in system.rk oauth_apps.
func TestBrokenConsentConnectorMatchPython(t *testing.T) {
	golden(t, "testdata/broken-consent-connector.expected.txt", Options{AppsDir: "testdata/modules-apps/apps", SiteDir: "testdata/broken-consent-connector/site", ConnectorsDir: "testdata/broken-consent-connector/connectors"})
}

// The valid consent fixture has only the pkce warning, and Consent reads auth.consent.
func TestConsentConnectorValid(t *testing.T) {
	reg, rep := ValidateOpts(Options{AppsDir: "../../testdata/modules-apps/apps", SiteDir: "../../testdata/consent-connector/site", ConnectorsDir: "../../testdata/consent-connector/connectors"}, nil, schema.Embedded())
	var buf bytes.Buffer
	if rep.Print(&buf); len(rep.All()) != 1 || rep.All()[0].Code != "oauth_consent_no_pkce" {
		t.Fatalf("expected only oauth_consent_no_pkce:\n%s", buf.String())
	}
	if cs := Consent(AsMap(reg.Connectors["sheets_demo"].Data)); cs == nil || cs["app"] != "google" {
		t.Fatalf("Consent(sheets_demo) = %v", cs)
	}
}

func TestHostPrivate(t *testing.T) {
	for h, want := range map[string]bool{
		"10.0.0.5": true, "127.0.0.1": true, "::1": true, "[::1]": true, "localhost": true, "app.localhost": true,
		"printer.local": true, "db.internal": true, "db": true, "Localhost.": true,
		"api.example.com": false, "graph.facebook.com": false, "internal.example.com": false, "localhost.example.com": false,
	} {
		if got := HostPrivate(h); got != want {
			t.Errorf("HostPrivate(%q) = %v, want %v", h, got, want)
		}
	}
}

func TestBrokenModulesAppsMatchPython(t *testing.T) {
	golden(t, "testdata/broken-modules-apps.expected.txt", Options{AppsDir: "testdata/broken-modules-apps/apps", SiteDir: "testdata/broken-modules-apps/site"})
}

// naming_on: device (contract 0058 §3): needs a string naming with {device.code}; {device.code} without it is an
// unknown field token; naming_on takes device only.
func TestBrokenNamingOnMatchPython(t *testing.T) {
	golden(t, "testdata/broken-naming-on.expected.txt", Options{AppsDir: "testdata/broken-naming-on/apps", SiteDir: "testdata/broken-naming-on/site"})
}

// Sub-menus in app menus and nav.side, and responsive in layouts (contracts 0037, 0038): broken links, a sub-menu
// nested too deep, an unknown tablet mode and phone tabs without tabs.
func TestBrokenNavMatchPython(t *testing.T) {
	golden(t, "testdata/broken-nav.expected.txt", Options{AppsDir: "testdata/broken-nav-apps/apps", SiteDir: "testdata/broken-nav-apps/site"})
}

// The valid nested navigation fixture has no problems.
func TestNavAppsValid(t *testing.T) {
	_, rep := ValidateOpts(Options{AppsDir: "../../testdata/nav-apps/apps", SiteDir: "../../testdata/nav-apps/site"}, nil, schema.Embedded())
	var buf bytes.Buffer
	if rep.Print(&buf); len(rep.All()) != 0 {
		t.Fatalf("expected no problems:\n%s", buf.String())
	}
}

// Print formats and letterheads (contract 0008): every check except template_error, which is kernel only.
func TestBrokenPrintMatchPython(t *testing.T) {
	golden(t, "testdata/broken-print.expected.txt", Options{AppsDir: "testdata/broken-print-apps/apps", SiteDir: "testdata/broken-print-site"})
}

// The contract 0001 layout: modules/ next to apps/, an app that names its modules, a site installing the app.
func TestModulesApps(t *testing.T) {
	reg, rep := ValidateOpts(Options{AppsDir: "../../testdata/modules-apps/apps", SiteDir: "../../testdata/modules-apps/site"}, nil, schema.Embedded())
	var buf bytes.Buffer
	if rep.Print(&buf); len(rep.All()) != 0 {
		t.Fatalf("expected no problems:\n%s", buf.String())
	}
	if got := strings.Join(reg.AppOrder(), ","); got != "contacts,pipeline,crm" {
		t.Errorf("installed = %s", got)
	}
	kinds := map[string]string{"contacts": KindModule, "pipeline": KindModule, "crm": KindApp}
	for n, k := range kinds {
		if reg.App[n] == nil || reg.App[n].Kind != k {
			t.Errorf("%s: kind %v want %s", n, reg.App[n], k)
		}
	}
	if m := reg.Model("deal"); m == nil || m.App != "pipeline" {
		t.Fatalf("deal = %+v", m)
	}
	for _, k := range []string{"modules/pipeline/module.rk", "modules/pipeline/models/deal.rk", "modules/pipeline/flows/deal_follow_up.rk",
		"modules/contacts/roles/sales_rep.rk", "apps/crm/app.rk", "apps/crm/dashboards/crm_overview.rk"} {
		if reg.Docs[k] == nil {
			t.Errorf("no doc %s", k)
		}
	}
	if reg.Dashboard("crm_overview") == nil {
		t.Error("app dashboard not installed")
	}
}

// Overlay fields are visible through links: sales_invoice's overlay rule reads customer.x_customer_group,
// which customer's overlay adds (testdata/overlay-site).
func TestOverlayFieldsThroughLinks(t *testing.T) {
	reg, rep := ValidateOpts(Options{AppsDir: testdb.Catalogue("apps"), SiteDir: "../../testdata/overlay-site"}, nil, schema.Embedded())
	if !onlyDeprecations(rep) {
		t.Fatalf("problems: %v", rep.All())
	}
	if reg.Model("customer").Field("x_customer_group") == nil || reg.Model("sales_invoice").Field("x_po_number") == nil {
		t.Fatal("overlays not merged")
	}
}

func TestOverlayMerge(t *testing.T) {
	dir := t.TempDir()
	exec.Command("cp", "-r", testdb.Catalogue("sites/kopi-senja"), dir+"/site").Run()
	os.MkdirAll(dir+"/site/custom", 0o755)
	os.WriteFile(dir+"/site/custom/sales_invoice.rk", []byte(`# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.4/overlay.json
model: sales_invoice
fields:
  - {name: x_po_number, type: data, label: {id: Nomor PO}}
rules:
  - {name: po_needed, on: submit, check: "x_po_number != ''", message: {id: Isi nomor PO}}
views:
  form: {add: [{field: x_po_number, after: outlet}]}
  list: {add: [{field: x_po_number, after: customer}]}
`), 0o644)
	reg, rep := ValidateOpts(Options{AppsDir: testdb.Catalogue("apps"), SiteDir: dir + "/site"}, nil, schema.Embedded())
	if rep.Errors() > 0 {
		t.Fatalf("errors: %v", rep.All())
	}
	m := reg.Model("sales_invoice")
	if m.Field("x_po_number") == nil || m.Overlay != "custom/sales_invoice.rk" || len(m.Rules) != 3 {
		t.Fatalf("overlay not merged: %v %v", m.Overlay, len(m.Rules))
	}
	cols := strList(asMap(asMap(m.Raw["views"])["list"])["columns"])
	if strings.Join(cols, ",") != "name,customer,x_po_number,posting_date,status,grand_total" {
		t.Errorf("list columns = %v", cols)
	}
	first := asMap(asList(asMap(asMap(m.Raw["views"])["form"])["layout"])[0])
	if got := strList(asList(first["columns"])[0]); strings.Join(got, ",") != "customer,outlet,x_po_number" {
		t.Errorf("form = %v", got)
	}
	if reg.App["sales"].Doc.Text == "" || strings.Contains(m.Doc.Text, "x_po_number") {
		t.Error("app file must not change")
	}
}

// approvals: key is parsed, ApprovalsFor filters by verb in declaration order (0007 §1).
func TestApprovalsParsed(t *testing.T) {
	dir := t.TempDir()
	if out, err := exec.Command("cp", "-r", testdb.Catalogue("apps"), dir+"/apps").CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	f := dir + "/apps/sales/models/sales_invoice.rk"
	b := mustRead(t, f)
	b = append(b, []byte(`approvals:
  - name: manager
    on: submit
    when: "grand_total > 10000000"
    approvers: [sales_manager]
    label: {id: Persetujuan manajer}
`)...)
	mustWrite(t, f, b)
	reg, rep := ValidateOpts(Options{AppsDir: dir + "/apps"}, nil, schema.Embedded())
	if rep.Errors() > 0 {
		t.Fatalf("errors: %v", rep.All())
	}
	m := reg.Models["sales_invoice"]
	got := m.ApprovalsFor("submit")
	if len(got) != 1 || strings.Join(got[0].Approvers, ",") != "sales_manager" || got[0].When != "grand_total > 10000000" ||
		got[0].Name != "manager" || got[0].On != "submit" || got[0].Label.Text() != "Persetujuan manajer" {
		t.Fatalf("ApprovalsFor(submit) = %+v", got)
	}
	if len(m.ApprovalsFor("cancel")) != 0 {
		t.Error("cancel must have no policies")
	}
}

// A company overlay adds policies after the app's own (ruling R1) and they are checked like the app's.
func TestApprovalsOverlay(t *testing.T) {
	dir := t.TempDir()
	if out, err := exec.Command("cp", "-r", testdb.Catalogue("apps"), dir+"/apps").CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	if out, err := exec.Command("cp", "-r", testdb.Catalogue("sites/kopi-senja"), dir+"/site").CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	f := dir + "/apps/sales/models/sales_invoice.rk"
	b := mustRead(t, f)
	mustWrite(t, f, append(b, []byte("approvals:\n  - {name: own, on: submit, approvers: [sales_manager]}\n")...))
	os.MkdirAll(dir+"/site/custom", 0o755)
	mustWrite(t, dir+"/site/custom/sales_invoice.rk", []byte(`# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.4/overlay.json
model: sales_invoice
approvals:
  - {name: big, on: submit, when: "grand_total > 50000000", approvers: [sales_manager]}
`))
	reg, rep := ValidateOpts(Options{AppsDir: dir + "/apps", SiteDir: dir + "/site"}, nil, schema.Embedded())
	if rep.Errors() > 0 {
		t.Fatalf("errors: %v", rep.All())
	}
	got := reg.Models["sales_invoice"].ApprovalsFor("submit")
	if len(got) != 2 || got[0].Name != "own" || got[1].Name != "big" || got[1].When != "grand_total > 50000000" {
		t.Fatalf("overlay approvals = %+v", got)
	}
	mustWrite(t, dir+"/site/custom/sales_invoice.rk", []byte(`model: sales_invoice
approvals:
  - {name: bad, on: post, when: "nope > 1", approvers: [sales_manager]}
`))
	_, rep = ValidateOpts(Options{AppsDir: dir + "/apps", SiteDir: dir + "/site"}, nil, schema.Embedded())
	var buf bytes.Buffer
	rep.Print(&buf)
	for _, want := range []string{"approvals/0/on", "unknown_verb", "approvals/0/when"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("missing %q in:\n%s", want, buf.String())
		}
	}
}

// Flow approve steps: schema, and parentheses in when (0007 §4).
func TestFlowApproveStep(t *testing.T) {
	dir := t.TempDir()
	exec.Command("cp", "-r", testdb.Catalogue("apps"), dir+"/apps").Run()
	flow := func(step string) string {
		mustWrite(t, dir+"/apps/crm/flows/morning_follow_up.rk", []byte("name: morning_follow_up\nschedule: 0 8 * * 1-5\nsteps:\n  - "+step+"\n"))
		_, rep := ValidateOpts(Options{AppsDir: dir + "/apps"}, nil, schema.Embedded())
		var buf bytes.Buffer
		rep.Print(&buf)
		return buf.String()
	}
	if out := flow(`{approve: {approvers: [sales_manager], when: "size(x) > 0", label: {id: Setujui}}, if: "true", as: gate}`); strings.Contains(out, "approve") {
		t.Errorf("valid approve step reported:\n%s", out)
	}
	if out := flow(`{approve: {approvers: [sales_manager], when: "size(x > 0"}}`); !strings.Contains(out, "steps/0/approve/when") || !strings.Contains(out, "cel_syntax") {
		t.Errorf("missing parens error:\n%s", out)
	}
	if out := flow(`{approve: {approvers: []}}`); !strings.Contains(out, "schema") {
		t.Errorf("empty approvers accepted:\n%s", out)
	}
}

func mustRead(t *testing.T, f string) []byte {
	t.Helper()
	b, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func mustWrite(t *testing.T, f string, b []byte) {
	t.Helper()
	if err := os.WriteFile(f, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSuggest(t *testing.T) {
	if got := suggest("customr", []string{"customer", "deal", "lead"}); got != `; did you mean "customer"?` {
		t.Errorf("got %q", got)
	}
	if got := suggest("zzz", []string{"customer"}); got != "" {
		t.Errorf("got %q", got)
	}
}

// An org listed in orgs: without letterheads/<id>.rk is a warning (its documents lose address, bank and
// signatory); one with its own letterhead is not.
func TestLetterheadMissingWarning(t *testing.T) {
	codes := func(site string) []string {
		_, rep := ValidateOpts(Options{AppsDir: "../../testdata/broken-print-apps/apps", SiteDir: site}, nil, schema.Embedded())
		var out []string
		for _, it := range rep.All() {
			if it.Code == "letterhead_missing" {
				out = append(out, it.Level+" "+it.Where+" "+it.Message)
			}
		}
		return out
	}
	want := []string{`warn orgs/pt_c org "pt_c" has no letterheads/pt_c.rk; its documents print without address, bank or signatory`}
	if got := codes("../../testdata/broken-print-site"); !reflect.DeepEqual(got, want) {
		t.Errorf("broken-print-site: %q", got)
	}
	if got := codes(overlaySite); got != nil {
		t.Errorf("overlay-site (pt_alpha has letterheads/pt_alpha.rk): %q", got)
	}
}

// Declared stock moves (contract 0021): every stock: check, plus the 0.5 schema of the block.
func TestBrokenStockMatchPython(t *testing.T) {
	golden(t, "testdata/broken-stock.expected.txt", Options{AppsDir: "testdata/broken-stock-apps/apps", SiteDir: "testdata/broken-stock-apps/site"})
}

func TestStockApps(t *testing.T) {
	_, rep := ValidateOpts(Options{AppsDir: "../../testdata/stock-apps/apps", SiteDir: "../../testdata/stock-apps/site"}, nil, schema.Embedded())
	if rep.Errors() != 0 {
		var buf bytes.Buffer
		rep.Print(&buf)
		t.Fatalf("declared stock documents do not validate:\n%s", buf.String())
	}
}

// Contract 0036: the catalogue keys (summary, category, icon) and config.connectors. The valid set has no
// problems; the broken one has the warnings and errors rangka_validate.py prints.
func TestCatalogueKeys(t *testing.T) {
	_, rep := ValidateOpts(Options{AppsDir: "../../testdata/catalogue-keys/apps", SiteDir: "../../testdata/catalogue-keys/site", ConnectorsDir: "../../testdata/catalogue-keys/connectors"}, nil, schema.Embedded())
	if n := len(rep.All()); n != 0 {
		t.Fatalf("problems: %+v", rep.All())
	}
}

func TestBrokenCatalogueKeysMatchPython(t *testing.T) {
	golden(t, "testdata/broken-catalogue-keys.expected.txt", Options{AppsDir: "testdata/broken-catalogue-keys/apps", SiteDir: "testdata/broken-catalogue-keys/site", ConnectorsDir: "testdata/broken-catalogue-keys/connectors"})
}

// The member record (contract 0056 §1, §5): a user model with account_id keeps its kernel-owned fields read_only
// and hides phone and email from every role but owner and head_office.
func TestBrokenMemberRecordMatchPython(t *testing.T) {
	golden(t, "testdata/broken-member-record.expected.txt", Options{AppsDir: "testdata/broken-member-record/apps", SiteDir: "testdata/broken-member-record/site"})
}

// Unknown methods are reported in rules, flow steps and the {…} parts of notice texts; join and the macros are known.
func TestUnknownMethod(t *testing.T) {
	var got []string
	for _, o := range []Options{
		{AppsDir: "../../testdata/broken-apps"},
		{AppsDir: "../../testdata/broken-notices/apps", SiteDir: "../../testdata/broken-notices/site"},
	} {
		_, rep := ValidateOpts(o, nil, schema.Embedded())
		for _, it := range rep.All() {
			if it.Code == "unknown_method" {
				got = append(got, it.Where+" "+it.Message)
			}
		}
	}
	want := []string{
		"rules/3/check `.lower()` is not a CEL or Rangka method; did you mean \"lowerAscii\"?",
		"steps/0/where `.upper()` is not a CEL or Rangka method; did you mean \"upperAscii\"?",
		"steps/3/template `.count()` is not a CEL or Rangka method; did you mean \"contains\"?",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
}

// limit_scope (contract 0057 §5): a known limit, scoped by the owner of the counted model, on a check field.
func TestLimitScope(t *testing.T) {
	_, rep := ValidateOpts(Options{AppsDir: "../../testdata/broken-limit-scope/apps", SiteDir: "../../testdata/broken-limit-scope/site"}, nil, schema.Embedded())
	var got []string
	for _, it := range rep.All() {
		if strings.HasPrefix(it.Code, "limit_scope") {
			got = append(got, it.Code+" "+it.Where)
		}
	}
	want := []string{"limit_scope_field limit_scope/outlets", "limit_scope_unknown_limit limit_scope/users", "limit_scope_not_owner limit_scope/outlets"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
	// the canvas modules (no limit_scope) report none
	_, rep = ValidateOpts(Options{AppsDir: "../../testdata/canvas/apps", SiteDir: "../../testdata/canvas/site"}, nil, schema.Embedded())
	for _, it := range rep.All() {
		if strings.HasPrefix(it.Code, "limit_scope") {
			t.Errorf("canvas: %s %s", it.Code, it.Where)
		}
	}
}

// Contract 0072: system.rk maps. The valid site (a tile mirror with subdomains, its own Nominatim faster than 1/s)
// has no problems; the broken ones have the schema errors and both maps codes rangka_validate.py prints.
func TestMapsSettings(t *testing.T) {
	_, rep := ValidateOpts(Options{AppsDir: "../../testdata/modules-apps/apps", SiteDir: "../../testdata/maps/site"}, nil, schema.Embedded())
	if n := len(rep.All()); n != 0 {
		t.Fatalf("problems: %+v", rep.All())
	}
}

// Contract 0092: system.rk webhooks and the emit step. The valid site (two declarations, a site flow that emits) has
// no problems; the broken one has every webhook code and the shapes the schema refuses.
func TestWebhooksSettings(t *testing.T) {
	_, rep := ValidateOpts(Options{AppsDir: "../../testdata/modules-apps/apps", SiteDir: "../../testdata/webhooks/site"}, nil, schema.Embedded())
	if n := len(rep.All()); n != 0 {
		t.Fatalf("problems: %+v", rep.All())
	}
}

func TestBrokenWebhooksMatchPython(t *testing.T) {
	golden(t, "testdata/broken-webhooks.expected.txt", Options{AppsDir: "testdata/modules-apps/apps", SiteDir: "testdata/broken-webhooks/site"})
}

func TestBrokenMapsMatchPython(t *testing.T) {
	golden(t, "testdata/broken-maps.expected.txt", Options{AppsDir: "testdata/modules-apps/apps", SiteDir: "testdata/broken-maps/site"})
	golden(t, "testdata/broken-maps-subdomains.expected.txt", Options{AppsDir: "testdata/modules-apps/apps", SiteDir: "testdata/broken-maps/site-subdomains"})
	golden(t, "testdata/broken-maps-unused.expected.txt", Options{AppsDir: "testdata/modules-apps/apps", SiteDir: "testdata/broken-maps/site-unused"})
}

// Dashboard widgets with a source (approvals, exceptions) read the kernel's queue: valid without a model, and every
// model-shaped key beside a source is source_conflict. The Python validator prints the same (make compare-python).
func TestQueueWidgets(t *testing.T) {
	_, rep := ValidateOpts(Options{AppsDir: "../../testdata/queue-widgets/apps", SiteDir: "../../testdata/queue-widgets/site"}, nil, schema.Embedded())
	if rep.Errors() != 0 {
		t.Fatalf("queue widgets are valid: %v", rep.All())
	}
	_, rep = ValidateOpts(Options{AppsDir: "../../testdata/broken-queue-widgets/apps", SiteDir: "../../testdata/broken-queue-widgets/site"}, nil, schema.Embedded())
	var got []string
	for _, it := range rep.All() {
		if it.Code == "source_conflict" {
			got = append(got, it.Where)
		}
	}
	want := []string{"widgets/2/model", "widgets/3/field", "widgets/3/aggregate", "widgets/3/sort", "widgets/3/columns", "widgets/4/group_by", "widgets/4/chart"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("source_conflict at %q, want %q", got, want)
	}
}

func TestOpenPortalValid(t *testing.T) { // contract 0109: the valid fixture has no finding
	wd, _ := os.Getwd()
	os.Chdir("../..")
	defer os.Chdir(wd)
	_, rep := ValidateOpts(Options{AppsDir: "testdata/open-portal/apps", SiteDir: "testdata/open-portal/site"}, nil, schema.Embedded())
	if items := withoutDeprecations(rep); len(items) != 0 {
		t.Fatalf("%v", items)
	}
}

func TestBrokenOpenPortalMatchPython(t *testing.T) {
	golden(t, "testdata/broken-open-portal.expected.txt", Options{AppsDir: "testdata/broken-open-portal/apps", SiteDir: "testdata/broken-open-portal/site"})
}

func TestBookingPortalValid(t *testing.T) { // contract 0130: the valid fixture has no finding
	wd, _ := os.Getwd()
	os.Chdir("../..")
	defer os.Chdir(wd)
	_, rep := ValidateOpts(Options{AppsDir: "testdata/booking-portal/apps", SiteDir: "testdata/booking-portal/site"}, nil, schema.Embedded())
	if items := withoutDeprecations(rep); len(items) != 0 {
		t.Fatalf("%v", items)
	}
}

func TestBrokenBookingPortalMatchPython(t *testing.T) { // contract 0130 §1: every booking code
	golden(t, "testdata/broken-booking-portal.expected.txt", Options{AppsDir: "testdata/broken-booking-portal/apps", SiteDir: "testdata/broken-booking-portal/site"})
}

func TestParsePortalWindow(t *testing.T) {
	for s, want := range map[string]PortalWindow{"09:00-12:00": {540, 720}, "00:00-24:00": {0, 1440}, "13:30-13:45": {810, 825}} {
		if got, ok := ParsePortalWindow(s); !ok || got != want {
			t.Errorf("%s = %v %v, want %v", s, got, ok, want)
		}
	}
	for _, s := range []string{"", "09:00", "9:00-10:00", "10:00-09:00", "10:00-10:00", "24:00-24:00", "09:60-10:00", "09:00-24:01", "+9:00-10:00", "09:00-25:00"} {
		if _, ok := ParsePortalWindow(s); ok {
			t.Errorf("%q parsed", s)
		}
	}
}

// on_delete (contract 0106 §1): the validator refuses cascade into a submittable model, a child model or a ledger,
// set_null on a required field or a ledger, and on_delete on a field that is not a link.
func TestOnDeleteValidation(t *testing.T) {
	var got []string
	add := func(level, path, where, code, msg string) { got = append(got, code) }
	link := func(od string, extra map[string]any) map[string]any {
		f := map[string]any{"name": "customer", "type": "link", "to": "customer", "on_delete": od}
		for k, v := range extra {
			f[k] = v
		}
		return f
	}
	cases := []struct {
		f     map[string]any
		model map[string]any
		want  string
	}{
		{link("cascade", nil), map[string]any{"is_submittable": true}, "on_delete_cascade_submittable"},
		{link("cascade", nil), map[string]any{"is_child": true}, "on_delete_cascade_child"},
		{link("cascade", nil), map[string]any{"append_only": true}, "on_delete_ledger"},
		{link("set_null", nil), map[string]any{"append_only": true}, "on_delete_ledger"},
		{link("set_null", map[string]any{"required": true}), map[string]any{}, "on_delete_required"},
		{link("set_null", map[string]any{"set_once": true}), map[string]any{}, "on_delete_set_once"},
		{map[string]any{"name": "note", "type": "data", "on_delete": "restrict"}, map[string]any{}, "on_delete_not_link"},
		{link("cascade", nil), map[string]any{}, ""},
		{link("set_null", nil), map[string]any{"is_submittable": true}, ""},
		{link("restrict", map[string]any{"required": true}), map[string]any{"append_only": true}, ""},
	}
	for _, c := range cases {
		got = nil
		onDeleteCheck(add, "m.rk", 0, c.f, c.model)
		want := []string{}
		if c.want != "" {
			want = []string{c.want}
		}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%v on %v: got %v, want %v", c.f, c.model, got, want)
		}
	}
	if (&Field{Raw: map[string]any{}}).OnDelete() != "restrict" || (&Field{Raw: map[string]any{"on_delete": "set_null"}}).OnDelete() != "set_null" {
		t.Error("OnDelete default or value")
	}
}

// Dashboard chart types and filters (contract 0122): the valid fixture uses every new chart type and both filters with
// no finding; the broken one has every new code once and matches the Python validator.
func TestDashWidgetsValid(t *testing.T) {
	wd, _ := os.Getwd()
	os.Chdir("../..")
	defer os.Chdir(wd)
	_, rep := ValidateOpts(Options{AppsDir: "testdata/dash-widgets/apps", SiteDir: "testdata/dash-widgets/site"}, nil, schema.Embedded())
	if items := withoutDeprecations(rep); len(items) != 0 {
		t.Fatalf("%v", items)
	}
}

func TestBrokenDashWidgetsMatchPython(t *testing.T) {
	golden(t, "testdata/broken-dash-widgets.expected.txt", Options{AppsDir: "testdata/broken-dash-widgets/apps", SiteDir: "testdata/broken-dash-widgets/site"})
}
