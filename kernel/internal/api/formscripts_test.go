package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/jsrt"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// The form's Worker runs the engine's own rkqjs.wasm, served from the kernel (no copy in web/app), revalidated by its
// hash; the Worker file itself carries a CSP that allows no connection (contract 0108 A5, #365).
func TestFormScriptsStatic(t *testing.T) {
	dir := t.TempDir()
	app := filepath.Join(dir, "app")
	if err := os.MkdirAll(app, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"formscripts-worker.js": "importScripts('formscripts-core.js');", "form.js": "1"} {
		if err := os.WriteFile(filepath.Join(app, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	h := (&Server{WebDir: dir}).static()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/app/rkqjs.wasm", nil))
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "application/wasm" || !bytes.Equal(rec.Body.Bytes(), jsrt.WASM()) {
		t.Fatalf("wasm: %d %q %d bytes", rec.Code, rec.Header().Get("Content-Type"), rec.Body.Len())
	}
	etag := rec.Header().Get("ETag")
	if etag == "" || rec.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("wasm headers %v", rec.Header())
	}
	req := httptest.NewRequest(http.MethodGet, "/app/rkqjs.wasm", nil)
	req.Header.Set("If-None-Match", etag)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotModified {
		t.Fatalf("revalidated wasm: %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/app/formscripts-worker.js", nil))
	if rec.Code != 200 || rec.Header().Get("Content-Security-Policy") != FormScriptWorkerCSP || !strings.Contains(FormScriptWorkerCSP, "default-src 'none'") {
		t.Fatalf("worker: %d CSP %q", rec.Code, rec.Header().Get("Content-Security-Policy"))
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/app/form.js", nil))
	if rec.Header().Get("Content-Security-Policy") != "" {
		t.Fatal("the worker's CSP leaked onto another file")
	}
}

// /meta lists, per model, the scripts its form runs: form events and runs: [form, server] checks, with the form's
// limit; server-only scripts and the ones the owner turned off are left out.
func TestFormScriptsMeta(t *testing.T) {
	reg, _ := meta.ValidateOpts(meta.Options{AppsDir: "../../testdata/broken-scripts/apps", SiteDir: "../../testdata/broken-scripts/site"}, nil, schema.Embedded())
	got := map[string]FormScript{}
	for _, f := range formScriptsMeta(reg, "customer", nil) {
		got[f.Name] = f
	}
	if _, ok := got["batas_tinggi"]; ok {
		t.Error("a server-only validate is in the form")
	}
	ck, ok := got["cek_kota"]
	if !ok || ck.On != meta.ScriptValidate || ck.Code == "" || ck.Limits != (FormScriptLimits{100, 16, 20, 1000}) || len(ck.Version) != 64 {
		t.Fatalf("cek_kota = %+v", ck)
	}
	if l, ok := got["kota_awal"]; !ok || l.On != meta.ScriptFormLoad || strings.Join(l.Runs, ",") != "form" {
		t.Fatalf("kota_awal = %+v", l)
	}
	if c, ok := got["kota_ubah"]; !ok || strings.Join(c.Fields, ",") != "city,tidak_ada" {
		t.Fatalf("kota_ubah = %+v", c)
	}
	off := map[string]store.ScriptDisabled{"cek_kota": {}}
	for _, f := range formScriptsMeta(reg, "customer", off) {
		if f.Name == "cek_kota" {
			t.Fatal("a script the owner turned off is still sent to the form")
		}
	}
	if b := formScriptsMeta(reg, "deal", nil); len(b) == 0 {
		t.Fatal("deal's form_button scripts are not listed")
	} else {
		for _, f := range b {
			if f.On == meta.ScriptFormButton && f.Button == nil {
				t.Fatalf("a form_button script without its button: %+v", f)
			}
		}
	}
}
