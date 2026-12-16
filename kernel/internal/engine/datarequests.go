package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Personal data requests under UU PDP (contract 0128): the owner records a person's request for a copy of their
// data, a correction or an erasure; the kernel tracks its deadline, works out which records it reaches (the subject and
// the records that link it), and carries it out. An erasure replaces personal fields in place, so invoices stay valid.

// PDPHours is 3 x 24 hours: the deadline of UU PDP Pasal 30 ayat (1) (correction) and Pasal 32 ayat (2) (access), the
// working target of an erasure (the law sets no hour limit for it), and the breach notice of Pasal 46 ayat (1).
const PDPHours = 72

const (
	dataRequestMaxRecords  = 5000 // records one request reaches, live and in Sampah (§6.1)
	dataRequestMaxValues   = 500  // erased values cleaned from what else the kernel keeps (§6.2 step 5)
	dataRequestMinValue    = 4    // shorter values are not cleaned from free text: "Ani" would rewrite unrelated text
	dataRequestMaxCorr     = 50
	dataRequestMaxVersions = 2000 // versions per record in a copy (§7)
	dataRequestMaxAudit    = 5000
	dataRequestScopeNames  = 50
	// DataRequestScrub replaces an erased value in free text the kernel keeps (comments, notices, imports, approvals).
	DataRequestScrub = "[dihapus]"
	// DataRequestErased replaces the requester and notes of the register after an erasure (§2).
	DataRequestErased = "Dihapus"
)

var dataRequestKinds = map[string]string{"access": "uu_pdp_32_2", "correction": "uu_pdp_30_1", "erasure": "target"}

// DataRequestIn is a request as the owner records it (POST /data-requests).
type DataRequestIn struct {
	Kind        string         `json:"kind"`
	Model       string         `json:"model"`
	Record      string         `json:"record"`
	Requester   string         `json:"requester"`
	Notes       string         `json:"notes"`
	ReceivedAt  string         `json:"received_at"`
	Corrections map[string]any `json:"corrections"`
}

// DataRequest is a request as the API answers it.
type DataRequest struct {
	ID          string            `json:"id"`
	Kind        string            `json:"kind"`
	State       string            `json:"state"`
	Model       string            `json:"model"`
	ModelLabel  string            `json:"model_label"`
	Record      string            `json:"record"`
	Title       string            `json:"title"`
	Requester   string            `json:"requester"`
	Notes       string            `json:"notes"`
	Corrections map[string]any    `json:"corrections"`
	ReceivedAt  string            `json:"received_at"`
	DueAt       string            `json:"due_at"`
	DueBasis    string            `json:"due_basis"`
	Overdue     bool              `json:"overdue"`
	DueInHours  int               `json:"due_in_hours"`
	CreatedBy   string            `json:"created_by"`
	CreatedAt   string            `json:"created_at"`
	ExportedAt  *string           `json:"exported_at"`
	ClosedBy    string            `json:"closed_by"`
	ClosedAt    *string           `json:"closed_at"`
	Outcome     map[string]any    `json:"outcome"`
	Reason      string            `json:"reason"`
	NotifiedAt  *string           `json:"notified_at"`
	Scope       *DataRequestScope `json:"scope,omitempty"`
}

// DataRequestCounts are the open requests, those due within 24 hours and the overdue ones (the sidebar's badge).
type DataRequestCounts struct {
	Open    int64 `json:"open"`
	DueSoon int64 `json:"due_soon"`
	Overdue int64 `json:"overdue"`
}

// DataRequestPage is a page of the register.
type DataRequestPage struct {
	Data   []DataRequest     `json:"data"`
	Next   *string           `json:"next"`
	Counts DataRequestCounts `json:"counts"`
}

// ScopeSubject is the subject record of a request as its scope shows it.
type ScopeSubject struct {
	Model   string `json:"model"`
	Name    string `json:"name"`
	Title   string `json:"title"`
	Live    bool   `json:"live"`
	InTrash int    `json:"in_trash"`
}

// ScopeGroup is the records of one model that link the subject through one field.
type ScopeGroup struct {
	Model          string   `json:"model"`
	ModelLabel     string   `json:"model_label"`
	Field          string   `json:"field"`
	Count          int      `json:"count"`
	InTrash        int      `json:"in_trash"`
	Names          []string `json:"names"`
	PersonalFields []string `json:"personal_fields"`
}

// ScopeField is one personal field of the subject model.
type ScopeField struct {
	Model string `json:"model"`
	Field string `json:"field"`
	Label string `json:"label"`
}

// DataRequestScope is what a request reaches now (contract 0128 §5.1).
type DataRequestScope struct {
	Subject        ScopeSubject `json:"subject"`
	Linked         []ScopeGroup `json:"linked"`
	PersonalFields []ScopeField `json:"personal_fields"`
	Records        int          `json:"records"`
	TooLarge       bool         `json:"too_large"`
}

// ---------- personal fields

// PersonalFields are m's personal fields that hold a value of their own (not table fields).
func PersonalFields(m *meta.Model) []*meta.Field {
	var out []*meta.Field
	for _, f := range m.Fields {
		if f.Type != "table" && f.IsPersonal() {
			out = append(out, f)
		}
	}
	return out
}

// hasPersonal reports whether m or one of its table fields' child models has a personal field.
func hasPersonal(reg *meta.Registry, m *meta.Model) bool {
	if len(PersonalFields(m)) > 0 {
		return true
	}
	for _, f := range m.Fields {
		if f.Type == "table" {
			if cm := reg.Model(f.Of); cm != nil && len(PersonalFields(cm)) > 0 {
				return true
			}
		}
	}
	return false
}

// IsSubjectModel reports whether m can be the subject of a personal data request (contract 0128 §1): a document model
// with a personal field of its own or in its child rows.
func IsSubjectModel(reg *meta.Registry, m *meta.Model) bool {
	return m != nil && !m.IsChild && hasPersonal(reg, m)
}

// personalPaths are the personal fields of m as paths: "phone", "items.recipient".
func personalPaths(reg *meta.Registry, m *meta.Model) []string {
	var out []string
	for _, f := range PersonalFields(m) {
		out = append(out, f.Name)
	}
	for _, t := range m.Fields {
		if t.Type != "table" {
			continue
		}
		if cm := reg.Model(t.Of); cm != nil {
			for _, f := range PersonalFields(cm) {
				out = append(out, t.Name+"."+f.Name)
			}
		}
	}
	return out
}

// ---------- the register

func dataRequestOwner(a Actor) error {
	if !unrestricted(a) {
		return Denied("data_request", "manage")
	}
	return nil
}

func iso(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func isoPtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := iso(*t)
	return &s
}

// subjectTitle is the subject's title field now ("" when it is not live or the model has none).
func subjectTitle(ctx context.Context, q pg.Querier, reg *meta.Registry, org string, m *meta.Model, name string) string {
	if m == nil || m.TitleField == "" || m.Field(m.TitleField) == nil {
		return ""
	}
	f := m.Field(m.TitleField)
	if f.Type == "table" || f.IsPassword() {
		return ""
	}
	rec, err := store.Get(ctx, q, reg, org, m, name)
	if err != nil {
		return ""
	}
	return str(rec[m.TitleField])
}

