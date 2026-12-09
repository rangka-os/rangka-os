package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/files"
	"github.com/rangka-os/rangka-os/kernel/internal/s3"
	"github.com/rangka-os/rangka-os/kernel/internal/s3/s3test"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// setS3Env points the s3 files driver at the fake (path style, its 127.0.0.1 address).
func setS3Env(t *testing.T, srv *s3test.Server) {
	t.Setenv("RANGKA_FILES_DRIVER", "s3")
	t.Setenv("RANGKA_S3_ENDPOINT", "http://"+srv.Addr())
	t.Setenv("RANGKA_S3_ALLOW_HTTP", "true")
	t.Setenv("RANGKA_S3_BUCKET", "rangka")
	t.Setenv("RANGKA_S3_ACCESS_KEY_ID", srv.AccessKey)
	t.Setenv("RANGKA_S3_SECRET_ACCESS_KEY", srv.SecretKey)
	t.Setenv("RANGKA_S3_SSE", "AES256")
}

// TestS3Attachments: with RANGKA_FILES_DRIVER=s3 attachments go to the bucket and every download still passes
// the record's permission check and gets the kernel's safe headers (contract 0097 §3-4).
func TestS3Attachments(t *testing.T) {
	srv := s3test.New(t, "rangka")
	setS3Env(t, srv)
	e := newEnv(t, false, nil)
	if _, err := auth.EnsureUser(context.Background(), e.s.DB, "rep@example.com", "Rina Wulandari", "rep-pass-123", "kopi-senja", "sales_rep", "USR-002"); err != nil {
		t.Fatal(err)
	}
	e.login()
	if e.s.API.Files.Driver() != "s3" {
		t.Fatalf("driver %s", e.s.API.Files.Driver())
	}
	st := e.must(200, "GET", "/api/v1/system/status", nil).JSON
	if f := get(st, "capabilities", "files").(map[string]any); f["driver"] != "s3" || f["path"] != "" || f["ok"] != true || strings.Contains(fmt.Sprint(f), "rangka/files") {
		t.Fatalf("status: %v", f)
	}
	base := "/api/v1/r/deal/DEAL-00011/attachments"
	pdf := e.upload(base, "bast.pdf", pdfBytes)
	if pdf.Status != 201 {
		t.Fatalf("upload: %d %s", pdf.Status, pdf.Body)
	}
	sum := sha256.Sum256(pdfBytes)
	h := hex.EncodeToString(sum[:])
	key := "files/kopi-senja/" + h[:2] + "/" + h
	obj, ok := srv.Object("rangka", key)
	if !ok || !bytes.Equal(obj.Data, pdfBytes) || obj.Header.Get("X-Amz-Server-Side-Encryption") != "AES256" || obj.Header.Get("Content-Disposition") != "attachment" {
		t.Fatalf("object %v: %v", ok, srv.Keys("rangka"))
	}
	if entries, _ := os.ReadDir(e.s.Cfg.FilesDir); len(entries) != 0 {
		t.Fatal("the files dir was written")
	}
	dl := e.must(200, "GET", pdf.JSON["url"].(string), nil)
	if !bytes.Equal(dl.Body, pdfBytes) || dl.Header.Get("Content-Type") != "application/pdf" || dl.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("download: %v", dl.Header)
	}
	// a range is served from a ranged GET
	req, _ := http.NewRequest("GET", e.ts.URL+pdf.JSON["url"].(string), nil)
	req.Header.Set("Range", "bytes=5-12")
	srv.Log()
	res, err := (&http.Client{Jar: e.jar}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	part, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 206 || !bytes.Equal(part, pdfBytes[5:13]) {
		t.Fatalf("range: %d %q", res.StatusCode, part)
	}
	sawRange := false
	for _, r := range srv.Log() {
		sawRange = sawRange || r.Header.Get("Range") == "bytes=5-"
	}
	if !sawRange {
		t.Fatal("no ranged GET reached the store")
	}
	// many ranges are answered whole, from one read of the store (review 18.14a L2)
	var spec []string
	for i := 0; i < 50; i++ {
		spec = append(spec, fmt.Sprintf("%d-%d", i, i))
	}
	req, _ = http.NewRequest("GET", e.ts.URL+pdf.JSON["url"].(string), nil)
	req.Header.Set("Range", "bytes="+strings.Join(spec, ","))
	srv.Log()
	res, err = (&http.Client{Jar: e.jar}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	whole, _ := io.ReadAll(res.Body)
	res.Body.Close()
	gets := 0
	for _, r := range srv.Log() {
		if r.Method == http.MethodGet {
			gets++
		}
	}
	if res.StatusCode != 200 || !bytes.Equal(whole, pdfBytes) || gets != 1 {
		t.Fatalf("many ranges: %d, %d GETs", res.StatusCode, gets)
	}
	// stored XSS stays a download
	for fn, body := range map[string]string{"x.svg": `<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`, "x.html": "<html><script>alert(1)</script></html>"} {
		up := e.upload(base, fn, []byte(body))
		if up.Status != 201 {
			t.Fatalf("%s: %d %s", fn, up.Status, up.Body)
		}
		hd := e.must(200, "GET", up.JSON["url"].(string), nil).Header
		if !strings.HasPrefix(hd.Get("Content-Disposition"), "attachment") || hd.Get("Content-Security-Policy") != "sandbox" || hd.Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("%s headers: %v", fn, hd)
		}
	}
	// a sales_rep cannot read DEAL-00011 (another rep's), so its attachment is not served from the bucket either
	e.jar, _ = cookiejar.New(nil)
	e.must(200, "POST", "/auth/login", map[string]any{"email": "rep@example.com", "password": "rep-pass-123"})
	srv.Log()
	if r := e.do("GET", pdf.JSON["url"].(string), nil); r.Status != 403 || code(r) != "permission_denied" || bytes.Contains(r.Body, pdfBytes) {
		t.Fatalf("rep download: %d %s", r.Status, r.Body)
	}
	for _, r := range srv.Log() {
		if r.Method == http.MethodGet && r.Key == key {
			t.Fatal("the bucket was read for a refused download")
		}
	}
	// the owner deletes it: the object goes with the last row
	e.jar, _ = cookiejar.New(nil)
	e.login()
	e.must(204, "DELETE", pdf.JSON["url"].(string), nil)
	if _, ok := srv.Object("rangka", key); ok {
		t.Fatal("object kept after its last attachment was deleted")
	}
	if r := e.do("GET", pdf.JSON["url"].(string), nil); r.Status != 404 {
		t.Fatalf("after delete: %d", r.Status)
	}
}

