package api

import (
	"reflect"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// Contract 0159 §6: printed tables, spreadsheets and delivery KPIs of an IDR org are unchanged; another base writes
// minor units as major units with its code.
func TestBaseFormatting(t *testing.T) {
	idr, usd, jpy := baseFmt{}, baseFmt{code: "USD", exp: 2}, baseFmt{code: "JPY", exp: 0}
	for _, c := range []struct {
		s     string
		money bool
		b     baseFmt
		want  string
	}{
		{"1250000", true, idr, "Rp 1.250.000"},
		{"1250000", false, idr, "1.250.000"},
		{"125050", true, usd, "USD 1.250,50"},
		{"-5", true, usd, "-USD 0,05"},
		{"1250.5", true, usd, "USD 12,51"},
		{"125050", false, usd, "125.050"},
		{"125050", true, jpy, "JPY 125.050"},
		{"", true, usd, ""},
		{"abc", true, usd, "abc"},
	} {
		if got := groupedIn(c.s, c.money, c.b); got != c.want {
			t.Errorf("groupedIn(%q, %v, %v) = %q, want %q", c.s, c.money, c.b, got, c.want)
		}
	}
	if grouped("1250000", true) != "Rp 1.250.000" {
		t.Error("grouped changed for IDR")
	}
	for _, c := range []struct {
		b       baseFmt
		in, out string
	}{{idr, "125050", "125050"}, {usd, "125050", "1250.50"}, {usd, "1250.5", "12.505"}, {usd, "x", "x"}, {jpy, "7", "7"}} {
		if got := c.b.major(c.in); got != c.out {
			t.Errorf("%v major(%s) = %s, want %s", c.b, c.in, got, c.out)
		}
	}
	tb := table{numeric: []bool{false, true, true}, money: []bool{false, true, false}, cur: usd}
	if got := tb.majorLine([]string{"A", "125050", "3"}); !reflect.DeepEqual(got, []string{"A", "1250.50", "3"}) {
		t.Errorf("majorLine %v", got)
	}
	tb.cur = idr
	if got := tb.majorLine([]string{"A", "125050", "3"}); !reflect.DeepEqual(got, []string{"A", "125050", "3"}) {
		t.Errorf("IDR majorLine %v", got)
	}
	cur, mon, flt := &meta.Field{Type: "currency"}, &meta.Field{Type: "money"}, &meta.Field{Type: "float"}
	if usd.cellOf(cur, "125050") != "1250.50" || usd.cellOf(mon, "12.5") != "12.5" || usd.cellOf(flt, "3") != "3" || idr.cellOf(cur, "5") != "5" || usd.cellOf(nil, "5") != "5" {
		t.Error("cellOf")
	}
	if !idr.moneyCol(mon) || usd.moneyCol(mon) || !usd.moneyCol(cur) {
		t.Error("moneyCol")
	}
	for in, want := range map[string]string{"Rp 1.250.000": "1250000", "USD 1.250,50": "1250.50", "-USD 0,05": "-0.05", "1.250": "1250", "JPY 1.000": "1000"} {
		if got := kpiCell(in); got != want {
			t.Errorf("kpiCell(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMoneyNote(t *testing.T) {
	reg := &meta.Registry{Site: &meta.Site{Config: map[string]any{}}}
	if got := moneyNote(reg, "x"); got != "Money is integer rupiah in currency fields; a money field holds a decimal text in its own currency." {
		t.Errorf("IDR note changed: %s", got)
	}
	reg.Site.Config["currency"] = "USD"
	if got := moneyNote(reg, "x"); !strings.Contains(got, "whole minor units of USD") || !strings.Contains(got, "1250 is USD 12.50") {
		t.Errorf("USD note: %s", got)
	}
	if m := currencyMeta(reg, "x"); m["code"] != "USD" || m["minor_units"] != 2 || m["rupiah"] != false {
		t.Errorf("meta %v", m)
	}
}