func (e *Engine) dataRequestOut(ctx context.Context, q pg.Querier, d *store.DataRequest) DataRequest {
	reg := e.Reg()
	now := e.Now()
	label := d.Model
	m := reg.Model(d.Model)
	if m != nil {
		label = labelOrModel(m)
	}
	corr := d.Corrections
	if corr == nil {
		corr = map[string]any{}
	}
	outcome := d.Outcome
	if outcome == nil {
		outcome = map[string]any{}
	}
	left := d.DueAt.Sub(now).Hours()
	return DataRequest{ID: d.ID, Kind: d.Kind, State: d.State, Model: d.Model, ModelLabel: label, Record: d.Record,
		Title: subjectTitle(ctx, q, reg, d.Org, m, d.Record), Requester: d.Requester, Notes: d.Notes, Corrections: corr,
		ReceivedAt: iso(d.ReceivedAt), DueAt: iso(d.DueAt), DueBasis: d.DueBasis, Overdue: d.State == "open" && now.After(d.DueAt),
		DueInHours: int(math.Floor(left)), CreatedBy: d.CreatedBy, CreatedAt: iso(d.CreatedAt), ExportedAt: isoPtr(d.ExportedAt),
		ClosedBy: d.ClosedBy, ClosedAt: isoPtr(d.ClosedAt), Outcome: outcome, Reason: d.Reason, NotifiedAt: isoPtr(d.NotifiedAt)}
}

func invalid(field, code, msg string) error {
	return &ValidationError{Errors: []Issue{{Field: field, Code: code, Message: msg}}, Warnings: []Issue{}}
}

// CreateDataRequest records a request (contract 0128 §5): the owner only; the subject must be a record of a subject
// model, live or in Sampah.
func (e *Engine) CreateDataRequest(ctx context.Context, a Actor, in DataRequestIn) (*DataRequest, error) {
	if err := dataRequestOwner(a); err != nil {
		return nil, err
	}
	reg := e.Reg()
	basis, ok := dataRequestKinds[in.Kind]
	if !ok {
		return nil, invalid("kind", "invalid", "Jenis permintaan harus access, correction atau erasure")
	}
	m := reg.Model(in.Model)
	if m == nil || m.IsChild {
		return nil, invalid("model", "unknown_model", "Jenis data tidak dikenal")
	}
	if !IsSubjectModel(reg, m) {
		return nil, &StatusError{Status: 422, Code: "not_personal",
			Msg: fmt.Sprintf("%s tidak punya isian data pribadi. Tandai isiannya dengan personal: true dulu.", labelOrModel(m))}
	}
	requester := strings.TrimSpace(in.Requester)
	if n := utf8.RuneCountInString(requester); n == 0 || n > 200 {
		return nil, invalid("requester", "length", "Tulis siapa yang meminta dan lewat apa, paling banyak 200 karakter")
	}
	notes := strings.TrimSpace(in.Notes)
	if utf8.RuneCountInString(notes) > 2000 {
		return nil, invalid("notes", "length", "Catatan paling banyak 2000 karakter")
	}
	now := e.Now()
	received := now
	if s := strings.TrimSpace(in.ReceivedAt); s != "" {
		t, err := time.Parse(time.RFC3339, s)
		if err != nil {
			return nil, invalid("received_at", "invalid", "Waktu diterima harus berformat RFC 3339, misalnya 2026-12-10T09:00:00+07:00")
		}
		if t.After(now.Add(5*time.Minute)) || t.Before(now.AddDate(-1, 0, 0)) {
			return nil, invalid("received_at", "out_of_range", "Waktu diterima tidak boleh di masa depan atau lebih dari setahun lalu")
		}
		received = t
	}
	var issues []Issue
	if in.Kind == "correction" {
		if len(in.Corrections) == 0 || len(in.Corrections) > dataRequestMaxCorr {
			return nil, invalid("corrections", "length", "Tulis 1 sampai 50 isian yang diperbaiki")
		}
		keys := make([]string, 0, len(in.Corrections))
		for k := range in.Corrections {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			f := m.Field(k)
			switch {
			case f == nil || f.Type == "table":
				issues = append(issues, Issue{Field: "corrections." + k, Code: "unknown_field", Message: fmt.Sprintf("%s tidak punya isian %s", labelOrModel(m), k)})
			case !f.IsPersonal():
				issues = append(issues, Issue{Field: "corrections." + k, Code: "not_personal", Message: fmt.Sprintf("%s bukan isian data pribadi", labelOr(f))})
			}
		}
	} else if len(in.Corrections) > 0 {
		return nil, invalid("corrections", "not_allowed", "Isian perbaikan hanya untuk permintaan perbaikan data")
	}
	if len(issues) > 0 {
		return nil, &ValidationError{Errors: issues, Warnings: []Issue{}}
	}
	d := &store.DataRequest{ID: store.NewDataRequestID(), Org: a.Org, Kind: in.Kind, Model: m.Name, Record: in.Record, Requester: requester,
		Notes: notes, Corrections: in.Corrections, ReceivedAt: received.UTC(), DueAt: received.Add(PDPHours * time.Hour).UTC(), DueBasis: basis, CreatedBy: a.ID}
	err := e.run(ctx, a, func(o *op) error {
		rid, err := store.RecordRID(o.ctx, o.tx, a.Org, m.Name, in.Record)
		switch {
		case err == nil:
			if rid == "" {
				rid, _ = store.FillRID(o.ctx, o.tx, a.Org, m.Name, in.Record)
			}
		case errors.Is(err, store.ErrNotFound):
			bin, err := store.TrashOfName(o.ctx, o.tx, a.Org, m.Name, in.Record)
			if err != nil {
				return err
			}
			if len(bin) == 0 {
				return notFound(m.Name + " " + in.Record)
			}
			if in.Kind == "correction" {
				return conflict("in_trash", fmt.Sprintf("%s %s ada di Sampah. Pulihkan dulu sebelum memperbaiki datanya.", labelOrModel(m), in.Record))
			}
			rid = bin[0].RID
		default:
			return err
		}
		d.RID = rid
		if err := store.InsertDataRequest(o.ctx, o.tx, d); err != nil {
			return err
		}
		return store.Audit(o.ctx, o.tx, a.Org, a.ID, "data_request.created", "data_request/"+d.ID,
			fmt.Sprintf("permintaan data pribadi (%s) untuk %s %s dicatat", d.Kind, m.Name, d.Record),
			map[string]any{"kind": d.Kind, "model": m.Name, "record": d.Record, "due_at": iso(d.DueAt)})
	})
	if err != nil {
		return nil, err
	}
	out := e.dataRequestOut(ctx, e.DB, d)
	return &out, nil
}

// ListDataRequests answers the register, newest first, with the open counts.
func (e *Engine) ListDataRequests(ctx context.Context, a Actor, state, before string, limit int) (*DataRequestPage, error) {
	if err := dataRequestOwner(a); err != nil {
		return nil, err
	}
	switch state {
	case "", "open", "done", "rejected":
	default:
		return nil, badRequest("state must be open, done or rejected")
	}
	var cur int64
	if before != "" {
		n, err := strconv.ParseInt(before, 10, 64)
		if err != nil || n <= 0 {
			return nil, badRequest("before must be the next of the previous page")
		}
		cur = n
	}
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	rows, err := store.ListDataRequests(ctx, e.DB, a.Org, state, cur, limit)
	if err != nil {
		return nil, err
	}
	page := &DataRequestPage{Data: make([]DataRequest, 0, len(rows))}
	for i := range rows {
		page.Data = append(page.Data, e.dataRequestOut(ctx, e.DB, &rows[i]))
	}
	if len(rows) == limit {
		s := strconv.FormatInt(rows[len(rows)-1].Seq, 10)
		page.Next = &s
	}
	if page.Counts.Open, page.Counts.DueSoon, page.Counts.Overdue, err = store.DataRequestCounts(ctx, e.DB, a.Org, e.Now(), 24*time.Hour); err != nil {
		return nil, err
	}
	return page, nil
}

