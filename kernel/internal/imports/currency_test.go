package imports

import (
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// Contract 0159 §6: an IDR upload reads whole rupiah as before; another base reads major units into minor units.
func TestConvertInBase(t *testing.T) {
	f := &meta.Field{Name: "price", Type: "currency"}
	for _, c := range []struct {
		base, cell string
		want       any
		msg        string
	}{
		{"", "1.250.000", int64(1250000), ""},
		{"IDR", "Rp 12.500", int64(12500), ""},
		{"IDR", "12,5", nil, `Kolom "Harga" harus rupiah bulat, isinya "12,5"`},
		{"USD", "12,50", int64(1250), ""},
		{"USD", "1,250.5", int64(125050), ""},
		{"USD", "USD 3", int64(300), ""},
		{"USD", "(2.5)", int64(-250), ""},
		{"USD", "0.005", nil, `Kolom "Harga" harus USD dengan paling banyak 2 angka desimal, isinya "0.005"`},
		{"JPY", "1.500", int64(1500), ""},
		{"JPY", "15,5", nil, `Kolom "Harga" harus JPY tanpa desimal, isinya "15,5"`},
		{"KWD", "0,125", int64(125), ""},
		{"USD", "dua", nil, `Kolom "Harga" harus angka, isinya "dua"`},
		{"USD", "", nil, ""},
	} {
		got, msg := ConvertIn(f, "Harga", c.cell, c.base)
		if got != c.want || msg != c.msg {
			t.Errorf("%s %q: %#v %q, want %#v %q", c.base, c.cell, got, msg, c.want, c.msg)
		}
	}
	// other types are untouched by the base
	if got, _ := ConvertIn(&meta.Field{Name: "qty", Type: "float"}, "Qty", "1,5", "USD"); got != "1.5" {
		t.Errorf("float %v", got)
	}
}
