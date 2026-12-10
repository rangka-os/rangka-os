package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

func TestPortalFormToken(t *testing.T) {
	key, hit, t0 := []byte("k"), &portalHit{id: "pl_1", org: "o", page: &meta.Portal{Name: "kontak"}}, time.Unix(1_800_000_000, 0)
	tok := portalFormToken(key, hit, t0)
	for d, want := range map[time.Duration]bool{time.Second: false, 2 * time.Second: true, 10 * time.Minute: true, 10*time.Minute + time.Second: false, -time.Second: false} {
		if got := portalFormCheck(key, hit, tok, t0.Add(d)); got != want {
			t.Errorf("after %v = %v", d, got)
		}
	}
	other := *hit
	other.id = "pl_2"
	if portalFormCheck(key, &other, tok, t0.Add(3*time.Second)) || portalFormCheck(key, hit, tok+"x", t0.Add(3*time.Second)) || portalFormCheck(key, hit, "", t0) {
		t.Fatal("foreign or broken token accepted")
	}
	page, org := *hit, *hit
	page.page = &meta.Portal{Name: "katalog"}
	org.org = "o2"
	if portalFormCheck(key, &page, tok, t0.Add(3*time.Second)) || portalFormCheck(key, &org, tok, t0.Add(3*time.Second)) || portalFormCheck([]byte("k2"), hit, tok, t0.Add(3*time.Second)) {
		t.Fatal("token of another page, organisation or key accepted")
	}
	// the time is part of the signature: moving it back does not make an old token fresh again
	sig := tok[strings.IndexByte(tok, '.'):]
	for _, forged := range []string{fmt.Sprint(t0.Unix()+60) + sig, "+" + tok, "0" + tok, " " + tok, tok + "\n", "1800000000", "." + sig} {
		if portalFormCheck(key, hit, forged, t0.Add(90*time.Second)) {
			t.Errorf("forged token %q accepted", forged)
		}
	}
}

func TestPortalAddrHash(t *testing.T) {
	key, addr := []byte("k"), "203.0.113.7"
	a := portalAddrHash(key, "2026-12-03", addr)
	if len(a) != 16 || strings.Trim(a, "0123456789abcdef") != "" {
		t.Fatalf("hash %q: want 16 hex characters", a)
	}
	if strings.Contains(a, addr) || strings.Contains(a, "203") {
		t.Fatalf("hash %q contains the address", a)
	}
	if a != portalAddrHash(key, "2026-12-03", addr) {
		t.Fatal("hash not stable within a day")
	}
	if a == portalAddrHash(key, "2026-12-04", addr) || a == portalAddrHash(key, "2026-12-03", "203.0.113.8") || a == portalAddrHash([]byte("k2"), "2026-12-03", addr) {
		t.Fatal("hash does not change with the day, the address or the key")
	}
}

func TestPortalOpenText(t *testing.T) {
	for _, c := range []struct {
		in    any
		multi bool
		want  string
	}{
		{"a\nb", true, "a\nb"},
		{"a\nb", false, "a b"},
		{"  a\r\nb\t c\x00d\u0085e  ", true, "a\nb  c d e"},
		{"  a\r\nb  ", false, "a b"},
		{nil, false, ""},
		{strings.Repeat("é", 1000), false, strings.Repeat("é", 1000)},
		{" " + strings.Repeat("x", 1000) + " ", false, strings.Repeat("x", 1000)},
	} {
		got, perr := portalOpenText(c.in, c.multi)
		if perr != nil || got != c.want {
			t.Errorf("portalOpenText(%q, %v) = %q, %v; want %q", c.in, c.multi, got, perr, c.want)
		}
	}
	for _, bad := range []any{strings.Repeat("é", 1001), 12.0, true, []any{"a"}, map[string]any{}} {
		if _, perr := portalOpenText(bad, true); perr == nil || perr.code != "portal_text" || perr.status != http.StatusBadRequest {
			t.Errorf("portalOpenText(%v) = %v, want 400 portal_text", bad, perr)
		}
	}
}

// guardEnv is a Server whose form key is already made, on a clock the test moves: the guard's steps before the day's
// count need no database.
type guardEnv struct {
	s     *Server
	hit   *portalHit
	now   time.Time
	fresh bool // each run from another address, so the create bucket never answers
	n     int
}

