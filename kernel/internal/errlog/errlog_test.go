package errlog

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/logx"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

func TestNormalize(t *testing.T) {
	for in, want := range map[string]string{
		"job 123 failed after 4.5s":                                   "job 0 failed after 0.0s",
		"record SO-2026-0001 not found":                               "record SO-0-0 not found",
		"token 9f86d081884c7d65 rejected":                             "token # rejected",
		"session 3f2b1c8e-1a2b-4c3d-8e9f-0a1b2c3d4e5f ended":          "session # ended",
		"field \"amount\"   is\nrequired":                             "field \"amount\" is required",
		"deadbeefcafe has no digit and stays":                         "deadbeefcafe has no digit and stays",
		`flow kirim_tagihan: step 2: connector "xendit" answered 503`: `flow kirim_tagihan: step 0: connector "xendit" answered 0`,
	} {
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFingerprintGroups(t *testing.T) {
	a := Entry{Source: SourceFlow, Kind: "kirim", Message: "record SO-0001 failed"}
	b := Entry{Source: SourceFlow, Kind: "kirim", Message: "record SO-0002 failed"}
	if Fingerprint(a) != Fingerprint(b) {
		t.Fatal("two records, one cause: one group")
	}
	for _, other := range []Entry{
		{Source: SourceJob, Kind: "kirim", Message: a.Message},
		{Source: SourceFlow, Kind: "lain", Message: a.Message},
		{Source: SourceFlow, Kind: "kirim", Code: "x", Message: a.Message},
		{Source: SourceFlow, Kind: "kirim", Message: "field \"total\" failed"},
	} {
		if Fingerprint(other) == Fingerprint(a) {
			t.Errorf("%+v groups with %+v", other, a)
		}
	}
	if len(Fingerprint(a)) != 16 {
		t.Fatalf("fingerprint %q", Fingerprint(a))
	}
}

// Every text of an entry is redacted and cut before it is stored (contract 0131 §1.2).
func TestCleanRedacts(t *testing.T) {
	logx.RegisterSecret("sk_live_errlog_secret_1234")
	e := clean(Entry{Message: "call failed: Authorization: Bearer abcdefghijklmnop key sk_live_errlog_secret_1234 for budi@example.com " +
		"postgres://rangka:hunter22@db/x", Record: "sk_live_errlog_secret_1234", Level: "fatal", Actor: "ceo@kopi.test"})
	for _, leak := range []string{"sk_live_errlog_secret_1234", "abcdefghijklmnop", "budi@example.com", "hunter22"} {
		if strings.Contains(e.Message+e.Record, leak) {
			t.Errorf("%q reached the entry: %q / %q", leak, e.Message, e.Record)
		}
	}
	if e.Level != LevelError {
		t.Errorf("unknown level kept: %q", e.Level)
	}
	if e.Actor != "ceo@kopi.test" {
		t.Errorf("the actor is the member's id, kept: %q", e.Actor)
	}
	long := clean(Entry{Message: strings.Repeat("é", MaxMessage+50), Kind: strings.Repeat("k", 500)})
	if n := len([]rune(long.Message)); n != MaxMessage {
		t.Errorf("message has %d characters", n)
	}
	if n := len([]rune(long.Kind)); n != maxField {
		t.Errorf("kind has %d characters", n)
	}
	if clean(Entry{}).Message != "(no message)" {
		t.Error("an empty message is named")
	}
}

func TestTrack(t *testing.T) {
	ctx := Track(context.Background())
	if Captured(ctx) {
		t.Fatal("fresh")
	}
	if Track(ctx) != ctx {
		t.Fatal("a tracked context is kept")
	}
	SetCaller(ctx, "kopi", "ceo@x")
	child := context.WithValue(ctx, struct{}{}, 1)
	markCaptured(child)
	if !Captured(ctx) {
		t.Fatal("a capture below marks the request")
	}
	if o, a := caller(child); o != "kopi" || a != "ceo@x" {
		t.Fatalf("caller %q %q", o, a)
	}
	if Captured(context.Background()) {
		t.Fatal("untracked")
	}
	var r *Recorder
	r.Capture(ctx, Entry{Org: "x"}) // a nil recorder is a no-op
}

func newDB(t *testing.T) *pg.Pool {
	t.Helper()
	url := testdb.New(t)
	ctx := context.Background()
	db, err := pg.NewPool(ctx, url, 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if _, err := db.Exec(ctx, store.SystemSQL()); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestCaptureGroupsAndLists(t *testing.T) {
	db := newDB(t)
	var captured []string
	r := &Recorder{DB: db, OnCapture: func(s string) { captured = append(captured, s) }}
	ctx := logx.With(context.Background(), slog.String("request_id", "req-1"), slog.Int64("job_id", 42))
	ctx = Track(ctx)
	SetCaller(ctx, "kopi", "ceo@kopi.test")
	r.Capture(ctx, Entry{Source: SourceFlow, Kind: "kirim", Flow: "kirim", Model: "sales.order", Record: "SO-0001", Message: "record SO-0001: stok kurang"})
	if !Captured(ctx) {
		t.Fatal("the request is marked")
	}
	r.Capture(Track(logx.WithRequestID(context.Background(), "req-2")), Entry{Org: "kopi", Source: SourceFlow, Kind: "kirim", Message: "record SO-0002: stok kurang"})
	r.Capture(context.Background(), Entry{Org: "kopi", Source: SourceHTTP, Kind: "GET /api/v1/x", Status: 500, Message: "boom", Level: LevelWarn})
	r.Capture(context.Background(), Entry{Org: "lain", Source: SourceJob, Kind: "call", Message: "other org"})
	r.Capture(context.Background(), Entry{Source: SourceHTTP, Message: "no org: not stored"})
	if len(captured) != 4 {
		t.Fatalf("captured %v", captured)
	}
	groups, open, err := List(ctx, db, "kopi", Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 2 || open[SourceFlow] != 1 || open[SourceHTTP] != 1 || open[SourceJob] != 0 {
		t.Fatalf("groups %v open %v", groups, open)
	}
	var flow map[string]any
	for _, g := range groups {
		if g["source"] == SourceFlow {
			flow = g
		}
	}
	if flow["count"].(int64) != 2 || flow["message"] != "record SO-0002: stok kurang" || flow["last_request_id"] != "req-2" || flow["state"] != "open" {
		t.Fatalf("flow group %v", flow)
	}
	got, err := Get(ctx, db, "kopi", flow["id"].(int64))
	if err != nil {
		t.Fatal(err)
	}
	occ := got["occurrences"].([]map[string]any)
	if len(occ) != 2 {
		t.Fatalf("occurrences %v", occ)
	}
	first := occ[1]
	if first["request_id"] != "req-1" || first["job_id"].(int64) != 42 || first["actor"] != "ceo@kopi.test" || first["model"] != "sales.order" || first["record"] != "SO-0001" {
		t.Fatalf("first occurrence %v", first)
	}
	// filters
	for f, want := range map[Filter]int{
		{Source: SourceHTTP}: 1, {Level: LevelWarn}: 1, {Query: "STOK"}: 1, {Query: "%"}: 0, {RequestID: "req-1"}: 1, {RequestID: "nope"}: 0, {State: "resolved"}: 0,
	} {
		g, _, err := List(ctx, db, "kopi", f)
		if err != nil || len(g) != want {
			t.Errorf("List(%+v) = %d groups (%v), want %d", f, len(g), err, want)
		}
	}
	if _, _, err := List(ctx, db, "kopi", Filter{Source: "nope"}); err != ErrBadFilter {
		t.Fatalf("bad source: %v", err)
	}
	// another org's group is not visible, not resolvable
	if g, _ := Get(ctx, db, "lain", flow["id"].(int64)); g != nil {
		t.Fatal("another org read the group")
	}
	if ok, _ := SetResolved(ctx, db, "lain", flow["id"].(int64), true, "x", time.Now()); ok {
		t.Fatal("another org resolved the group")
	}
	// resolve, then a new occurrence opens it again
	if ok, err := SetResolved(ctx, db, "kopi", flow["id"].(int64), true, "ceo@kopi.test", time.Now()); !ok || err != nil {
		t.Fatalf("resolve: %v %v", ok, err)
	}
	if n, _ := OpenCount(ctx, db, "kopi"); n != 1 {
		t.Fatalf("open after resolve = %d", n)
	}
	r.Capture(context.Background(), Entry{Org: "kopi", Source: SourceFlow, Kind: "kirim", Message: "record SO-0003: stok kurang"})
	got, _ = Get(ctx, db, "kopi", flow["id"].(int64))
	if got["state"] != "open" || got["count"].(int64) != 3 {
		t.Fatalf("after a new occurrence: %v", got)
	}
}

// A storm of the same failure keeps at most perGroupMinute occurrence rows a minute while the count goes on, and the
// process stops storing at perProcessMinute (counted as dropped).
func TestCaptureBudgets(t *testing.T) {
	db := newDB(t)
	now := time.Date(2026, 12, 10, 8, 0, 30, 0, time.UTC)
	dropped := 0
	r := &Recorder{DB: db, Now: func() time.Time { return now }, OnDrop: func() { dropped++ }}
	ctx := context.Background()
	for i := 0; i < perGroupMinute+5; i++ {
		r.Capture(ctx, Entry{Org: "kopi", Source: SourceJob, Kind: "call", Message: "timeout"})
	}
	res, err := db.Query(ctx, "select (select count from rk_error_groups), (select count(*) from rk_errors)")
	if err != nil {
		t.Fatal(err)
	}
	if res.Rows[0][0].(int64) != int64(perGroupMinute+5) || res.Rows[0][1].(int64) != perGroupMinute {
		t.Fatalf("count %v rows %v", res.Rows[0][0], res.Rows[0][1])
	}
	r.mu.Lock()
	r.inMinute = perProcessMinute
	r.mu.Unlock()
	r.Capture(ctx, Entry{Org: "kopi", Source: SourceJob, Kind: "call", Message: "timeout"})
	if dropped != 1 {
		t.Fatalf("dropped %d", dropped)
	}
	now = now.Add(time.Minute) // a new minute, a new budget
	r.Capture(ctx, Entry{Org: "kopi", Source: SourceJob, Kind: "call", Message: "timeout"})
	if res, _ := db.Query(ctx, "select count(*) from rk_errors"); res.Rows[0][0].(int64) != perGroupMinute+1 {
		t.Fatalf("next minute rows %v", res.Rows[0][0])
	}
}

func TestKeepPerGroupAndPrune(t *testing.T) {
	db := newDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	r := &Recorder{DB: db, Now: func() time.Time { return now }}
	for i := 0; i < KeepPerGroup+7; i++ {
		now = now.Add(time.Minute) // each in its own minute: every one is kept
		r.Capture(ctx, Entry{Org: "kopi", Source: SourceJob, Kind: "call", Message: "timeout"})
	}
	if res, _ := db.Query(ctx, "select count(*) from rk_errors"); res.Rows[0][0].(int64) != KeepPerGroup {
		t.Fatalf("rows %v, want %d", res.Rows[0][0], KeepPerGroup)
	}
	r.Capture(ctx, Entry{Org: "kopi", Source: SourceHTTP, Kind: "x", Message: "old"})
	if _, err := db.Exec(ctx, "update rk_errors set at = at - interval '31 days' where group_id = (select id from rk_error_groups where source = 'http')"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, "update rk_error_groups set last_seen = last_seen - interval '91 days' where source = 'job'"); err != nil {
		t.Fatal(err)
	}
	if err := Prune(ctx, db, now); err != nil {
		t.Fatal(err)
	}
	res, err := db.Query(ctx, "select (select count(*) from rk_error_groups), (select count(*) from rk_errors)")
	if err != nil {
		t.Fatal(err)
	}
	if res.Rows[0][0].(int64) != 1 || res.Rows[0][1].(int64) != 0 {
		t.Fatalf("after prune: groups %v rows %v", res.Rows[0][0], res.Rows[0][1])
	}
}
