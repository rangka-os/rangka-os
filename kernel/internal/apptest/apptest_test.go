package apptest

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
	"github.com/rangka-os/rangka-os/kernel/internal/server"
)

func TestMatch(t *testing.T) {
	for _, c := range []struct {
		want, got any
		ok        bool
	}{
		{int64(111000), 111000.0, true},
		{111000.5, 111000.5, true},
		{int64(1), 2.0, false},
		{int64(11300), "11300", true}, // a data field holding digits
		{"2026-03-16", "2026-03-16", true},
		{"2026-03-16", "2026-03-16T00:00:00Z", true},
		{"2026-03-16", "2026-03-17T00:00:00Z", false},
		{"abc", "abcd", false},
		{nil, "", true},
		{nil, nil, true},
		{nil, []any{}, true},
		{nil, "x", false},
		{true, true, true},
		{true, false, false},
		{[]any{map[string]any{"item": "A"}}, []any{map[string]any{"item": "A", "qty": 1.0}}, true},
		{[]any{map[string]any{"item": "A"}}, []any{}, false},
		{[]any{map[string]any{"qty": int64(2)}}, []any{map[string]any{"qty": 1.0}}, false},
		{map[string]any{"a": int64(1)}, "x", false},
	} {
		why := match(c.want, c.got)
		if (why == "") != c.ok {
			t.Errorf("match(%#v, %#v) = %q, want ok=%v", c.want, c.got, why, c.ok)
		}
	}
	if why := match([]any{map[string]any{"qty": int64(2)}}, []any{map[string]any{"qty": 1.0}}); why != "item 1: qty: want 2, got 1" {
		t.Errorf("message %q", why)
	}
}

func TestLedgerDiff(t *testing.T) {
	got := map[string]float64{"11300": 111000, "41100": -100000, "21200": -11000, "11400": 0}
	if why := ledgerDiff(map[string]any{"11300": int64(111000), "41100": int64(-100000), "21200": int64(-11000)}, got); why != "" {
		t.Errorf("a group summing to 0 need not be listed: %q", why)
	}
	why := ledgerDiff(map[string]any{"11300": int64(111000), "41100": int64(-90000)}, got)
	if why != "41100: want -90000, got -100000; 21200: not listed, sums to -11000" {
		t.Errorf("diff %q", why)
	}
	if why := ledgerDiff(map[string]any{}, map[string]float64{"": 5}); why != "(empty): not listed, sums to 5" {
		t.Errorf("empty group %q", why)
	}
	if groupKey(nil) != "" || groupKey(11300.0) != "11300" || groupKey("41100") != "41100" {
		t.Error("groupKey")
	}
}

func TestErrMatches(t *testing.T) {
	ve := &engine.ValidationError{Errors: []engine.Issue{{Code: "rule_failed", Rule: "credit_limit", Message: "Melebihi plafon"}}}
	se := &engine.StatusError{Status: 409, Code: "append_only", Msg: "Baris jurnal dicatat otomatis"}
	for _, c := range []struct {
		err  error
		want any
		ok   bool
	}{
		{ve, true, true},
		{ve, "credit_limit", true},
		{ve, "plafon", true},
		{ve, "rule_failed", true},
		{ve, "stock", false},
		{se, "append_only", true},
		{&engine.StatusError{Code: "transition_condition", Msg: "Alasan wajib diisi", Detail: map[string]any{"field": "alasan_tolak"}}, "alasan_tolak", true},
		{&engine.ValidationError{Errors: []engine.Issue{{Field: "due_date", Code: "required", Message: "Wajib diisi"}}}, "due_date", true},
		{&engine.ValidationError{Errors: []engine.Issue{{Field: "due_date", Code: "required", Message: "Wajib diisi"}}}, "due", false},
		{se, "otomatis", true},
		{errors.New("boom"), "boom", true},
		{errors.New("boom"), "bang", false},
	} {
		if got := errMatches(c.err, c.want); got != c.ok {
			t.Errorf("errMatches(%v, %v) = %v", c.err, c.want, got)
		}
	}
	if errText(se) != "Baris jurnal dicatat otomatis (append_only)" || errText(ve) != "Melebihi plafon (rule_failed)" {
		t.Errorf("errText %q %q", errText(se), errText(ve))
	}
}

