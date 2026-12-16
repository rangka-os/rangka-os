package server

import (
	"encoding/csv"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/docprint"
	"github.com/rangka-os/rangka-os/kernel/internal/money"
)

// Contract 0159: the catalogue's demo business once in IDR (as every site before 0159) and once with currency USD
// (its tax: removed, which the validator requires). Fixtures, invoices, prints, exports and pivots run on both; the
// USD business keeps cents, prints and exports dollars, and is refused the rupiah-only XML tax file.

// asUSD turns the copied kopi-senja site into a USD business.
func asUSD(t *testing.T) func(apps, site string) {
	return func(apps, site string) {
		p := filepath.Join(site, "config.rk")
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		s := strings.Replace(string(b), "currency: IDR", "currency: USD", 1)
		lines := strings.Split(s, "\n")
		out := lines[:0]
		for _, l := range lines {
			if !strings.HasPrefix(l, "tax:") {
				out = append(out, l)
			}
		}
		if err := os.WriteFile(p, []byte(strings.Join(out, "\n")), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

type siteCase struct {
	name, base string
	exp        int
	mutate     func(t *testing.T) func(apps, site string)
}

var siteCases = []siteCase{
	{"IDR", "IDR", 0, func(*testing.T) func(apps, site string) { return func(string, string) {} }},
	{"USD", "USD", 2, asUSD},
}

func csvRows(t *testing.T, body []byte) [][]string {
	t.Helper()
	r := csv.NewReader(strings.NewReader(strings.TrimPrefix(string(body), "\uFEFF")))
	r.FieldsPerRecord = -1
	rows, err := r.ReadAll()
	if err != nil {
		t.Fatalf("csv: %v\n%s", err, body)
	}
	return rows
}

func TestCurrencyDemoBusiness(t *testing.T) {
	for _, c := range siteCases {
		t.Run(c.name, func(t *testing.T) {
			e := printEnv(t, c.mutate(t))
			meta := e.must(200, "GET", "/api/v1/meta", nil).JSON
			if cur := meta["currency"].(map[string]any); cur["code"] != c.base || cur["minor_units"] != float64(c.exp) || cur["rupiah"] != (c.base == "IDR") {
				t.Fatalf("meta currency %v", cur)
			}
			// an invoice: currency fields are whole minor units in the API (BRG-0044's price is the same number)
			name := e.submittedInvoice("CUST-0012")
			inv := e.must(200, "GET", "/api/v1/r/sales_invoice/"+name, nil).JSON
			total, ok := inv["grand_total"].(float64)
			if !ok || total <= 0 || total != float64(int64(total)) {
				t.Fatalf("grand_total %v", inv["grand_total"])
			}
			n := int64(total)
			// print: rupiah and terbilang follow the base
			page := string(e.must(200, "GET", "/api/v1/r/sales_invoice/"+name+"/print", nil).Body)
			wantMoney, wantWords := docprint.Rupiah(n), docprint.Terbilang(n)
			if c.base != "IDR" {
				wantMoney, wantWords = docprint.BaseMoney(n, c.base), docprint.TerbilangIn(n, c.base)
			}
			if !strings.Contains(page, wantMoney) || !strings.Contains(page, wantWords) {
				i := strings.Index(page, "class=\"grand\"")
				t.Errorf("print lacks %q / %q: %s", wantMoney, wantWords, page[max(0, i-200):min(len(page), i+800)])
			}
			if c.base != "IDR" && strings.Contains(page, "Rp ") {
				t.Errorf("a USD print shows rupiah")
			}
			// export: a spreadsheet reads major units
			rows := csvRows(t, e.must(200, "GET", "/api/v1/export/r/sales_invoice?columns=name,grand_total&filter="+urlq("name == '"+name+"'"), nil).Body)
			if len(rows) != 2 || rows[1][0] != name || rows[1][1] != money.MajorText(n, c.exp) {
				t.Errorf("export rows %v, want %s", rows, money.MajorText(n, c.exp))
			}
			// pivot: the total of a currency field, in the CSV and in the printed page
			pv := e.must(200, "GET", "/api/v1/pivot/sales_invoice?values=sum:grand_total&filter="+urlq("name == '"+name+"'"), nil).JSON
			if got := fmt.Sprint(get(pv, "total", "sum:grand_total")); got != fmt.Sprint(total) {
				t.Errorf("pivot total %v, want %v", got, total)
			}
			prow := csvRows(t, e.must(200, "GET", "/api/v1/export/pivot/sales_invoice?values=sum:grand_total&filter="+urlq("name == '"+name+"'"), nil).Body)
			if last := prow[len(prow)-1]; last[len(last)-1] != money.MajorText(n, c.exp) {
				t.Errorf("pivot csv %v", prow)
			}
			html := string(e.must(200, "GET", "/api/v1/export/pivot/sales_invoice?format=html&values=sum:grand_total&filter="+urlq("name == '"+name+"'"), nil).Body)
			wantCell := docprint.Rupiah(n)
			if c.base != "IDR" {
				wantCell = docprint.BaseMoney(n, c.base)
			}
			if !strings.Contains(html, wantCell) {
				t.Errorf("printed pivot lacks %q", wantCell)
			}
		})
	}
}

// XML tax files (Coretax) are rupiah files: an org whose base is not IDR is refused before anything renders.
func TestCurrencyXMLRefused(t *testing.T) {
	for _, c := range siteCases {
		t.Run(c.name, func(t *testing.T) {
			e := xmlEnv(t, ledgerXMLRK, ledgerXML)
			if c.base != "IDR" {
				e = printEnv(t, c.mutate(t), func(apps, site string) {
					dir := filepath.Join(site, "print")
					os.MkdirAll(dir, 0o755)
					os.WriteFile(filepath.Join(dir, "ledger_xml.rk"), []byte(ledgerXMLRK), 0o644)
					os.WriteFile(filepath.Join(dir, "ledger_xml.xml"), []byte(ledgerXML), 0o644)
				})
			}
			cust := e.must(201, "POST", "/api/v1/r/customer", map[string]any{"customer_name": "PT Satu Faktur"}).JSON["name"].(string)
			r := e.do("GET", "/api/v1/r/customer/"+cust+"/print?format=ledger_xml", nil)
			if c.base == "IDR" && r.Status != 200 {
				t.Fatalf("IDR xml: %d %s", r.Status, r.Body)
			}
			if c.base != "IDR" && (r.Status != 409 || get(r.JSON, "error", "code") != "currency_not_idr") {
				t.Fatalf("USD xml: %d %s", r.Status, r.Body)
			}
		})
	}
}

// Rates by hand through the API: owners write, members read, bad input is refused, and the audit records it.
func TestFXRatesAPI(t *testing.T) {
	e := newEnv(t, false, nil)
	e.login()
	r := e.must(200, "POST", "/api/v1/fx-rates", map[string]any{"currency": "usd", "rate": "15873.5", "date": "2026-10-01"})
	if r.JSON["currency"] != "USD" || r.JSON["rate"] != "15873.5" || r.JSON["base"] != "IDR" || r.JSON["source"] != "manual" || r.JSON["set_by"] != "ceo@saga.co.id" {
		t.Fatalf("saved %s", r.Body)
	}
	e.must(200, "POST", "/api/v1/fx-rates", map[string]any{"currency": "USD", "rate": 16000, "date": "2026-10-01"}) // the same day again replaces
	e.must(200, "POST", "/api/v1/fx-rates", map[string]any{"currency": "EUR", "rate": "17000"})                     // today
	list := e.must(200, "GET", "/api/v1/fx-rates", nil).JSON
	data := list["data"].([]any)
	if list["base"] != "IDR" || list["minor_units"] != float64(0) || len(data) != 2 || get(data[1], "rate") != "16000" || get(data[0], "currency") != "EUR" {
		t.Fatalf("list %v", list)
	}
	if d := e.must(200, "GET", "/api/v1/fx-rates?currency=USD", nil).JSON["data"].([]any); len(d) != 1 {
		t.Fatalf("filtered %v", d)
	}
	for _, bad := range []map[string]any{{"currency": "IDR", "rate": 1}, {"currency": "USD", "rate": 0}, {"currency": "USD", "rate": "x"}, {"currency": "USD", "rate": 1, "date": "kemarin"}} {
		if r := e.do("POST", "/api/v1/fx-rates", bad); r.Status != 422 || get(r.JSON, "error", "code") != "invalid_rate" {
			t.Errorf("%v: %d %s", bad, r.Status, r.Body)
		}
	}
	if r := e.do("POST", "/api/v1/fx-rates", map[string]any{"currency": "USD", "rate": 1, "source": "flow:x"}); r.Status != 400 {
		t.Errorf("unknown key: %d", r.Status)
	}
	if r := e.do("GET", "/api/v1/fx-rates?currency=usd1", nil); r.Status != 400 {
		t.Errorf("bad filter: %d", r.Status)
	}
	// a member who is not an owner reads but does not write
	edgeMemberRole(e, "rep@saga.co.id", "sales_rep")
	rep := e.userEnv("rep@saga.co.id", "rahasia-123")
	rep.must(200, "GET", "/api/v1/fx-rates", nil)
	if r := rep.do("POST", "/api/v1/fx-rates", map[string]any{"currency": "SGD", "rate": 12000}); r.Status != 403 {
		t.Errorf("non-owner write: %d", r.Status)
	}
	if r := rep.do("DELETE", "/api/v1/fx-rates/USD/2026-10-01", nil); r.Status != 403 {
		t.Errorf("non-owner delete: %d", r.Status)
	}
	e.must(204, "DELETE", "/api/v1/fx-rates/USD/2026-10-01", nil)
	if r := e.do("DELETE", "/api/v1/fx-rates/USD/2026-10-01", nil); r.Status != 404 {
		t.Errorf("delete twice: %d", r.Status)
	}
	if r := e.do("DELETE", "/api/v1/fx-rates/USD/01-10-2026", nil); r.Status != 400 {
		t.Errorf("bad date path: %d", r.Status)
	}
	if n := e.scalar("select count(*) from rk_audit where kind in ('fx_rate.saved', 'fx_rate.deleted')"); n != int64(4) {
		t.Errorf("audit rows %v", n)
	}
}

// A connector feeds rates: the vendor pushes a rate (kurs_mock.rate_published, a mock vendor's webhook) and the
// kurs_masuk flow records it; the daily kurs_harian flow asks the vendor (an answered call to the mock) and records
// each rate it gets. Both land in the org's rates with source flow:<name>.
func TestFXRatesConnectorFed(t *testing.T) {
	e, v := actionCallsEnvWith(t, func(apps string) {
		for _, f := range []string{"kurs_masuk.rk", "kurs_harian.rk"} {
			copyFile(t, filepath.Join("..", "..", "testdata", "currency", "apps", "billing", "flows", f), filepath.Join(apps, "crm", "flows", f))
		}
		dst := filepath.Join(filepath.Dir(apps), "rangka-connectors", "kurs_mock")
		os.MkdirAll(dst, 0o755)
		copyFile(t, filepath.Join("..", "..", "testdata", "currency", "connectors", "kurs_mock", "connector.rk"), filepath.Join(dst, "connector.rk"))
	})
	e.must(204, "PUT", "/api/v1/connectors/kurs_mock/auth/api_key", map[string]any{"value": "kurs-kunci-0159"})
	v.set(func(path string, body map[string]any, n int) (int, string, time.Duration) {
		if path == "/v1/latest" {
			return 200, `{"base": "IDR", "rates": [{"currency": "USD", "rate": "15873.5", "date": "2026-10-30"}, {"currency": "SGD", "rate": 12101.25, "date": "2026-10-30"}]}`, 0
		}
		return 404, `{}`, 0
	})
	// the push
	r := e.raw("POST", "/hooks/kopi-senja/kurs_mock/rate_published", "application/json",
		strings.NewReader(`{"currency": "EUR", "rate": "17250.75", "date": "2026-10-29"}`))
	if r.Status >= 300 {
		t.Fatalf("hook: %d %s", r.Status, r.Body)
	}
	waitRates := func(cur string) map[string]any {
		for i := 0; i < 100; i++ {
			if d := e.must(200, "GET", "/api/v1/fx-rates?currency="+cur, nil).JSON["data"].([]any); len(d) > 0 {
				return d[0].(map[string]any)
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("no %s rate", cur)
		return nil
	}
	if x := waitRates("EUR"); x["rate"] != "17250.75" || x["source"] != "flow:kurs_masuk" || x["date"] != "2026-10-29" {
		t.Fatalf("pushed rate %v", x)
	}
	// the daily feed, run by hand
	e.do("POST", "/api/v1/flows/kurs_harian/run", map[string]any{})
	if x := waitRates("USD"); x["rate"] != "15873.5" || x["source"] != "flow:kurs_harian" {
		t.Fatalf("fed USD %v", x)
	}
	if x := waitRates("SGD"); x["rate"] != "12101.25" {
		t.Fatalf("fed SGD %v", x)
	}
	if sent := v.sentTo("/v1/latest"); len(sent) != 1 || sent[0].auth != "Bearer kurs-kunci-0159" {
		t.Fatalf("vendor calls %+v", sent)
	}
}

func copyFile(t *testing.T, src, dst string) {
	t.Helper()
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// actionCallsEnvWith is the action call tests' kernel (catalogue, connector keys in the database, a fake vendor
// transport) with layout adding files to the copied apps and connectors.
func actionCallsEnvWith(t *testing.T, layout func(apps string)) (*env, *routeVendor) {
	t.Helper()
	t.Setenv("RANGKA_MASTER_KEY", testKEK(t))
	t.Setenv("RANGKA_MASTER_KEY_FILE", "")
	e := newEnv(t, false, func(apps, site string) {
		p := filepath.Join(site, "system.rk")
		b, _ := os.ReadFile(p)
		os.WriteFile(p, []byte(strings.Replace(string(b), "secrets: {driver: env}", "secrets: {driver: db}", 1)), 0o644)
		layout(apps)
	})
	v := &routeVendor{}
	v.set(func(string, map[string]any, int) (int, string, time.Duration) { return 404, `{}`, 0 })
	e.s.Connectors.HTTP = &http.Client{Transport: v, Timeout: 10 * time.Second}
	e.login()
	return e, v
}
