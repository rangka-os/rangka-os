package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Sampah, the restore bin (contract 0104). A delete of a document whose model keeps a bin copies the record as it was
// read under its row lock (child rows included) and moves its attachment rows into rk_deleted_records, keyed by the
// record's incarnation id (_rid). A restore puts the same row back under the same uid, so the record's history (0101)
// reads on from its deleted version.

// deleteSteps run in a record delete's transaction once every check has passed and before the row goes, in order,
// with the record as it was (child rows included). A step that fails rolls the delete back. The bin is the first; a
// feature that keeps data per record (record comments) adds its own step here and its counterpart to restoreSteps,
// instead of editing the delete.
var deleteSteps = []func(o *op, m *meta.Model, cur store.Record) error{
	(*op).binRecord,
	(*op).deleteComments,
	(*op).deleteAssignments,
	(*op).deleteRecordSchedules, // contracts 0144 §7, 0145 §7
	(*op).deleteFollowShare,     // contract 0151 §1
	(*op).stampDeletedRID,
}

// restoreSteps run in a restore's transaction once the record is back (with its uid and child rows), before its
// version and event are written. A step that fails rolls the restore back.
var restoreSteps []func(o *op, m *meta.Model, rec store.Record) error

// binRecord writes the record into Sampah when its model keeps a bin (contract 0104 §2): the record, its attachment
// rows (moved out of rk_attachments; the blobs stay), who and when.
func (o *op) binRecord(m *meta.Model, cur store.Record) error {
	if !m.Trash {
		return nil
	}
	name := str(cur["name"])
	rec := copyRecord(cur)
	delete(rec, store.RIDKey)
	delete(rec, "status")
	if m.NamingOn == "device" { // the device it was made on (contract 0058 §6) comes back with it
		if d, err := store.CreatedDevice(o.ctx, o.tx, o.actor.Org, m, name); err == nil && d != "" {
			rec["created_device"] = d
		}
	}
	body, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	atts, err := store.DeleteRecordAttachments(o.ctx, o.tx, o.actor.Org, m.Name, name)
	if err != nil {
		return err
	}
	ab, _ := json.Marshal(atts)
	size := len(body) + len(ab)
	if size > store.TrashMaxBytes {
		return conflict("trash_too_large", fmt.Sprintf("Record ini terlalu besar untuk Sampah (%d MB, batasnya %d MB), jadi tidak dihapus. Pemilik bisa mengatur model ini tanpa Sampah (trash: false) bila record sebesar ini memang perlu dihapus.",
			(size+(1<<20)-1)>>20, store.TrashMaxBytes>>20))
	}
	kind, via, _ := o.attribution()
	e := &store.TrashEntry{Model: m.Name, RID: str(cur[store.RIDKey]), Name: name, Record: body, Attachments: atts, Size: int64(size),
		DeletedBy: o.actor.ID, ActorKind: kind, Via: via, CascadeOf: o.cascadeOf}
	if m.TitleField != "" {
		e.Title = str(cur[m.TitleField])
	}
	return store.PutTrash(o.ctx, o.tx, o.actor.Org, e)
}

// attribution is how this unit of work's writes are attributed (contract 0101 §5): the actor kind, the channel and the
// paired device's code.
func (o *op) attribution() (kind, via, device string) {
	src := sourceOf(o.ctx)
	via = src.Via
	if d := o.actor.Device; d != nil {
		device = d.Code
		if deviceWriteOf(o.ctx) != nil {
			via = "device"
		}
	}
	switch {
	case o.actor.System:
		kind = "system"
	case src.Kind != "":
		kind = src.Kind
	default:
		kind = "person"
	}
	return kind, via, device
}

// trashSystemKeys are the stored columns a bin entry keeps beside the fields.
var trashSystemKeys = []string{"name", "created_by", "created_at", "modified_at", "docstatus", "amended_from", "created_device"}

// trashRecord is a bin entry's record with its values typed by m's fields as they are now (fields the model no longer
// has are left out), its child rows with their names, and its system columns. The issues are stored values that no
// longer fit their field's type (a field retyped since the delete): a restore refuses them (contract 0104 §4).
func (e *Engine) trashRecord(reg *meta.Registry, m *meta.Model, raw map[string]any) (store.Record, []Issue) {
	rec, issues := e.normalizeIn(reg, m, raw, nil, false)
	for _, k := range trashSystemKeys {
		if v, ok := raw[k]; ok && v != nil {
			rec[k] = v
		}
	}
	if m.IsSubmittable {
		rec["docstatus"] = toInt(raw["docstatus"])
	}
	return rec, issues
}

// keepTwins copies the stored IDR twins (money_of fields) of raw back into rec, on the document and its child rows: a
// cancelled document is restored as it was stored, never recomputed (contract 0104 §4), and normalize drops twins.
func keepTwins(reg *meta.Registry, m *meta.Model, raw map[string]any, rec map[string]any) {
	if m == nil {
		return
	}
	for _, f := range m.Fields {
		switch {
		case f.MoneyOf() != "":
			if v, ok := raw[f.Name]; ok && v != nil {
				if c, err := store.Coerce(f, v); err == nil {
					rec[f.Name] = c
				}
			}
		case f.Type == "table":
			rr, out := rows(raw[f.Name]), rows(rec[f.Name])
			for i := range out {
				if i < len(rr) {
					keepTwins(reg, reg.Models[f.Of], rr[i], out[i])
				}
			}
		}
	}
}

