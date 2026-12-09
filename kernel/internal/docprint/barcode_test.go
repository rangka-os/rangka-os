package docprint

import (
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

func TestCode128Table(t *testing.T) {
	seen := map[string]bool{}
	for i, p := range code128 {
		sum := 0
		for _, w := range p {
			sum += int(w - '0')
		}
		want := 11
		if i == code128Stop {
			want = 13
		}
		if sum != want {
			t.Errorf("symbol %d (%s) is %d modules, want %d", i, p, sum, want)
		}
		if seen[p] {
			t.Errorf("symbol %d (%s) repeats", i, p)
		}
		seen[p] = true
	}
}

func TestCode128(t *testing.T) {
	mods, ok := Code128("PJJ123C")
	if !ok {
		t.Fatal("not encoded")
	}
	// start B + 7 characters + check + stop: 10 symbols of 11 modules, the stop 13
	if len(mods) != 9*11+13 {
		t.Fatalf("modules = %d", len(mods))
	}
	// the check symbol: (104 + 48*1 + 42*2 + 42*3 + 17*4 + 18*5 + 19*6 + 35*7) mod 103 = 55
	check := pattern(mods[8*11 : 9*11])
	if check != code128[55] {
		t.Errorf("check symbol %s, want %s", check, code128[55])
	}
	if pattern(mods[:11]) != code128[code128StartB] {
		t.Errorf("does not start with start B")
	}
	for _, bad := range []string{"", "kopi ☕", "a\tb", strings.Repeat("x", 81)} {
		if _, ok := Code128(bad); ok {
			t.Errorf("Code128(%q) encoded", bad)
		}
	}
}

// pattern turns modules back into the widths of alternating bars and spaces.
func pattern(m []bool) string {
	var b strings.Builder
	n := 1
	for i := 1; i <= len(m); i++ {
		if i < len(m) && m[i] == m[i-1] {
			n++
			continue
		}
		b.WriteByte(byte('0' + n))
		n = 1
	}
	return b.String()
}

func TestPrintHelpers(t *testing.T) {
	if u := string(Barcode("SKU-001")); !strings.HasPrefix(u, "data:image/png;base64,") {
		t.Errorf("Barcode: %q", u)
	}
	if Barcode("☕") != "" || Barcode(nil) != "" {
		t.Error("an unencodable value gave an image")
	}
	if got := string(RichText(`<p onclick="x">a</p><script>b</script>`)); got != "<p>a</p>" {
		t.Errorf("RichText: %q", got)
	}
	if got := string(MarkdownHTML("**a** <b>")); got != "<p><strong>a</strong> &lt;b&gt;</p>" {
		t.Errorf("MarkdownHTML: %q", got)
	}
}

func TestFillBlanksPasswords(t *testing.T) {
	m := &meta.Model{Name: "x", Fields: []*meta.Field{{Name: "pin", Type: "password"}, {Name: "nama", Type: "data"}}}
	out := fill(map[string]any{"pin": "$2a$04$abcdefghijklmnopqrstuuJ8xQd8xQd8xQd8xQd8xQd8xQd8xQd8x", "nama": "Sari"}, m, nil)
	if out["pin"] != "" || out["nama"] != "Sari" {
		t.Errorf("fill: %v", out)
	}
}
