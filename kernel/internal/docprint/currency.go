package docprint

import (
	"fmt"
	"math/big"
	"strconv"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/money"
)

// Base currencies in print (contract 0159 §6). A currency field and a money twin hold whole minor units of the org's
// base currency. For an IDR org `rupiah` and `terbilang` are unchanged; for another base they are bound per render:
// `rupiah` prints the base amount in its currency ("USD 1.250,50" for 125050), `terbilang` spells it in Indonesian
// with the currency code instead of "rupiah".

// bindBase replaces rupiah and terbilang in funcs for base ("" or IDR: left as they are).
func bindBase(funcs map[string]any, base string) {
	if base == "" || base == money.Base {
		return
	}
	funcs["rupiah"] = func(v any) string { return BaseMoney(v, base) }
	funcs["terbilang"] = func(v any) string { return TerbilangIn(v, base) }
}

// BaseMoney prints a base amount n (whole minor units of base) in base: BaseMoney(125050, "USD") is "USD 1.250,50".
func BaseMoney(v any, base string) string {
	if m, ok := maskedText(v); ok {
		return m
	}
	r, ok := toRat(v)
	if !ok {
		return ""
	}
	return Money(major(r, base).FloatString(money.MinorUnits(base)), base)
}

// major is r minor units of code in major units.
func major(r *big.Rat, code string) *big.Rat {
	exp := money.MinorUnits(code)
	return new(big.Rat).Quo(r, new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(exp)), nil)))
}

// TerbilangIn spells a base amount (whole minor units of code) in Indonesian: the whole units, then "koma" and the
// decimals as they are read aloud when there are any, then the code: 125050 in USD is "seribu dua ratus lima puluh
// koma lima USD"; for IDR it is Terbilang. Amounts beyond int64 give "".
func TerbilangIn(v any, code string) string {
	if code == "" || code == money.Base {
		return Terbilang(v)
	}
	if m, ok := maskedText(v); ok {
		return m
	}
	r, ok := toRat(v)
	if !ok {
		return ""
	}
	n, neg := scaled(r, 0) // whole minor units
	if !n.IsInt64() {
		return ""
	}
	exp := money.MinorUnits(code)
	unit := int64(1)
	for i := 0; i < exp; i++ {
		unit *= 10
	}
	whole, frac := n.Int64()/unit, n.Int64()%unit
	out := "nol"
	if whole > 0 {
		out = spell(whole)
	}
	if frac > 0 { // as the decimal is read aloud: 12,50 "koma lima", 12,05 "koma nol lima"
		digits := strings.TrimRight(fmt.Sprintf("%0*d", exp, frac), "0")
		words := []string{}
		for len(digits) > 0 && digits[0] == '0' {
			words, digits = append(words, "nol"), digits[1:]
		}
		rest, _ := strconv.ParseInt(digits, 10, 64)
		out += " koma " + strings.Join(append(words, spell(rest)), " ")
	}
	if neg {
		out = "minus " + out
	}
	return out + " " + code
}

// baseCode is a base currency for print data: "" is IDR.
func baseCode(c string) string {
	if c == "" {
		return money.Base
	}
	return c
}
