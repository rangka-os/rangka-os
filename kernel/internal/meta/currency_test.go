package meta

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/money"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

// Contract 0159: the site keeps IDR, one org USD, one JPY; the IDR orgs keep their PPN settings, the others get none.
func TestBaseCurrencyPerOrg(t *testing.T) {
	reg, rep := ValidateOpts(Options{AppsDir: "../../testdata/currency/apps", SiteDir: "../../testdata/currency/site", ConnectorsDir: "../../testdata/currency/connectors"}, nil, schema.Embedded())
	if rep.Errors() > 0 {
		t.Fatalf("errors: %v", rep.All())
	}
	for org, want := range map[string]string{"toko_idr": "IDR", "toko_usd": "USD", "toko_jpy": "JPY", "not-listed": "IDR"} {
		if got := reg.BaseCurrency(org); got != want {
			t.Errorf("%s: base %s, want %s", org, got, want)
		}
		if reg.IsRupiahOrg(org) != (want == "IDR") {
			t.Errorf("%s: IsRupiahOrg %v", org, reg.IsRupiahOrg(org))
		}
	}
	if n := reg.BaseMinorUnits("toko_usd"); n != 2 {
		t.Errorf("USD minor units %d", n)
	}
	idr := reg.TaxSettings("toko_idr")
	if idr["ppn_rate"] != int64(12) || idr["pkp"] != true || idr["dpp_ratio"] != "11/12" {
		t.Errorf("IDR org tax %v", idr)
	}
	for _, org := range []string{"toko_usd", "toko_jpy"} {
		tx := reg.TaxSettings(org)
		if tx["ppn_rate"] != int64(0) || tx["pkp"] != false || tx["ppn_fee_only"] != false {
			t.Errorf("%s inherits the site's PPN: %v", org, tx)
		}
		if v := reg.TaxVar(org); v["pkp"] != false || v["ppn_rate"] != int64(0) {
			t.Errorf("%s CEL tax %v", org, v)
		}
	}
}

// A site without currency is IDR, exactly as before: TaxSettings is untouched.
func TestBaseCurrencyDefaultsToIDR(t *testing.T) {
	reg, rep := ValidateOpts(Options{AppsDir: "../../testdata/money-apps"}, nil, schema.Embedded())
	if rep.Errors() > 0 {
		t.Fatalf("errors: %v", rep.All())
	}
	if reg.BaseCurrency("any") != "IDR" || !reg.IsRupiahOrg("any") || reg.BaseMinorUnits("any") != 0 {
		t.Errorf("default base %s", reg.BaseCurrency("any"))
	}
	if tx := reg.TaxSettings("any"); tx["ppn_rate"] != int64(DefaultPPNRate) {
		t.Errorf("default tax %v", tx)
	}
}

// The broken fixture raises tax_needs_idr on the site and on an org, refuses an unknown code, checks fx_rate steps,
// and Python prints the same.
func TestBaseCurrencyBroken(t *testing.T) {
	golden(t, "testdata/broken-currency.expected.txt", Options{AppsDir: "testdata/broken-currency/apps", SiteDir: "testdata/broken-currency/site", ConnectorsDir: "testdata/currency/connectors"})
	_, rep := ValidateOpts(Options{AppsDir: "../../testdata/broken-currency/apps", SiteDir: "../../testdata/broken-currency/site", ConnectorsDir: "../../testdata/currency/connectors"}, nil, schema.Embedded())
	seen := map[string]int{}
	for _, is := range rep.All() {
		seen[is.Code]++
	}
	for code, n := range map[string]int{"tax_needs_idr": 2, "schema": 2, "cel_syntax": 1} {
		if seen[code] != n {
			t.Errorf("%s raised %d times, want %d (%v)", code, seen[code], n, rep.All())
		}
	}
}

// The schema's currency enum is the kernel's list of base currencies, in both schema copies.
func TestBaseCurrenciesMatchSchema(t *testing.T) {
	for _, p := range []string{"../../../schema/0.5/config.json", "../schema/0.5/config.json"} {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Properties struct {
				Currency struct {
					Enum []string `json:"enum"`
				} `json:"currency"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(b, &doc); err != nil {
			t.Fatal(err)
		}
		if got := doc.Properties.Currency.Enum; !reflect.DeepEqual(got, money.BaseCurrencies()) {
			t.Errorf("%s currency enum %v, kernel %v", p, got, money.BaseCurrencies())
		}
	}
}

// A connector whose flow writes exchange rates touches money (contract 0159 §4): a rate changes every base amount
// saved after it, whatever model the flow writes.
func TestFXRateStepTouchesMoney(t *testing.T) {
	never := func(string) bool { return false }
	flows := []map[string]any{{"name": "kurs", "steps": []any{
		map[string]any{"call": "kurs_mock.latest", "answer": "k"},
		map[string]any{"for_each": "k.rates", "as": "r", "do": []any{map[string]any{"fx_rate": map[string]any{"currency": "r.currency", "rate": "r.rate"}}}},
	}}}
	if !MoneyByFlow("kurs_mock", flows, never, nil) {
		t.Error("a flow that feeds rates from the connector does not touch money")
	}
	if MoneyByFlow("other", flows, never, nil) {
		t.Error("another connector touches money through this flow")
	}
}
