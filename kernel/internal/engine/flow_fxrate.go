package engine

import (
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/money"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// fxRateStep records an exchange rate of the organisation (contract 0159 §4): currency, rate and date are CEL. The
// rate is base-currency units per one unit of currency; the day defaults to today in the organisation time zone. It
// is written in the flow's transaction (a failed run leaves no rate), replacing a rate set for that currency and
// day, with source flow:<flow name>. A connector feeds rates through a flow: an answered call to its action, then
// fx_rate (under for_each for a list).
func (r *flowRun) fxRateStep(st map[string]any, i string) error {
	spec := meta.AsMap(st["fx_rate"])
	vals, err := r.evalMap(spec, i, "fx_rate")
	if err != nil {
		return err
	}
	base := r.reg.BaseCurrency(r.a.Org)
	x, msg := FXRateInput(base, vals["currency"], vals["rate"], vals["date"], r.e.todayIn(r.o.ctx))
	if msg != "" {
		return badRequest(fmt.Sprintf("flow %s step %s: fx_rate: %s", r.f.Name, i, msg))
	}
	x.Source, x.SetBy = "flow:"+r.f.Name, r.a.ID
	if _, err := store.SaveFXRate(r.o.ctx, r.o.tx, r.a.Org, x); err != nil {
		return err
	}
	r.out.Steps = append(r.out.Steps, fmt.Sprintf("%s: fx_rate %s %s on %s", i, x.Currency, x.Rate, x.Date))
	return nil
}

// FXRateMax bounds a rate (numeric(24,10)): at most 14 integer digits.
var FXRateMax = new(big.Rat).SetInt64(99_999_999_999_999)

// FXRateInput checks one rate as a person (POST /fx-rates) or a flow (fx_rate) gives it: currency three capital
// letters other than base, rate a number above 0 with at most 10 decimals, date YYYY-MM-DD (today when empty). msg
// is the Indonesian refusal, "" when the rate is good.
func FXRateInput(base string, currency, rate, date any, today string) (store.FXRate, string) {
	code := strings.ToUpper(strings.TrimSpace(str(currency)))
	if code == "" || len(code) != 3 || !money.ValidCode(code) {
		return store.FXRate{}, "Kode mata uang harus tiga huruf besar, misalnya USD"
	}
	if code == base {
		return store.FXRate{}, "Kurs " + code + " tidak perlu dicatat: itu mata uang dasar usaha ini"
	}
	r, ok := rateRat(rate)
	if !ok || r.Sign() <= 0 {
		return store.FXRate{}, "Kurs harus angka lebih dari 0"
	}
	if r.Cmp(FXRateMax) > 0 {
		return store.FXRate{}, "Kurs terlalu besar"
	}
	text := r.FloatString(10)
	if back, _ := new(big.Rat).SetString(text); back.Cmp(r) != 0 {
		return store.FXRate{}, "Kurs maksimal 10 angka desimal"
	}
	day := strings.TrimSpace(str(date))
	if day == "" {
		day = today
	}
	if _, err := time.Parse("2006-01-02", day); err != nil {
		return store.FXRate{}, "Tanggal kurs harus YYYY-MM-DD"
	}
	return store.FXRate{Currency: code, Base: base, Date: day, Rate: text}, ""
}

// rateRat is the exact value of a rate given as a number, a money decimal or a decimal text.
func rateRat(v any) (*big.Rat, bool) {
	switch x := v.(type) {
	case string:
		s := strings.TrimSpace(x)
		if s == "" || strings.ContainsAny(s, "eE/") {
			return nil, false
		}
		return new(big.Rat).SetString(s)
	}
	return money.Rat(v)
}