// TestS3FilesStart: what start-up refuses (contract 0097 §1-2).
func TestS3FilesStart(t *testing.T) {
	dir := t.TempDir()
	for _, p := range []string{testdb.Catalogue("apps"), testdb.Catalogue("sites")} {
		if err := exec.Command("cp", "-r", p, filepath.Join(dir, filepath.Base(p))).Run(); err != nil {
			t.Fatal(err)
		}
	}
	site := filepath.Join(dir, "sites", "kopi-senja")
	sysPath := filepath.Join(site, "system.rk")
	orig, err := os.ReadFile(sysPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{AppsDir: filepath.Join(dir, "apps"), SiteDir: site, Schemas: schema.Embedded(), FilesDir: t.TempDir(),
		DatabaseURL: "postgres://u@127.0.0.1:1/db", Addr: ":0"}
	var logged []string
	open := func(system string) error {
		t.Helper()
		if err := os.WriteFile(sysPath, []byte(system), 0o644); err != nil {
			t.Fatal(err)
		}
		reg, err := LoadRegistry(cfg)
		if err != nil {
			t.Fatal(err)
		}
		_, err = openFiles(context.Background(), cfg, reg, func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) })
		return err
	}
	withFiles := func(files string) string {
		var out []string
		for _, l := range strings.Split(string(orig), "\n") {
			if !strings.HasPrefix(l, "files:") {
				out = append(out, l)
			}
		}
		return strings.Join(out, "\n") + "\nfiles: " + files + "\n"
	}
	srv := s3test.New(t, "rangka")
	setS3Env(t, srv)
	if err := open(string(orig)); err != nil {
		t.Fatalf("good config: %v", err)
	}
	// keys in system.rk next to driver: s3 are refused (that site believes they work)
	if err := open(withFiles("{driver: s3, bucket: rangka}")); err == nil || !strings.Contains(err.Error(), "files.bucket is not read") {
		t.Fatalf("system.rk bucket: %v", err)
	}
	// inert leftovers next to driver: local only warn (review 18.14a L1)
	logged = nil
	if err := open(withFiles("{driver: local, secret_key: '${MY_KEY}'}")); err != nil || !strings.Contains(strings.Join(logged, "\n"), "files.secret_key is not read") {
		t.Fatalf("system.rk secret_key: %v %v", err, logged)
	}
	// system.rk says s3, the operator did not
	t.Setenv("RANGKA_FILES_DRIVER", "")
	if err := open(withFiles("{driver: s3}")); err == nil || !strings.Contains(err.Error(), "RANGKA_FILES_DRIVER") {
		t.Fatalf("system.rk s3 only: %v", err)
	}
	t.Setenv("RANGKA_FILES_DRIVER", "gcs")
	if err := open(string(orig)); err == nil {
		t.Fatal("unknown driver accepted")
	}
	t.Setenv("RANGKA_FILES_DRIVER", "s3")
	// a wrong key pair stops the start, without the secret in the message
	t.Setenv("RANGKA_S3_SECRET_ACCESS_KEY", "wrong-secret-value")
	err = open(string(orig))
	var se *s3.Error
	if !errors.As(err, &se) || !se.Auth() || strings.Contains(err.Error(), "wrong-secret-value") {
		t.Fatalf("bad key pair: %v", err)
	}
	t.Setenv("RANGKA_S3_SECRET_ACCESS_KEY", srv.SecretKey)
	// the endpoint is the kernel's database, or its own listen address
	for name, c := range map[string]Config{
		"database": {DatabaseURL: "postgres://u@" + srv.Addr() + "/db", Addr: ":0"},
		"listen":   {DatabaseURL: "postgres://u@127.0.0.1:1/db", Addr: ":" + strings.Split(srv.Addr(), ":")[1]},
	} {
		cfg.DatabaseURL, cfg.Addr = c.DatabaseURL, c.Addr
		if err := open(string(orig)); !errors.Is(err, s3.ErrOwnAddress) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	cfg.DatabaseURL, cfg.Addr = "postgres://u@127.0.0.1:1/db", ":0"
	// http is refused without the opt-in
	t.Setenv("RANGKA_S3_ALLOW_HTTP", "")
	if err := open(string(orig)); err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("http: %v", err)
	}
	t.Setenv("RANGKA_S3_ALLOW_HTTP", "true")
	// a 503 at the check is transient: log and start (review 18.14a L7)
	srv.Fail = func(*http.Request) int { return 503 }
	if err := open(string(orig)); err != nil {
		t.Fatalf("503: %v", err)
	}
	srv.Fail = func(*http.Request) int { return 429 }
	if err := open(string(orig)); err != nil {
		t.Fatalf("429: %v", err)
	}
	srv.Fail = nil
	// an unreachable store logs and starts
	t.Setenv("RANGKA_S3_ENDPOINT", "http://127.0.0.1:1")
	if err := open(string(orig)); err != nil {
		t.Fatalf("unreachable: %v", err)
	}
}

