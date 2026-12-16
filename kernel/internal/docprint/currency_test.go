package docprint

import (
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// Contract 0159 §6: money uses each currency's ISO decimals; a base amount (whole minor units) prints in its base.
func TestMoneyMinorUnits(t *testing.T) {
	for _, c := range []struct {
		in   any
		code string
		want string
	}{
		{"1234.5", "USD", "USD 1.234,50"},
		{"1234.5", "JPY", "JPY 1.235"},
		{"1.2345", "KWD", "KWD 1,235"},
		{"1234", "IDR", "Rp 1.234"},
	} {
		if got := Money(c.in, c.code); got != c.want {
			t.Errorf("Money(%v, %s) = %q, want %q", c.in, c.code, got, c.want)
		}
	}
	for _, c := range []struct {
		in   any
		code string
		want string
	}{
		{125050, "USD", "USD 1.250,50"},
		{float64(-5), "USD", "-USD 0,05"},
		{125050, "JPY", "JPY 125.050"},
		{1234, "KWD", "KWD 1,234"},
		{nil, "USD", ""},
		{"**** 12", "USD", "**** 12"},
	} {
		if got := BaseMoney(c.in, c.code); got != c.want {
			t.Errorf("BaseMoney(%v, %s) = %q, want %q", c.in, c.code, got, c.want)
		}
	}
}

func TestTerbilangIn(t *testing.T) {
	for _, c := range []struct {
		in   any
		code string
		want string
	}{
		{125050, "USD", "seribu dua ratus lima puluh koma lima USD"},
		{1205, "USD", "dua belas koma nol lima USD"},
		{1225, "USD", "dua belas koma dua puluh lima USD"},
		{100, "USD", "satu USD"},
		{0, "USD", "nol USD"},
		{-150, "USD", "minus satu koma lima USD"},
		{1000, "JPY", "seribu JPY"},
		{1250000, "IDR", "satu juta dua ratus lima puluh ribu rupiah"},
		{1250000, "", "satu juta dua ratus lima puluh ribu rupiah"},
	} {
		if got := TerbilangIn(c.in, c.code); got != c.want {
			t.Errorf("TerbilangIn(%v, %s) = %q, want %q", c.in, c.code, got, c.want)
		}
	}
}

// A render binds rupiah and terbilang to the org's base currency; an IDR org (Currency "" or IDR) prints as before.
func TestRenderInBaseCurrency(t *testing.T) {
	m := &meta.Model{Name: "bill", Fields: []*meta.Field{{Name: "total", Type: "currency"}}}
	f := &meta.Print{Name: "bon", Source: []byte(`{{rupiah .Doc.total}}|{{terbilang .Doc.total}}|{{.Currency}}`)}
	for _, c := range []struct{ base, want string }{
		{"", "Rp 125.050|seratus dua puluh lima ribu lima puluh rupiah|IDR"},
		{"IDR", "Rp 125.050|seratus dua puluh lima ribu lima puluh rupiah|IDR"},
		{"USD", "USD 1.250,50|seribu dua ratus lima puluh koma lima USD|USD"},
	} {
		page, err := Render(Input{Format: f, Model: m, Doc: map[string]any{"total": float64(125050)}, Currency: c.base, Printed: time.Unix(0, 0)})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(page), c.want) {
			t.Errorf("base %q: page lacks %q", c.base, c.want)
		}
	}
}