func newGuardEnv(t *testing.T, reg *meta.Registry, db *pg.Pool) *guardEnv {
	t.Helper()
	if reg == nil {
		reg = &meta.Registry{}
	}
	g := &guardEnv{now: time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)}
	e := engine.New(db, reg)
	e.Now = func() time.Time { return g.now }
	g.s = &Server{Engine: e, DB: db, formKey: bytes.Repeat([]byte{7}, 32)}
	g.s.portal.Now = func() time.Time { return g.now }
	g.hit = &portalHit{id: "pl_1", org: "o", kind: "open", addr: "a1", page: &meta.Portal{Name: "kontak", Model: "prospek"},
		actor: engine.Actor{Org: "o", ID: "portal:open:pl_1", System: true}}
	return g
}

func (g *guardEnv) form() string {
	return portalFormToken(g.s.formKey, g.hit, g.now)
}

// run posts body through portalOpenGuard (body is already buffered, as portalIdempotent leaves it).
func (g *guardEnv) run(body any, daily int) (*httptest.ResponseRecorder, map[string]any, bool, bool) {
	raw, _ := json.Marshal(body)
	if s, ok := body.(string); ok {
		raw = []byte(s)
	}
	if g.fresh {
		g.n++
		g.hit.addr = fmt.Sprint("addr-", g.n)
	}
	r := httptest.NewRequest("POST", "/p/o/kontak/submit", bytes.NewReader(raw))
	w := httptest.NewRecorder()
	got, honey, ok := g.s.portalOpenGuard(w, r, g.hit, daily)
	return w, got, honey, ok
}

func errCode(w *httptest.ResponseRecorder) string {
	var b struct {
		Error struct{ Code, Message string }
	}
	json.Unmarshal(w.Body.Bytes(), &b)
	return b.Error.Code
}

func TestPortalOpenGuardSteps(t *testing.T) {
	g := newGuardEnv(t, nil, nil)
	g.fresh = true
	tok := g.form()
	g.now = g.now.Add(time.Second)

	// too fresh, missing, not a string, foreign: 400 portal_form_stale
	other := *g.hit
	other.id = "pl_2"
	for _, body := range []map[string]any{{"form": tok}, {}, {"form": 12}, {"form": portalFormToken(g.s.formKey, &other, g.now.Add(-5*time.Second))}} {
		w, _, honey, ok := g.run(body, 10)
		if ok || honey || w.Code != 400 || errCode(w) != "portal_form_stale" {
			t.Fatalf("%v: ok=%v honey=%v %d %s", body, ok, honey, w.Code, w.Body)
		}
	}
	// a body that is no object: 400, nothing about why
	if w, _, _, ok := g.run("[1]", 10); ok || w.Code != 400 || errCode(w) != "bad_json" || strings.Contains(w.Body.String(), "unmarshal") {
		t.Fatalf("array body: %d %s", w.Code, w.Body)
	}
	// the honeypot: honey, nothing else looked at (not even the form token), and the answer is left to the caller
	w, _, honey, ok := g.run(map[string]any{"website": "http://spam", "form": "nonsense"}, 10)
	if !ok || !honey || w.Body.Len() != 0 {
		t.Fatalf("honeypot: ok=%v honey=%v %s", ok, honey, w.Body)
	}
	// an empty honeypot is no honeypot
	if w, _, honey, _ := g.run(map[string]any{"website": "  "}, 10); honey || errCode(w) != "portal_form_stale" {
		t.Fatalf("empty honeypot: honey=%v %s", honey, w.Body)
	}
	// the token goes stale after 10 minutes
	g.now = g.now.Add(10 * time.Minute)
	if w, _, _, _ := g.run(map[string]any{"form": tok}, 10); errCode(w) != "portal_form_stale" {
		t.Fatalf("old token: %s", w.Body)
	}
}