func (e *Engine) loadDataRequest(ctx context.Context, q pg.Querier, a Actor, id string, lock bool) (*store.DataRequest, error) {
	d, err := store.GetDataRequest(ctx, q, a.Org, id, lock)
	if errors.Is(err, store.ErrNotFound) {
		return nil, notFound("data request " + id)
	}
	return d, err
}

// GetDataRequest answers one request with its scope.
func (e *Engine) GetDataRequest(ctx context.Context, a Actor, id string) (*DataRequest, error) {
	if err := dataRequestOwner(a); err != nil {
		return nil, err
	}
	d, err := e.loadDataRequest(ctx, e.DB, a, id, false)
	if err != nil {
		return nil, err
	}
	out := e.dataRequestOut(ctx, e.DB, d)
	r, err := e.reachOf(ctx, e.DB, e.Reg(), d, false)
	if err != nil && !isRefusal(err) {
		return nil, err
	}
	if r != nil {
		out.Scope = r.scope(e.Reg(), ctx, e.DB, d.Org)
	}
	return &out, nil
}

// RejectDataRequest closes an open request with the owner's reason (contract 0128 §5).
func (e *Engine) RejectDataRequest(ctx context.Context, a Actor, id, reason string) (*DataRequest, error) {
	if err := dataRequestOwner(a); err != nil {
		return nil, err
	}
	reason = strings.TrimSpace(reason)
	if n := utf8.RuneCountInString(reason); n == 0 || n > 1000 {
		return nil, invalid("reason", "length", "Tulis alasan penolakan, paling banyak 1000 karakter")
	}
	var d *store.DataRequest
	err := e.run(ctx, a, func(o *op) error {
		var err error
		if d, err = e.loadDataRequest(o.ctx, o.tx, a, id, true); err != nil {
			return err
		}
		if d.State != "open" {
			return notOpen()
		}
		now := e.Now().UTC()
		d.State, d.Reason, d.ClosedBy, d.ClosedAt = "rejected", reason, a.ID, &now
		if err := store.SaveDataRequest(o.ctx, o.tx, d); err != nil {
			return err
		}
		return store.Audit(o.ctx, o.tx, a.Org, a.ID, "data_request.rejected", "data_request/"+d.ID,
			fmt.Sprintf("permintaan data pribadi (%s) untuk %s %s ditolak", d.Kind, d.Model, d.Record), map[string]any{"kind": d.Kind, "model": d.Model, "record": d.Record})
	})
	if err != nil {
		return nil, err
	}
	out := e.dataRequestOut(ctx, e.DB, d)
	return &out, nil
}

// MarkDataRequestNotified records that the person was told the result (Pasal 30 ayat (2), Pasal 45); once.
func (e *Engine) MarkDataRequestNotified(ctx context.Context, a Actor, id string) (*DataRequest, error) {
	if err := dataRequestOwner(a); err != nil {
		return nil, err
	}
	var d *store.DataRequest
	err := e.run(ctx, a, func(o *op) error {
		var err error
		if d, err = e.loadDataRequest(o.ctx, o.tx, a, id, true); err != nil {
			return err
		}
		if d.State == "open" {
			return conflict("still_open", "Selesaikan atau tolak permintaannya dulu, baru tandai pemohon sudah diberi tahu.")
		}
		if d.NotifiedAt != nil {
			return nil
		}
		now := e.Now().UTC()
		d.NotifiedAt = &now
		if err := store.SaveDataRequest(o.ctx, o.tx, d); err != nil {
			return err
		}
		return store.Audit(o.ctx, o.tx, a.Org, a.ID, "data_request.notified", "data_request/"+d.ID,
			fmt.Sprintf("pemohon permintaan data pribadi %s diberi tahu hasilnya", d.ID), map[string]any{"kind": d.Kind})
	})
	if err != nil {
		return nil, err
	}
	out := e.dataRequestOut(ctx, e.DB, d)
	return &out, nil
}

func notOpen() error {
	return conflict("not_open", "Permintaan ini sudah selesai atau ditolak.")
}

// ---------- what a request reaches (contract 0128 §6.1)

type reachRec struct {
	m   *meta.Model
	rec store.Record
	rid string
}

type reachBin struct {
	m     *meta.Model
	entry store.TrashEntry
	rec   map[string]any // the entry's record, decoded
}

type reachGroup struct {
	ref   store.LinkRef
	names []string
	bin   int
}

type reach struct {
	subject    *meta.Model
	name       string
	live       *reachRec
	subjectBin *store.TrashEntry
	linked     []reachRec
	bins       []reachBin
	groups     []reachGroup
	total      int
	tooLarge   bool
}

// linksSubject reports whether a stored record links name through r.
func linksSubject(r store.LinkRef, rec map[string]any, name string) bool {
	if r.Table == nil {
		if r.Multi() {
			for _, v := range store.MultilinkNames(rec[r.Field.Name]) {
				if v == name {
					return true
				}
			}
			return false
		}
		return str(rec[r.Field.Name]) == name
	}
	for _, row := range rows(rec[r.Table.Name]) {
		if str(row[r.Field.Name]) == name {
			return true
		}
	}
	return false
}

func decodeRecord(b json.RawMessage) map[string]any {
	out := map[string]any{}
	_ = json.Unmarshal(b, &out)
	return out
}

