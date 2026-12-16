package money

import (
	"errors"
	"math/big"
	"sort"
)

// Base currencies (contract 0159): an organisation keeps its own amounts (currency fields, the twins of money
// fields) as whole minor units of its base currency. IDR's minor unit is the rupiah itself (exponent 0), so an IDR
// organisation stores whole rupiah exactly as before; a USD organisation stores cents.

// Base is the base currency of an organisation whose config sets none.
const Base = "IDR"

// minorUnits is the exponent of each base currency the kernel accepts (ISO 4217, except IDR: Indonesian practice
// writes whole rupiah, so Rangka uses 0 where ISO lists 2). The schema's config.json currency enum lists the same
// codes; TestBaseCurrenciesMatchSchema keeps them equal.
var minorUnits = map[string]int{
	"IDR": 0,
	"AED": 2, "AUD": 2, "BND": 2, "CAD": 2, "CHF": 2, "CNY": 2, "DKK": 2, "EUR": 2, "GBP": 2, "HKD": 2, "INR": 2,
	"MYR": 2, "NOK": 2, "NZD": 2, "PHP": 2, "QAR": 2, "SAR": 2, "SEK": 2, "SGD": 2, "THB": 2, "TWD": 2, "USD": 2,
	"JPY": 0, "KRW": 0, "VND": 0,
	"BHD": 3, "KWD": 3, "OMR": 3,
}

// BaseCurrencies lists the codes a config may name as currency, IDR first, then alphabetical.
func BaseCurrencies() []string {
	out := make([]string, 0, len(minorUnits))
	for c := range minorUnits {
		if c != Base {
			out = append(out, c)
		}
	}
	sort.Strings(out)
	return append([]string{Base}, out...)
}

// MinorUnits is the exponent of code: 0 for IDR, JPY, KRW, VND; 3 for BHD, KWD, OMR; 2 for the other listed codes
// and for any other valid code (foreign documents keep 4 decimals; this only decides how they are shown).
// An empty code is IDR.
func MinorUnits(code string) int {
	if code == "" {
		code = Base
	}
	if n, ok := minorUnits[code]; ok {
		return n
	}
	return 2
}

// KnownBase reports whether code may be an organisation's base currency.
func KnownBase(code string) bool {
	_, ok := minorUnits[code]
	return ok
}

// SameCurrency reports whether a document currency code is the base currency: equal codes, an empty code
// meaning the base.
func SameCurrency(code, base string) bool {
	if base == "" {
		base = Base
	}
	return code == "" || code == base
}

var ten = big.NewInt(10)

// pow10 is 10^n as a rational (n >= 0).
func pow10(n int) *big.Rat {
	return new(big.Rat).SetInt(new(big.Int).Exp(ten, big.NewInt(int64(n)), nil))
}

// ToBase returns round(amount × rate × 10^exp) half away from zero: an amount in a document's currency as whole
// minor units of the base currency (exp its exponent). With exp 0 it is ToIDR.
func ToBase(amount Decimal, rate *big.Rat, exp int) (int64, error) {
	p := new(big.Rat).Mul(amount.Rat(), rate)
	if exp > 0 {
		p.Mul(p, pow10(exp))
	}
	n := divRound(p.Num(), p.Denom())
	if !n.IsInt64() {
		return 0, errors.New("money: base amount overflows int64")
	}
	return n.Int64(), nil
}

// MinorFromRat is round(r × 10^exp) half away from zero: a major-unit amount (a money decimal written into a
// currency field) as whole minor units; ok is false when it overflows int64.
func MinorFromRat(r *big.Rat, exp int) (int64, bool) {
	p := new(big.Rat).Set(r)
	if exp > 0 {
		p.Mul(p, pow10(exp))
	}
	n := divRound(p.Num(), p.Denom())
	if !n.IsInt64() {
		return 0, false
	}
	return n.Int64(), true
}

// MajorText is n minor units written in major units with exactly exp decimals, "." as the point: 125050 with
// exp 2 is "1250.50", with exp 0 "125050". It is how exports and imports write a base amount for people.
func MajorText(n int64, exp int) string {
	return new(big.Rat).Quo(new(big.Rat).SetInt64(n), pow10(exp)).FloatString(exp)
}