func TestPortalOpenGuardBucket(t *testing.T) {
	g := newGuardEnv(t, nil, nil)
	for i := range 5 {
		if w, _, honey, ok := g.run(map[string]any{"website": "x"}, 10); !ok || !honey {
			t.Fatalf("create %d: %d %s", i+1, w.Code, w.Body)
		}
	}
	w, _, _, ok := g.run(map[string]any{"website": "x"}, 10)
	if ok || w.Code != 429 || errCode(w) != "rate_limited" || w.Header().Get("Retry-After") == "" {
		t.Fatalf("6th create: %d %s %q", w.Code, w.Body, w.Header().Get("Retry-After"))
	}
	// another address has its own bucket
	g.hit.addr = "a2"
	if _, _, _, ok := g.run(map[string]any{"website": "x"}, 10); !ok {
		t.Fatal("another address refused")
	}
	// one more every 30 s
	g.hit.addr = "a1"
	g.now = g.now.Add(29 * time.Second)
	if w, _, _, ok := g.run(map[string]any{"website": "x"}, 10); ok || w.Code != 429 {
		t.Fatalf("after 29 s: %d", w.Code)
	}
	g.now = g.now.Add(time.Second)
	if _, _, _, ok := g.run(map[string]any{"website": "x"}, 10); !ok {
		t.Fatal("after 30 s refused")
	}
	// estimates have their own bucket, 15 then 1/s
	for i := range 15 {
		if !g.s.portalOpenBucket(httptest.NewRecorder(), httptest.NewRequest("POST", "/", nil), "poe:"+g.hit.addr, portalOpenEstimateRate) {
			t.Fatalf("estimate %d refused", i+1)
		}
	}
	if w := httptest.NewRecorder(); g.s.portalOpenBucket(w, httptest.NewRequest("POST", "/", nil), "poe:"+g.hit.addr, portalOpenEstimateRate) || w.Code != 429 {
		t.Fatal("16th estimate not refused")
	}
}

// guardDB is a guardEnv on a database with the open-portal fixture's tables.
func guardDB(t *testing.T) (*guardEnv, *pg.Pool) {
	t.Helper()
	url := testdb.New(t)
	ctx := context.Background()
	db, err := pg.NewPool(ctx, url, 4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	root := filepath.Join(testdb.RepoRoot(), "kernel", "testdata", "open-portal")
	reg := meta.LoadOpts(meta.Options{AppsDir: filepath.Join(root, "apps"), SiteDir: filepath.Join(root, "site"), ModulesDir: filepath.Join(root, "modules")}, nil)
	if reg.Model("prospek") == nil {
		t.Fatal("fixture: no prospek model")
	}
	if _, err := store.Migrate(ctx, db, reg, false, "test"); err != nil {
		t.Fatal(err)
	}
	g := newGuardEnv(t, reg, db)
	g.s.formKey = nil
	g.fresh = true
	return g, db
}

func TestPortalFormKey(t *testing.T) {
	g, db := guardDB(t)
	ctx := context.Background()
	// made once, whichever of several first callers wins
	keys := make([][]byte, 8)
	var wg sync.WaitGroup
	for i := range keys {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s := &Server{DB: db}
			k, err := s.portalFormKey(ctx)
			if err != nil {
				t.Error(err)
			}
			keys[i] = k
		}()
	}
	wg.Wait()
	k, err := g.s.portalFormKey(ctx)
	if err != nil || len(k) != 32 {
		t.Fatalf("key %d bytes, %v", len(k), err)
	}
	for i, x := range keys {
		if !bytes.Equal(x, k) {
			t.Fatalf("caller %d got another key", i)
		}
	}
	res, err := db.Query(ctx, `select alg, count(*) over () from rk_keys where kid = 'portal-form'`)
	if err != nil || len(res.Rows) != 1 || res.Rows[0][0] != "HS256" {
		t.Fatalf("rk_keys rows %v %v", res.Rows, err)
	}
	// kept in the server after the first read
	if _, err := db.Exec(ctx, `delete from rk_keys where kid = 'portal-form'`); err != nil {
		t.Fatal(err)
	}
	if again, _ := g.s.portalFormKey(ctx); !bytes.Equal(again, k) {
		t.Fatal("key not cached")
	}
	// the RS256 signing key is not taken for it, nor it for the signing key
	if _, err := db.Exec(ctx, `insert into rk_keys (kid, alg, private_pem) values ('x', 'RS256', 'pem')`); err != nil {
		t.Fatal(err)
	}
	if k2, err := (&Server{DB: db}).portalFormKey(ctx); err != nil || len(k2) != 32 || bytes.Equal(k2, k) {
		t.Fatalf("after delete: %d bytes %v", len(k2), err)
	}
	// a stored key that is not 32 bytes of base64 is an error, not a weak key
	if _, err := db.Exec(ctx, `update rk_keys set private_pem = 'c2hvcnQ=' where kid = 'portal-form'`); err != nil {
		t.Fatal(err)
	}
	if _, err := (&Server{DB: db}).portalFormKey(ctx); err == nil {
		t.Fatal("short key accepted")
	}
}