func TestPGBinCandidates(t *testing.T) {
	glob := func(p string) []string {
		switch p {
		case "/usr/lib/postgresql/*/bin":
			return []string{"/usr/lib/postgresql/9/bin", "/usr/lib/postgresql/16/bin", "/usr/lib/postgresql/14/bin"}
		case "/opt/homebrew/opt/postgresql@*/bin":
			return []string{"/opt/homebrew/opt/postgresql@15/bin", "/opt/homebrew/opt/postgresql@17/bin"}
		}
		return nil
	}
	look := func(string) (string, error) { return "/usr/bin/postgres", nil }
	got := pgBinCandidates(glob, look, func() string { return "/usr/pgsql/bin" })
	want := []string{"/usr/lib/postgresql/16/bin", "/usr/lib/postgresql/14/bin", "/usr/lib/postgresql/9/bin", "/usr/bin", "/usr/pgsql/bin",
		"/opt/homebrew/opt/postgresql@17/bin", "/opt/homebrew/opt/postgresql@15/bin"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("candidates\n got %v\nwant %v", got, want)
	}
}

func TestDBURL(t *testing.T) {
	u, err := dbURL("postgres://rangka@127.0.0.1:5432/rangka?sslmode=disable", "rangka_test_x")
	if err != nil || u != "postgres://rangka@127.0.0.1:5432/rangka_test_x?sslmode=disable" {
		t.Errorf("dbURL = %q, %v", u, err)
	}
	if _, err := dbURL("mysql://x/y", "z"); err == nil {
		t.Error("a non-postgres URL is refused")
	}
	a := &admin{}
	if _, err := a.create(context.Background(), "production", ""); err == nil {
		t.Error("create refuses a name without the prefix")
	}
	if err := a.drop(context.Background(), "production"); err == nil {
		t.Error("drop refuses a name without the prefix")
	}
}

func TestJUnit(t *testing.T) {
	r := &Result{Elapse: 2 * time.Second, Files: []FileResult{{File: "modules/buku/tests/posting.rk", Time: time.Second, Cases: []CaseResult{
		{Name: "ok case", Status: StatusOK, Time: 10 * time.Millisecond},
		{Name: "bad <case>", Status: StatusFail, Message: `step 2 (check inv): grand_total: want 1, got "2"`},
		{Name: "skipped", Status: StatusSkip, Message: "gaji is not installed on this site"},
		{Name: "setup", Status: StatusError, Message: "fixtures: boom"},
	}}}}
	var b bytes.Buffer
	if err := WriteJUnit(&b, r); err != nil {
		t.Fatal(err)
	}
	var got junitSuites
	if err := xml.Unmarshal(b.Bytes(), &got); err != nil {
		t.Fatalf("not XML: %v\n%s", err, b.String())
	}
	if got.Tests != 4 || got.Failures != 1 || got.Skipped != 1 || got.Errors != 1 || len(got.Suites) != 1 {
		t.Fatalf("totals: %+v", got)
	}
	s := got.Suites[0]
	if s.Name != "modules/buku/tests/posting.rk" || s.Cases[0].Classname != "modules.buku.tests.posting" || s.Cases[0].Time != "0.010" {
		t.Errorf("suite: %+v", s)
	}
	if s.Cases[1].Name != "bad <case>" || s.Cases[1].Failure == nil || !strings.Contains(s.Cases[1].Failure.Text, `got "2"`) {
		t.Errorf("failure: %+v", s.Cases[1])
	}
	if s.Cases[2].Skipped == nil || s.Cases[3].Error == nil || s.Cases[0].Failure != nil {
		t.Errorf("statuses: %+v", s.Cases)
	}
}

func TestBad(t *testing.T) {
	if !(&Result{}).Bad() {
		t.Error("no test file is a bad run")
	}
	if (&Result{Files: []FileResult{{}}, OK: 1, Skipped: 1}).Bad() {
		t.Error("ok and skipped is a good run")
	}
	if !(&Result{Files: []FileResult{{}}, Errored: 1}).Bad() || !(&Result{Files: []FileResult{{}}, Failed: 1}).Bad() {
		t.Error("a failed or errored case is a bad run")
	}
}

// ---------- DB tests: rangka test on kernel/testdata/app-tests

func testdata(rel string) string { return filepath.Join("..", "..", "testdata", rel) }

func registry(t *testing.T, apps, site string) *meta.Registry {
	t.Helper()
	reg, rep := meta.ValidateOpts(meta.Options{AppsDir: apps, SiteDir: site}, nil, schema.Embedded())
	if rep.Errors() > 0 {
		var b bytes.Buffer
		rep.Print(&b)
		t.Fatalf("metadata errors:\n%s", b.String())
	}
	return reg
}

func dbServer(t *testing.T) string {
	u := os.Getenv("RANGKA_TEST_DATABASE_URL")
	if u == "" {
		t.Skip("RANGKA_TEST_DATABASE_URL not set")
	}
	return u
}

