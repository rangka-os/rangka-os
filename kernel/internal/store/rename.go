package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Rename and merge (contract 0124 §4): the per-record side tables follow a record to its new name (a rename) or to
// another record (a merge). Every statement carries org_id and runs under row-level security; none saves a linking
// record again.

// recordLink is the web app's address of a record, as notices store it.
func recordLink(model, name string) string { return "/app/#/r/" + model + "/" + name }

// RenameRecordNotices points the notices about model/from at to: their link and data.name. A merge passes the
// target's uid (rid) so its timeline lists them; "" keeps each notice's uid.
func RenameRecordNotices(ctx context.Context, q pg.Querier, org, model, from, to, rid string) error {
	_, err := q.Exec(ctx, `update rk_notices set link = $4,
		data = case when data->>'model' = $2 and data->>'name' = $3 then jsonb_set(data, '{name}', to_jsonb($5::text)) else data end,
		rid = coalesce(nullif($6, '')::uuid, rid)
		where org_id = $1 and link = $7`, org, model, from, recordLink(model, to), to, rid, recordLink(model, from))
	return err
}

// MergeRecordComments moves the comments of model/from to to under the target's uid rid (a merge, contract 0124 §4).
func MergeRecordComments(ctx context.Context, q pg.Querier, org, model, from, to, rid string) error {
	_, err := q.Exec(ctx, "update rk_comments set record = $4, rid = coalesce(nullif($5, '')::uuid, rid) where org_id = $1 and model = $2 and record = $3",
		org, model, from, to, rid)
	return err
}

// MergeRecordAttachments moves the attachments of model/from to to under the target's uid rid (a merge).
func MergeRecordAttachments(ctx context.Context, q pg.Querier, org, model, from, to, rid string) error {
	_, err := q.Exec(ctx, "update rk_attachments set record = $4, rid = coalesce(nullif($5, '')::uuid, rid) where org_id = $1 and model = $2 and record = $3",
		org, model, from, to, rid)
	return err
}

// MergeRecordAssignments moves the assignments of model/from to to. A person who already has an open assignment on
// to keeps that one: their open assignment on from is cancelled by the system first (one open assignment per person
// and record, contract 0113 §1).
func MergeRecordAssignments(ctx context.Context, q pg.Querier, org, model, from, to string, at time.Time) error {
	if _, err := q.Exec(ctx, `update rk_assignments s set state = 'cancelled', closed_by = 'system', closed_at = $5
		where s.org_id = $1 and s.model = $2 and s.record = $3 and s.state = 'open'
		  and exists (select 1 from rk_assignments t where t.org_id = $1 and t.model = $2 and t.record = $4 and t.assignee = s.assignee and t.state = 'open')`,
		org, model, from, to, at); err != nil {
		return err
	}
	return RenameRecordAssignments(ctx, q, org, model, from, to)
}

// RenameRecordPortalLinks moves the portal links (contract 0109) of model/from to to. An open link of a page on
// which to already has one (open links are one per record and page, and a closed one keeps its slug) is closed and
// stays on from.
func RenameRecordPortalLinks(ctx context.Context, q pg.Querier, org, model, from, to string, at time.Time) error {
	if _, err := q.Exec(ctx, `update rk_portal_links s set closed_at = coalesce(s.closed_at, $5)
		where s.org_id = $1 and s.model = $2 and s.record = $3 and s.kind = 'open'
		  and exists (select 1 from rk_portal_links t where t.org_id = $1 and t.page = s.page and t.record = $4 and t.kind = 'open')`,
		org, model, from, to, at); err != nil {
		return err
	}
	_, err := q.Exec(ctx, `update rk_portal_links s set record = $4
		where s.org_id = $1 and s.model = $2 and s.record = $3
		  and not (s.kind = 'open' and exists (select 1 from rk_portal_links t where t.org_id = $1 and t.page = s.page and t.record = $4 and t.kind = 'open'))`,
		org, model, from, to)
	return err
}

// TrashLink is a Sampah entry whose stored record may link a renamed record: its id, model and record.
type TrashLink struct {
	ID     int64
	Model  string
	Record map[string]any
}