func TestPortalOpenGuardDaily(t *testing.T) {
	g, db := guardDB(t)
	ctx := pg.WithOrg(context.Background(), "o")
	tbl := pg.QuoteIdent(store.TableName("prospek"))
	add := func(name, by string, at time.Time) {
		t.Helper()
		if _, err := db.Exec(ctx, `insert into `+tbl+` (org_id, name, created_by, created_at, modified_at) values ('o', $1, $2, $3, $3)`, name, by, at); err != nil {
			t.Fatal(err)
		}
	}
	submit := func(daily int) (*httptest.ResponseRecorder, map[string]any, bool) {
		k, err := g.s.portalFormKey(ctx)
		if err != nil {
			t.Fatal(err)
		}
		tok := portalFormToken(k, g.hit, g.now.Add(-3*time.Second))
		w, body, _, ok := g.run(map[string]any{"form": tok, "website": "", "pesan": "halo"}, daily)
		return w, body, ok
	}
	// yesterday's (in the organisation's Asia/Jakarta, though today in UTC), another link's and a member's records do
	// not count
	add("PR-1", g.hit.actor.ID, time.Date(2026, 12, 2, 16, 59, 0, 0, time.UTC))
	add("PR-2", "portal:open:pl_9", g.now)
	add("PR-3", "ceo@saga.co.id", g.now)
	w, body, ok := submit(2)
	if !ok || body["pesan"] != "halo" {
		t.Fatalf("first: %d %s", w.Code, w.Body)
	}
	if _, has := body["form"]; has {
		t.Fatal("form key left in the body")
	}
	if _, has := body["website"]; has {
		t.Fatal("website key left in the body")
	}
	add("PR-4", g.hit.actor.ID, g.now)
	if _, _, ok := submit(2); !ok {
		t.Fatal("one of two refused")
	}
	add("PR-5", g.hit.actor.ID, g.now)
	w, _, ok = submit(2)
	if ok || w.Code != 429 || errCode(w) != "portal_daily_max" || !strings.Contains(w.Body.String(), "Halaman ini sedang ramai, coba lagi besok atau hubungi kami") {
		t.Fatalf("third: %d %s", w.Code, w.Body)
	}
	// a new day in the organisation's time zone starts again (00:00:01 in Jakarta)
	g.now = time.Date(2026, 12, 3, 17, 0, 1, 0, time.UTC)
	if _, _, ok := submit(2); !ok {
		t.Fatal("next day refused")
	}
	// no limit given is a server error, not an open door
	if w, _, ok := submit(0); ok || w.Code != 500 {
		t.Fatalf("daily 0: %d", w.Code)
	}
}

func TestPortalOpenAudit(t *testing.T) {
	g, db := guardDB(t)
	ctx := context.Background()
	r := httptest.NewRequest("POST", "/p/o/kontak/submit", nil)
	g.s.portalOpenAudit(ctx, r, g.hit, "prospek/PR-00001", nil)
	res, err := db.Query(ctx, `select actor, target, data from rk_audit where kind = 'portal.open.create'`)
	if err != nil || len(res.Rows) != 1 {
		t.Fatalf("audit rows %v %v", res.Rows, err)
	}
	row := res.Maps()[0]
	data := fmt.Sprint(row["data"])
	k, _ := g.s.portalFormKey(ctx)
	want := portalAddrHash(k, "2026-12-03", g.hit.addr)
	if row["actor"] != "portal:open:pl_1" || row["target"] != "prospek/PR-00001" || !strings.Contains(data, want) || !strings.Contains(data, "kontak") || !strings.Contains(data, "pl_1") {
		t.Fatalf("audit = %v", row)
	}
}

func TestPortalIdemBody(t *testing.T) {
	a := portalIdemBody([]byte(`{"lines":[{"item":"x","qty":1}],"form":"t1","website":""}`))
	b := portalIdemBody([]byte(`{"form":"t2","lines":[{"item":"x","qty":1}]}`))
	if string(a) != string(b) || string(a) != `{"lines":[{"item":"x","qty":1}]}` {
		t.Fatalf("open bodies = %s, %s", a, b)
	}
	// a token link's body (no form, no honeypot) hashes exactly as canonicalBody reads it
	for _, in := range []string{`{"guest":"Budi","lines":[]}`, ``, `not json`} {
		if got, want := portalIdemBody([]byte(in)), canonicalBody([]byte(in), []byte(in)); string(got) != string(want) {
			t.Errorf("%q = %s, want %s", in, got, want)
		}
	}
}