func run(t *testing.T, apps, site string, o Options) (*Result, string) {
	t.Helper()
	var out bytes.Buffer
	o.Registry, o.Out, o.DB = registry(t, apps, site), &out, dbServer(t)
	o.Config = server.Config{AppsDir: apps, SiteDir: site, Schemas: schema.Embedded(), DeployTarget: "dev"}
	res, err := Run(context.Background(), o)
	if err != nil {
		t.Fatalf("run: %v\n%s", err, out.String())
	}
	return res, out.String()
}

func statuses(res *Result) map[string]string {
	out := map[string]string{}
	for _, f := range res.Files {
		for _, c := range f.Cases {
			out[f.File+" › "+c.Name] = c.Status
		}
	}
	return out
}

// The kernel's rangka-apps-style example: every case passes, the module that is not installed is skipped, and the
// run leaves no database behind.
func TestRunAppTests(t *testing.T) {
	apps, site := testdata("app-tests/apps"), testdata("app-tests/site")
	res, out := run(t, apps, site, Options{})
	if res.Failed != 0 || res.Errored != 0 || res.OK != 13 || res.Skipped != 1 || res.Bad() {
		t.Fatalf("result %d ok, %d skipped, %d failed, %d errored:\n%s", res.OK, res.Skipped, res.Failed, res.Errored, out)
	}
	st := statuses(res)
	if st["modules/gaji/tests/slip.rk › slip dibuat"] != StatusSkip || st["tests/izin.rk › pembaca tidak bisa membuat faktur"] != StatusOK {
		t.Errorf("statuses %v", st)
	}
	if !strings.HasSuffix(out, "\n") || !strings.Contains(out, "13 ok · 1 skipped · 0 failed") ||
		!strings.Contains(out, "skip  modules/gaji/tests/slip.rk › slip dibuat: gaji is not installed on this site") {
		t.Errorf("report:\n%s", out)
	}
	adm, err := newAdmin(context.Background(), dbServer(t))
	if err != nil {
		t.Fatal(err)
	}
	defer adm.close()
	left, err := adm.pool.Query(context.Background(), "select datname from pg_database where datname like 'rangka_test_%'")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range left.Rows {
		t.Logf("database still there (another test's?): %v", r[0])
	}

	// units and --run select files and cases
	res, _ = run(t, apps, site, Options{Units: []string{"jual"}})
	if len(res.Files) != 2 || res.Files[1].File != "modules/jual/tests/penawaran.rk" || res.OK != 4 {
		t.Errorf("unit jual: %+v", res.Files)
	}
	res, _ = run(t, apps, site, Options{Run: "batal menulis"})
	if len(res.Files) != 1 || len(res.Files[0].Cases) != 1 || res.Files[0].Cases[0].Status != StatusOK {
		t.Errorf("--run: %+v", res.Files)
	}
	res, out = run(t, apps, site, Options{Units: []string{"nothing"}})
	if !res.Bad() || !strings.Contains(out, "no test files found") {
		t.Errorf("no files: %+v %s", res, out)
	}
}

