package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// The installable web app: sw.js and the manifest are always revalidated and the manifest has its media type.
func TestStaticPWAHeaders(t *testing.T) {
	dir := t.TempDir()
	app := filepath.Join(dir, "app")
	if err := os.MkdirAll(app, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"index.html":           "<!doctype html><title>Rangka</title>",
		"sw.js":                "self.addEventListener('fetch', function () {});",
		"manifest.webmanifest": `{"name":"Rangka"}`,
		"app.css":              "body{}",
	} {
		if err := os.WriteFile(filepath.Join(app, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	h := (&Server{WebDir: dir}).static()

	cases := []struct {
		path, cacheControl, contentType string
	}{
		{"/app/sw.js", "no-cache", "text/javascript; charset=utf-8"},
		{"/app/manifest.webmanifest", "no-cache", "application/manifest+json"},
		{"/app/", "no-cache", "text/html; charset=utf-8"},
		{"/app/app.css", "", "text/css; charset=utf-8"},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, c.path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d", c.path, rec.Code)
		}
		if got := rec.Header().Get("Cache-Control"); got != c.cacheControl {
			t.Errorf("%s: Cache-Control %q, want %q", c.path, got, c.cacheControl)
		}
		if got := rec.Header().Get("Content-Type"); got != c.contentType {
			t.Errorf("%s: Content-Type %q, want %q", c.path, got, c.contentType)
		}
	}
}

// A deployment's brand directory replaces the installable app's manifest and icons, and nothing else.
func TestStaticBrandDir(t *testing.T) {
	web, brand := t.TempDir(), t.TempDir()
	write := func(root, rel, body string) {
		t.Helper()
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(web, "app/index.html", "<!doctype html><title>Rangka</title>")
	write(web, "app/manifest.webmanifest", `{"name":"Rangka"}`)
	write(web, "app/icons/icon-192.png", "rangka-icon")
	write(web, "app/icons/favicon.svg", "rangka-svg")
	write(web, "app/app.css", "body{}")
	write(brand, "manifest.webmanifest", `{"name":"Zafdoz"}`)
	write(brand, "icons/icon-192.png", "zafdoz-icon")
	write(brand, "app.css", "brand-must-not-win")
	write(brand, "secret.txt", "never")
	write(brand, "icons/.hidden", "never")
	if err := os.MkdirAll(filepath.Join(brand, "icons", "dir"), 0o755); err != nil {
		t.Fatal(err)
	}

	get := func(s *Server, p string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		s.static().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		return rec
	}
	s := &Server{WebDir: web, BrandDir: brand}
	cases := []struct{ path, body string }{
		{"/app/manifest.webmanifest", `{"name":"Zafdoz"}`}, // from the brand
		{"/app/icons/icon-192.png", "zafdoz-icon"},         // from the brand
		{"/app/icons/favicon.svg", "rangka-svg"},           // not in the brand: the bundled one
		{"/app/app.css", "body{}"},                         // only the manifest and icons are replaceable
	}
	for _, c := range cases {
		rec := get(s, c.path)
		if rec.Code != http.StatusOK || rec.Body.String() != c.body {
			t.Errorf("%s: %d %q, want %q", c.path, rec.Code, rec.Body.String(), c.body)
		}
	}
	if got := get(s, "/app/manifest.webmanifest").Header(); got.Get("Content-Type") != "application/manifest+json" || got.Get("Cache-Control") != "no-cache" {
		t.Errorf("brand manifest headers: %v", got)
	}
	for _, p := range []string{"/app/secret.txt", "/app/icons/../secret.txt", "/app/icons/dir", "/app/icons/", "/app/icons/.hidden"} {
		if body := get(s, p).Body.String(); body == "never" {
			t.Errorf("%s served a brand file outside manifest and icons", p)
		}
	}
	if body := get(&Server{WebDir: web}, "/app/manifest.webmanifest").Body.String(); body != `{"name":"Rangka"}` {
		t.Errorf("no brand dir: %q", body)
	}
}
