package store

import (
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

func TestNormalizeTime(t *testing.T) {
	for in, want := range map[string]string{"8:30": "08:30", "08.30": "08:30", " 23:59 ": "23:59", "07:05:09": "07:05:09", "0:00": "00:00"} {
		if got, ok := NormalizeTime(in); !ok || got != want {
			t.Errorf("NormalizeTime(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, bad := range []string{"24:00", "8", "08:60", "08:30:60", "8 30", "08:30pm", "123:00"} {
		if _, ok := NormalizeTime(bad); ok {
			t.Errorf("NormalizeTime(%q) accepted", bad)
		}
	}
}

func TestNormalizeEmail(t *testing.T) {
	if got, ok := NormalizeEmail(" Budi.S@Kopi-Senja.CO.ID "); !ok || got != "Budi.S@kopi-senja.co.id" {
		t.Errorf("got %q %v", got, ok)
	}
	for _, bad := range []string{"budi", "budi@", "@x.id", "a@b", "a b@c.id", "a@@b.id", "a@b..id", "a@.b.id", "a@b.id."} {
		if _, ok := NormalizeEmail(bad); ok {
			t.Errorf("NormalizeEmail(%q) accepted", bad)
		}
	}
}

func TestNormalizeURL(t *testing.T) {
	for in, want := range map[string]string{"tokoku.id": "https://tokoku.id", "http://a.id/x?y=1": "http://a.id/x?y=1", "localhost:8080/x": "https://localhost:8080/x", " https://rangka.id ": "https://rangka.id"} {
		if got, ok := NormalizeURL(in); !ok || got != want {
			t.Errorf("NormalizeURL(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, bad := range []string{"javascript:alert(1)", "data:text/html,x", "ftp://a.id", "mailto:a@b.id", "https://", "https://a b", "http://user:pw@a.id", "https:\\\\a.id"} {
		if _, ok := NormalizeURL(bad); ok {
			t.Errorf("NormalizeURL(%q) accepted", bad)
		}
	}
}

func TestCoerceTypes(t *testing.T) {
	f := func(typ string, raw map[string]any) *meta.Field {
		if raw == nil {
			raw = map[string]any{}
		}
		return &meta.Field{Name: "x", Type: typ, Label: meta.Label{"id": "Isian"}, Raw: raw}
	}
	if v, err := Coerce(f("barcode", nil), " ABC-123 "); err != nil || v != "ABC-123" {
		t.Errorf("barcode: %v %v", v, err)
	}
	if _, err := Coerce(f("barcode", nil), "kopi ☕"); err == nil {
		t.Error("code128 accepted a non-ASCII value")
	}
	if v, err := Coerce(f("barcode", map[string]any{"symbology": "qr"}), "kopi ☕"); err != nil || v != "kopi ☕" {
		t.Errorf("qr: %v %v", v, err)
	}
	if v, err := Coerce(f("barcode", nil), int64(899123)); err != nil || v != "899123" {
		t.Errorf("barcode number: %v %v", v, err)
	}
	if v, err := Coerce(f("richtext", nil), `<p onclick="x">a<script>b</script></p>`); err != nil || v != "<p>a</p>" {
		t.Errorf("richtext: %v %v", v, err)
	}
	if _, err := Coerce(f("email", nil), "bukan email"); err == nil || err.Error() != "Isian: alamat email tidak valid" {
		t.Errorf("email error: %v", err)
	}
	if v, err := Coerce(f("time", nil), ""); err != nil || v != "" {
		t.Errorf("empty time: %v %v", v, err)
	}
	if v, err := Coerce(f("time", nil), nil); err != nil || v != "" {
		t.Errorf("nil time: %v %v", v, err)
	}
}