// issueField resolves an issue's field path ("field", or "table.<i>.field" down the child rows) on rec: the field it
// names, its value, whether a may not see it (the field, or a table field above it, is hidden from a), and the path a
// may be shown: the path itself when visible, else the nearest visible ancestor without a row index ("record" for a
// hidden top-level field). Visibility is decided from the models alone, whatever the row index says.
func (e *Engine) issueField(reg *meta.Registry, a Actor, m *meta.Model, rec map[string]any, path string) (f *meta.Field, val any, hidden bool, shown string) {
	if m == nil || path == "" {
		return nil, nil, false, path
	}
	parts := strings.SplitN(path, ".", 3)
	f = m.Field(parts[0])
	if f == nil {
		return nil, nil, false, path
	}
	if e.FieldConcealed(a, m, f) { // a masked value is not named either (contract 0143)
		return f, rec[parts[0]], true, "record"
	}
	if len(parts) < 3 || f.Type != "table" {
		return f, rec[parts[0]], false, path
	}
	row := map[string]any{}
	if i, err := strconv.Atoi(parts[1]); err == nil {
		if rr := rows(rec[parts[0]]); i >= 0 && i < len(rr) {
			row = rr[i]
		}
	}
	cf, v, h, _ := e.issueField(reg, a, reg.Model(f.Of), row, parts[2])
	if h {
		return cf, v, true, parts[0]
	}
	return cf, v, false, path
}

func decodeTrash(b json.RawMessage) map[string]any {
	var raw map[string]any
	d := json.NewDecoder(bytes.NewReader(b))
	_ = d.Decode(&raw)
	if raw == nil {
		raw = map[string]any{}
	}
	return raw
}

// trashCan reports whether a may act (read, delete) on the record as it was: the model's grant with its if: evaluated
// on that record, then the row scope. The owner and kernel actors always may.
func (e *Engine) trashCan(ctx context.Context, a Actor, m *meta.Model, rec store.Record, action string) bool {
	if unrestricted(a) {
		return true
	}
	out := e.Output(m, copyRecord(rec))
	if e.authorize(ctx, e.DB, nil, a, m.Name, action, out) != nil {
		return false
	}
	return e.Guard(ctx, a, m.Name, out, action) == nil
}

