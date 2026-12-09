package server

import (
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// Contract 0118: appointments on a calendar (outlet row scope) and project tasks on a Gantt chart. The kernel has no
// calendar endpoint: the web app sends the list request with a range clause and reschedules with a PATCH.

const janjiTemuModel = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json\n" +
	"name: janji_temu\nnaming: JT-{####}\nlabel: {id: Janji temu}\ntitle_field: pelanggan\nfields:\n" +
	"  - {name: pelanggan, type: data, label: {id: Pelanggan}, required: true}\n" +
	"  - {name: outlet, type: link, to: outlet, label: {id: Outlet}}\n" +
	"  - {name: layanan, type: select, label: {id: Layanan}, options: [{value: potong, label: {id: Potong}}, {value: warna, label: {id: Warna}}]}\n" +
	"  - {name: mulai, type: datetime, label: {id: Mulai}, required: true}\n" +
	"  - {name: selesai, type: datetime, label: {id: Selesai}}\n" +
	"permissions:\n  - {role: outlet_staff, read: true, create: true, write: true}\n" +
	"views:\n  default: calendar\n  calendar: {start: mulai, end: selesai, title: pelanggan, color_by: layanan}\n"

const tugasProyekModel = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json\n" +
	"name: tugas_proyek\nnaming: TP-{####}\nlabel: {id: Tugas proyek}\ntitle_field: tugas\nfields:\n" +
	"  - {name: tugas, type: data, label: {id: Tugas}, required: true}\n" +
	"  - {name: proyek, type: select, label: {id: Proyek}, options: [{value: renovasi, label: {id: Renovasi}}, {value: cabang, label: {id: Cabang baru}}]}\n" +
	"  - {name: mulai, type: date, label: {id: Mulai}}\n" +
	"  - {name: selesai, type: date, label: {id: Selesai}}\n" +
	"  - {name: kemajuan, type: percent, label: {id: Kemajuan}}\n" +
	"  - {name: setelah, type: link, to: tugas_proyek, label: {id: Setelah}}\n" +
	"  - {name: tim, type: select, label: {id: Tim}, hidden_for: [outlet_staff], options: [{value: sipil, label: {id: Sipil}}, {value: listrik, label: {id: Listrik}}]}\n" +
	"  - {name: rencana_awal, type: date, label: {id: Rencana awal}, read_only: true}\n" +
	"permissions:\n  - {role: outlet_staff, read: true}\n" +
	"views:\n  default: gantt\n  gantt: {start: mulai, end: selesai, title: tugas, progress: kemajuan, depends_on: setelah, group_by: proyek}\n"

func calGanttEnv(t *testing.T) (owner, staff *env) {
	t.Helper()
	return scopedEnv(t, []string{"OUT-01"}, func(apps, site string) {
		for p, c := range map[string]string{
			filepath.Join(apps, "crm", "models", "janji_temu.rk"):   janjiTemuModel,
			filepath.Join(apps, "crm", "models", "tugas_proyek.rk"): tugasProyekModel,
		} {
			if err := os.WriteFile(p, []byte(c), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	})
}

// calRange is the clause web/app/calendar.js rangeClause sends for a datetime start with an end, the bounds widened
// by a day each side (contract 0118 §5).
func calRange(from, to string) string {
	return "mulai != '' && mulai < '" + to + "' && (mulai >= '" + from + "' || selesai >= '" + from + "')"
}

func customers(r *resp) string {
	var out []string
	for _, x := range rowsOf(r) {
		out = append(out, get(x, "pelanggan").(string))
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

func TestCalendarAppointmentsScopedAndRescheduled(t *testing.T) {
	owner, staff := calGanttEnv(t)
	var names = map[string]string{}
	for _, a := range []map[string]any{
		{"pelanggan": "Ani", "outlet": "OUT-01", "layanan": "potong", "mulai": "2026-12-10T02:00:00Z", "selesai": "2026-12-10T03:00:00Z"},
		{"pelanggan": "Budi", "outlet": "OUT-01", "layanan": "warna", "mulai": "2026-11-20T02:00:00Z"},                                      // before the range
		{"pelanggan": "Citra", "outlet": "OUT-02", "layanan": "potong", "mulai": "2026-12-11T02:00:00Z", "selesai": "2026-12-11T04:00:00Z"}, // another outlet
		{"pelanggan": "Dodi", "outlet": "OUT-01", "layanan": "warna", "mulai": "2026-11-29T23:00:00Z", "selesai": "2026-12-01T01:00:00Z"},   // starts before, ends inside
		{"pelanggan": "Eka", "outlet": "OUT-01", "layanan": "potong", "mulai": "2027-01-02T02:00:00Z"},                                      // after the range
	} {
		r := owner.must(201, "POST", "/api/v1/r/janji_temu", a)
		names[a["pelanggan"].(string)] = get(r.JSON, "name").(string)
	}
	// December 2026 as Bulan shows it (30 Nov to 10 Jan), widened a day each side for a datetime start
	q := "/api/v1/r/janji_temu?limit=500&sort=mulai&filter=" + url.QueryEscape(calRange("2026-11-29", "2027-01-12"))
	if got := customers(owner.must(200, "GET", q, nil)); got != "Ani,Citra,Dodi,Eka" {
		t.Fatalf("owner range: %s", got)
	}
	// the outlet's staff sees only their outlet's appointments in the range (row scope, contract 0010)
	if got := customers(staff.must(200, "GET", q, nil)); got != "Ani,Dodi,Eka" {
		t.Fatalf("staff range: %s", got)
	}
	// one week, with the end clause catching an appointment that started before it
	week := "/api/v1/r/janji_temu?filter=" + url.QueryEscape(calRange("2026-11-30", "2026-12-08"))
	if got := customers(staff.must(200, "GET", week, nil)); got != "Dodi" {
		t.Fatalf("staff week: %s", got)
	}
	// a drag: start and end move together; a read answers UTC whatever offset was sent
	staff.must(200, "PATCH", "/api/v1/r/janji_temu/"+names["Ani"], map[string]any{"mulai": "2026-12-12T09:30:00+07:00", "selesai": "2026-12-12T10:30:00+07:00"})
	if r := staff.must(200, "GET", "/api/v1/r/janji_temu/"+names["Ani"], nil); get(r.JSON, "mulai") != "2026-12-12T02:30:00Z" || get(r.JSON, "selesai") != "2026-12-12T03:30:00Z" {
		t.Fatalf("rescheduled: %v %v", get(r.JSON, "mulai"), get(r.JSON, "selesai"))
	}
	// another outlet's appointment cannot be moved by the staff (it is not even theirs to read)
	if r := staff.do("PATCH", "/api/v1/r/janji_temu/"+names["Citra"], map[string]any{"mulai": "2026-12-12T02:00:00Z"}); r.Status != 404 && r.Status != 403 {
		t.Fatalf("moving another outlet's appointment: %d %s", r.Status, r.Body)
	}
	if got := owner.must(200, "GET", "/api/v1/r/janji_temu/"+names["Citra"], nil); get(got.JSON, "mulai") != "2026-12-11T02:00:00Z" {
		t.Fatalf("Citra moved: %v", get(got.JSON, "mulai"))
	}
	// the meta carries views.calendar for the web app
	m := staff.must(200, "GET", "/api/v1/meta", nil)
	if get(m.JSON, "models", "janji_temu", "views", "calendar", "start") != "mulai" || get(m.JSON, "models", "janji_temu", "views", "default") != "calendar" {
		t.Fatalf("meta views: %v", get(m.JSON, "models", "janji_temu", "views"))
	}

	// a saved calendar view (contract 0118 §7) and applying it with the range
	v := staff.must(201, "POST", "/api/v1/views/janji_temu", map[string]any{"name": "Warna saja", "view_type": "calendar",
		"filter_rows": []any{map[string]any{"field": "layanan", "op": "in", "value": []any{"warna"}}}})
	if get(v.JSON, "view_type") != "calendar" {
		t.Fatalf("calendar view: %s", v.Body)
	}
	if got := customers(staff.must(200, "GET", q+"&view="+get(v.JSON, "id").(string), nil)); got != "Dodi" {
		t.Fatalf("calendar view applied: %s", got)
	}
}

func TestGanttTasksMoveAndSavedViews(t *testing.T) {
	owner, staff := calGanttEnv(t)
	t1 := get(owner.must(201, "POST", "/api/v1/r/tugas_proyek", map[string]any{"tugas": "Bongkar", "proyek": "renovasi", "mulai": "2026-12-01", "selesai": "2026-12-04", "kemajuan": 100}).JSON, "name").(string)
	t2 := get(owner.must(201, "POST", "/api/v1/r/tugas_proyek", map[string]any{"tugas": "Cat ulang", "proyek": "renovasi", "mulai": "2026-12-05", "selesai": "2026-12-09", "kemajuan": 20, "setelah": t1, "rencana_awal": "2026-12-05"}).JSON, "name").(string)
	// a move keeps the length; a resize changes one edge
	r := owner.must(200, "PATCH", "/api/v1/r/tugas_proyek/"+t2, map[string]any{"mulai": "2026-12-07", "selesai": "2026-12-11"})
	if get(r.JSON, "mulai") != "2026-12-07" || get(r.JSON, "selesai") != "2026-12-11" || get(r.JSON, "setelah") != t1 {
		t.Fatalf("moved: %s", r.Body)
	}
	r = owner.must(200, "PATCH", "/api/v1/r/tugas_proyek/"+t2, map[string]any{"selesai": "2026-12-14"})
	if get(r.JSON, "mulai") != "2026-12-07" || get(r.JSON, "selesai") != "2026-12-14" {
		t.Fatalf("resized: %s", r.Body)
	}
	// a read-only date is dropped from a client's update (why the web app makes such a view read only, §4)
	r = owner.must(200, "PATCH", "/api/v1/r/tugas_proyek/"+t2, map[string]any{"rencana_awal": "2026-12-20"})
	if v := get(r.JSON, "rencana_awal"); v == "2026-12-20" {
		t.Fatalf("a read-only field was written: %v", v)
	}
	// staff may read but not write the tasks: a drag is refused like any update
	if r := staff.do("PATCH", "/api/v1/r/tugas_proyek/"+t2, map[string]any{"mulai": "2026-12-08"}); r.Status != 403 {
		t.Fatalf("staff moved a task: %d %s", r.Status, r.Body)
	}

	// saved Gantt views keep their lane in group_by, checked like the group view's field
	v := owner.must(201, "POST", "/api/v1/views/tugas_proyek", map[string]any{"name": "Per tim", "view_type": "gantt", "group_by": "tim", "shared_with": []string{"*"}})
	if get(v.JSON, "view_type") != "gantt" || get(v.JSON, "group_by") != "tim" {
		t.Fatalf("gantt view: %s", v.Body)
	}
	if r := owner.do("POST", "/api/v1/views/tugas_proyek", map[string]any{"name": "Per kemajuan", "view_type": "gantt", "group_by": "kemajuan"}); r.Status != 422 {
		t.Fatalf("a percent lane: %d %s", r.Status, r.Body)
	}
	if r := owner.do("POST", "/api/v1/views/tugas_proyek", map[string]any{"name": "Galeri", "view_type": "gallery"}); r.Status != 422 ||
		!strings.Contains(string(r.Body), "calendar, gantt") {
		t.Fatalf("an unknown view type: %d %s", r.Status, r.Body)
	}
	// the lane field hidden from the staff is dropped for them; the view stays usable
	for _, x := range viewsOf(staff, "tugas_proyek") {
		if get(x, "id") == get(v.JSON, "id") {
			if get(x, "group_by") != "" || get(x, "usable") != true || get(x, "view_type") != "gantt" {
				t.Fatalf("staff sees: %v", x)
			}
			return
		}
	}
	t.Fatal("the shared gantt view is not listed for the staff")
}
