package engine

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Access is one read of a sensitive model's data (contract 0123 §2), written to rk_audit as access.<Action>.
type Access struct {
	Action string // view, list, export, print, report
	Model  string // the model read ("" for a dashboard)
	Name   string // the record (view, print)
	// Dashboard is the dashboard read (report, export): the target is dashboard/<name> and Models the sensitive models
	// its widgets read
	Dashboard string
	// Report is the report read (report, export; contract 0120): the target is report/<name> and Models the sensitive
	// models it reads
	Report string
	Models []string
	// What is what a view opened: record (""), versions, timeline, trash, attachment, message (a message preview's
	// record), merge (the target a merge answers); device for a device's copy; bulk_edit for a bulk edit's result; import for an update import's review (0132); pivot for a pivot (report, export); data_request for a personal data copy (export); script for a script's rk.get (view) or rk.find (list), the script in Data (0108)
	What string
	// Summary replaces the default words (a print keeps record.print's)
	Summary string
	// Data is added to the common keys (via, actor_kind, token_id, ip, device)
	Data map[string]any
}

// AuditFailedMessage is the refusal of a sensitive read whose access entry could not be written (contract 0123 §2).
const AuditFailedMessage = "Akses ke data sensitif tidak bisa dicatat, jadi datanya tidak ditampilkan. Coba lagi."

// ErrAuditFailed is 500 audit_failed: the read is refused because it could not be recorded.
func ErrAuditFailed() error {
	return &StatusError{Status: 500, Code: "audit_failed", Msg: AuditFailedMessage}
}

// accessTextMax bounds a filter or search text kept in an entry (contract 0123 Limits).
const accessTextMax = 500

// Sensitive reports whether reads of model are recorded (sensitive: true, contract 0123 §1).
func (e *Engine) Sensitive(model string) bool {
	m := e.Reg().Model(model)
	return m != nil && m.Sensitive
}

// PreviewAccess is the access entry of a message preview rendered with a stored record (contract 0123 x 0116): a view
// of that record, what: message; a made-up sample is nobody's data and records nothing.
func PreviewAccess(p *MessagePreview) Access {
	if p == nil || p.Sample || p.Record == nil {
		return Access{}
	}
	return Access{Action: "view", Model: p.Model, Name: *p.Record, What: "message", Data: map[string]any{"message": p.Message}}
}

// DashAccessData is the data of a dashboard's access entry: the period, and the date range and outlet the viewer
// filtered it to (contract 0122 §4), as the result applied them.
func DashAccessData(d map[string]any) map[string]any {
	out := map[string]any{"period": d["period"]}
	for _, k := range []string{"from", "to", "outlet"} {
		if v, ok := d[k].(string); ok && v != "" {
			out[k] = v
		}
	}
	return out
}