// reachOf works out what request d reaches: the subject (live, locked with lock) and its Sampah entry, the records of
// every installed document model that link it and the Sampah entries of those models that do. Past
// dataRequestMaxRecords it stops with tooLarge set (records are not loaded then).
func (e *Engine) reachOf(ctx context.Context, q pg.Querier, reg *meta.Registry, d *store.DataRequest, lock bool) (*reach, error) {
	m := reg.Model(d.Model)
	if m == nil {
		return nil, conflict("model_gone", fmt.Sprintf("Jenis data %s sudah tidak ada di aplikasi ini.", d.Model))
	}
	r := &reach{subject: m, name: d.Record}
	get := store.Get
	if lock {
		get = store.GetForUpdate
	}
	rec, err := get(ctx, q, reg, d.Org, m, d.Record)
	switch {
	case err == nil:
		rid := str(rec[store.RIDKey])
		if d.RID != "" && rid != "" && rid != d.RID {
			return nil, conflict("subject_changed", fmt.Sprintf("%s %s sekarang record lain dari yang diminta. Catat permintaan baru bila perlu.", labelOrModel(m), d.Record))
		}
		r.live = &reachRec{m: m, rec: rec, rid: rid}
		r.total++
	case !errors.Is(err, store.ErrNotFound):
		return nil, err
	}
	if d.RID != "" {
		en, err := store.TrashByRID(ctx, q, d.Org, d.RID)
		if err == nil && en.Model == m.Name {
			r.subjectBin = en
			r.total++
		} else if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
	}
	seen := map[string]bool{}
	models := map[string][]store.LinkRef{}
	var order []string
	for _, ref := range store.LinkRefs(reg, m.Name) {
		if ref.Model.Name == m.Name {
			continue // a customer another customer refers to: those records are other people (contract 0128 §1)
		}
		names, err := store.LinkingNames(ctx, q, d.Org, ref, d.Record, store.LinkQuery{}, dataRequestMaxRecords+1)
		if err != nil {
			return nil, err
		}
		g := reachGroup{ref: ref, names: names}
		r.groups = append(r.groups, g)
		if _, ok := models[ref.Model.Name]; !ok {
			order = append(order, ref.Model.Name)
		}
		models[ref.Model.Name] = append(models[ref.Model.Name], ref)
		for _, n := range names {
			k := ref.Model.Name + "/" + n
			if seen[k] {
				continue
			}
			seen[k] = true
			r.total++
		}
	}
	if r.total > dataRequestMaxRecords {
		r.tooLarge = true
		return r, nil
	}
	// Sampah entries of the linking models whose record links the subject
	for _, mn := range order {
		lm := reg.Model(mn)
		entries, err := store.TrashOfModel(ctx, q, d.Org, mn)
		if err != nil {
			return nil, err
		}
		for _, en := range entries {
			if en.RID == d.RID || (r.subjectBin != nil && en.CascadeOf == r.subjectBin.RID) {
				continue // the subject's own entry, or one its delete cascaded to (purged with it)
			}
			raw := decodeRecord(en.Record)
			for gi := range r.groups {
				g := &r.groups[gi]
				if g.ref.Model.Name == mn && linksSubject(g.ref, raw, d.Record) {
					g.bin++
				}
			}
			for _, ref := range models[mn] {
				if linksSubject(ref, raw, d.Record) {
					r.bins = append(r.bins, reachBin{m: lm, entry: en, rec: raw})
					r.total++
					break
				}
			}
			if r.total > dataRequestMaxRecords {
				r.tooLarge = true
				return r, nil
			}
		}
	}
	// the linked live records, in model then name order, locked with lock
	keys := make([]string, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		i := strings.IndexByte(k, '/')
		lm := reg.Model(k[:i])
		rec, err := get(ctx, q, reg, d.Org, lm, k[i+1:])
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		r.linked = append(r.linked, reachRec{m: lm, rec: rec, rid: str(rec[store.RIDKey])})
	}
	return r, nil
}

func (r *reach) scope(reg *meta.Registry, ctx context.Context, q pg.Querier, org string) *DataRequestScope {
	s := &DataRequestScope{Subject: ScopeSubject{Model: r.subject.Name, Name: r.name, Live: r.live != nil}, Linked: []ScopeGroup{},
		PersonalFields: []ScopeField{}, Records: r.total, TooLarge: r.tooLarge}
	if r.subjectBin != nil {
		s.Subject.InTrash = 1
	}
	if r.live != nil && r.subject.TitleField != "" {
		s.Subject.Title = str(r.live.rec[r.subject.TitleField])
	}
	for _, f := range PersonalFields(r.subject) {
		s.PersonalFields = append(s.PersonalFields, ScopeField{Model: r.subject.Name, Field: f.Name, Label: labelOr(f)})
	}
	for _, t := range r.subject.Fields {
		if t.Type != "table" {
			continue
		}
		if cm := reg.Model(t.Of); cm != nil {
			for _, f := range PersonalFields(cm) {
				s.PersonalFields = append(s.PersonalFields, ScopeField{Model: r.subject.Name, Field: t.Name + "." + f.Name, Label: labelOr(t) + " · " + labelOr(f)})
			}
		}
	}
	for _, g := range r.groups {
		if len(g.names) == 0 && g.bin == 0 {
			continue
		}
		names := g.names
		if len(names) > dataRequestScopeNames {
			names = names[:dataRequestScopeNames]
		}
		pp := personalPaths(reg, g.ref.Model)
		if pp == nil {
			pp = []string{}
		}
		s.Linked = append(s.Linked, ScopeGroup{Model: g.ref.Model.Name, ModelLabel: labelOrModel(g.ref.Model), Field: g.ref.Path(),
			Count: len(g.names), InTrash: g.bin, Names: append([]string{}, names...), PersonalFields: pp})
	}
	return s
}

// ---------- the erasure (contract 0128 §6.2)

var textTypes = map[string]bool{"data": true, "text": true, "markdown": true, "richtext": true}
var fileTypes = map[string]bool{"attach": true, "image": true, "signature": true}

// markerHex is the start of a SHA-256 over the request, the record, the row and the field: the same for a retry,
// different per record.
func markerHex(req, model, name, row, field string) string {
	h := sha256.Sum256([]byte(req + "\x00" + model + "\x00" + name + "\x00" + row + "\x00" + field))
	return hex.EncodeToString(h[:4])
}

// erasedValue is what an erasure stores in personal field f: a marker for text fields and a required e-mail, empty
// (nil) for every other type.
func erasedValue(f *meta.Field, req, model, name, row string) any {
	h := markerHex(req, model, name, row, f.Name)
	switch {
	case textTypes[f.Type]:
		return "Dihapus-" + h
	case f.Type == "email" && f.Required:
		return "dihapus-" + h + "@dihapus.invalid"
	}
	return nil
}

// isEmpty reports whether a stored value is empty.
func isEmpty(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case string:
		return x == ""
	case []any:
		return len(x) == 0
	case map[string]any:
		return len(x) == 0
	}
	return false
}

// eraser collects one erasure's work: the values it replaced (to clean from free text), the attachment ids of personal
// file fields, and counts.
type eraser struct {
	req    string
	values map[string]bool
	list   []string // values, longest first, at most dataRequestMaxValues (finish)
	files  []string
	fields int
}

// collect keeps the values the personal fields of rec (a document of m with its child rows) hold, before anything is
// replaced, so that every record the erasure reaches is cleaned of every value.
func (er *eraser) collect(reg *meta.Registry, m *meta.Model, rec map[string]any) {
	for _, f := range PersonalFields(m) {
		er.keepField(f, rec[f.Name])
	}
	for _, t := range m.Fields {
		if t.Type != "table" {
			continue
		}
		if cm := reg.Model(t.Of); cm != nil {
			for _, row := range rows(rec[t.Name]) {
				er.collect(reg, cm, row)
			}
		}
	}
}

// finish orders the collected values longest first (a value containing another is replaced whole) and bounds them.
func (er *eraser) finish() {
	er.list = make([]string, 0, len(er.values))
	for v := range er.values {
		er.list = append(er.list, v)
	}
	sort.Slice(er.list, func(i, j int) bool {
		if len(er.list[i]) != len(er.list[j]) {
			return len(er.list[i]) > len(er.list[j])
		}
		return er.list[i] < er.list[j]
	})
	if len(er.list) > dataRequestMaxValues {
		er.list = er.list[:dataRequestMaxValues]
	}
}

// keepField keeps the value of personal field f: a password's hash is no text anyone typed (contract 0111), and a
// richtext's words are kept as text too, so a plain note that repeats them is cleaned (contract 0128 x 0111).
func (er *eraser) keepField(f *meta.Field, v any) {
	if f.IsPassword() {
		return
	}
	er.keep(v)
	if s, ok := v.(string); ok && f.Type == "richtext" {
		er.keep(richTextWords(s))
	}
}

var htmlTag = regexp.MustCompile(`<[^>]*>`)

// richTextWords is the text of a richtext value: tags dropped, entities read, spaces collapsed.
func richTextWords(s string) string {
	return strings.Join(strings.Fields(html.UnescapeString(htmlTag.ReplaceAllString(s, " "))), " ")
}