// TrashFile is one attachment a record in Sampah keeps.
type TrashFile struct {
	ID          string `json:"id"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
}

// TrashItem is one entry of Sampah as a caller sees it (contract 0104 §5). Record and Files are set on the entry's own
// route only.
type TrashItem struct {
	ID          string       `json:"id"`
	UID         string       `json:"uid"`
	Model       string       `json:"model"`
	ModelLabel  string       `json:"model_label"`
	Name        string       `json:"name"`
	Title       string       `json:"title"`
	DeletedAt   string       `json:"deleted_at"`
	DeletedBy   string       `json:"deleted_by"`
	ActorKind   string       `json:"actor_kind"`
	Via         string       `json:"via"`
	PurgeAt     string       `json:"purge_at"`
	Attachments int          `json:"attachments"`
	CanRestore  bool         `json:"can_restore"`
	CanPurge    bool         `json:"can_purge"`
	Record      store.Record `json:"record,omitempty"`
	Files       []TrashFile  `json:"files,omitempty"`
	// CascadeOf is the entry whose delete cascaded to this one (contract 0106 §4); Model and Name only when the caller
	// can see that entry. Cascaded lists, on the entry's own route, the entries its delete cascaded to that the caller
	// can see; CascadedHidden says there are others.
	CascadeOf      *TrashTie  `json:"cascade_of,omitempty"`
	Cascaded       []TrashTie `json:"cascaded,omitempty"`
	CascadedHidden bool       `json:"cascaded_hidden,omitempty"`
}

// rootTie is an entry's tie and whether the caller may see it (its record readable to them).
type rootTie struct {
	Tie     TrashTie
	Visible bool
}

// trashFetched, when set (a test), is told the stored bytes of every payload fetch of a Sampah read.
var trashFetched func(bytes int64)

// trashTies decodes the entries refs names, at most trashChunkBytes of payload per fetch (one entry when a single one is
// larger), and returns each one's tie by uid, keeping nothing of the payloads (contract 0104 §5, review R2).
func (e *Engine) trashTies(ctx context.Context, a Actor, reg *meta.Registry, refs []store.TrashRef) (map[string]rootTie, error) {
	out := map[string]rootTie{}
	for start := 0; start < len(refs); {
		end, chunk := start, int64(0)
		for end < len(refs) && (end == start || chunk+refs[end].Size <= trashChunkBytes) {
			chunk += refs[end].Size
			end++
		}
		ids := make([]int64, 0, end-start)
		for _, r := range refs[start:end] {
			ids = append(ids, r.ID)
		}
		entries, err := store.TrashByIDs(ctx, e.DB, a.Org, ids)
		if err != nil {
			return nil, err
		}
		if trashFetched != nil {
			trashFetched(chunk)
		}
		for _, en := range entries {
			t, ok := e.trashTie(ctx, a, reg, en)
			out[en.RID] = rootTie{Tie: t, Visible: ok}
		}
		start = end
	}
	return out, nil
}

// TrashTie names an entry tied to another by a cascaded delete (contract 0106 §4).
type TrashTie struct {
	UID        string `json:"uid"`
	Model      string `json:"model,omitempty"`
	ModelLabel string `json:"model_label,omitempty"`
	Name       string `json:"name,omitempty"`
}

// trashTie is entry as a tie a may see: its model and name only when a could read the record.
func (e *Engine) trashTie(ctx context.Context, a Actor, reg *meta.Registry, en store.TrashEntry) (TrashTie, bool) {
	t := TrashTie{UID: en.RID}
	m := reg.Model(en.Model)
	if m == nil || m.IsChild {
		if !unrestricted(a) {
			return t, false
		}
		t.Model, t.ModelLabel, t.Name = en.Model, en.Model, en.Name
		return t, true
	}
	rec, _ := e.trashRecord(reg, m, decodeTrash(en.Record))
	if !e.trashCan(ctx, a, m, rec, "read") {
		return t, false
	}
	t.Model, t.ModelLabel, t.Name = m.Name, labelOrModel(m), en.Name
	return t, true
}

// TrashPage is a page of Sampah, newest first; Next is the cursor of the following page (nil on the last).
type TrashPage struct {
	Data          []TrashItem `json:"data"`
	Next          *string     `json:"next"`
	RetentionDays int         `json:"retention_days"`
}

// TrashQuery narrows a Sampah list: one model, a search text over the name and the title, the id cursor of the
// previous page, a page size (1 to 100, default 50).
type TrashQuery struct {
	Model  string
	Q      string
	Before int64
	Limit  int
}

// trashReadRows bounds one Sampah list read (contract 0104 §5): it stops after this many entries, counted whatever the
// caller may see and whatever their size, so where a page stops never depends on what hidden entries hold or weigh.
// Memory is bounded by the chunked fetch (trashChunkBytes). A variable only so a test can make it bind with a few
// entries; such a test must not run in parallel.
var trashReadRows = 500

// trashItem is entry as a sees it; ok is false when a may not see it. full adds the masked record and its files.
// roots holds the ties of a list page's roots, resolved by size (trashTies); nil resolves this entry's root alone.
func (e *Engine) trashItem(ctx context.Context, a Actor, reg *meta.Registry, entry store.TrashEntry, q string, full bool, roots map[string]rootTie) (TrashItem, bool) {
	item := TrashItem{ID: strconv.FormatInt(entry.ID, 10), UID: entry.RID, Model: entry.Model, ModelLabel: entry.Model, Name: entry.Name,
		Title: entry.Title, DeletedAt: entry.DeletedAt.UTC().Format(time.RFC3339), DeletedBy: entry.DeletedBy, ActorKind: entry.ActorKind,
		Via: entry.Via, Attachments: len(entry.Attachments), CanPurge: unrestricted(a)}
	org := a.Org
	item.PurgeAt = entry.DeletedAt.Add(time.Duration(e.TrashRetentionDays(org)) * 24 * time.Hour).UTC().Format(time.RFC3339)
	raw := decodeTrash(entry.Record)
	m := reg.Model(entry.Model)
	if m == nil || m.IsChild { // a model the site no longer has: the owner only, and nothing to restore it into
		if !unrestricted(a) || !trashMatches(q, entry.Name, entry.Title) {
			return item, false
		}
		if full {
			item.Record = store.Record(raw)
		}
	} else {
		rec, _ := e.trashRecord(reg, m, raw)
		if !e.trashCan(ctx, a, m, rec, "read") {
			return item, false
		}
		if l := m.Label.Text(); l != "" {
			item.ModelLabel = l
		}
		// the title by the model's title_field now, from the stored record; one the caller cannot see is neither shown
		// nor searched (the stored title column only serves models the site no longer has)
		item.Title = ""
		if f := m.Field(m.TitleField); f != nil && !e.FieldConcealed(a, m, f) && rec[f.Name] != nil {
			item.Title = str(rec[f.Name])
		}
		if !trashMatches(q, entry.Name, item.Title) {
			return item, false
		}
		item.CanRestore = e.trashCan(ctx, a, m, rec, "delete")
		if full {
			out := e.Output(m, copyRecord(rec))
			if unrestricted(a) { // the owner also sees the values of fields the model has dropped since
				for k, v := range raw {
					if _, ok := out[k]; !ok {
						out[k] = v
					}
				}
			}
			delete(out, "created_device")
			item.Record = e.Redact(a, m, out)
		}
	}
	if entry.CascadeOf != "" {
		item.CascadeOf = &TrashTie{UID: entry.CascadeOf}
		if roots == nil {
			refs, err := store.TrashRefsByRIDs(ctx, e.DB, org, []string{entry.CascadeOf})
			if err == nil {
				roots, _ = e.trashTies(ctx, a, reg, refs)
			}
		}
		if rt, ok := roots[entry.CascadeOf]; ok {
			if rt.Visible {
				t := rt.Tie
				item.CascadeOf = &t
			}
			item.CanRestore = false // it comes back with that entry
		}
	}
	if full {
		if refs, err := store.TrashTiedRefs(ctx, e.DB, org, entry.RID, false); err == nil {
			if ties, err := e.trashTies(ctx, a, reg, refs); err == nil {
				for _, r := range refs {
					if rt := ties[r.RID]; rt.Visible {
						item.Cascaded = append(item.Cascaded, rt.Tie)
					} else {
						item.CascadedHidden = true
					}
				}
			}
		}
		item.Files = make([]TrashFile, 0, len(entry.Attachments))
		for _, f := range entry.Attachments {
			item.Files = append(item.Files, TrashFile{ID: f.ID, Filename: f.Filename, ContentType: f.ContentType, Size: f.Size})
		}
	}
	return item, true
}

// trashMatches reports whether a search text q matches a name or a title (case-insensitive; "" matches all).
func trashMatches(q, name, title string) bool {
	if q == "" {
		return true
	}
	q = strings.ToLower(q)
	return strings.Contains(strings.ToLower(name), q) || (title != "" && strings.Contains(strings.ToLower(title), q))
}

// trashChunkBytes bounds the stored payload one list query fetches: payloads are read a few at a time, after their
// sizes, so a request never holds more than one chunk (this, or one entry of at most store.TrashMaxBytes) in memory.
const trashChunkBytes = 1 << 20

// TrashList lists the entries of Sampah a may see, newest first (contract 0104 §5): an entry is shown when a could
// have read the record as it was (the read grant and its if:, then the row scope), with the fields a may see now. It
// reads ids and sizes first and fetches payloads in chunks of trashChunkBytes, stopping after trashReadRows entries. The search q never reaches SQL: the rows scanned, the budget they use, the time it
// takes and the cursor depend only on the org, the model filter and the position, and q is matched in Go against the
// name and the title the caller can see. So neither data, next nor the timing tells whether hidden content matches.
func (e *Engine) TrashList(ctx context.Context, a Actor, f TrashQuery) (*TrashPage, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 100 {
		limit = 100
	}
	reg := e.Reg()
	page := &TrashPage{Data: []TrashItem{}, RetentionDays: e.TrashRetentionDays(a.Org)}
	cursor, scanned := f.Before, 0
	stop := func(id int64) (*TrashPage, error) {
		next := strconv.FormatInt(id, 10)
		page.Next = &next
		return page, nil
	}
	const batch = 200
	roots := map[string]rootTie{} // ties of the roots met so far: small, kept for the request
	for {
		refs, err := store.ListTrashRefs(ctx, e.DB, a.Org, store.TrashFilter{Model: f.Model, Before: cursor, Limit: batch})
		if err != nil {
			return nil, err
		}
		for start := 0; start < len(refs); {
			if scanned >= trashReadRows {
				return stop(cursor)
			}
			// one chunk: entries up to trashChunkBytes of payload (at least one), within the row budget; a chunk is
			// decoded and released before the next is fetched
			end, chunk := start, int64(0)
			for end < len(refs) && scanned+(end-start) < trashReadRows && (end == start || chunk+refs[end].Size <= trashChunkBytes) {
				chunk += refs[end].Size
				end++
			}
			ids := make([]int64, 0, end-start)
			for _, r := range refs[start:end] {
				ids = append(ids, r.ID)
			}
			entries, err := store.TrashByIDs(ctx, e.DB, a.Org, ids)
			if err != nil {
				return nil, err
			}
			if trashFetched != nil {
				trashFetched(chunk)
			}
			// the roots of this chunk's tied entries are resolved by size too, one payload chunk at a time, and only
			// their ties are kept (review R2): a page never holds more than one chunk of payload
			var rids []string
			for _, en := range entries {
				if _, done := roots[en.CascadeOf]; en.CascadeOf != "" && !done {
					rids = append(rids, en.CascadeOf)
				}
			}
			rrefs, err := store.TrashRefsByRIDs(ctx, e.DB, a.Org, rids)
			if err != nil {
				return nil, err
			}
			more, err := e.trashTies(ctx, a, reg, rrefs)
			if err != nil {
				return nil, err
			}
			for k, v := range more {
				roots[k] = v
			}
			for _, en := range entries {
				cursor = en.ID
				if item, ok := e.trashItem(ctx, a, reg, en, f.Q, false, roots); ok {
					page.Data = append(page.Data, item)
				}
				if len(page.Data) == limit {
					return stop(cursor)
				}
			}
			scanned += end - start
			cursor = refs[end-1].ID
			start = end
		}
		if len(refs) < batch {
			return page, nil
		}
	}
}

// trashKey checks a Sampah route's model and uid.
func trashKey(model, uid string) error {
	if model == "" {
		return badRequest("model is required")
	}
	if !uidRe.MatchString(uid) {
		return badRequest("uid must be a record uid (from the Sampah list)")
	}
	return nil
}

func trashNotFound(model, uid string) error {
	return &StatusError{Status: 404, Code: "not_found", Msg: "Tidak ada di Sampah: " + model + " " + uid}
}

// TrashGet is one entry of Sampah with its masked record and its files, for a who may see it (else 404, as the list
// leaves it out).
func (e *Engine) TrashGet(ctx context.Context, a Actor, model, uid string) (*TrashItem, error) {
	if err := trashKey(model, uid); err != nil {
		return nil, err
	}
	en, err := store.GetTrash(ctx, e.DB, a.Org, model, uid, false)
	if errors.Is(err, store.ErrNotFound) {
		return nil, trashNotFound(model, uid)
	}
	if err != nil {
		return nil, err
	}
	item, ok := e.trashItem(ctx, a, e.Reg(), *en, "", true, nil)
	if !ok {
		return nil, trashNotFound(model, uid)
	}
	return &item, nil
}

// Restore puts a record back from Sampah (contract 0104 §4): under its name and uid, with its child rows and
// attachments, after the checks a save runs. a needs the model's delete grant on the record as it was. A name another
// record has taken is 409 name_taken; a link target that is gone is 409 link_gone.
func (e *Engine) Restore(ctx context.Context, a Actor, model, uid string) (*Result, error) {
	if err := trashKey(model, uid); err != nil {
		return nil, err
	}
	var res *Result
	err := e.run(ctx, a, func(o *op) error {
		var err error
		res, err = o.restore(model, uid)
		return err
	})
	return e.redactResult(a, model, res), err
}

func (o *op) restore(model, uid string) (*Result, error) {
	m := o.registry().Model(model)
	if m == nil || m.IsChild {
		return nil, trashNotFound(model, uid)
	}
	if m.AppendOnly { // a model made a ledger since the delete: nobody writes its rows by hand (contract 0026)
		return nil, appendOnly(m)
	}
	entry, err := store.GetTrash(o.ctx, o.tx, o.actor.Org, m.Name, uid, true)
	if errors.Is(err, store.ErrNotFound) {
		return nil, trashNotFound(model, uid)
	}
	if err != nil {
		return nil, err
	}
	if entry.CascadeOf != "" { // tied to the record whose delete cascaded to it (contract 0106 §4)
		root, err := store.TrashByRID(o.ctx, o.tx, o.actor.Org, entry.CascadeOf)
		if err == nil {
			what := "record asalnya"
			if rm := o.registry().Model(root.Model); rm != nil && !rm.IsChild {
				if rr, _ := o.e.trashRecord(o.registry(), rm, decodeTrash(root.Record)); o.e.trashCan(o.ctx, o.actor, rm, rr, "read") {
					what = labelOrModel(rm) + " " + root.Name
				}
			}
			return nil, conflict("restore_with_parent", "Record ini ikut terhapus bersama "+what+". Pulihkan "+what+"; record ini ikut kembali bersamanya.")
		}
		if !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
	}
	res, err := o.restoreEntry(m, entry)
	if err != nil {
		return nil, err
	}
	// the entries its delete cascaded to come back with it, outer levels first (they were deleted deepest first), all
	// or nothing (contract 0106 §4)
	// The refs (id, size, uid) are read and locked first, then the payloads fetched newest first in chunks of at most
	// trashChunkBytes (one entry when a single one is larger) and restored one by one, so a large cascade never loads
	// all its entries at once (review N1).
	refs, err := store.TrashTiedRefs(o.ctx, o.tx, o.actor.Org, entry.RID, true)
	if err != nil {
		return nil, err
	}
	for i, j := 0, len(refs)-1; i < j; i, j = i+1, j-1 {
		refs[i], refs[j] = refs[j], refs[i]
	}
	for start := 0; start < len(refs); {
		end, chunk := start, int64(0)
		for end < len(refs) && (end == start || chunk+refs[end].Size <= trashChunkBytes) {
			chunk += refs[end].Size
			end++
		}
		ids := make([]int64, 0, end-start)
		for _, r := range refs[start:end] {
			ids = append(ids, r.ID)
		}
		start = end
		tied, err := store.TrashByIDs(o.ctx, o.tx, o.actor.Org, ids) // newest first, as the refs are now
		if err != nil {
			return nil, err
		}
		if trashFetched != nil {
			trashFetched(chunk)
		}
		if err := o.restoreTied(tied); err != nil {
			return nil, err
		}
	}
	return res, nil
}

// restoreTied restores one chunk of entries a delete cascaded to, in order; a refusal names an entry only when the
// caller can read it (contract 0106 §4).
func (o *op) restoreTied(tied []store.TrashEntry) error {
	for i := range tied {
		te := tied[i]
		tm := o.registry().Model(te.Model)
		what := "record terkait yang tidak bisa kamu lihat"
		var seen bool
		if tm != nil && !tm.IsChild {
			rr, _ := o.e.trashRecord(o.registry(), tm, decodeTrash(te.Record))
			if seen = o.e.trashCan(o.ctx, o.actor, tm, rr, "read"); seen {
				what = labelOrModel(tm) + " " + te.Name
			}
		}
		if tm == nil || tm.IsChild || tm.AppendOnly {
			return conflict("restore_blocked", "Tidak bisa dipulihkan bersama "+what+": modelnya sudah tidak ada. Pemilik bisa menghapus permanen entri itu dari Sampah, lalu memulihkan lagi.")
		}
		if _, err := o.restoreEntry(tm, &te); err != nil {
			msg := "tidak lolos pemeriksaan"
			if seen {
				var se *StatusError
				var ve *ValidationError
				var pe *PermissionError
				switch {
				case errors.As(err, &se):
					msg = se.Msg
				case errors.As(err, &ve) && len(ve.Errors) > 0:
					msg = ve.Errors[0].Message
				case errors.As(err, &pe):
					msg = "kamu tidak boleh memulihkannya"
				default:
					return err
				}
			} else if !isRefusal(err) {
				return err
			}
			return conflict("restore_blocked", "Tidak bisa dipulihkan bersama "+what+": "+msg+". Pemilik bisa menghapus permanen entri itu dari Sampah, lalu memulihkan lagi.")
		}
	}
	return nil
}

// isRefusal reports whether err is a refusal (a status, validation or permission error) rather than a failure.
func isRefusal(err error) bool {
	var se *StatusError
	var ve *ValidationError
	var pe *PermissionError
	return errors.As(err, &se) || errors.As(err, &ve) || errors.As(err, &pe)
}

// restoreEntry puts entry back as a record of m (contract 0104 §4): the caller's permission, its name, the checks a
// save runs, the row with its uid and child rows, its attachments, its restore steps, a restored version and its event.
func (o *op) restoreEntry(m *meta.Model, entry *store.TrashEntry) (*Result, error) {
	model, uid := m.Name, entry.RID
	raw := decodeTrash(entry.Record)
	rec, typeIssues := o.e.trashRecord(o.registry(), m, raw)
	if !o.e.trashCan(o.ctx, o.actor, m, rec, "read") { // hidden from the caller: as if it were not there
		return nil, trashNotFound(model, uid)
	}
	if err := o.authorize(m, "delete", o.e.Output(m, copyRecord(rec))); err != nil {
		return nil, err
	}
	if err := o.e.guardIn(o.registry(), o.ctx, o.actor, m.Name, rec, "delete"); err != nil {
		return nil, err
	}
	name := entry.Name
	rec["name"] = name
	if err := o.lockRecord(m.Name, name); err != nil {
		return nil, err
	}
	nameTaken := conflict("name_taken", fmt.Sprintf("Nama %s sudah dipakai %s lain sejak dihapus, jadi record ini tidak bisa dipulihkan dengan nama yang sama.", name, strings.ToLower(labelOrModel(m))))
	if taken, err := store.Exists(o.ctx, o.tx, o.actor.Org, m.Name, name); err != nil {
		return nil, err
	} else if taken {
		return nil, nameTaken
	}
	ds := toInt(rec["docstatus"])
	if m.IsSubmittable && ds == 1 {
		return nil, conflict("immutable", "Dokumen yang sudah diajukan tidak bisa dipulihkan dari Sampah")
	}
	// values that no longer fit their field's type (retyped since the delete) are refused, never dropped
	errs, warns := append([]Issue{}, typeIssues...), []Issue(nil)
	if m.IsSubmittable && ds == 2 { // cancelled: immutable, not recomputed, its rules held when it was live
		keepTwins(o.registry(), m, raw, rec) // its stored IDR twins come back as they were
		issues, err := o.checkValues(m, rec, "")
		if err != nil {
			return nil, err
		}
		for _, is := range issues {
			if is.Code == "link_not_found" {
				errs = append(errs, is)
			}
		}
	} else {
		o.prepare(m, rec, false)
		more, w, err := o.check(m, rec, "save")
		if err != nil {
			return nil, err
		}
		errs, warns = append(errs, more...), w
	}
	errs = o.e.restoreIssues(o.registry(), o.actor, m, rec, name, errs)
	warns = o.e.restoreIssues(o.registry(), o.actor, m, rec, name, warns)
	var gone []string
	for _, is := range errs {
		if is.Code == "link_not_found" {
			gone = append(gone, is.Message)
		}
	}
	if af := str(rec["amended_from"]); m.IsSubmittable && af != "" {
		if ok, err := store.Exists(o.ctx, o.tx, o.actor.Org, m.Name, af); err != nil {
			return nil, err
		} else if !ok {
			gone = append(gone, fmt.Sprintf("Dokumen asal: %s %s tidak ditemukan", labelOrModel(m), af))
		} else if ds == 0 {
			if err := o.oneLiveAmendment(m, af, name); err != nil {
				return nil, err
			}
		}
	}
	if len(gone) > 0 {
		return nil, &StatusError{Status: 409, Code: "link_gone", Msg: "Tidak bisa dipulihkan karena record yang ditautkan sudah tidak ada: " + strings.Join(gone, "; ") +
			". Pulihkan dulu record itu dari Sampah, atau buat lagi lalu pulihkan record ini."}
	}
	if len(errs) > 0 {
		return nil, validation(errs, warns)
	}
	if err := store.InsertRestored(o.ctx, o.tx, o.registry(), o.actor.Org, m, rec, store.Restored{RID: entry.RID, CreatedAt: str(raw["created_at"])}); err != nil {
		var pe *pg.Error
		if errors.As(err, &pe) && pe.Code == "23505" && pe.Constraint == store.TableName(m.Name)+"_pkey" {
			return nil, nameTaken
		}
		return nil, dbIssue(m, err)
	}
	delete(rec, "created_device")
	if err := store.RestoreAttachments(o.ctx, o.tx, o.actor.Org, entry.RID, entry.Attachments); err != nil {
		return nil, err
	}
	if _, err := store.DeleteTrash(o.ctx, o.tx, o.actor.Org, entry.ID); err != nil {
		return nil, err
	}
	for _, step := range restoreSteps {
		if err := step(o, m, rec); err != nil {
			return nil, err
		}
	}
	o.version(m, "restored", nil, rec)
	if err := o.event(m, rec, "restored"); err != nil {
		return nil, err
	}
	return &Result{Record: o.e.Output(m, rec), Warnings: warns}, nil
}

// restoreIssues prepares a restore's issues for a (contract 0104 §4): a link to the record itself (its own name, or a
// child row linking its parent) counts as present, since the row comes back in the same transaction, and an issue on a
// field hidden from a says so without the field's value or option.
func (e *Engine) restoreIssues(reg *meta.Registry, a Actor, m *meta.Model, rec map[string]any, name string, in []Issue) []Issue {
	out := make([]Issue, 0, len(in))
	hides := e.hidesAny(reg, a, m)
	seen := map[string]bool{} // hidden checks collapse to one issue per shown path and code: their count is not told
	for _, is := range in {
		f, val, hidden, shown := e.issueField(reg, a, m, rec, is.Field)
		if is.Code == "link_not_found" && f != nil && str(val) == name {
			if tm := reg.Model(f.To); tm != nil && tm.Name == m.Name {
				continue
			}
		}
		switch {
		case hidden:
			is.Field = shown // the nearest visible ancestor: neither the hidden field's name nor a row position
			if is.Code != "link_not_found" {
				is.Code = "hidden_check" // one code for every hidden check: neither its kind nor its count is told
			}
			key := is.Field + "\x00" + is.Code
			if seen[key] {
				continue
			}
			seen[key] = true
			if is.Code == "link_not_found" {
				is.Message = "Sebuah isian yang tidak bisa kamu lihat menautkan record yang sudah tidak ada; minta pemilik memulihkannya"
			} else {
				is.Message = "Sebuah isian yang tidak bisa kamu lihat tidak lolos pemeriksaan; minta pemilik memulihkan data ini"
			}
		case is.Code == "missing_rate" && hides: // the currency code may come from a field hidden from a
			is.Message = "Kurs wajib diisi untuk mata uang dokumen ini"
		}
		out = append(out, is)
	}
	return out
}

func labelOrModel(m *meta.Model) string {
	if l := m.Label.Text(); l != "" {
		return l
	}
	return m.Name
}

// PurgeTrash deletes one entry of Sampah for good (contract 0104 §6): the owner only, audited as trash.purged. It
// returns the entry's attachment rows; the caller removes the blobs no row and no other entry points at.
func (e *Engine) PurgeTrash(ctx context.Context, a Actor, model, uid string) ([]store.Attachment, error) {
	if !unrestricted(a) {
		return nil, Denied(model, "purge")
	}
	if err := trashKey(model, uid); err != nil {
		return nil, err
	}
	var atts []store.Attachment
	err := e.run(ctx, a, func(o *op) error {
		en, err := store.GetTrash(o.ctx, o.tx, a.Org, model, uid, true)
		if errors.Is(err, store.ErrNotFound) {
			return trashNotFound(model, uid)
		}
		if err != nil {
			return err
		}
		if _, err := store.DeleteTrash(o.ctx, o.tx, a.Org, en.ID); err != nil {
			return err
		}
		tied, err := store.DeleteTrashTied(o.ctx, o.tx, a.Org, en.RID) // what its delete cascaded to (contract 0106 §4)
		if err != nil {
			return err
		}
		atts = append(append([]store.Attachment{}, en.Attachments...), tied...)
		return store.Audit(o.ctx, o.tx, a.Org, a.ID, "trash.purged", model+"/"+en.Name,
			fmt.Sprintf("%s %s dihapus permanen dari Sampah", model, en.Name), map[string]any{"model": model, "name": en.Name, "uid": uid})
	})
	if err != nil {
		return nil, err
	}
	return atts, nil
}

// ---------- retention (contract 0104 §7)

// trashKeepDays is the default of config.rk trash.retention_days.
const trashKeepDays = 30

// TrashRetentionDays is config.rk trash.retention_days for org (orgs.<id>.config first), 1 to 3650, default 30.
func (e *Engine) TrashRetentionDays(org string) int {
	n := int(toInt(e.Reg().OrgConfig(org, "trash.retention_days")))
	switch {
	case n <= 0:
		return trashKeepDays
	case n > 3650:
		return 3650
	}
	return n
}

// Purge batches: entries per statement (they are larger than versions), and how long one purge may run.
const (
	trashPurgeBatch  = 500
	trashPurgeBudget = 30 * time.Second
)

// purgeTrash runs PurgeTrashBatch for org until nothing p selects is left or deadline (zero: none) passes, and returns
// everything the committed batches removed, also when a later batch fails, so the caller still removes their blobs.
// more reports that it stopped at the deadline with entries possibly left. Each batch is audited in its own transaction.
func (e *Engine) purgeTrash(ctx context.Context, org string, p store.TrashPurge, deadline time.Time) (all *store.PurgedTrash, more bool, err error) {
	all = &store.PurgedTrash{Org: org}
	for {
		if ctx.Err() != nil {
			return all, true, ctx.Err()
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			return all, true, nil
		}
		got, err := store.PurgeTrashBatch(ctx, e.DB, org, p, trashPurgeBatch)
		if err != nil {
			return all, true, err
		}
		all.Names = append(all.Names, got.Names...)
		all.Attachments = append(all.Attachments, got.Attachments...)
		if len(got.Names) < trashPurgeBatch {
			return all, false, nil
		}
	}
}

// ExpireTrash purges, per organisation, the entries older than its retention, trashPurgeBatch per transaction, until
// deadline (at most trashPurgeBudget from now; zero = that). Every batch is audited as trash.expired in its own
// transaction. It returns what went, also after a failed batch, so the caller can remove the blobs nothing points at any
// more. ctx must not be limited to one org (pg.WithOrg(ctx, "")).
func (e *Engine) ExpireTrash(ctx context.Context, now, deadline time.Time) ([]*store.PurgedTrash, error) {
	orgs, err := store.TrashOrgs(ctx, e.DB)
	if err != nil {
		return nil, err
	}
	if limit := time.Now().Add(trashPurgeBudget); deadline.IsZero() || deadline.After(limit) {
		deadline = limit
	}
	var out []*store.PurgedTrash
	for _, org := range orgs {
		days := e.TrashRetentionDays(org)
		got, _, err := e.purgeTrash(ctx, org, store.TrashPurge{Before: now.Add(-time.Duration(days) * 24 * time.Hour), Actor: "system", Kind: "trash.expired",
			Summary: "%d record dihapus permanen dari Sampah setelah " + strconv.Itoa(days) + " hari", Data: map[string]any{"retention_days": days}}, deadline)
		if len(got.Names) > 0 {
			out = append(out, got)
		}
		if err != nil {
			return out, err
		}
		if time.Now().After(deadline) {
			return out, nil
		}
	}
	return out, nil
}

// TrashKey names one entry of a bulk purge.
type TrashKey struct {
	Model string `json:"model"`
	UID   string `json:"uid"`
}

// trashEmptyBudget bounds one "Kosongkan Sampah" request: it answers more and the app asks again, so a large bin never
// outlives a request's time limit (a proxy, a request-only kernel's platform).
const trashEmptyBudget = 20 * time.Second

// PurgeTrashMany deletes entries of Sampah for good, for the owner (contract 0104 §6): the given entries (at most 500),
// or with all every entry (of model when it is set), "Kosongkan Sampah", for at most trashEmptyBudget (more: entries
// may be left; ask again). Each batch is audited in its own transaction (trash.purged for a selection, trash.emptied
// for all). It returns what went, also after a failed batch, so the caller removes the blobs nothing points at.
func (e *Engine) PurgeTrashMany(ctx context.Context, a Actor, keys []TrashKey, all bool, model string) (got *store.PurgedTrash, more bool, err error) {
	none := &store.PurgedTrash{Org: a.Org}
	if !unrestricted(a) {
		return none, false, Denied("trash", "purge")
	}
	p := store.TrashPurge{Actor: a.ID, Model: model}
	switch {
	case all:
		p.Kind, p.Summary = "trash.emptied", "Sampah dikosongkan: %d record dihapus permanen"
		if model != "" {
			p.Data = map[string]any{"model": model}
		}
	case len(keys) == 0 || len(keys) > 500:
		return none, false, badRequest("entries: 1 to 500 {model, uid}, or all: true")
	default:
		p.Kind, p.Summary, p.Model = "trash.purged", "%d record dihapus permanen dari Sampah", ""
		p.Keys = make([]string, 0, len(keys))
		for _, k := range keys {
			if err := trashKey(k.Model, k.UID); err != nil {
				return none, false, err
			}
			p.Keys = append(p.Keys, k.Model+"/"+k.UID)
		}
	}
	return e.purgeTrash(pg.WithOrg(ctx, a.Org), a.Org, p, time.Now().Add(trashEmptyBudget))
}