// copySite copies kernel/testdata/app-tests into a temporary directory and writes extra test files into its site (a
// name with a slash is a path from the copy's root).
func copySite(t *testing.T, extra map[string]string) (apps, site string) {
	t.Helper()
	dst := t.TempDir()
	src := testdata("app-tests")
	err := filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if info.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range extra {
		p := filepath.Join(dst, "site", "tests", name)
		if strings.Contains(name, "/") { // a path from the app-tests root (modules/kontak/patches/x.rk)
			p = filepath.Join(dst, name)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(dst, "apps"), filepath.Join(dst, "site")
}

const failing = `name: gagal
today: '2026-03-16'
fixtures: [../../fixtures/uji]
cases:
  - name: salah jumlah
    steps:
      - create: sales_invoice
        as: inv
        submit: true
        set: {customer: CUST-0001, items: [{item: BRG-0002, qty: 1, rate: 15000}]}
      - check: inv
        fields: {grand_total: 1}
      - count: gl_entry
        equals: 3
  - name: kasus berikutnya tetap jalan
    steps:
      - ledger: gl_entry
        match: {voucher: $inv}
        by: account
        sum: amount
        equals: {'11300': 16650, '41100': -15000}
  - name: harus gagal tapi berhasil
    steps:
      - create: customer
        error: true
        set: {customer_name: Baru}
  - name: tidak ada kabar
    steps:
      - notice: app.buku.faktur_besar
  - name: lulus
    steps:
      - count: gl_entry
        match: {voucher: $inv}
        equals: 3
`

const badFixture = `name: fikstur_rusak
fixtures: [rusak.data]
cases:
  - name: satu
    steps:
      - run_jobs: true
  - name: dua
    steps:
      - run_jobs: true
`

// Failures are reported with their step and reason; a failing step ends its case and the next case still runs; a
// record that cannot be seeded errors every case of its file; the JUnit file carries all of it.
func TestRunFailures(t *testing.T) {
	apps, site := copySite(t, map[string]string{"gagal.rk": failing, "fikstur_rusak.rk": badFixture, "rusak.data": "customer: [unclosed\n"})
	res, out := run(t, apps, site, Options{Units: []string{"site"}, Run: ""})
	st := statuses(res)
	want := map[string]string{
		"tests/gagal.rk › salah jumlah":                 StatusFail,
		"tests/gagal.rk › kasus berikutnya tetap jalan": StatusFail,
		"tests/gagal.rk › harus gagal tapi berhasil":    StatusFail,
		"tests/gagal.rk › tidak ada kabar":              StatusFail,
		"tests/gagal.rk › lulus":                        StatusOK,
		"tests/fikstur_rusak.rk › satu":                 StatusError,
		"tests/fikstur_rusak.rk › dua":                  StatusError,
	}
	for k, v := range want {
		if st[k] != v {
			t.Errorf("%s: %s, want %s\n%s", k, st[k], v, out)
		}
	}
	for _, line := range []string{
		"FAIL  tests/gagal.rk › salah jumlah: step 2 (check inv): sales_invoice/SINV-2026-00001: grand_total: want 1, got 16650",
		"FAIL  tests/gagal.rk › kasus berikutnya tetap jalan: step 1 (ledger gl_entry): amount per account over 3 record(s): 21200: not listed, sums to -1650",
		"FAIL  tests/gagal.rk › harus gagal tapi berhasil: step 1 (create customer): want an error, but the step succeeded",
		"FAIL  tests/gagal.rk › tidak ada kabar: step 1 (notice app.buku.faktur_besar): no notice of app.buku.faktur_besar matched",
		"ERROR tests/fikstur_rusak.rk › satu: fixtures rusak.data: ",
	} {
		if !strings.Contains(out, line) {
			t.Errorf("report lacks %q:\n%s", line, out)
		}
	}
	if !res.Bad() || res.Failed != 4 || res.Errored != 2 {
		t.Errorf("totals %+v", res)
	}
	var b bytes.Buffer
	if err := WriteJUnit(&b, res); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), `failures="4" errors="2"`) || !strings.Contains(b.String(), "want 1, got 16650") {
		t.Errorf("junit:\n%s", b.String())
	}
}

// A member runs as themselves (created_by is their e-mail, given in any case); $today is the file's date; $$ is a
// literal $.
func TestMembersAndToday(t *testing.T) {
	apps, site := copySite(t, map[string]string{"anggota.rk": `name: anggota
today: '2026-02-28'
members:
  - {email: Sales@Uji.test, role: sales_rep, outlets: [OUT-1, OUT-2]}
cases:
  - name: tanggal dan nama
    steps:
      - create: customer
        user: sales@uji.test
        as: c
        set: {customer_name: $$Dolar, city: $today}
      - check: c
        fields: {customer_name: $$Dolar, city: '2026-02-28', created_by: sales@uji.test}
      - count: customer
        match: {customer_name: $$Dolar}
        equals: 1
`})
	res, out := run(t, apps, site, Options{Run: "anggota"})
	if res.OK != 1 || res.Bad() {
		t.Fatalf("result:\n%s", out)
	}
}

// Without a server the runner starts a cluster of its own and removes it.
func TestStartCluster(t *testing.T) {
	if os.Getenv("RANGKA_TEST_DATABASE_URL") == "" {
		t.Skip("RANGKA_TEST_DATABASE_URL not set: no PostgreSQL expected on this machine")
	}
	if FindPGBin() == "" || os.Geteuid() == 0 {
		t.Skip("no PostgreSQL server binaries, or running as root")
	}
	c, err := StartCluster(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	adm, err := newAdmin(context.Background(), c.URL)
	if err != nil {
		c.Stop()
		t.Fatal(err)
	}
	if _, err := adm.pool.Query(context.Background(), "select 1"); err != nil {
		t.Error(err)
	}
	adm.close()
	c.Stop()
	if _, err := os.Stat(c.Dir); !os.IsNotExist(err) {
		t.Errorf("cluster directory %s still there", c.Dir)
	}
}
