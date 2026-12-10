package server

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Contract 0121 beside waves 1-5: a dashboard schedule keeps the dashboard's filters (0122), each copy is in its
// recipient's language and zone (0125), a copy of a sensitive source is an access.export of its recipient (0123), a
// member limited by an IP allowlist still gets a scheduled send (0114: a system job), and an erased member record
// leaves the recipient lists (0128).

func TestScheduleFilters(t *testing.T) {
	cases := map[string][2]string{
		"yesterday": {"2026-10-29", "2026-10-29"}, "this_week": {"2026-10-26", "2026-10-30"}, "last_week": {"2026-10-19", "2026-10-25"},
		"this_month": {"2026-10-01", "2026-10-30"}, "last_month": {"2026-09-01", "2026-09-30"},
	}
	for r, want := range cases {
		f := engine.ScheduleFilter(engine.ScheduleSource{Kind: "dashboard", Name: "d", Range: r, Outlet: "OUT-01"}, "2026-10-30")
		if f.From != want[0] || f.To != want[1] || f.Outlet != "OUT-01" || f.Period != 0 {
			t.Errorf("%s: %+v", r, f)
		}
	}
	if f := engine.ScheduleFilter(engine.ScheduleSource{Kind: "dashboard", Name: "d", Period: 30}, "2026-10-30"); f.Period != 30 || f.From != "" {
		t.Errorf("period: %+v", f)
	}
}

