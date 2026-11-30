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
		DeletedBy: o.actor.ID, ActorKind: kind, Via: via}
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
// has are left out), its child rows with their names, and its system columns.
func (e *Engine) trashRecord(reg *meta.Registry, m *meta.Model, raw map[string]any) store.Record {
	rec, _ := e.normalizeIn(reg, m, raw, nil, false)
	for _, k := range trashSystemKeys {
		if v, ok := raw[k]; ok && v != nil {
			rec[k] = v
		}
	}
	if m.IsSubmittable {
		rec["docstatus"] = toInt(raw["docstatus"])
	}
	return rec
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

// Bounds on one Sampah list read (contract 0104 §5): at most trashReadRows entries and trashReadBytes of stored entries,
// each charged trashRowCost on top of its size, so entries hidden from the caller cannot make one request heavy.
const (
	trashReadRows  = 1000
	trashReadBytes = 8 << 20
	trashRowCost   = 256
)

// trashItem is entry as a sees it; ok is false when a may not see it. full adds the masked record and its files.
func (e *Engine) trashItem(ctx context.Context, a Actor, reg *meta.Registry, entry store.TrashEntry, q string, full bool) (TrashItem, bool) {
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
		rec := e.trashRecord(reg, m, raw)
		if !e.trashCan(ctx, a, m, rec, "read") {
			return item, false
		}
		if l := m.Label.Text(); l != "" {
			item.ModelLabel = l
		}
		if f := m.Field(m.TitleField); f == nil || e.FieldHidden(a, m, f) {
			item.Title = "" // a title the caller cannot see is neither shown nor searched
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
	if full {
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

// TrashList lists the entries of Sampah a may see, newest first (contract 0104 §5): an entry is shown when a could
// have read the record as it was (the read grant and its if:, then the row scope), with the fields a may see now.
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
	cursor, read, rows := f.Before, 0, 0
	const batch = 100
	for {
		entries, err := store.ListTrash(ctx, e.DB, a.Org, store.TrashFilter{Model: f.Model, Q: f.Q, Before: cursor, Limit: batch})
		if err != nil {
			return nil, err
		}
		for i, en := range entries {
			cursor = en.ID
			read += len(en.Record) + trashRowCost
			rows++
			if item, ok := e.trashItem(ctx, a, reg, en, f.Q, false); ok {
				page.Data = append(page.Data, item)
			}
			more := i < len(entries)-1 || len(entries) == batch
			if len(page.Data) == limit || read >= trashReadBytes || rows >= trashReadRows {
				if more {
					next := strconv.FormatInt(en.ID, 10)
					page.Next = &next
				}
				return page, nil
			}
		}
		if len(entries) < batch {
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
	return &StatusError{404, "not_found", "Tidak ada di Sampah: " + model + " " + uid}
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
	item, ok := e.trashItem(ctx, a, e.Reg(), *en, "", true)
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
	entry, err := store.GetTrash(o.ctx, o.tx, o.actor.Org, m.Name, uid, true)
	if errors.Is(err, store.ErrNotFound) {
		return nil, trashNotFound(model, uid)
	}
	if err != nil {
		return nil, err
	}
	raw := decodeTrash(entry.Record)
	rec := o.e.trashRecord(o.registry(), m, raw)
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
	var errs, warns []Issue
	if m.IsSubmittable && ds == 2 { // cancelled: immutable, not recomputed, its rules held when it was live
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
		if errs, warns, err = o.check(m, rec, "save"); err != nil {
			return nil, err
		}
	}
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
		return nil, &StatusError{409, "link_gone", "Tidak bisa dipulihkan karena record yang ditautkan sudah tidak ada: " + strings.Join(gone, "; ") +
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
	if err := store.RestoreAttachments(o.ctx, o.tx, o.actor.Org, entry.Attachments); err != nil {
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
		atts = en.Attachments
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

// ExpireTrash purges, per organisation, the entries older than its retention, trashPurgeBatch per transaction, until
// deadline (at most trashPurgeBudget from now; zero = that). Each org's purged entries are audited as one
// trash.expired entry. It returns what went, so the caller can remove the blobs nothing points at any more. ctx must
// not be limited to one org (pg.WithOrg(ctx, "")).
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
		cutoff := now.Add(-time.Duration(e.TrashRetentionDays(org)) * 24 * time.Hour)
		all := &store.PurgedTrash{Org: org}
		for {
			if time.Now().After(deadline) || ctx.Err() != nil {
				break
			}
			p, err := store.PurgeTrashBatch(ctx, e.DB, org, cutoff, trashPurgeBatch)
			if err != nil {
				return out, err
			}
			all.Names = append(all.Names, p.Names...)
			all.Attachments = append(all.Attachments, p.Attachments...)
			if len(p.Names) < trashPurgeBatch {
				break
			}
		}
		if len(all.Names) == 0 {
			continue
		}
		out = append(out, all)
		first := all.Names
		if len(first) > 20 {
			first = first[:20]
		}
		_ = store.Audit(ctx, e.DB, org, "system", "trash.expired", "trash",
			fmt.Sprintf("%d record dihapus permanen dari Sampah setelah %d hari", len(all.Names), e.TrashRetentionDays(org)),
			map[string]any{"count": len(all.Names), "records": first, "retention_days": e.TrashRetentionDays(org)})
		if time.Now().After(deadline) || ctx.Err() != nil {
			return out, ctx.Err()
		}
	}
	return out, nil
}