// TrashLinking lists, locked for update, the Sampah entries of the given models whose stored record holds the text
// from as a JSON string somewhere (a prefilter: the caller decides which values are links). Contract 0124 §4.
func TrashLinking(ctx context.Context, q pg.Querier, org string, models []string, from string) ([]TrashLink, error) {
	if len(models) == 0 {
		return nil, nil
	}
	// the name as jsonb prints a string: quoted, with <, > and & as they are (json.Marshal would escape them)
	var buf strings.Builder
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(from); err != nil {
		return nil, err
	}
	needle := strings.TrimSuffix(buf.String(), "\n")
	res, err := q.Query(ctx, `select id, model, record::text from rk_deleted_records
		where org_id = $1 and model = any($2) and strpos(record::text, $3) > 0 order by id for update`, org, pg.Array(models), needle)
	if err != nil {
		return nil, err
	}
	out := make([]TrashLink, 0, len(res.Rows))
	for _, r := range res.Rows {
		var rec map[string]any
		if err := json.Unmarshal([]byte(str(r[2])), &rec); err != nil {
			continue // not a record the kernel wrote: left as it is
		}
		out = append(out, TrashLink{ID: toInt(r[0]), Model: str(r[1]), Record: rec})
	}
	return out, nil
}

// SetTrashRecord stores the rewritten record of Sampah entry id, keeping its size in step.
func SetTrashRecord(ctx context.Context, q pg.Querier, org string, id int64, rec map[string]any) error {
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	_, err = q.Exec(ctx, `update rk_deleted_records set record = $3::jsonb,
		size = $4 + octet_length(attachments::text) where org_id = $1 and id = $2`, org, id, string(b), len(b))
	return err
}

// TreeRepath recomputes the path of record name of tree model m and of every record below it (a merge moved the
// source's children under it, contract 0124 §6).
func TreeRepath(ctx context.Context, q pg.Querier, org string, m *meta.Model, name string) error {
	if m.Tree == nil || m.IsChild {
		return nil
	}
	return treeRepath(ctx, q, org, m, name)
}

// TreeDepth is how many levels the deepest record below record name of tree model m sits under the root (its path
// length in uids); 0 for a record without a path.
func TreeDepth(ctx context.Context, q pg.Querier, org string, m *meta.Model, name string) (int, error) {
	t, tp := pg.QuoteIdent(TableName(m.Name)), pg.QuoteIdent(meta.TreePath)
	res, err := q.Query(ctx, fmt.Sprintf(`select coalesce(max(array_length(string_to_array(rtrim(d.%[2]s, '/'), '/'), 1)), 0)
		from %[1]s x join %[1]s d on d.org_id = x.org_id and d.%[2]s like x.%[2]s || '%%'
		where x.org_id = $1 and x.name = $2 and x.%[2]s is not null`, t, tp), org, name)
	if err != nil || len(res.Rows) == 0 {
		return 0, err
	}
	return int(toInt(res.Rows[0][0])), nil
}

// SubmittedLinking reports whether a submitted or cancelled document (docstatus 1 or 2) of a submittable model links
// record from of model: a link field, an x_ link, a child row, a multilink or a dynamic link (contract 0124 §5).
func SubmittedLinking(ctx context.Context, q pg.Querier, reg *meta.Registry, org, model, from string) (string, error) {
	for _, rm := range reg.InstalledModels() {
		if rm.IsChild || !rm.IsSubmittable || rm.IsVirtual() {
			continue
		}
		names, err := RecordsLinking(ctx, q, reg, org, rm, model, from)
		if err != nil {
			return "", err
		}
		if len(names) == 0 {
			continue
		}
		res, err := q.Query(ctx, fmt.Sprintf("select name from %s where org_id = $1 and name = any($2) and docstatus in (1, 2) order by name limit 1",
			pg.QuoteIdent(TableName(rm.Name))), org, pg.Array(names))
		if err != nil {
			return "", err
		}
		if len(res.Rows) > 0 {
			return rm.Name + "/" + str(res.Rows[0][0]), nil
		}
	}
	return "", nil
}