// TestS3FilesOwner (review 18.14a N1): serve claims the prefix for its database at start (also one that already holds
// blobs but no marker, an install from before markers), another database's start is refused, and RANGKA_S3_ADOPT=1
// takes the prefix over.
func TestS3FilesOwner(t *testing.T) {
	srv := s3test.New(t, "rangka")
	setS3Env(t, srv)
	old := "files/kopi-senja/ab/ab" + strings.Repeat("0", 62)
	srv.SetObject("rangka", old, []byte("from before markers"))
	e := newEnv(t, false, nil)
	ctx := context.Background()
	id, err := store.InstallationID(ctx, e.s.DB)
	if err != nil {
		t.Fatal(err)
	}
	owner := func() files.Marker {
		t.Helper()
		o, ok := srv.Object("rangka", "files/"+files.OwnerKey)
		if !ok {
			t.Fatal("no owner marker")
		}
		var m files.Marker
		if err := json.Unmarshal(o.Data, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	if m := owner(); m.Installation != id || m.Database == "" {
		t.Fatalf("marker %+v, installation %s", m, id)
	}
	if _, ok := srv.Object("rangka", old); !ok {
		t.Fatal("the existing blob is gone")
	}
	// a copy of the database (another rk_installation) with production's bucket: refused at start
	cfg := e.s.Cfg
	cfg.DatabaseURL = testdb.New(t)
	_, err = New(ctx, cfg)
	if !errors.Is(err, files.ErrForeignPrefix) || !strings.Contains(err.Error(), id) || !strings.Contains(err.Error(), "RANGKA_S3_ADOPT=1") {
		t.Fatalf("copy start: %v", err)
	}
	if m := owner(); m.Installation != id {
		t.Fatal("the refused start changed the marker")
	}
	// adopt: the copy replaces production
	t.Setenv("RANGKA_S3_ADOPT", "1")
	var logged []string
	cfg.Logf = func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) }
	s2, err := New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	id2, _ := store.InstallationID(ctx, s2.DB)
	if m := owner(); m.Installation != id2 || id2 == id {
		t.Fatalf("adopted marker %+v", m)
	}
	if !strings.Contains(strings.Join(logged, "\n"), "unset RANGKA_S3_ADOPT") {
		t.Fatalf("no adopt notice: %v", logged)
	}
}
