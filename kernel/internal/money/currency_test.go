package money

import (
	"math/big"
	"testing"
)

func TestMinorUnits(t *testing.T) {
	for code, want := range map[string]int{"": 0, "IDR": 0, "USD": 2, "EUR": 2, "JPY": 0, "KRW": 0, "VND": 0, "KWD": 3, "BHD": 3, "XAF": 2} {
		if got := MinorUnits(code); got != want {
			t.Errorf("%q: %d, want %d", code, got, want)
		}
	}
	if !KnownBase("USD") || KnownBase("XAF") || KnownBase("") {
		t.Error("KnownBase")
	}
	if l := BaseCurrencies(); l[0] != "IDR" || len(l) != len(minorUnits) {
		t.Errorf("BaseCurrencies %v", l)
	}
	if !SameCurrency("", "USD") || !SameCurrency("USD", "USD") || SameCurrency("IDR", "USD") || !SameCurrency("IDR", "") {
		t.Error("SameCurrency")
	}
}

// ToBase with exponent 0 is ToIDR, bit for bit; with 2 it gives cents, half away from zero.
func TestToBase(t *testing.T) {
	d, _ := Parse("1250.5")
	rate, _ := new(big.Rat).SetString("15873.5")
	a, _ := ToIDR(d, rate)
	b, _ := ToBase(d, rate, 0)
	if a != b || a != 19849812 {
		t.Errorf("IDR %d vs %d", a, b)
	}
	eur, _ := Parse("100.005")
	for _, c := range []struct {
		amount Decimal
		rate   string
		exp    int
		want   int64
	}{
		{eur, "1.08", 2, 10801}, // 108.0054 USD = 10800.54 cents -> 10801
		{eur, "1", 2, 10001},    // 100.005 -> 10000.5 -> 10001 (half away)
		{eur.Neg(), "1", 2, -10001},
		{eur, "1", 0, 100},     // JPY
		{eur, "0.3", 3, 30002}, // KWD: 30.0015 -> 30001.5 -> 30002
	} {
		r, _ := new(big.Rat).SetString(c.rate)
		if got, err := ToBase(c.amount, r, c.exp); err != nil || got != c.want {
			t.Errorf("ToBase(%s, %s, %d) = %d, %v; want %d", c.amount, c.rate, c.exp, got, err, c.want)
		}
	}
	huge, _ := Parse("9999999999999999")
	if _, err := ToBase(huge, big.NewRat(1000, 1), 2); err == nil {
		t.Error("overflow not refused")
	}
}

func TestMinorAndMajor(t *testing.T) {
	if n, ok := MinorFromRat(big.NewRat(125, 10), 2); !ok || n != 1250 {
		t.Errorf("12.5 -> %d", n)
	}
	if n, _ := MinorFromRat(big.NewRat(-1, 8), 2); n != -13 { // -12.5 cents -> -13
		t.Errorf("-0.125 -> %d", n)
	}
	for _, c := range []struct {
		n    int64
		exp  int
		want string
	}{{125050, 2, "1250.50"}, {5, 2, "0.05"}, {-5, 2, "-0.05"}, {125050, 0, "125050"}, {1, 3, "0.001"}} {
		if got := MajorText(c.n, c.exp); got != c.want {
			t.Errorf("MajorText(%d, %d) = %s, want %s", c.n, c.exp, got, c.want)
		}
	}
}