// htmlEscaped adds each value as a richtext field stores it (& < > " ' escaped) when that differs.
func htmlEscaped(values []string) []string {
	out := append([]string{}, values...)
	for _, v := range values {
		if e := html.EscapeString(v); e != v {
			out = append(out, e)
		}
	}
	return out
}

func (er *eraser) keep(v any) {
	s, ok := v.(string)
	if !ok || utf8.RuneCountInString(strings.TrimSpace(s)) < dataRequestMinValue || strings.HasPrefix(s, "Dihapus-") || strings.HasPrefix(s, "dihapus-") {
		return
	}
	er.values[strings.TrimSpace(s)] = true
}

// fieldsOf replaces the personal fields of m in rec (a document or a child row) in place, and returns the new values
// of the fields that changed.
func (er *eraser) fieldsOf(m *meta.Model, rec map[string]any, model, name, row string) map[string]any {
	out := map[string]any{}
	for _, f := range PersonalFields(m) {
		cur := rec[f.Name]
		next := erasedValue(f, er.req, model, name, row)
		if isEmpty(cur) || next != nil && str(cur) == str(next) {
			continue // nothing personal to replace: an empty field stays empty
		}
		er.keepField(f, cur)
		if fileTypes[f.Type] {
			if s := strings.TrimSpace(str(cur)); s != "" {
				er.files = append(er.files, s)
			}
		}
		out[f.Name] = next
		if next == nil {
			rec[f.Name] = store.Zero(f)
		} else {
			rec[f.Name] = next
		}
		er.fields++
	}
	// free text the owner typed into the record's other text fields ("antar ke rumah Bu Sari") loses the values too
	for _, f := range m.Fields {
		if !textTypes[f.Type] || f.IsPersonal() || len(er.list) == 0 {
			continue
		}
		if cur, ok := rec[f.Name].(string); ok {
			values := er.list
			if f.Type == "richtext" { // its text is stored HTML-escaped (contract 0111)
				values = htmlEscaped(er.list)
			}
			if next, changed := store.ScrubValues(cur, values, DataRequestScrub); changed {
				out[f.Name], rec[f.Name] = next, next
				er.fields++
			}
		}
	}
	return out
}

type rowChange2 struct {
	table *meta.Field
	cm    *meta.Model
	row   string
	idx   int64
	vals  map[string]any
}

// record replaces the personal fields of document rec of m and of its child rows in place. It returns the changes of
// the document and of each child row.
func (er *eraser) record(reg *meta.Registry, m *meta.Model, rec map[string]any) (map[string]any, []rowChange2) {
	name := str(rec["name"])
	top := er.fieldsOf(m, rec, m.Name, name, "")
	var rowsOut []rowChange2
	for _, t := range m.Fields {
		if t.Type != "table" {
			continue
		}
		cm := reg.Model(t.Of)
		if cm == nil || len(PersonalFields(cm)) == 0 {
			continue
		}
		for _, row := range rows(rec[t.Name]) {
			if ch := er.fieldsOf(cm, row, m.Name, name, str(row["name"])); len(ch) > 0 {
				rowsOut = append(rowsOut, rowChange2{table: t, cm: cm, row: str(row["name"]), idx: toInt(row["idx"]), vals: ch})
			}
		}
	}
	return top, rowsOut
}

// scrubChanges rewrites one stored version so that m's personal fields carry no value (contract 0128 §6.2 step 1):
// a field's change becomes {"changed": true}, a child row's values lose the personal keys and a changed row's personal
// fields become {"changed": true}.
func scrubChanges(reg *meta.Registry, m *meta.Model, b []byte, values []string) ([]byte, bool) {
	var cs map[string]any
	if json.Unmarshal(b, &cs) != nil || cs == nil {
		return b, false
	}
	changed := false
	mark := func(fields map[string]any, personal map[string]bool) {
		for k, v := range fields {
			if !personal[k] {
				continue
			}
			if fm, ok := v.(map[string]any); ok && len(fm) == 1 && fm["changed"] == true {
				continue
			}
			fields[k] = map[string]any{"changed": true}
			changed = true
		}
	}
	set := func(mm *meta.Model) map[string]bool {
		out := map[string]bool{}
		for _, f := range PersonalFields(mm) {
			out[f.Name] = true
		}
		return out
	}
	if fs, ok := cs["fields"].(map[string]any); ok {
		mark(fs, set(m))
	}
	if ts, ok := cs["tables"].(map[string]any); ok {
		for tn, tv := range ts {
			tf := m.Field(tn)
			if tf == nil || tf.Type != "table" {
				continue
			}
			cm := reg.Model(tf.Of)
			if cm == nil {
				continue
			}
			personal := set(cm)
			if len(personal) == 0 {
				continue
			}
			tc, _ := tv.(map[string]any)
			for _, kind := range []string{"added", "removed"} {
				for _, rv := range asSlice(tc[kind]) {
					row, _ := rv.(map[string]any)
					vals, _ := row["values"].(map[string]any)
					for k := range vals {
						if personal[k] {
							delete(vals, k)
							changed = true
						}
					}
				}
			}
			for _, rv := range asSlice(tc["changed"]) {
				row, _ := rv.(map[string]any)
				if fs, ok := row["fields"].(map[string]any); ok {
					mark(fs, personal)
				}
			}
		}
	}
	// the erased values in any other text the version kept (a note that named the person)
	if len(values) > 0 && scrubLeaves(cs, values) {
		changed = true
	}
	if !changed {
		return b, false
	}
	out, err := json.Marshal(cs)
	if err != nil {
		return b, false
	}
	return out, true
}

// scrubLeaves replaces values in every string of v (decoded JSON: maps and lists) in place, keys excluded.
func scrubLeaves(v any, values []string) bool {
	changed := false
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			if s, ok := e.(string); ok {
				if n, c := store.ScrubValues(s, values, DataRequestScrub); c {
					x[k], changed = n, true
				}
				continue
			}
			changed = scrubLeaves(e, values) || changed
		}
	case []any:
		for i, e := range x {
			if s, ok := e.(string); ok {
				if n, c := store.ScrubValues(s, values, DataRequestScrub); c {
					x[i], changed = n, true
				}
				continue
			}
			changed = scrubLeaves(e, values) || changed
		}
	}
	return changed
}

func asSlice(v any) []any {
	l, _ := v.([]any)
	return l
}

// anonymisedVersion is the version an erasure writes for a record it changed: its personal fields as changed only.
func anonymisedVersion(top map[string]any, rowsOut []rowChange2) json.RawMessage {
	cs := map[string]any{}
	if len(top) > 0 {
		fs := map[string]any{}
		for k := range top {
			fs[k] = map[string]any{"changed": true}
		}
		cs["fields"] = fs
	}
	if len(rowsOut) > 0 {
		ts := map[string]any{}
		for _, rc := range rowsOut {
			tc, _ := ts[rc.table.Name].(map[string]any)
			if tc == nil {
				tc = map[string]any{"changed": []any{}}
				ts[rc.table.Name] = tc
			}
			fs := map[string]any{}
			for k := range rc.vals {
				fs[k] = map[string]any{"changed": true}
			}
			tc["changed"] = append(tc["changed"].([]any), map[string]any{"row": rc.row, "idx": rc.idx, "fields": fs})
		}
		cs["tables"] = ts
	}
	b, _ := json.Marshal(cs)
	return b
}