// SensitiveModels is the sorted sensitive models among models, each once.
func SensitiveModels(reg *meta.Registry, models []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, name := range models {
		if m := reg.Model(name); m != nil && m.Sensitive && !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// SensitiveWidgets is the sorted sensitive models the shown widgets of a dashboard result read: widget i of out is
// widget i of reg's definition of name; a hidden or failed widget showed nothing.
func SensitiveWidgets(reg *meta.Registry, name string, out map[string]any) []string {
	def := reg.Dashboard(name)
	if def == nil {
		return nil
	}
	shown, _ := out["widgets"].([]any)
	seen := map[string]bool{}
	var models []string
	for i, w := range def.Widgets {
		if w == nil || w.Model == "" || seen[w.Model] {
			continue
		}
		if i < len(shown) {
			if wo, _ := shown[i].(map[string]any); wo != nil && (wo["hidden"] == true || wo["error"] != nil) {
				continue
			}
		}
		if m := reg.Model(w.Model); m != nil && m.Sensitive {
			seen[w.Model] = true
			models = append(models, w.Model)
		}
	}
	sort.Strings(models)
	return models
}

// RecordAccess writes x when it reads a sensitive model (or a dashboard over one), before the answer leaves; nil
// when there is nothing to record. A view, list or report already recorded for the same actor and target within
// store.AccessCollapse is not written again. When the entry cannot be written it answers ErrAuditFailed, and the
// caller refuses the read (fail closed).
func (e *Engine) RecordAccess(ctx context.Context, a Actor, x Access) error {
	reg := e.Reg()
	var target, what string
	if x.Dashboard != "" {
		if len(x.Models) == 0 {
			return nil
		}
		target = "dashboard/" + x.Dashboard
		what = "dasbor " + dashboardWord(reg, x.Dashboard)
	} else if x.Report != "" {
		if len(x.Models) == 0 {
			return nil
		}
		target = "report/" + x.Report
		what = "laporan " + reportWord(reg, x.Report)
	} else {
		m := reg.Model(x.Model)
		if m == nil || !m.Sensitive {
			return nil
		}
		target, what = m.Name, lowerFirst(m.Label.Text())
		if what == "" {
			what = m.Name
		}
		if x.Name != "" {
			target += "/" + x.Name
		}
	}
	summary := x.Summary
	if summary == "" {
		summary = accessSummary(x, what)
	}
	data := map[string]any{}
	for k, v := range x.Data {
		if s, ok := v.(string); ok {
			if s == "" {
				continue
			}
			v = cutText(s, accessTextMax)
		}
		data[k] = v
	}
	if x.What != "" {
		data["what"] = x.What
	}
	if len(x.Models) > 0 {
		data["models"] = x.Models
	}
	src := sourceOf(ctx)
	if _, own := data["via"]; !own && src.Via != "" { // a mailed PDF names its own channel (notify_email)
		data["via"] = src.Via
	}
	kind := src.Kind
	if kind == "" {
		kind = "person"
		if a.System {
			kind = "system"
		}
	}
	data["actor_kind"] = kind
	if src.TokenID != 0 {
		data["token_id"] = src.TokenID
	}
	if src.IP != "" {
		data["ip"] = src.IP
	}
	if a.Device != nil && a.Device.Code != "" {
		data["device"] = a.Device.Code
	}
	ctx = pg.WithOrg(ctx, a.Org)
	var err error
	switch x.Action {
	case "view", "list", "report":
		_, err = store.AuditOnce(ctx, e.DB, a.Org, a.ID, "access."+x.Action, target, x.What, summary, data, store.AccessCollapse)
	default:
		err = store.Audit(ctx, e.DB, a.Org, a.ID, "access."+x.Action, target, summary, data)
	}
	if err != nil {
		if e.Log != nil {
			e.Log("access log: %s %s: %v", x.Action, target, err)
		}
		return ErrAuditFailed()
	}
	return nil
}

// accessSummary is the entry's short Indonesian words (contract 0123 §2).
func accessSummary(x Access, what string) string {
	switch x.Action {
	case "view":
		switch x.What {
		case "versions":
			return "Membuka riwayat " + what + " " + x.Name
		case "timeline":
			return "Membuka linimasa " + what + " " + x.Name
		case "trash":
			return "Membuka " + what + " " + x.Name + " di Sampah"
		case "attachment":
			file, _ := x.Data["file"].(string)
			return "Membuka lampiran " + file + " dari " + what + " " + x.Name
		case "message":
			return "Membuka " + what + " " + x.Name + " untuk pratinjau pesan"
		case "merge":
			merged, _ := x.Data["merged"].(string)
			return "Menggabungkan " + what + " " + merged + " ke " + x.Name
		case "script":
			return "Skrip " + str(x.Data["script"]) + " membaca " + what + " " + x.Name
		}
		return "Membuka " + what + " " + x.Name
	case "list":
		if x.What == "bulk_edit" {
			return "Membuka hasil ubah massal " + what
		}
		if x.What == "import" {
			return "Membuka pratinjau impor " + what
		}
		if x.What == "script" {
			return "Skrip " + str(x.Data["script"]) + " mencari " + what
		}
		return "Melihat daftar " + what
	case "export":
		format, _ := x.Data["format"].(string)
		if x.Dashboard != "" || x.Report != "" {
			return fmt.Sprintf("Mengekspor %s (%s)", what, format)
		}
		if x.What == "pivot" {
			return fmt.Sprintf("Mengekspor pivot %s (%s)", what, format)
		}
		if x.What == "data_request" {
			return fmt.Sprintf("Mengekspor %v baris %s dalam salinan data pribadi", x.Data["rows"], what)
		}
		return fmt.Sprintf("Mengekspor %v baris %s (%s)", x.Data["rows"], what, format)
	case "print":
		return "Mencetak " + what + " " + x.Name
	case "report":
		if x.Dashboard != "" {
			return "Membuka " + what
		}
		if x.Report != "" {
			return "Menjalankan " + what
		}
		if x.What == "pivot" {
			return "Menjalankan pivot " + what
		}
		return "Menjalankan laporan " + what
	}
	return what
}

func dashboardWord(reg *meta.Registry, name string) string {
	if d := reg.Dashboard(name); d != nil && d.Label.Text() != "" {
		return d.Label.Text()
	}
	return name
}

func reportWord(reg *meta.Registry, name string) string {
	if r := reg.Report(name); r != nil && r.Label.Text() != "" {
		return r.Label.Text()
	}
	return name
}

// cutText cuts s to at most max runes.
func cutText(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:max]))
}
