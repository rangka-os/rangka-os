package engine

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// Contract 0159: the money tests of contract 0013 run for an organisation per base currency, on one database (the
// tables are shared, the rows are per org): toko_idr keeps whole rupiah (exponent 0, the behaviour of every site
// before 0159), toko_usd cents (exponent 2), toko_jpy whole yen (exponent 0, not rupiah). testdata/currency is the
// money-apps billing app; its bill has no default currency, so an empty one is the org's base.

type baseCase struct {
	name    string
	org     string
	base    string  // the org's base currency
	foreign string  // a currency that is foreign to it
	rate    float64 // base units per one unit of foreign
	exp     int
}

var baseCases = []baseCase{
	{"IDR", "toko_idr", "IDR", "USD", 15873.5, 0},
	{"USD", "toko_usd", "USD", "EUR", 1.08, 2},
	{"JPY", "toko_jpy", "JPY", "USD", 150, 0},
}

// pick is the value of the case's column: IDR, USD, JPY.
func (c baseCase) pick(idr, usd, jpy any) any {
	switch c.base {
	case "USD":
		return usd
	case "JPY":
		return jpy
	}
	return idr
}

func (c baseCase) actor() Actor {
	return Actor{Org: c.org, ID: "ceo@saga.co.id", UserName: "USR-001", Roles: []string{"owner"}, Human: true}
}

