package api

import (
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestWebRenderEscapes(t *testing.T) {
	evil := `"><script>alert(1)</script><img src=x onerror=alert(2)>`
	doc := renderWebDoc(webDoc{Title: evil, Description: evil, Canonical: "https://kopi.example/p/k?a=1&b=" + evil, Image: evil, Org: evil,
		Logo: evil, Home: evil, Nav: []webNav{{Label: evil, Href: evil}}, Address: evil, Body: "<p>ok</p>",
		JSONLD: map[string]any{"headline": "</script><script>alert(3)</script>"}})
	s := string(doc)
	for _, bad := range []string{"<script>alert", "<img src=x", `href=""`, "</script><script>"} {
		if strings.Contains(s, bad) {
			t.Fatalf("%q in:\n%s", bad, s)
		}
	}
	if !strings.Contains(s, `</script>`) {
		t.Fatal("JSON-LD must escape <")
	}
	// the stylesheet is the one the CSP names
	sum := sha256.Sum256([]byte(webCSS))
	if !strings.Contains(webCSP, "'sha256-"+base64.StdEncoding.EncodeToString(sum[:])+"'") || !strings.Contains(s, "<style>"+webCSS+"</style>") {
		t.Fatal("CSS hash")
	}
	if strings.Contains(webCSP, "unsafe-inline") || !strings.Contains(webCSP, "script-src 'self'") || !strings.Contains(webCSP, "frame-ancestors 'none'") {
		t.Fatal(webCSP)
	}
}

func TestWebHelpers(t *testing.T) {
	for v, want := range map[any]string{25000.0: "Rp 25.000", int64(1500000): "Rp 1.500.000", 0.0: "Rp 0", -1200.0: "Rp -1.200", 999.0: "Rp 999"} {
		if got := webMoney(v, "IDR"); got != want {
			t.Errorf("webMoney(%v) = %q, want %q", v, got, want)
		}
	}
	if got := webMoney(1234.5, "USD"); got != "USD 1.234,50" {
		t.Errorf("USD = %q", got)
	}
	if webMoney("x", "IDR") != "" {
		t.Error("not a number")
	}
	rows := webHoursRows(map[string]any{"mon": []any{"07:00-21:00"}, "fri": []any{"07:00-12:00", "13:00-24:00"}, "sat": []any{"bad"}})
	if rows[0] != [2]string{"Senin", "07.00–21.00"} || rows[4] != [2]string{"Jumat", "07.00–12.00, 13.00–24.00"} || rows[5][1] != "Tutup" || rows[6] != [2]string{"Minggu", "Tutup"} {
		t.Fatalf("hours = %v", rows)
	}
	jkt, _ := time.LoadLocation("Asia/Jakarta")
	if d := webDate(time.Date(2026, 12, 31, 18, 0, 0, 0, time.UTC), jkt); d != "1 Januari 2027" {
		t.Errorf("webDate = %q", d)
	}
	for in, want := range map[string]string{"## Halo **dunia**\nlain": "Halo dunia", "\n\n> kutip": "kutip", "```\ncode\n```\nteks": "code", "": ""} {
		if got := webFirstLine(in); got != want {
			t.Errorf("webFirstLine(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"Menu baru: kopi pandan!": "menu-baru-kopi-pandan", "  ": "tulisan", "Kafé Ümit 2026": "kaf-mit-2026", strings.Repeat("a", 90): strings.Repeat("a", 80)} {
		if got := webSlugify(in); got != want {
			t.Errorf("webSlugify(%q) = %q, want %q", in, got, want)
		}
	}
	for ae, want := range map[string]bool{"gzip": true, "br, gzip;q=0.8": true, "gzip;q=0": false, "identity": false, "": false, "GZIP": true} {
		r, _ := http.NewRequest("GET", "/", nil)
		r.Header.Set("Accept-Encoding", ae)
		if webAcceptsGzip(r) != want {
			t.Errorf("webAcceptsGzip(%q) != %v", ae, want)
		}
	}
	if !webETagMatch(`W/"abc", "def"`, `"abc"`) || !webETagMatch("*", `"x"`) || webETagMatch(`"abd"`, `"abc"`) {
		t.Error("etag")
	}
	paths := webPaths{"kopi senja"}
	if paths.post("kabar", "a-b") != "/p/kopi%20senja/kabar/@a-b" || paths.media("wm_1") != "/p/kopi%20senja/-/wm_1" {
		t.Error(paths.post("kabar", "a-b"))
	}
	known := map[string][2]int64{"wm_0123456789abcdef0123456789abcdef": {1, 1}}
	if webImageURL(paths, "wm_0123456789abcdef0123456789abcdef", known) == "" || webImageURL(paths, "wm_ffffffffffffffffffffffffffffffff", known) != "" ||
		webImageURL(paths, "javascript:alert(1)", known) != "" || webImageURL(paths, "https://img.example/a.jpg", known) != "https://img.example/a.jpg" {
		t.Error("webImageURL")
	}
	if webHref("javascript:alert(1)") != "" || webHref("https://wa.me/62812") == "" {
		t.Error("webHref")
	}
}

func TestWebImageSize(t *testing.T) {
	// a minimal lossless WebP header: 10 × 20
	vp8l := []byte("RIFF\x00\x00\x00\x00WEBPVP8L\x00\x00\x00\x00\x2f")
	bits := uint32(10-1) | uint32(20-1)<<14
	vp8l = append(vp8l, byte(bits), byte(bits>>8), byte(bits>>16), byte(bits>>24))
	vp8l = append(vp8l, make([]byte, 8)...)
	if w, h, ok := webpSize(vp8l); !ok || w != 10 || h != 20 {
		t.Fatalf("VP8L = %d %d %v", w, h, ok)
	}
	vp8x := []byte("RIFF\x00\x00\x00\x00WEBPVP8X\x0a\x00\x00\x00\x00\x00\x00\x00")
	vp8x = append(vp8x, 99, 0, 0, 49, 0, 0) // 100 × 50
	if w, h, ok := webpSize(vp8x); !ok || w != 100 || h != 50 {
		t.Fatalf("VP8X = %d %d %v", w, h, ok)
	}
	if _, _, ok := webpSize([]byte("RIFF")); ok {
		t.Fatal("short")
	}
	if _, _, _, ok := webImageSize([]byte("<svg onload=alert(1)></svg>")); ok {
		t.Fatal("svg accepted")
	}
	if _, _, _, ok := webImageSize([]byte("GIF89a\x01\x00\x01\x00")); ok {
		t.Fatal("gif accepted")
	}
}