// ValidRecordName says what is wrong with name as a record's new name (contract 0124 §2), "" when nothing is.
func ValidRecordName(name string) string {
	switch {
	case name == "":
		return "Nama baru wajib diisi."
	case len([]rune(name)) > MaxRecordName:
		return fmt.Sprintf("Nama paling panjang %d karakter.", MaxRecordName)
	case strings.TrimSpace(name) != name:
		return "Nama tidak boleh diawali atau diakhiri spasi."
	case strings.Contains(name, "/"):
		return "Nama tidak boleh memuat garis miring (/)."
	case strings.HasPrefix(name, "DRAFT-"):
		return "Awalan DRAFT- dipakai untuk draf yang belum diajukan."
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return "Nama tidak boleh memuat karakter kendali."
		}
	}
	return ""
}

// MaxRecordName is the longest name a rename gives a record, in characters.
const MaxRecordName = 140

// RenameFlowDateRuns moves the date-flow claims (contract 0116 §3, rk_flow_date_runs) of model/from to to, so a record
// that already ran today under its old name does not run again under its new one. A merge onto a record that holds
// the same flow's claim for the day keeps the target's (one claim per flow, record and day).
func RenameFlowDateRuns(ctx context.Context, q pg.Querier, org, model, from, to string) error {
	if _, err := q.Exec(ctx, `delete from rk_flow_date_runs s where s.org_id = $1 and s.model = $2 and s.record = $3
		and exists (select 1 from rk_flow_date_runs t where t.org_id = $1 and t.flow = s.flow and t.record = $4 and t.day = s.day)`,
		org, model, from, to); err != nil {
		return err
	}
	_, err := q.Exec(ctx, "update rk_flow_date_runs set record = $4 where org_id = $1 and model = $2 and record = $3", org, model, from, to)
	return err
}

// BulkEditLink is a field whose value a bulk edit may set to a record of the renamed model: model.field, a link or a
// multilink (contract 0119).
type BulkEditLink struct{ Model, Field string }

// RenameBulkEdits points the bulk edits still to run (queued or running, contract 0119 §5) at the new name: the
// record names they will still edit when model is theirs (in place, so the job's done index keeps its meaning), and
// the value they set when it links the record (a link's name, or an entry of a multilink's list, kept once). Ended
// jobs keep what they did, as an audit row does.
func RenameBulkEdits(ctx context.Context, q pg.Querier, org, model, from, to string, links []BulkEditLink) error {
	res, err := q.Query(ctx, `select id, model, field, value::text, names::text from rk_bulk_edits
		where org_id = $1 and state in ('queued', 'running') order by id for update`, org)
	if err != nil {
		return err
	}
	linked := map[BulkEditLink]bool{}
	for _, l := range links {
		linked[l] = true
	}
	for _, r := range res.Rows {
		id, jm, jf := str(r[0]), str(r[1]), str(r[2])
		var value any
		var names []any
		_ = json.Unmarshal([]byte(str(r[3])), &value)
		if err := json.Unmarshal([]byte(str(r[4])), &names); err != nil {
			continue
		}
		changed, valueChanged := false, false
		if jm == model {
			for i, n := range names {
				if n == from {
					names[i], changed = to, true
				}
			}
		}
		if linked[BulkEditLink{jm, jf}] {
			switch v := value.(type) {
			case string:
				if v == from {
					value, changed, valueChanged = to, true, true
				}
			case []any:
				out, seen, hit := []any{}, map[any]bool{}, false
				for _, x := range v {
					if x == from {
						x, hit = to, true
					}
					if !seen[x] {
						seen[x] = true
						out = append(out, x)
					}
				}
				if hit {
					value, changed, valueChanged = out, true, true
				}
			}
		}
		if !changed {
			continue
		}
		var vs any = r[3] // the stored value as it is (null stays SQL null) unless it named the record
		if valueChanged {
			vb, _ := json.Marshal(value)
			vs = string(vb)
		}
		nb, _ := json.Marshal(names)
		if _, err := q.Exec(ctx, "update rk_bulk_edits set value = $3::jsonb, names = $4::jsonb where org_id = $1 and id = $2", org, id, vs, string(nb)); err != nil {
			return err
		}
	}
	return nil
}