// noticeLink is the link a notice about a record carries (engine/notices.go).
func noticeLink(model, name string) string { return "/app/#/r/" + model + "/" + name }

// CompleteResult is what completing a request did: the request and, for an erasure, the attachment rows whose blobs
// the caller removes after the commit when nothing else points at them.
type CompleteResult struct {
	Request     *DataRequest
	Attachments []store.Attachment
}

// CompleteDataRequest carries out an open request (contract 0128 §6): an erasure, a correction through the engine, or
// the hand-over of a copy already downloaded.
func (e *Engine) CompleteDataRequest(ctx context.Context, a Actor, id string) (*CompleteResult, error) {
	if err := dataRequestOwner(a); err != nil {
		return nil, err
	}
	var d *store.DataRequest
	var atts []store.Attachment
	err := e.run(ctx, a, func(o *op) error {
		atts = nil
		var err error
		if d, err = e.loadDataRequest(o.ctx, o.tx, a, id, true); err != nil {
			return err
		}
		if d.State != "open" {
			return notOpen()
		}
		now := e.Now().UTC()
		switch d.Kind {
		case "access":
			if d.ExportedAt == nil {
				return conflict("not_exported", "Unduh salinannya dulu, lalu tandai sudah diserahkan.")
			}
			r, err := e.reachOf(o.ctx, o.tx, o.registry(), d, false)
			if err != nil {
				return err
			}
			d.Outcome = map[string]any{"records": r.total}
		case "correction":
			if _, err := o.update(d.Model, d.Record, copyRecord(d.Corrections), true, true); err != nil {
				return err
			}
			d.Outcome = map[string]any{"fields": len(d.Corrections)}
		case "erasure":
			out, got, err := o.erase(d)
			if err != nil {
				return err
			}
			d.Outcome, atts = out, got
			d.Requester = DataRequestErased
			if d.Notes != "" {
				d.Notes = DataRequestErased
			}
		}
		d.State, d.ClosedBy, d.ClosedAt = "done", a.ID, &now
		if err := store.SaveDataRequest(o.ctx, o.tx, d); err != nil {
			return err
		}
		data := map[string]any{"kind": d.Kind, "model": d.Model, "record": d.Record, "uid": d.RID}
		for k, v := range d.Outcome {
			data[k] = v
		}
		return store.Audit(o.ctx, o.tx, a.Org, a.ID, "data_request.completed", "data_request/"+d.ID,
			fmt.Sprintf("permintaan data pribadi (%s) untuk %s %s selesai", d.Kind, d.Model, d.Record), data)
	})
	if err != nil {
		return nil, err
	}
	out := e.dataRequestOut(ctx, e.DB, d)
	return &CompleteResult{Request: &out, Attachments: atts}, nil
}

// erase carries out an erasure inside the unit of work (contract 0128 §6.2) and returns its outcome and the attachment
// rows it removed.
func (o *op) erase(d *store.DataRequest) (map[string]any, []store.Attachment, error) {
	reg := o.registry()
	org := o.actor.Org
	r, err := o.e.reachOf(o.ctx, o.tx, reg, d, true)
	if err != nil {
		return nil, nil, err
	}
	if r.tooLarge {
		return nil, nil, conflict("request_too_large", "Data orang ini ada di lebih dari 5.000 record; hubungi kami.")
	}
	er := &eraser{req: d.ID, values: map[string]bool{}}
	var atts []store.Attachment
	var versions, comments, trash, notices, accessLog, errorLog, scriptRuns, schedules, messages int64
	records := 0
	byModel := map[string][]string{} // live records the erasure reaches: comments, approvals
	var links, targets, rids []string
	kind, via, device := o.attribution()

	// 1. live records: the subject, then the linked records; first every value they and the Sampah entries hold
	live := r.linked
	if r.live != nil {
		live = append([]reachRec{*r.live}, live...)
	}
	for _, lr := range live {
		er.collect(reg, lr.m, lr.rec)
	}
	var subjectRaw map[string]any
	if r.subjectBin != nil {
		subjectRaw = decodeRecord(r.subjectBin.Record)
		er.collect(reg, r.subject, subjectRaw)
	}
	for _, b := range r.bins {
		er.collect(reg, b.m, b.rec)
	}
	er.finish()
	for _, lr := range live {
		name := str(lr.rec["name"])
		byModel[lr.m.Name] = append(byModel[lr.m.Name], name)
		links = append(links, noticeLink(lr.m.Name, name))
		targets = append(targets, lr.m.Name+"/"+name)
		if lr.rid != "" {
			rids = append(rids, lr.m.Name+"\x00"+lr.rid)
		}
		top, rowsOut := er.record(reg, lr.m, lr.rec)
		if len(top) == 0 && len(rowsOut) == 0 {
			continue
		}
		if _, err := store.AnonymiseRecord(o.ctx, o.tx, org, lr.m, name, top); err != nil {
			return nil, nil, err
		}
		for _, rc := range rowsOut {
			if err := store.AnonymiseChildRow(o.ctx, o.tx, org, rc.cm, name, rc.table.Name, rc.row, rc.vals); err != nil {
				return nil, nil, err
			}
		}
		records++
		o.touched[lr.m.Name] = true
		if lr.m.TrackChanges && lr.rid != "" {
			o.hist.versions = append(o.hist.versions, store.NewVersion{Model: lr.m.Name, RID: lr.rid, Name: name, Op: "anonymised",
				Actor: o.actor.ID, ActorKind: kind, Via: via, Device: device, Changes: anonymisedVersion(top, rowsOut)})
		}
		if err := store.Notify(o.ctx, o.tx, store.Event{Type: "record", Org: org, Model: lr.m.Name, Name: name, Op: "anonymised"}); err != nil {
			return nil, nil, err
		}
	}
	// 2. Sampah: the subject's entry is purged with what its delete cascaded to; linked entries are anonymised
	if r.subjectBin != nil {
		if _, err := store.DeleteTrash(o.ctx, o.tx, org, r.subjectBin.ID); err != nil {
			return nil, nil, err
		}
		tied, err := store.DeleteTrashTied(o.ctx, o.tx, org, r.subjectBin.RID)
		if err != nil {
			return nil, nil, err
		}
		atts = append(append(atts, r.subjectBin.Attachments...), tied...)
		rids = append(rids, r.subject.Name+"\x00"+r.subjectBin.RID)
		er.record(reg, r.subject, subjectRaw) // its personal file fields' ids, so the rows go with it
		trash++
	}
	for _, b := range r.bins {
		rids = append(rids, b.m.Name+"\x00"+b.entry.RID)
		top, rowsOut := er.record(reg, b.m, b.rec)
		if len(top) == 0 && len(rowsOut) == 0 {
			continue
		}
		drop := map[string]bool{}
		for _, id := range er.files {
			drop[id] = true
		}
		var keep []store.Attachment
		for _, at := range b.entry.Attachments {
			if drop[at.ID] {
				atts = append(atts, at)
				continue
			}
			keep = append(keep, at)
		}
		enc, err := json.Marshal(b.rec)
		if err != nil {
			return nil, nil, err
		}
		if err := store.UpdateTrashEntry(o.ctx, o.tx, org, b.entry.ID, enc, keep); err != nil {
			return nil, nil, err
		}
		trash++
	}
	// 3. history: every version of every incarnation the erasure reached
	sort.Strings(rids)
	for i, k := range rids {
		if i > 0 && rids[i-1] == k {
			continue
		}
		j := strings.IndexByte(k, 0)
		vm := reg.Model(k[:j])
		if vm == nil {
			continue
		}
		n, err := store.RewriteVersions(o.ctx, o.tx, org, k[j+1:], func(b []byte) ([]byte, bool) { return scrubChanges(reg, vm, b, er.list) })
		if err != nil {
			return nil, nil, err
		}
		versions += n
	}
	// 4. comments: the subject's go, linked records' are cleaned below; attachments: the subject's own and personal files
	subjectRID := d.RID
	if n, err := store.HardDeleteRecordComments(o.ctx, o.tx, org, r.subject.Name, d.Record, subjectRID); err != nil {
		return nil, nil, err
	} else {
		comments += n
	}
	if r.live != nil {
		got, err := store.DeleteRecordAttachments(o.ctx, o.tx, org, r.subject.Name, d.Record)
		if err != nil {
			return nil, nil, err
		}
		atts = append(atts, got...)
	}
	if got, err := store.DeleteAttachmentsByID(o.ctx, o.tx, org, er.files); err != nil {
		return nil, nil, err
	} else {
		atts = append(atts, got...)
	}
	// 5. what else the kernel keeps: by value, bounded
	values := er.list
	// background report results (contract 0154 §4) may hold the person's data: every run of the organisation goes
	if err := store.DropReportRuns(o.ctx, o.tx, org); err != nil {
		return nil, nil, err
	}
	delete(byModel, r.subject.Name) // the subject's comments are gone already
	if len(values) > 0 {
		n, err := store.ScrubComments(o.ctx, o.tx, org, byModel, values, DataRequestScrub)
		if err != nil {
			return nil, nil, err
		}
		comments += n
		if notices, err = store.ScrubNotices(o.ctx, o.tx, org, links, values, DataRequestScrub); err != nil {
			return nil, nil, err
		}
		approvals := copyNames(byModel)
		approvals[r.subject.Name] = []string{d.Record}
		if _, err := store.ScrubApprovals(o.ctx, o.tx, org, approvals, values, DataRequestScrub); err != nil {
			return nil, nil, err
		}
		if _, err := store.ScrubImports(o.ctx, o.tx, org, values, DataRequestScrub); err != nil {
			return nil, nil, err
		}
		// a bulk edit that ran over one of the records (0119) and the access log's searches and filters (0123)
		if _, err := store.ScrubBulkEdits(o.ctx, o.tx, org, approvals, values, DataRequestScrub); err != nil {
			return nil, nil, err
		}
		models := make([]string, 0, len(approvals))
		for mn := range approvals {
			models = append(models, mn)
		}
		sort.Strings(models)
		if accessLog, err = store.ScrubAccessLog(o.ctx, o.tx, org, models, values, DataRequestScrub); err != nil {
			return nil, nil, err
		}
		// a failure that quoted one of the values in the error log (0131)
		if errorLog, err = store.ScrubErrorLog(o.ctx, o.tx, org, values, DataRequestScrub); err != nil {
			return nil, nil, err
		}
		// a script run that logged or threw with one of the values (0108 §7)
		if scriptRuns, err = store.ScrubScriptRuns(o.ctx, o.tx, org, values, DataRequestScrub); err != nil {
			return nil, nil, err
		}
		// an SMS or WhatsApp message queued to the person (0136 §4): the number as the step sent it (digits only)
		if messages, err = store.ScrubMessageCalls(o.ctx, o.tx, org, messageCalls(reg), withPhoneDigits(values), DataRequestScrub); err != nil {
			return nil, nil, err
		}
	}
	// an erased member record (0056): the member leaves every delivery recipient list, their sends go (0121)
	if mr := memberRecord(reg); mr != nil && mr.Name == r.subject.Name {
		n, err := store.RemoveMembersFromSchedules(o.ctx, o.tx, org, d.Record)
		if err != nil {
			return nil, nil, err
		}
		schedules = n
	}
	if _, err := store.DeleteIdempotencyFor(o.ctx, o.tx, org, targets); err != nil {
		return nil, nil, err
	}
	return map[string]any{"records": records, "fields": er.fields, "versions": versions, "comments": comments,
		"attachments": len(atts), "trash": trash, "notices": notices, "access_log": accessLog, "error_log": errorLog, "script_runs": scriptRuns, "schedules": schedules, "messages": messages}, atts, nil
}

