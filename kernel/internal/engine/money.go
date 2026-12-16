package engine

import (
	"errors"
	"fmt"
	"math/big"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/money"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Money fields (contract 0013 §1, §3): the currency comes from currency_field (the row first, then the parent
// document), the rate from rate_field on the document (never a child row, whose rate is a unit price). IDR
// computes are rounded to whole rupiah, and every money field has an IDR twin <field>_idr.

var one = big.NewRat(1, 1)

// currencyOf is the ISO code of money field f: currency_field on the record, else on the parent document.
func (s *scope) currencyOf(f *meta.Field) string {
	cf := f.CurrencyField()
	if cf == "" {
		return ""
	}
	if s.m.Field(cf) != nil {
		return str(s.rec[cf])
	}
	if s.parent != nil && s.parent.m.Field(cf) != nil {
		return str(s.parent.rec[cf])
	}
	return ""
}

// docScope is the scope holding the document's rate: the record itself, or for a child row (at any depth)
// the document it belongs to.
func (s *scope) docScope() *scope {
	d := s
	for d != nil && d.m.IsChild {
		d = d.parent
	}
	return d
}

// rateOf is the positive IDR rate of money field f, read from rate_field on the document.
func (s *scope) rateOf(f *meta.Field) (*big.Rat, bool) {
	d := s.docScope()
	rf := f.RateField()
	if d == nil || d.m.Field(rf) == nil {
		return nil, false
	}
	r, ok := money.Rat(d.rec[rf])
	if !ok || r.Sign() <= 0 {
		return nil, false
	}
	return r, true
}

// idrRate is the rate a twin uses: 1 for the base currency (IDR unless config currency says otherwise, contract
// 0159), the document rate otherwise (false when it is missing).
func (s *scope) idrRate(f *meta.Field) (*big.Rat, bool) {
	if s.isBase(s.currencyOf(f)) {
		return one, true
	}
	return s.rateOf(f)
}

// base is the organisation's base currency and its exponent (contract 0159): IDR and 0 unless config currency
// names another.
func (s *scope) base() (string, int) {
	c := s.e.Reg().BaseCurrency(s.org)
	return c, money.MinorUnits(c)
}

// isBase reports whether a document currency code is the organisation's base currency (an empty code is).
func (s *scope) isBase(code string) bool {
	b, _ := s.base()
	return money.SameCurrency(code, b)
}

// toBase is the twin of amount d at rate r: whole minor units of the base currency (whole rupiah for IDR).
func (s *scope) toBase(d money.Decimal, r *big.Rat) (int64, error) {
	_, exp := s.base()
	return money.ToBase(d, r, exp)
}

// exact is the exact value of a number or money decimal (false for anything else, text included).
func exact(v any) (*big.Rat, bool) {
	switch v.(type) {
	case money.Decimal, int64, int, float64:
		return money.Rat(v)
	}
	return nil, false
}

// decimal is the money value of field name in rec (zero when it is not a decimal).
func decimal(rec store.Record, name string) money.Decimal {
	d, _ := rec[name].(money.Decimal)
	return d
}

// childScopes returns a scope for every row of every table field of s, linked to s as parent.
func (s *scope) childScopes(fn func(f *meta.Field, i int, cs *scope)) {
	for _, f := range s.m.Fields {
		if f.Type != "table" {
			continue
		}
		cm := s.e.Reg().Models[f.Of]
		if cm == nil {
			continue
		}
		for i, row := range rows(s.rec[f.Name]) {
			cs := s.e.newScope(s.ctx, s.q, s.actor, cm, row, s.links)
			cs.parent = s
			fn(f, i, cs)
		}
	}
}

// settleMoney sets every IDR twin of the record and its rows: round(value × rate), rate 1 for IDR. A missing
// rate or an overflow gives 0 here; check refuses that save.
func (o *op) settleMoney(m *meta.Model, rec store.Record) {
	o.scope(m, rec).settle()
}

func (s *scope) settle() {
	s.settleOwn()
	s.childScopes(func(_ *meta.Field, _ int, cs *scope) { cs.settle() })
}

// settleOwn sets the IDR twins of the record itself (not its rows).
func (s *scope) settleOwn() {
	for _, tw := range s.m.Fields {
		mf := s.m.Field(tw.MoneyOf())
		if tw.MoneyOf() == "" || mf == nil {
			continue
		}
		var n int64
		if r, ok := s.idrRate(mf); ok {
			n, _ = s.toBase(decimal(s.rec, mf.Name), r)
		}
		s.rec[tw.Name] = n
	}
}

const (
	msgBadCode  = "Kode mata uang harus tiga huruf besar, misalnya USD"
	msgFraction = "Rupiah tidak memakai desimal"
)

// fractionMsg refuses an entered base-currency amount finer than the currency's minor unit (contract 0159 §3):
// IDR keeps its message, a currency without decimals says so, others name how many decimals they keep.
func fractionMsg(code string, exp int) string {
	switch {
	case code == money.Base:
		return msgFraction
	case exp == 0:
		return code + " tidak memakai desimal"
	}
	return fmt.Sprintf("%s maksimal %d angka desimal", code, exp)
}

// checkMoney reports money issues of the record and its rows: an invalid currency code, a missing rate for a
// foreign currency, an entered IDR value with a fraction, and a value or twin out of range. prefix is the
// record's issue path ("items.0." for a row), parentPrefix the path of its parent row or document (where a
// row's currency_field may be), docPrefix the path of its top-level document (where the rate is).
func (s *scope) checkMoney(prefix, parentPrefix, docPrefix string, seen map[string]bool) []Issue {
	var out []Issue
	add := func(field, code, msg string) {
		if !seen[field+"\x00"+code] {
			seen[field+"\x00"+code] = true
			out = append(out, Issue{Field: field, Code: code, Message: msg})
		}
	}
	for _, f := range s.m.Fields {
		if msg, bad := s.baseFraction(f, s.rec[f.Name]); bad {
			add(prefix+f.Name, "bad_value", msg)
		}
		if f.Type != "money" {
			continue
		}
		code := s.currencyOf(f)
		cfPath := parentPrefix + f.CurrencyField()
		if s.m.Field(f.CurrencyField()) != nil {
			cfPath = prefix + f.CurrencyField()
		}
		rfPath := prefix + f.RateField()
		if s.m.IsChild {
			rfPath = docPrefix + f.RateField()
		}
		d := decimal(s.rec, f.Name)
		switch {
		case !money.ValidCode(code):
			add(cfPath, "bad_value", msgBadCode)
		case s.isBase(code):
			if b, exp := s.base(); f.Compute == "" && !d.Round(exp).Equal(d) {
				add(prefix+f.Name, "bad_value", fractionMsg(b, exp))
			}
		default:
			if _, ok := s.rateOf(f); !ok {
				add(rfPath, "missing_rate", "Kurs wajib diisi untuk mata uang "+code)
			}
		}
		if f.Compute != "" {
			if err := s.computeErr(f); err != nil {
				msg := labelOr(f) + " tidak bisa dihitung"
				if isRange(err) {
					msg = labelOr(f) + " terlalu besar"
				}
				add(prefix+f.Name, "bad_value", msg)
			}
		}
		tooLarge := !money.InRange(d)
		if r, ok := s.idrRate(f); ok && money.ValidCode(code) {
			if _, err := s.toBase(d, r); err != nil {
				tooLarge = true
			}
		}
		if tooLarge {
			add(prefix+f.Name, "bad_value", labelOr(f)+" terlalu besar")
		}
	}
	doc := prefix
	if s.m.IsChild {
		doc = docPrefix
	}
	s.childScopes(func(tf *meta.Field, i int, cs *scope) {
		out = append(out, cs.checkMoney(fmt.Sprintf("%s%s.%d.", prefix, tf.Name, i), prefix, doc, seen)...)
	})
	return out
}

// computeErr re-evaluates computed money field f; compute stores 0 on an error, so check reports it here.
func (s *scope) computeErr(f *meta.Field) error {
	v, err := s.eval(f.Compute)
	if err != nil {
		return err
	}
	_, err = store.Coerce(f, v)
	return err
}

// isRange reports an amount outside numeric(20,4), from CEL decimal arithmetic or from store.Coerce.
func isRange(err error) bool { return errors.Is(err, money.ErrRange) }
