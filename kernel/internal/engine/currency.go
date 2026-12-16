package engine

import (
	"math/big"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/money"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Base currencies (contract 0159 §3): computed and default values are rounded to the base currency's minor unit as
// they are stored. For an IDR organisation this is exactly the rounding of contract 0013 (money in an IDR document
// to whole rupiah) and a currency field is left as it was computed.

// baseRound is c (v as store.Coerce made it for field f) rounded for the organisation's base currency:
//   - a money field in the base currency: to the currency's decimals (IDR: whole rupiah, USD: cents);
//   - a currency field of an organisation whose base is not IDR: whole minor units, a money decimal (an amount in
//     major units) first scaled by 10^exponent, so grand_total - paid_amount of USD 12.5 stores 1250 (cents).
func (s *scope) baseRound(f *meta.Field, v, c any) any {
	if d, ok := c.(money.Decimal); ok {
		if s.isBase(s.currencyOf(f)) {
			_, exp := s.base()
			return d.Round(exp)
		}
		return c
	}
	if f.Type != "currency" || f.MoneyOf() != "" {
		return c
	}
	code, exp := s.base()
	if code == money.Base {
		return c // IDR: unchanged (contract 0013)
	}
	var r *big.Rat
	if d, ok := v.(money.Decimal); ok {
		r = d.Rat()
		if n, ok := money.MinorFromRat(r, exp); ok {
			return float64(n)
		}
		return c
	}
	r, ok := money.Rat(c)
	if !ok {
		return c
	}
	if n, ok := money.MinorFromRat(r, 0); ok {
		return float64(n)
	}
	return c
}

// baseFraction reports an entered currency-field value with a fraction in an organisation whose base is not IDR:
// such a field holds whole minor units (cents for USD), so 12.5 is refused rather than guessed (contract 0159 §3).
// An IDR organisation keeps accepting what it accepted before.
func (s *scope) baseFraction(f *meta.Field, c any) (string, bool) {
	if f.Type != "currency" || f.MoneyOf() != "" {
		return "", false
	}
	code, exp := s.base()
	if code == money.Base {
		return "", false
	}
	r, ok := money.Rat(c)
	if !ok || r.IsInt() {
		return "", false
	}
	return minorUnitMsg(labelOr(f), code, exp), true
}

// minorUnitMsg tells that a base amount is whole minor units.
func minorUnitMsg(label, code string, exp int) string {
	if exp == 0 {
		return label + " ditulis tanpa desimal (" + code + ")"
	}
	unit := "1/100"
	if exp == 3 {
		unit = "1/1000"
	}
	return label + " ditulis dalam satuan terkecil " + code + " (" + unit + "), tanpa desimal"
}

// rateDateFields are the document date fields a looked-up rate is taken on, in order (contract 0159 §4).
var rateDateFields = []string{"posting_date", "date"}

// fillRates sets an empty rate field of a document in a foreign currency from the organisation's exchange rates
// (rk_fx_rates): the newest rate of that currency on or before the document's posting_date or date, else today. A
// rate the document holds (above 0) is never replaced, and without a stored rate the field stays empty, so the save
// fails with missing_rate as before. An organisation without rates (every site before contract 0159) sees no change.
func (s *scope) fillRates() {
	if s.m.IsChild {
		return
	}
	base, _ := s.base()
	done := map[string]bool{}
	try := func(f *meta.Field, onDoc bool) {
		if !onDoc {
			return
		}
		rf := s.m.Field(f.RateField())
		code := str(s.rec[f.CurrencyField()])
		if rf == nil || done[rf.Name] || code == "" || !money.ValidCode(code) || money.SameCurrency(code, base) {
			return
		}
		done[rf.Name] = true
		if r, ok := money.Rat(s.rec[rf.Name]); ok && r.Sign() > 0 {
			return
		}
		day := s.e.todayIn(s.ctx)
		for _, n := range rateDateFields {
			if df := s.m.Field(n); df != nil && df.Type == "date" {
				if d := str(s.rec[n]); len(d) >= 10 {
					day = d[:10]
					break
				}
			}
		}
		rate, ok, err := store.FXRateOn(s.ctx, s.q, s.org, base, code, day)
		if err != nil || !ok {
			return
		}
		if c, err := store.Coerce(rf, rate); err == nil {
			s.rec[rf.Name] = c
		}
	}
	for _, f := range s.m.Fields {
		if f.Type == "money" {
			try(f, s.m.Field(f.CurrencyField()) != nil)
		}
		if f.Type != "table" {
			continue
		}
		if cm := s.e.Reg().Models[f.Of]; cm != nil {
			for _, cf := range cm.Fields {
				// a row's money in the document's currency (the row has no currency field of its own) uses the document rate
				if cf.Type == "money" && cm.Field(cf.CurrencyField()) == nil {
					try(cf, s.m.Field(cf.CurrencyField()) != nil)
				}
			}
		}
	}
}