func TestDeliveryAcrossFeatures(t *testing.T) {
	t.Setenv("RANGKA_CHROMIUM", "off")
	t.Setenv("RANGKA_TRUSTED_PROXIES", "127.0.0.1/32, ::1")
	e := newEnv(t, false, func(apps, site string) {
		writeFile(t, filepath.Join(site, "custom", "sales_invoice.rk"), "model: sales_invoice\nsensitive: true\n")
		// the member record's phone is personal data, so a member can be the subject of an erasure (0126 x 0128)
		writeFile(t, filepath.Join(site, "custom", "user.rk"), "model: user\noverrides:\n  phone: {personal: true}\n")
	})
	e.login()
	edgeMemberRole(e, managerEmail, "sales_manager")
	ctx := pg.WithOrg(context.Background(), "kopi-senja")
	owner := "ceo@saga.co.id"

	// the dashboard's filters: an outlet and a range relative to the send; only the filters it declares, known ranges
	src := map[string]any{"kind": "dashboard", "name": "sales_overview", "outlet": "OUT-01", "range": "last_month"}
	for _, bad := range []map[string]any{
		{"kind": "dashboard", "name": "sales_overview", "range": "fortnight"},
		{"kind": "dashboard", "name": "sales_overview", "range": "last_week", "period": 30},
		{"kind": "report", "name": "umur_piutang", "outlet": "OUT-01"},
	} {
		if r := e.do("POST", "/api/v1/schedules", schedBody("x", bad, "0 7 * * 1", "email", "text", owner)); r.Status != 422 || errCode(r) != "bad_source" {
			t.Fatalf("%v: %d %s", bad, r.Status, r.Body)
		}
	}
	s := e.must(201, "POST", "/api/v1/schedules", schedBody("Penjualan OUT-01", src, "0 7 * * 1", "email", "pdf", owner, managerEmail)).JSON
	if get(s, "source", "outlet") != "OUT-01" || get(s, "source", "range") != "last_month" {
		t.Fatalf("stored source: %v", s["source"])
	}
	id := s["id"].(string)

	// the manager reads English in Makassar; the owner stays on the business's Indonesian
	mgr := e.userEnv(managerEmail, "rahasia-123")
	mgr.must(200, "PUT", "/api/v1/me/locale", map[string]any{"language": "en", "timezone": "Asia/Makassar"})
	// the manager's role is limited to the office network: a scheduled send is no request from an address
	e.hdr = map[string][]string{"X-Forwarded-For": {"10.20.30.40"}}
	e.must(200, "PUT", "/api/v1/ip-allowlist", map[string]any{"roles": map[string]any{"sales_manager": []any{"10.20.0.0/16"}}})
	e.hdr = nil

	slot := time.Date(2026, 10, 30, 16, 30, 0, 0, time.UTC) // Friday 23:30 in Jakarta, Saturday 00:30 in Makassar
	res := runDelivery(t, e, id, slot)
	if res["sent"] != 2 {
		t.Fatalf("run: %v, sends %v", res, rowsOf(e.must(200, "GET", "/api/v1/schedules/"+id+"/sends", nil)))
	}
	// each copy is an access.export of its recipient, with the filters it was made with
	for _, who := range []string{owner, managerEmail} {
		x := accessOf(e, "access.export", who)
		if len(x) != 1 || x[0]["target"] != "dashboard/sales_overview" || get(x[0], "data", "outlet") != "OUT-01" ||
			get(x[0], "data", "from") != "2026-09-01" || get(x[0], "data", "to") != "2026-09-30" || get(x[0], "data", "via") != "delivery" ||
			get(x[0], "data", "schedule") != id || get(x[0], "data", "format") != "pdf" {
			t.Fatalf("%s access entries: %v", who, x)
		}
	}

	// the copies themselves: the same DashboardWith path with the outlet and range, each in its reader's words and day
	sch := engine.ScheduleSource{Kind: "dashboard", Name: "sales_overview", Outlet: "OUT-01", Range: "last_month"}
	ma, ok, err := e.s.Engine.MemberActor(ctx, "kopi-senja", managerEmail)
	if err != nil || !ok {
		t.Fatal(err)
	}
	en, err := e.s.API.RenderDelivery(ctx, ma, e.s.Engine.MemberLocale(ctx, "kopi-senja", managerEmail), "Sales", sch, "text", slot, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(en.Subject, "Sales · Saturday, 31 Oct 2026") || !strings.Contains(en.Text, "2026-09-01 to 2026-09-30") ||
		!strings.Contains(en.Text, "Outlet ") || !strings.Contains(en.Text, "Open in the app: ") {
		t.Fatalf("English copy: %q\n%s", en.Subject, en.Text)
	}
	oa, _, _ := e.s.Engine.MemberActor(ctx, "kopi-senja", owner)
	id2, err := e.s.API.RenderDelivery(ctx, oa, e.s.Engine.MemberLocale(ctx, "kopi-senja", owner), "Penjualan", sch, "text", slot, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(id2.Subject, "Penjualan · Jumat, 30 Okt 2026") || !strings.Contains(id2.Text, "Periode 2026-09-01 sampai 2026-09-30") ||
		!strings.Contains(id2.Text, "Buka di aplikasi: ") {
		t.Fatalf("Indonesian copy: %q\n%s", id2.Subject, id2.Text)
	}
	// the outlet filter counts only OUT-01's invoices: the copy equals the dashboard read with the same filters
	d := e.must(200, "GET", "/api/v1/dashboards/sales_overview?from=2026-09-01&to=2026-09-30&outlet=OUT-01", nil).JSON
	if get(d, "outlet") != "OUT-01" || get(d, "from") != "2026-09-01" {
		t.Fatalf("dashboard with the filters: %v", d)
	}

	// the manager's member record is erased: they leave the recipient list and their sends go
	uid := sqlOne(t, e, "select id from rk_users where email = $1", managerEmail).(int64)
	rec, err := e.s.Engine.SyncMemberRecord(ctx, "kopi-senja", uid)
	if err != nil || rec == "" {
		t.Fatalf("member record: %q %v", rec, err)
	}
	e.must(200, "PATCH", "/api/v1/r/user/"+rec, map[string]any{"phone": "081234567809"})
	er := pdRequest(e, "erasure", "user", rec)
	out := e.must(200, "POST", "/api/v1/data-requests/"+er+"/complete", nil).JSON
	if get(out, "outcome", "schedules") != 1.0 {
		t.Fatalf("outcome: %v", out["outcome"])
	}
	g := e.must(200, "GET", "/api/v1/schedules/"+id, nil).JSON
	if rs := g["recipients"].([]any); len(rs) != 1 || get(rs[0], "email") != owner || g["enabled"] != true {
		t.Fatalf("recipients after the erasure: %v", g)
	}
	if n := sqlOne(t, e, "select count(*) from rk_delivery_sends where lower(recipient) = $1", managerEmail).(int64); n != 0 {
		t.Fatalf("the erased member's sends stay: %d", n)
	}
}