func setupCurrency(t *testing.T) *Engine {
	t.Helper()
	url := testdb.New(t)
	ctx := context.Background()
	reg, rep := meta.ValidateOpts(meta.Options{AppsDir: "../../testdata/currency/apps", SiteDir: "../../testdata/currency/site",
		ConnectorsDir: "../../testdata/currency/connectors"}, nil, schema.Embedded())
	if rep.Errors() > 0 {
		t.Fatalf("metadata errors: %v", rep.All())
	}
	db, err := pg.NewPool(ctx, url, 4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if _, err := store.Migrate(ctx, db, reg, false, "test"); err != nil {
		t.Fatal(err)
	}
	e := New(db, reg)
	e.Now = FixedNow
	return e
}

// eachBase runs fn for every base currency on one engine.
func eachBase(t *testing.T, fn func(t *testing.T, e *Engine, c baseCase)) {
	e := setupCurrency(t)
	for _, c := range baseCases {
		t.Run(c.name, func(t *testing.T) { fn(t, e, c) })
	}
}

// A document in the base currency: computes are rounded to the base's decimals, the rate is ignored, and the twin is
// the amount in whole minor units. The prices are 3 × 333 rupiah, 3 × 3.33 dollars, 3 × 333 yen.
func TestCurrencyBaseDocument(t *testing.T) {
	eachBase(t, func(t *testing.T, e *Engine, c baseCase) {
		a := c.actor()
		price := c.pick("333", "3.33", "333").(string)
		rec := createBill(t, e, a, map[string]any{"rate": 99, "items": []any{line(3, price)}})
		both(t, e, a, rec, func(r map[string]any) {
			if got, want := dec(t, firstLine(r), "amount"), c.pick("999", "9.99", "999"); got != want {
				t.Errorf("amount = %s, want %s", got, want)
			}
			// 11% of 999 is 109.89, of 9.99 is 1.0989: rounded to the base's decimals
			if got, want := dec(t, r, "tax"), c.pick("110", "1.1", "110"); got != want {
				t.Errorf("tax = %s, want %s", got, want)
			}
			if got, want := dec(t, r, "grand_total"), c.pick("1109", "11.09", "1109"); got != want {
				t.Errorf("grand_total = %s, want %s", got, want)
			}
			// whole minor units: rupiah, cents, yen
			if got := idr(t, r, "grand_total_idr"); got != 1109 {
				t.Errorf("grand_total_idr = %d, want 1109", got)
			}
			if got := idr(t, r, "tax_idr"); got != 110 {
				t.Errorf("tax_idr = %d, want 110", got)
			}
		})
		// the base's own code is the base too
		rec = createBill(t, e, a, map[string]any{"currency": c.base, "items": []any{line(1, price)}})
		if got := idr(t, rec, "total_idr"); got != 333 {
			t.Errorf("explicit %s total_idr = %d", c.base, got)
		}
	})
}

// A document in a foreign currency keeps 4 decimals and its twin is round(amount × rate × 10^exp).
func TestCurrencyForeignDocument(t *testing.T) {
	eachBase(t, func(t *testing.T, e *Engine, c baseCase) {
		a := c.actor()
		rec := createBill(t, e, a, map[string]any{"currency": c.foreign, "rate": c.rate, "items": []any{line(1, "1250.5")}})
		// 1250.5 × 15873.5 = 19849811.75; × 1.08 = 1350.54 → 135054 cents; × 150 = 187575
		want := c.pick(int64(19849812), int64(135054), int64(187575)).(int64)
		both(t, e, a, rec, func(r map[string]any) {
			if got := dec(t, r, "total"); got != "1250.5" {
				t.Errorf("total = %s", got)
			}
			for _, k := range []string{"total_idr"} {
				if got := idr(t, r, k); got != want {
					t.Errorf("%s = %d, want %d", k, got, want)
				}
			}
			if got := idr(t, firstLine(r), "amount_idr"); got != want {
				t.Errorf("amount_idr = %d, want %d", got, want)
			}
		})
		// a header's twin comes from its own amount: 0.25 + 0.25 at 3
		rec = createBill(t, e, a, map[string]any{"currency": c.foreign, "rate": 3, "items": []any{line(1, "0.25"), line(1, "0.25")}})
		both(t, e, a, rec, func(r map[string]any) {
			lineTwin := c.pick(int64(1), int64(75), int64(1)).(int64) // 0.75 → 1, 75 cents, 1
			for i, l := range r["items"].([]any) {
				if got := idr(t, l.(map[string]any), "amount_idr"); got != lineTwin {
					t.Errorf("line %d amount_idr = %d, want %d", i, got, lineTwin)
				}
			}
			if got, want := idr(t, r, "total_idr"), c.pick(int64(2), int64(150), int64(2)).(int64); got != want {
				t.Errorf("total_idr = %d, want %d", got, want)
			}
			// 0.555 × 3 = 1.665: 2, 166.5 → 167 cents, 2
			if got, want := idr(t, r, "grand_total_idr"), c.pick(int64(2), int64(167), int64(2)).(int64); got != want {
				t.Errorf("grand_total_idr = %d, want %d", got, want)
			}
			if got := dec(t, r, "grand_total"); got != "0.555" {
				t.Errorf("a foreign grand_total keeps 4 decimals: %s", got)
			}
		})
	})
}

// Switching a document from a foreign currency to the base: the twin becomes the amount at rate 1.
func TestCurrencySwitchToBase(t *testing.T) {
	eachBase(t, func(t *testing.T, e *Engine, c baseCase) {
		a := c.actor()
		rec := createBill(t, e, a, map[string]any{"currency": c.foreign, "rate": c.rate, "items": []any{line(1, "1250.5")}})
		res, err := e.Update(context.Background(), a, "bill", rec["name"].(string), map[string]any{"currency": c.base, "items": []any{line(1, "1250")}})
		if err != nil {
			t.Fatal(err)
		}
		want := c.pick(int64(1250), int64(125000), int64(1250)).(int64)
		both(t, e, a, res.Record, func(r map[string]any) {
			if got := idr(t, r, "total_idr"); got != want {
				t.Errorf("total_idr = %d, want %d", got, want)
			}
		})
	})
}

// Checks: a base amount finer than the base's minor unit is refused with the base's message; a foreign one keeps
// 4 decimals; a foreign document needs a rate; a twin out of range is refused.
func TestCurrencyChecks(t *testing.T) {
	eachBase(t, func(t *testing.T, e *Engine, c baseCase) {
		ctx, a := context.Background(), c.actor()
		fine := c.pick("10.5", "10.505", "10.5").(string)
		_, err := e.Create(ctx, a, "bill", map[string]any{"items": []any{line(1, fine)}})
		msg := c.pick("Rupiah tidak memakai desimal", "USD maksimal 2 angka desimal", "JPY tidak memakai desimal")
		if is := issueOf(t, err, "bad_value"); is.Field != "items.0.price" || is.Message != msg {
			t.Errorf("base fraction: %+v", is)
		}
		if c.base == "USD" {
			createBill(t, e, a, map[string]any{"items": []any{line(1, "10.5")}}) // cents are fine
		}
		createBill(t, e, a, map[string]any{"currency": c.foreign, "rate": c.rate, "items": []any{line(1, "1.2345")}})
		_, err = e.Create(ctx, a, "bill", map[string]any{"currency": c.foreign, "items": []any{line(1, "10")}})
		if is := issueOf(t, err, "missing_rate"); is.Field != "rate" || is.Message != "Kurs wajib diisi untuk mata uang "+c.foreign {
			t.Errorf("missing rate: %+v", is)
		}
		// 9e15 at a rate of 15000: beyond int64 minor units for every base
		_, err = e.Create(ctx, a, "bill", map[string]any{"currency": c.foreign, "rate": 15000, "items": []any{line(1, "9000000000000000")}})
		wantIssues(t, err, map[string]string{"items.0.price": "Harga terlalu besar", "total": "Total terlalu besar"})
		// a client-sent twin is ignored
		rec := createBill(t, e, a, map[string]any{"currency": c.foreign, "rate": 2, "total_idr": 1, "items": []any{line(1, "5")}})
		if got, want := idr(t, rec, "total_idr"), c.pick(int64(10), int64(1000), int64(10)).(int64); got != want {
			t.Errorf("total_idr = %d, want %d", got, want)
		}
	})
}

// A money decimal written into a currency field is an amount in major units: an IDR org stores it as computed (as
// before), another base stores whole minor units. An int compute of a money field is the plain rounded number.
func TestCurrencyMoneyIntoCurrencyField(t *testing.T) {
	eachBase(t, func(t *testing.T, e *Engine, c baseCase) {
		a := c.actor()
		price, paid := c.pick("1050", "10.5", "1050").(string), c.pick("500", "5", "500").(string)
		rec := createBill(t, e, a, map[string]any{"paid_amount": paid, "items": []any{line(1, price)}})
		// tax 115.5 → 116 (1.155 → 1.16); grand 1166 (11.66); balance 666 rupiah, 666 cents (6.66), 666 yen
		both(t, e, a, rec, func(r map[string]any) {
			if got := r["balance"]; got != float64(666) {
				t.Errorf("balance = %#v, want 666", got)
			}
			if got, want := r["grand_whole"], c.pick(int64(1166), int64(12), int64(1166)); got != want {
				t.Errorf("grand_whole = %#v, want %v", got, want)
			}
			if got := idr(t, r, "outstanding_idr"); got != 666 {
				t.Errorf("outstanding_idr = %d, want 666", got)
			}
		})
		// IDR keeps today's behaviour exactly: a foreign decimal lands unrounded in the rupiah field
		if c.base == "IDR" {
			rec := createBill(t, e, a, map[string]any{"currency": "USD", "rate": 2, "paid_amount": "5", "items": []any{line(1, "10.5")}})
			if got := rec["balance"]; got != 6.655 {
				t.Errorf("IDR org foreign balance = %#v, want 6.655", got)
			}
		}
	})
}

// An entered currency field: an IDR org takes a fraction as before; another base takes whole minor units only.
func TestCurrencyEnteredCurrencyField(t *testing.T) {
	eachBase(t, func(t *testing.T, e *Engine, c baseCase) {
		ctx, a := context.Background(), c.actor()
		_, err := e.Create(ctx, a, "bill", map[string]any{"deposit": 12.5, "items": []any{line(1, "1")}})
		switch c.base {
		case "IDR":
			if err != nil {
				t.Fatalf("IDR deposit with a fraction: %v", err)
			}
		case "USD":
			wantIssues(t, err, map[string]string{"deposit": "Deposit ditulis dalam satuan terkecil USD (1/100), tanpa desimal"})
		case "JPY":
			wantIssues(t, err, map[string]string{"deposit": "Deposit ditulis tanpa desimal (JPY)"})
		}
		rec := createBill(t, e, a, map[string]any{"deposit": 1250, "items": []any{line(1, "1")}})
		both(t, e, a, rec, func(r map[string]any) {
			if r["deposit"] != float64(1250) {
				t.Errorf("deposit = %#v", r["deposit"])
			}
		})
	})
}

// Totals: a pivot and an aggregate of twins and currency fields sum whole minor units in every base.
func TestCurrencyTotals(t *testing.T) {
	eachBase(t, func(t *testing.T, e *Engine, c baseCase) {
		ctx, a := context.Background(), c.actor()
		price := c.pick("1000", "10", "1000").(string)
		for i := 0; i < 3; i++ {
			createBill(t, e, a, map[string]any{"deposit": 250, "items": []any{line(1, price)}})
		}
		res, err := e.Aggregate(ctx, a, "bill", ListOpts{}, "", []AggFn{{Kind: "sum", Field: "total_idr"}, {Kind: "sum", Field: "deposit"}})
		if err != nil {
			t.Fatal(err)
		}
		want := c.pick(3000.0, 3000.0, 3000.0).(float64) // 3 × 1000 rupiah, 3 × 1000 cents, 3 × 1000 yen
		if got := num(res.Values["sum:total_idr"]); got != want {
			t.Errorf("sum total_idr = %v (%v)", got, res.Values)
		}
		if got := num(res.Values["sum:deposit"]); got != 750 {
			t.Errorf("sum deposit = %v (%v)", got, res.Values)
		}
	})
}

// Rates by hand: a foreign document without a rate takes the newest rate on or before its date (else today); a
// rate the document holds stays; another org's rates are never used; without a rate the save still fails.
func TestCurrencyRateLookup(t *testing.T) {
	eachBase(t, func(t *testing.T, e *Engine, c baseCase) {
		ctx, a := context.Background(), c.actor()
		if _, err := e.Create(ctx, a, "bill", map[string]any{"currency": c.foreign, "items": []any{line(1, "10")}}); err == nil {
			t.Fatal("no rate yet: saved")
		}
		r1 := c.pick("15000", "1.05", "140").(string)
		r2 := c.pick("16000", "1.1", "155").(string)
		if _, err := e.SaveFXRate(ctx, a, c.foreign, r1, "2026-10-01"); err != nil {
			t.Fatal(err)
		}
		if _, err := e.SaveFXRate(ctx, a, strings.ToLower(c.foreign), r2, "2026-10-20"); err != nil {
			t.Fatal(err)
		}
		at := func(date string) map[string]any {
			in := map[string]any{"currency": c.foreign, "items": []any{line(1, "10")}}
			if date != "" {
				in["date"] = date
			}
			return createBill(t, e, a, in)
		}
		rate := func(r map[string]any) float64 { return num(r["rate"]) }
		want1, _ := strconv.ParseFloat(r1, 64)
		want2, _ := strconv.ParseFloat(r2, 64)
		if r := at("2026-10-05"); rate(r) != want1 {
			t.Errorf("rate on 5 Oct = %v, want %v", r["rate"], want1)
		}
		if r := at("2026-10-25"); rate(r) != want2 || idr(t, r, "total_idr") != int64(want2*10*pow(c.exp)+0.5) {
			t.Errorf("rate on 25 Oct = %v, twin %v", r["rate"], r["total_idr"])
		}
		if r := at(""); rate(r) != want2 { // no date: today (30 Oct)
			t.Errorf("rate today = %v, want %v", r["rate"], want2)
		}
		if _, err := e.Create(ctx, a, "bill", map[string]any{"currency": c.foreign, "date": "2026-09-01", "items": []any{line(1, "10")}}); err == nil {
			t.Error("before the first rate: saved")
		}
		if r := createBill(t, e, a, map[string]any{"currency": c.foreign, "rate": 7, "items": []any{line(1, "10")}}); rate(r) != 7 {
			t.Errorf("a rate the document holds was replaced: %v", r["rate"])
		}
		list, err := e.ListFXRates(ctx, a, "")
		if err != nil || list.Base != c.base || len(list.Data) != 2 || list.Data[0].Date != "2026-10-20" || list.Data[0].Source != "manual" {
			t.Errorf("list: %+v %v", list, err)
		}
	})
	// one org's rates stay its own (RLS and the org filter)
	e := setupCurrency(t)
	ctx := context.Background()
	idrOrg, jpyOrg := baseCases[0].actor(), baseCases[2].actor()
	if _, err := e.SaveFXRate(ctx, idrOrg, "USD", "15000", "2026-10-01"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Create(ctx, jpyOrg, "bill", map[string]any{"currency": "USD", "items": []any{line(1, "10")}}); err == nil {
		t.Error("the JPY org used the IDR org's USD rate")
	}
	if list, _ := e.ListFXRates(ctx, jpyOrg, ""); len(list.Data) != 0 {
		t.Errorf("the JPY org lists another org's rates: %+v", list.Data)
	}
}

// Rate input checks: a code other than the base, a rate above 0 with at most 10 decimals, a real date.
func TestCurrencyRateInput(t *testing.T) {
	for _, c := range []struct {
		cur, rate, date any
		msg             string
	}{
		{"usd", "15873.5", "", ""},
		{"US", "1", "", "Kode mata uang harus tiga huruf besar, misalnya USD"},
		{"IDR", "1", "", "Kurs IDR tidak perlu dicatat: itu mata uang dasar usaha ini"},
		{"USD", "0", "", "Kurs harus angka lebih dari 0"},
		{"USD", "-1", "", "Kurs harus angka lebih dari 0"},
		{"USD", "1e5", "", "Kurs harus angka lebih dari 0"},
		{"USD", 15873.5, "", ""},
		{"USD", "0.00000000001", "", "Kurs maksimal 10 angka desimal"},
		{"USD", "100000000000000", "", "Kurs terlalu besar"},
		{"USD", "1", "2026-13-01", "Tanggal kurs harus YYYY-MM-DD"},
	} {
		x, msg := FXRateInput("IDR", c.cur, c.rate, c.date, "2026-10-30")
		if msg != c.msg {
			t.Errorf("%v %v %v: %q, want %q", c.cur, c.rate, c.date, msg, c.msg)
		}
		if msg == "" && (x.Currency != "USD" || x.Date != "2026-10-30" || x.Rate != "15873.5000000000") {
			t.Errorf("good rate: %+v", x)
		}
	}
}

// A connector-fed rate: the vendor's push (kurs_mock.rate_published) runs kurs_masuk, whose fx_rate step records the
// rate with source flow:kurs_masuk, and the next document uses it. A bad rate fails the run and records nothing.
func TestCurrencyFXRateStep(t *testing.T) {
	eachBase(t, func(t *testing.T, e *Engine, c baseCase) {
		ctx, a := context.Background(), c.actor()
		res, err := e.RunFlow(ctx, a, "kurs_masuk", map[string]any{"currency": c.foreign, "rate": "2.5", "date": "2026-10-29"})
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(res.Steps, "|"); !strings.Contains(got, "fx_rate "+c.foreign+" 2.5000000000 on 2026-10-29") {
			t.Errorf("steps %s", got)
		}
		list, _ := e.ListFXRates(ctx, a, c.foreign)
		if len(list.Data) != 1 || list.Data[0].Rate != "2.5" || list.Data[0].Source != "flow:kurs_masuk" || list.Data[0].Base != c.base {
			t.Fatalf("rates %+v", list.Data)
		}
		rec := createBill(t, e, a, map[string]any{"currency": c.foreign, "items": []any{line(1, "10")}})
		if got, want := idr(t, rec, "total_idr"), int64(25*pow(c.exp)); got != want {
			t.Errorf("total_idr = %d, want %d", got, want)
		}
		_, err = e.RunFlow(ctx, a, "kurs_masuk", map[string]any{"currency": c.foreign, "rate": "0", "date": "2026-10-28"})
		var se *StatusError
		if !errors.As(err, &se) || !strings.Contains(se.Msg, "Kurs harus angka lebih dari 0") {
			t.Errorf("a zero rate: %v", err)
		}
		if list, _ := e.ListFXRates(ctx, a, c.foreign); len(list.Data) != 1 {
			t.Errorf("a failed run recorded a rate: %+v", list.Data)
		}
	})
}

// The base currency is recorded the first time an org is synced; a config that names another one later is refused.
func TestCurrencyBaseLock(t *testing.T) {
	e := setupCurrency(t)
	ctx := pg.WithOrg(context.Background(), "")
	for _, id := range []string{"toko_idr", "toko_usd"} {
		if _, err := e.DB.Query(ctx, "insert into rk_orgs (id, name) values ($1, $1)", id); err != nil {
			t.Fatal(err)
		}
	}
	reg := e.Reg()
	if err := store.LockBaseCurrencies(ctx, e.DB, reg.BaseCurrency); err != nil {
		t.Fatal(err)
	}
	if err := store.LockBaseCurrencies(ctx, e.DB, reg.BaseCurrency); err != nil {
		t.Fatalf("the same config again: %v", err)
	}
	flipped := func(org string) string {
		if org == "toko_usd" {
			return "EUR"
		}
		return reg.BaseCurrency(org)
	}
	err := store.LockBaseCurrencies(ctx, e.DB, flipped)
	if !errors.Is(err, store.ErrBaseCurrencyChanged) || !strings.Contains(err.Error(), "org toko_usd keeps its amounts in USD, config.rk now says currency EUR") {
		t.Fatalf("a changed base: %v", err)
	}
}

func pow(exp int) float64 {
	p := 1.0
	for i := 0; i < exp; i++ {
		p *= 10
	}
	return p
}