// messageCalls are the connector actions system.rk names to send SMS and WhatsApp messages (contracts 0116 §10, 0136 §4).
func messageCalls(reg *meta.Registry) []string {
	var out []string
	for _, ch := range []string{"sms", "whatsapp"} {
		if c := str(meta.AsMap(reg.SystemConfig("notify." + ch))["call"]); c != "" {
			out = append(out, c)
		}
	}
	return out
}

// withPhoneDigits is values plus, for each that is a phone number written with spaces, dashes or brackets, the digits a
// notify step sends (phoneDigits), longest first as ScrubValues needs.
func withPhoneDigits(values []string) []string {
	out := append([]string{}, values...)
	seen := map[string]bool{}
	for _, v := range values {
		seen[v] = true
	}
	for _, v := range values {
		if d := phoneDigits(v); d != "" && !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return out
}

func copyNames(m map[string][]string) map[string][]string {
	out := make(map[string][]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// ---------- the copy (contract 0128 §7)

// ExportRecord is one record in a copy.
type ExportRecord struct {
	Model      string            `json:"model"`
	ModelLabel string            `json:"model_label"`
	Name       string            `json:"name"`
	Subject    bool              `json:"subject"`
	Record     store.Record      `json:"record"`
	Labels     map[string]string `json:"-"`
	Personal   []string          `json:"-"`
}

// ExportBin is one Sampah entry in a copy.
// withoutPasswords is a stored Sampah record with its password fields (contract 0111) and its child rows' left out: a
// copy never holds a password hash (contract 0128 §7).
func withoutPasswords(reg *meta.Registry, m *meta.Model, raw json.RawMessage) json.RawMessage {
	if !holdsPassword(reg, m) {
		return raw
	}
	rec := decodeRecord(raw)
	dropPasswords(reg, m, rec)
	out, err := json.Marshal(rec)
	if err != nil {
		return raw
	}
	return out
}

func holdsPassword(reg *meta.Registry, m *meta.Model) bool {
	for _, f := range m.Fields {
		if f.IsPassword() {
			return true
		}
		if f.Type == "table" {
			if cm := reg.Model(f.Of); cm != nil && holdsPassword(reg, cm) {
				return true
			}
		}
	}
	return false
}

type ExportBin struct {
	Model     string          `json:"model"`
	Name      string          `json:"name"`
	UID       string          `json:"uid"`
	DeletedAt string          `json:"deleted_at"`
	DeletedBy string          `json:"deleted_by"`
	Record    json.RawMessage `json:"record"`
}

// ExportVersion is one version in a copy's record of processing.
type ExportVersion struct {
	At      string          `json:"at"`
	Op      string          `json:"op"`
	Name    string          `json:"name"`
	Actor   string          `json:"actor"`
	Kind    string          `json:"actor_kind"`
	Via     string          `json:"via"`
	Changes json.RawMessage `json:"changes"`
}

// ExportHistory is the versions of one record.
type ExportHistory struct {
	Model    string          `json:"model"`
	Name     string          `json:"name"`
	UID      string          `json:"uid"`
	Versions []ExportVersion `json:"versions"`
}

// ExportComment is one comment on the subject.
type ExportComment struct {
	Author string `json:"author"`
	At     string `json:"at"`
	Body   string `json:"body"`
}

// ExportFile is one file a copy carries: the attachment row and the record it belongs to.
type ExportFile struct {
	Model      string
	Name       string
	Attachment store.Attachment
}

// DataExport is everything a copy holds; the API writes it as a ZIP.
type DataExport struct {
	Request  DataRequest
	Org      string
	Made     time.Time
	Records  []ExportRecord
	Bins     []ExportBin
	History  []ExportHistory
	Comments []ExportComment
	Audit    []map[string]any
	Files    []ExportFile
}

func fieldLabels(reg *meta.Registry, m *meta.Model) map[string]string {
	out := map[string]string{}
	for _, f := range m.Fields {
		out[f.Name] = labelOr(f)
		if f.Type == "table" {
			if cm := reg.Model(f.Of); cm != nil {
				for _, cf := range cm.Fields {
					out[f.Name+"."+cf.Name] = labelOr(cf)
				}
			}
		}
	}
	return out
}

// DataRequestExport gathers the copy of an access request (contract 0128 §7): the owner only, an access request that
// is open or done.
func (e *Engine) DataRequestExport(ctx context.Context, a Actor, id string) (*DataExport, error) {
	if err := dataRequestOwner(a); err != nil {
		return nil, err
	}
	reg := e.Reg()
	d, err := e.loadDataRequest(ctx, e.DB, a, id, false)
	if err != nil {
		return nil, err
	}
	if d.Kind != "access" {
		return nil, conflict("not_access", "Salinan hanya untuk permintaan salinan data.")
	}
	if d.State == "rejected" {
		return nil, notOpen()
	}
	r, err := e.reachOf(ctx, e.DB, reg, d, false)
	if err != nil {
		return nil, err
	}
	if r.tooLarge {
		return nil, conflict("request_too_large", "Data orang ini ada di lebih dari 5.000 record; hubungi kami.")
	}
	x := &DataExport{Request: e.dataRequestOut(ctx, e.DB, d), Org: a.Org, Made: e.Now().UTC(), Bins: []ExportBin{}, History: []ExportHistory{},
		Comments: []ExportComment{}, Files: []ExportFile{}}
	var targets []string
	addHistory := func(m *meta.Model, name, rid string) error {
		if rid == "" {
			return nil
		}
		vs, err := store.ListVersionsAsc(ctx, e.DB, a.Org, rid, dataRequestMaxVersions)
		if err != nil {
			return err
		}
		h := ExportHistory{Model: m.Name, Name: name, UID: rid, Versions: []ExportVersion{}}
		for _, v := range vs {
			h.Versions = append(h.Versions, ExportVersion{At: iso(v.At), Op: v.Op, Name: v.Name, Actor: v.Actor, Kind: v.ActorKind, Via: v.Via, Changes: v.Changes})
		}
		if len(h.Versions) > 0 {
			x.History = append(x.History, h)
		}
		return nil
	}
	live := r.linked
	if r.live != nil {
		live = append([]reachRec{*r.live}, live...)
	}
	for i, lr := range live {
		name := str(lr.rec["name"])
		subject := i == 0 && r.live != nil
		targets = append(targets, lr.m.Name+"/"+name)
		out := e.Redact(a, lr.m, e.Output(lr.m, copyRecord(lr.rec)))
		x.Records = append(x.Records, ExportRecord{Model: lr.m.Name, ModelLabel: labelOrModel(lr.m), Name: name, Subject: subject, Record: out,
			Labels: fieldLabels(reg, lr.m), Personal: personalPaths(reg, lr.m)})
		if err := addHistory(lr.m, name, lr.rid); err != nil {
			return nil, err
		}
		// the files of personal file fields; the subject's attachments come below
		if !subject {
			for _, ref := range personalFiles(reg, lr.m, lr.rec) {
				at, err := store.GetAttachment(ctx, e.DB, a.Org, ref)
				if err == nil {
					x.Files = append(x.Files, ExportFile{Model: lr.m.Name, Name: name, Attachment: *at})
				}
			}
		}
	}
	bins := r.bins
	if r.subjectBin != nil {
		bins = append([]reachBin{{m: r.subject, entry: *r.subjectBin}}, bins...)
	}
	for _, b := range bins {
		x.Bins = append(x.Bins, ExportBin{Model: b.m.Name, Name: b.entry.Name, UID: b.entry.RID, DeletedAt: iso(b.entry.DeletedAt), DeletedBy: b.entry.DeletedBy,
			Record: withoutPasswords(reg, b.m, b.entry.Record)})
		targets = append(targets, b.m.Name+"/"+b.entry.Name)
		if err := addHistory(b.m, b.entry.Name, b.entry.RID); err != nil {
			return nil, err
		}
		if b.m == r.subject {
			for _, at := range b.entry.Attachments {
				x.Files = append(x.Files, ExportFile{Model: b.m.Name, Name: b.entry.Name, Attachment: at})
			}
		}
	}
	if r.live != nil {
		got, err := store.ListAttachments(ctx, e.DB, a.Org, r.subject.Name, d.Record)
		if err != nil {
			return nil, err
		}
		for _, at := range got {
			x.Files = append(x.Files, ExportFile{Model: r.subject.Name, Name: d.Record, Attachment: at})
		}
	}
	cs, err := store.ListRecordComments(ctx, e.DB, a.Org, r.subject.Name, d.Record, d.RID)
	if err != nil {
		return nil, err
	}
	for _, c := range cs {
		x.Comments = append(x.Comments, ExportComment{Author: c.Author, At: iso(c.CreatedAt), Body: c.Body})
	}
	if x.Audit, err = store.AuditFor(ctx, e.DB, a.Org, targets, dataRequestMaxAudit); err != nil {
		return nil, err
	}
	return x, nil
}

// personalFiles are the attachment ids personal file fields of rec (and its child rows) hold.
func personalFiles(reg *meta.Registry, m *meta.Model, rec map[string]any) []string {
	var out []string
	for _, f := range PersonalFields(m) {
		if fileTypes[f.Type] {
			if s := strings.TrimSpace(str(rec[f.Name])); s != "" {
				out = append(out, s)
			}
		}
	}
	for _, t := range m.Fields {
		if t.Type != "table" {
			continue
		}
		if cm := reg.Model(t.Of); cm != nil {
			for _, row := range rows(rec[t.Name]) {
				out = append(out, personalFiles(reg, cm, row)...)
			}
		}
	}
	return out
}

// MarkDataRequestExported records that the copy of request id was downloaded, audited as data_request.exported.
func (e *Engine) MarkDataRequestExported(ctx context.Context, a Actor, id string, files, left int) error {
	return e.run(ctx, a, func(o *op) error {
		d, err := e.loadDataRequest(o.ctx, o.tx, a, id, true)
		if err != nil {
			return err
		}
		now := e.Now().UTC()
		d.ExportedAt = &now
		if err := store.SaveDataRequest(o.ctx, o.tx, d); err != nil {
			return err
		}
		return store.Audit(o.ctx, o.tx, a.Org, a.ID, "data_request.exported", "data_request/"+d.ID,
			fmt.Sprintf("salinan data pribadi %s %s diunduh", d.Model, d.Record), map[string]any{"model": d.Model, "record": d.Record, "files": files, "files_left_out": left})
	})
}
