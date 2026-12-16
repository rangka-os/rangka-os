package engine

import (
	"context"
	"fmt"
	"github.com/rangka-os/rangka-os/kernel/internal/locale"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Assignments on records and the Tugas saya inbox (contract 0113). An assignment hands a document record to a member
// with an optional due date and note. Listing and assigning need read permission on the record (row scope included),
// the assignee must be a member who may read it, the assignee, the assigner or the owner mark it done, and only the
// assigner or the owner change or cancel it. A new assignment and a passed due date tell the assignee through a kernel
// notice (0066).

const (
	// AssignMaxPeople is the most assignees one request may name (§3).
	AssignMaxPeople = 10
	// AssignNoteMax is the longest note, in characters after normalising (§3).
	AssignNoteMax = 500
	// AssignPerMinute and AssignPerHour bound the assignments one person writes (§4).
	AssignPerMinute = 10
	AssignPerHour   = 100
	// AssignAssistantPerHour bounds the embedded assistant's assignments per organisation (§4).
	AssignAssistantPerHour = 5
	// AssignOverduePerRun is the most overdue notices one chores run sends per organisation (§5).
	AssignOverduePerRun = 20
	// AssignedNoticeKind and OverdueNoticeKind are the built-in notices of §5.
	AssignedNoticeKind = "kernel.assignment.assigned"
	OverdueNoticeKind  = "kernel.assignment.overdue"

	assignExcerpt = 140
)

// AssignmentPerson is a member as an assignment shows them.
type AssignmentPerson struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// AssignmentActor is who assigned or closed an assignment.
type AssignmentActor struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind,omitempty"`
}

// Assignment is an assignment as the API and MCP show it (§7).
type Assignment struct {
	ID         string           `json:"id"`
	Model      string           `json:"model"`
	Record     string           `json:"record"`
	Title      string           `json:"title"`
	Assignee   AssignmentPerson `json:"assignee"`
	AssignedBy AssignmentActor  `json:"assigned_by"`
	DueOn      *string          `json:"due_on"`
	Overdue    bool             `json:"overdue"`
	Note       string           `json:"note"`
	State      string           `json:"state"`
	CreatedAt  string           `json:"created_at"`
	ClosedAt   *string          `json:"closed_at"`
	ClosedBy   *AssignmentActor `json:"closed_by"`
	CanDone    bool             `json:"can_done"`
	CanCancel  bool             `json:"can_cancel"`
	CanEdit    bool             `json:"can_edit"`
}

// AssignmentList is a record's assignments.
type AssignmentList struct {
	Data []Assignment `json:"data"`
}

// AssignResult is what POST …/assignments answers: one assignment per assignee, and how many were new.
type AssignResult struct {
	Data    []Assignment `json:"data"`
	Created int          `json:"created"`
}

// MyTasksPage is one page of Tugas saya; Next is the offset of the next page.
type MyTasksPage struct {
	Data    []Assignment `json:"data"`
	Next    *int         `json:"next"`
	Open    int64        `json:"open"`
	Overdue int64        `json:"overdue"`
}

// AssignInput is a new assignment (§3).
type AssignInput struct {
	Assignees []int64
	DueOn     string
	Note      string
}

// AssignOpts say how an assignment is written.
type AssignOpts struct {
	// Assistant marks an assignment the embedded assistant writes for the person (by_kind assistant).
	Assistant bool
}

func assignInvalid(field, code, msg string) error {
	return &ValidationError{Errors: []Issue{{Field: field, Code: code, Message: msg}}, Warnings: []Issue{}}
}

// precheckAssignNote is a note as stored (§3): normalised as a comment body, at most AssignNoteMax characters.
func precheckAssignNote(raw string) (string, error) {
	if len(raw) > 4*AssignNoteMax+256 {
		return "", assignInvalid("note", "too_long", fmt.Sprintf("Catatan paling panjang %d karakter.", AssignNoteMax))
	}
	note := NormalizeCommentBody(raw)
	if utf8.RuneCountInString(note) > AssignNoteMax {
		return "", assignInvalid("note", "too_long", fmt.Sprintf("Catatan paling panjang %d karakter.", AssignNoteMax))
	}
	return note, nil
}

// precheckAssignDue checks a due date (§3): "" or YYYY-MM-DD, not before today.
func precheckAssignDue(due, today string) (string, error) {
	due = strings.TrimSpace(due)
	if due == "" {
		return "", nil
	}
	t, err := time.Parse("2006-01-02", due)
	if err != nil || t.Format("2006-01-02") != due {
		return "", assignInvalid("due_on", "invalid", "Tenggat harus tanggal dengan bentuk TTTT-BB-HH.")
	}
	if due < today {
		return "", assignInvalid("due_on", "due_in_past", "Tenggat tidak boleh sebelum hari ini.")
	}
	return due, nil
}

// AssignDueText is a due date in words for a notice: "12 Des 2026".
func AssignDueText(due string) string {
	t, err := time.Parse("2006-01-02", due)
	if err != nil {
		return due
	}
	return strconv.Itoa(t.Day()) + " " + months[t.Month()-1] + " " + strconv.Itoa(t.Year())
}

// assignMember is a person who may have a task: a member of the organisation, never an integration key's service user.
type assignMember struct {
	noticeMember
	name string
}

// assignMembers lists the organisation's people with their names.
func (o *op) assignMembers() ([]assignMember, error) {
	res, err := o.tx.Query(o.ctx, `select m.user_id, u.email, m.role, coalesce(m.record, ''), m.outlets, coalesce(u.full_name, '')
		from rk_members m join rk_users u on u.id = m.user_id where m.org_id = $1 and not u.service order by m.user_id`, o.actor.Org)
	if err != nil {
		return nil, err
	}
	out := make([]assignMember, 0, len(res.Rows))
	for _, r := range res.Rows {
		id, _ := r[0].(int64)
		out = append(out, assignMember{noticeMember: noticeMember{user: id, email: strings.ToLower(str(r[1])), role: str(r[2]), record: str(r[3]),
			outlets: meta.StrList(r[4])}, name: commentName(str(r[5]), id)})
	}
	return out, nil
}

// selfID is the caller's rk_users id (0 for an actor that is no user: the kernel, a flow).
func selfID(ctx context.Context, q pg.Querier, a Actor) (int64, error) {
	if a.System || a.ID == "" {
		return 0, nil
	}
	res, err := q.Query(ctx, "select id from rk_users where email = $1", strings.ToLower(a.ID))
	if err != nil || len(res.Rows) == 0 {
		return 0, err
	}
	id, _ := res.Rows[0][0].(int64)
	return id, nil
}

// assignNames reads the names the rows show: assignees by user id, assigners and closers by e-mail.
type assignNames struct {
	byID    map[int64]string
	byEmail map[string]string
}

func (o *op) assignNames(rows []store.Assignment) (assignNames, error) {
	n := assignNames{byID: map[int64]string{}, byEmail: map[string]string{"system": "Sistem"}}
	ids, emails := []string{}, []string{}
	for _, r := range rows {
		ids = append(ids, strconv.FormatInt(r.Assignee, 10))
		emails = append(emails, strings.ToLower(r.AssignedBy))
		if r.ClosedBy != "" {
			emails = append(emails, strings.ToLower(r.ClosedBy))
		}
	}
	if len(rows) == 0 {
		return n, nil
	}
	res, err := o.tx.Query(o.ctx, "select id, email, coalesce(full_name, '') from rk_users where id = any(($1::text[])::bigint[]) or email = any($2)", pg.Array(ids), emails)
	if err != nil {
		return n, err
	}
	for _, r := range res.Rows {
		id, _ := r[0].(int64)
		name := commentName(str(r[2]), id)
		n.byID[id] = name
		n.byEmail[strings.ToLower(str(r[1]))] = name
	}
	return n, nil
}

func (n assignNames) email(id string) string {
	if v, ok := n.byEmail[strings.ToLower(id)]; ok {
		return v
	}
	return commentName("", 0)
}

func (n assignNames) user(id int64) string {
	if v, ok := n.byID[id]; ok {
		return v
	}
	return commentName("", id)
}

// assignmentOut is a stored assignment as the caller (whose user id is self) sees it; title is the record's title as
// they may see it.
func (o *op) assignmentOut(r *store.Assignment, names assignNames, self int64, title string) Assignment {
	out := Assignment{ID: r.ID, Model: r.Model, Record: r.Record, Title: title, Assignee: AssignmentPerson{ID: r.Assignee, Name: names.user(r.Assignee)},
		AssignedBy: AssignmentActor{ID: r.AssignedBy, Name: names.email(r.AssignedBy), Kind: r.ByKind}, Note: r.Note, State: r.State,
		CreatedAt: r.CreatedAt.UTC().Format(time.RFC3339)}
	if r.ByKind == "rule" { // contract 0150 §6: the rule that made it
		out.AssignedBy.Name = o.ruleAssignerName(r.Model, r.AssignedBy)
	}
	if r.DueOn != "" {
		d := r.DueOn
		out.DueOn = &d
	}
	open := r.State == store.AssignmentOpen
	out.Overdue = open && r.DueOn != "" && r.DueOn < o.e.Today()
	if r.ClosedAt != nil {
		s := r.ClosedAt.UTC().Format(time.RFC3339)
		out.ClosedAt = &s
		out.ClosedBy = &AssignmentActor{ID: r.ClosedBy, Name: names.email(r.ClosedBy)}
	}
	assigner := strings.EqualFold(r.AssignedBy, o.actor.ID) && !o.actor.System
	boss := assigner || unrestricted(o.actor)
	out.CanDone = open && (boss || (self != 0 && self == r.Assignee))
	out.CanCancel = open && boss
	out.CanEdit = open && boss
	return out
}

// recordTitle is the record's title field as the caller may see it, else "".
func (o *op) recordTitle(m *meta.Model, rec store.Record) string {
	if m.TitleField == "" {
		return ""
	}
	f := m.Field(m.TitleField)
	if f == nil || o.e.FieldConcealed(o.actor, m, f) || rec[f.Name] == nil {
		return ""
	}
	return fmt.Sprint(rec[f.Name])
}

// ListAssignments is a record's assignments (§7) for a caller who may read the record.
func (e *Engine) ListAssignments(ctx context.Context, a Actor, model, name string) (*AssignmentList, error) {
	var out *AssignmentList
	err := e.run(ctx, a, func(o *op) error {
		m, rec, err := o.commentRecord(model, name, false)
		if err != nil {
			return err
		}
		rows, err := store.RecordAssignments(o.ctx, o.tx, a.Org, m.Name, name, 200)
		if err != nil {
			return err
		}
		names, err := o.assignNames(rows)
		if err != nil {
			return err
		}
		self, err := selfID(o.ctx, o.tx, a)
		if err != nil {
			return err
		}
		title := o.recordTitle(m, rec)
		out = &AssignmentList{Data: make([]Assignment, 0, len(rows))}
		for i := range rows {
			out.Data = append(out.Data, o.assignmentOut(&rows[i], names, self, title))
		}
		return nil
	})
	return out, err
}

// assignRate refuses adding new assignments past the assigner's limits or the assistant's (§4), under transaction
// advisory locks that are tried, never waited for.
func (o *op) assignRate(adding int, assistant bool) error {
	if adding == 0 || o.actor.System {
		return nil
	}
	org, now := o.actor.Org, o.e.Now()
	busy := &StatusError{Status: 429, Code: "assign_busy", Msg: "Penugasan sebelumnya masih disimpan. Coba lagi sebentar lagi."}
	if assistant {
		if ok, err := store.TryLockAssignRate(o.ctx, o.tx, org, ""); err != nil {
			return err
		} else if !ok {
			return busy
		}
		n, err := store.AssistantAssignmentsSince(o.ctx, o.tx, org, now.Add(-time.Hour))
		if err != nil {
			return err
		}
		if n+int64(adding) > AssignAssistantPerHour {
			return &StatusError{Status: 429, Code: "assign_rate", Msg: fmt.Sprintf("Asisten sudah membuat %d penugasan dalam satu jam terakhir. Tugaskan orangnya sendiri di aplikasi.", n)}
		}
	}
	by := strings.ToLower(o.actor.ID)
	if ok, err := store.TryLockAssignRate(o.ctx, o.tx, org, by); err != nil {
		return err
	} else if !ok {
		return busy
	}
	n, err := store.AssignmentsSince(o.ctx, o.tx, org, by, now.Add(-time.Hour))
	if err != nil {
		return err
	}
	if n+int64(adding) > AssignPerHour {
		return &StatusError{Status: 429, Code: "assign_rate", Msg: fmt.Sprintf("Kamu sudah membuat %d penugasan dalam satu jam terakhir. Coba lagi nanti.", n)}
	}
	n, err = store.AssignmentsSince(o.ctx, o.tx, org, by, now.Add(-time.Minute))
	if err != nil {
		return err
	}
	if n+int64(adding) > AssignPerMinute {
		return &StatusError{Status: 429, Code: "assign_rate", Msg: fmt.Sprintf("Kamu sudah membuat %d penugasan dalam semenit terakhir. Tunggu sebentar, lalu coba lagi.", n)}
	}
	return nil
}

// assignNoticeText is the text of a notice: the due date in words and the note, else lead.
func assignNoticeText(due, note, lead string, noLinks bool) string {
	return assignNoticeTextIn(locale.ID, due, note, lead, noLinks)
}

// assignNoticeTextIn is assignNoticeText in a language (contract 0125 §3): lead translated, the date in that language.
func assignNoticeTextIn(lang, due, note, lead string, noLinks bool) string {
	var parts []string
	if due != "" {
		d := due
		if t, err := time.Parse("2006-01-02", due); err == nil {
			d = locale.Date(lang, t, false)
		}
		parts = append(parts, locale.T(lang, lead, nil)+" "+d+".")
	}
	if note != "" {
		parts = append(parts, note)
	}
	text := strings.Join(parts, " ")
	if noLinks {
		return CommentPlainNoLinks(text, assignExcerpt)
	}
	return NoticePlain(text, assignExcerpt)
}

// assignedNotice tells the assignee of a new assignment (§5); an assistant's is inbox only, without links.
func (o *op) assignedNotice(m *meta.Model, name string, r *store.Assignment, to assignMember) error {
	by := o.commentAuthorName(r.AssignedBy)
	opt := noticeOpts{record: &noticeRecord{model: m.Name, name: name}}
	if r.ByKind == "rule" { // an assignment rule's (contract 0150 §4): "Aturan <label>", on the auto budget
		by, opt.budget = o.ruleAssignerName(m.Name, r.AssignedBy), store.NoticeBudgetAuto
	}
	title := by + " menugaskanmu di " + name
	text := assignNoticeText(r.DueOn, r.Note, "Tenggat", r.ByKind == "assistant")
	if r.ByKind == "assistant" {
		title, opt.noMail = "Asisten (atas nama "+by+") menugaskanmu di "+name, true
	} else {
		mail := true
		opt.mail = &mail
	}
	if text == "" {
		text = "Buka " + name + " untuk melihat tugasnya."
	}
	local := func(l locale.Locale) (string, string) {
		lang, a := l.Language(), map[string]string{"by": by, "name": name}
		t := locale.T(lang, "{by} menugaskanmu di {name}", a)
		if r.ByKind == "assistant" {
			t = locale.T(lang, "Asisten (atas nama {by}) menugaskanmu di {name}", a)
		}
		x := assignNoticeTextIn(lang, r.DueOn, r.Note, "Tenggat", r.ByKind == "assistant")
		if x == "" {
			x = locale.T(lang, "Buka {name} untuk melihat tugasnya.", a)
		}
		return t, x
	}
	return o.notice(NoticeEvent{
		ID: AssignedNoticeKind + ":" + r.ID, Kind: AssignedNoticeKind, Severity: "info",
		To: NoticeTo{Emails: []string{to.email}}, Title: title, Text: text, Local: local,
		Link: "/app/#/r/" + m.Name + "/" + name, Data: map[string]any{"model": m.Name, "name": name, "assignment": r.ID},
	}, opt)
}

// Assign hands a record the caller may read to members who may read it (§2–§5): one open assignment per assignee
// (an assignee who already has one gets it back unchanged), each new one audited and told to its assignee.
func (e *Engine) Assign(ctx context.Context, a Actor, model, name string, in AssignInput, opt AssignOpts) (*AssignResult, error) {
	if err := e.VirtualRefusal(model, false); err != nil { // contract 0157 §5
		return nil, err
	}
	ids := []int64{}
	seen := map[int64]bool{}
	for _, id := range in.Assignees {
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, assignInvalid("assignees", "required", "Pilih orang yang ditugaskan.")
	}
	if len(ids) > AssignMaxPeople {
		return nil, assignInvalid("assignees", "too_many_assignees", fmt.Sprintf("Satu penugasan paling banyak untuk %d orang.", AssignMaxPeople))
	}
	note, err := precheckAssignNote(in.Note)
	if err != nil {
		return nil, err
	}
	due, err := precheckAssignDue(in.DueOn, e.Today())
	if err != nil {
		return nil, err
	}
	var out *AssignResult
	err = e.run(ctx, a, func(o *op) error {
		m, rec, err := o.commentRecord(model, name, true)
		if err != nil {
			return err
		}
		if err := o.e.planReadOnlyIn(o.registry(), a, m, "assign", rec); err != nil {
			return err
		}
		members, err := o.assignMembers()
		if err != nil {
			return err
		}
		byID := map[int64]assignMember{}
		for _, mb := range members {
			byID[mb.user] = mb
		}
		// every id gets the same work before the answer (contract 0103 §5): one that is no member is checked as the
		// caller would be
		self := commentMember{noticeMember: noticeMember{email: strings.ToLower(a.ID), role: firstRole(a), record: a.UserName, outlets: a.Outlets}}
		var to []assignMember
		refused := false
		for _, id := range ids {
			mb, ok := byID[id]
			if !ok {
				o.memberCanRead(m, rec, self)
				refused = true
				continue
			}
			if !o.memberCanRead(m, rec, commentMember{noticeMember: mb.noticeMember}) {
				refused = true
				continue
			}
			to = append(to, mb)
		}
		if refused {
			return assignInvalid("assignees", "assignee_refused", "Ada orang yang dipilih yang tidak bisa membuka "+name+" atau tidak ada di tim ini. Pilih orang dari daftar.")
		}
		open, err := o.tx.Query(o.ctx, "select assignee from rk_assignments where org_id = $1 and model = $2 and record = $3 and state = 'open'", a.Org, m.Name, name)
		if err != nil {
			return err
		}
		has := map[int64]bool{}
		for _, r := range open.Rows {
			has[toInt64(r[0])] = true
		}
		adding := 0
		for _, mb := range to {
			if !has[mb.user] {
				adding++
			}
		}
		kind := "user"
		if opt.Assistant && !a.System {
			kind = "assistant"
		}
		if err := o.assignRate(adding, kind == "assistant"); err != nil {
			return err
		}
		by := strings.ToLower(a.ID)
		if a.System {
			by = "system"
		}
		mine, err := selfID(o.ctx, o.tx, a)
		if err != nil {
			return err
		}
		now := o.e.Now().UTC()
		rows := make([]store.Assignment, 0, len(to))
		created := 0
		for _, mb := range to {
			r := store.Assignment{Org: a.Org, Model: m.Name, Record: name, Assignee: mb.user, AssignedBy: by, ByKind: kind, DueOn: due, Note: note, CreatedAt: now}
			isNew, err := store.InsertAssignment(o.ctx, o.tx, &r)
			if err != nil {
				return err
			}
			if isNew {
				created++
				if err := store.Audit(o.ctx, o.tx, a.Org, a.ID, "assignment.added", m.Name+"/"+name, "assignment "+r.ID+" added",
					map[string]any{"id": r.ID, "assignee": r.Assignee, "due_on": r.DueOn, "kind": kind}); err != nil {
					return err
				}
				if mb.user != mine {
					if err := o.assignedNotice(m, name, &r, mb); err != nil {
						return err
					}
				}
			}
			rows = append(rows, r)
		}
		names, err := o.assignNames(rows)
		if err != nil {
			return err
		}
		title := o.recordTitle(m, rec)
		out = &AssignResult{Data: make([]Assignment, 0, len(rows)), Created: created}
		for i := range rows {
			out.Data = append(out.Data, o.assignmentOut(&rows[i], names, mine, title))
		}
		return nil
	})
	return out, err
}

func toInt64(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int32:
		return int64(x)
	case int:
		return int64(x)
	}
	return 0
}

// assignmentFor loads an assignment of a record the caller may read, locked, with the caller's user id.
func (o *op) assignmentFor(model, name, id string) (*meta.Model, store.Record, *store.Assignment, int64, error) {
	m, rec, err := o.commentRecord(model, name, true)
	if err != nil {
		return nil, nil, nil, 0, err
	}
	r, err := store.GetAssignment(o.ctx, o.tx, o.actor.Org, m.Name, name, id, true)
	if err != nil {
		if IsNotFound(err) {
			return nil, nil, nil, 0, notFound("tugas")
		}
		return nil, nil, nil, 0, err
	}
	self, err := selfID(o.ctx, o.tx, o.actor)
	if err != nil {
		return nil, nil, nil, 0, err
	}
	return m, rec, r, self, nil
}

// assignmentDone is the answer after a change: the assignment as the caller sees it now.
func (o *op) assignmentAfter(m *meta.Model, rec store.Record, r *store.Assignment, self int64) (*Assignment, error) {
	names, err := o.assignNames([]store.Assignment{*r})
	if err != nil {
		return nil, err
	}
	v := o.assignmentOut(r, names, self, o.recordTitle(m, rec))
	return &v, nil
}

var errAssignmentClosed = conflict("closed", "Tugas ini sudah selesai atau dibatalkan.")

// EditAssignment changes an open assignment's due date or note (nil keeps it), for the assigner or the owner (§2).
// A due date that changes must not be before today; a changed one may tell again once it passes (§5).
func (e *Engine) EditAssignment(ctx context.Context, a Actor, model, name, id string, due, note *string) (*Assignment, error) {
	var nn string
	if note != nil {
		v, err := precheckAssignNote(*note)
		if err != nil {
			return nil, err
		}
		nn = v
	}
	var out *Assignment
	err := e.run(ctx, a, func(o *op) error {
		m, rec, r, self, err := o.assignmentFor(model, name, id)
		if err != nil {
			return err
		}
		if r.State != store.AssignmentOpen {
			return errAssignmentClosed
		}
		if !(strings.EqualFold(r.AssignedBy, a.ID) && !a.System) && !unrestricted(a) {
			return &StatusError{Status: 403, Code: "not_assigner", Msg: "Hanya yang menugaskan atau pemilik yang bisa mengubah tugas ini."}
		}
		if err := o.e.planReadOnlyIn(o.registry(), a, m, "assign", rec); err != nil {
			return err
		}
		newDue, newNote := r.DueOn, r.Note
		if due != nil && strings.TrimSpace(*due) != r.DueOn {
			if newDue, err = precheckAssignDue(*due, o.e.Today()); err != nil {
				return err
			}
		}
		if note != nil {
			newNote = nn
		}
		if err := store.EditAssignment(o.ctx, o.tx, a.Org, r.ID, newDue, newNote); err != nil {
			return err
		}
		if newDue != r.DueOn {
			r.OverdueTold = false
		}
		r.DueOn, r.Note = newDue, newNote
		if err := store.Audit(o.ctx, o.tx, a.Org, a.ID, "assignment.edited", m.Name+"/"+name, "assignment "+r.ID+" edited",
			map[string]any{"id": r.ID, "assignee": r.Assignee, "due_on": r.DueOn}); err != nil {
			return err
		}
		out, err = o.assignmentAfter(m, rec, r, self)
		return err
	})
	return out, err
}

// CloseAssignment marks an open assignment done (the assignee, the assigner or the owner) or cancels it (the assigner
// or the owner), §2.
func (e *Engine) CloseAssignment(ctx context.Context, a Actor, model, name, id string, done bool) (*Assignment, error) {
	var out *Assignment
	err := e.run(ctx, a, func(o *op) error {
		m, rec, r, self, err := o.assignmentFor(model, name, id)
		if err != nil {
			return err
		}
		if r.State != store.AssignmentOpen {
			return errAssignmentClosed
		}
		boss := (strings.EqualFold(r.AssignedBy, a.ID) && !a.System) || unrestricted(a)
		state, kind := store.AssignmentDone, "assignment.done"
		if done {
			if !boss && (self == 0 || self != r.Assignee) {
				return &StatusError{Status: 403, Code: "not_allowed", Msg: "Hanya yang ditugaskan, yang menugaskan, atau pemilik yang bisa menandai tugas ini selesai."}
			}
		} else {
			if !boss {
				return &StatusError{Status: 403, Code: "not_assigner", Msg: "Hanya yang menugaskan atau pemilik yang bisa membatalkan tugas ini."}
			}
			state, kind = store.AssignmentCancelled, "assignment.cancelled"
		}
		by := strings.ToLower(a.ID)
		if a.System {
			by = "system"
		}
		now := o.e.Now().UTC()
		if err := store.CloseAssignment(o.ctx, o.tx, a.Org, r.ID, state, by, now); err != nil {
			return err
		}
		r.State, r.ClosedBy, r.ClosedAt = state, by, &now
		if err := store.Audit(o.ctx, o.tx, a.Org, a.ID, kind, m.Name+"/"+name, kind+" "+r.ID,
			map[string]any{"id": r.ID, "assignee": r.Assignee, "due_on": r.DueOn}); err != nil {
			return err
		}
		out, err = o.assignmentAfter(m, rec, r, self)
		return err
	})
	return out, err
}

// AssignableMembers is a page of the members who may be assigned the record: those who may read it, as
// MentionableMembers answers (contract 0113 §7), integration keys' service users left out.
func (e *Engine) AssignableMembers(ctx context.Context, a Actor, model, name, q string, limit, offset int) (*MentionablePage, error) {
	page, err := e.MentionableMembers(ctx, a, model, name, q, limit, offset)
	if err != nil || len(page.Data) == 0 {
		return page, err
	}
	var service map[int64]bool
	err = e.run(ctx, a, func(o *op) error {
		service = map[int64]bool{}
		ids := []string{}
		for _, m := range page.Data {
			ids = append(ids, strconv.FormatInt(m.ID, 10))
		}
		res, err := o.tx.Query(o.ctx, "select id from rk_users where service and id = any(($1::text[])::bigint[])", pg.Array(ids))
		if err != nil {
			return err
		}
		for _, r := range res.Rows {
			service[toInt64(r[0])] = true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	kept := page.Data[:0]
	for _, m := range page.Data {
		if !service[m.ID] {
			kept = append(kept, m)
		}
	}
	page.Data = kept
	return page, nil
}

// MyTasks is a page of the caller's own assignments (Tugas saya, §7): open (overdue first) or closed. An assignment
// whose record the caller can no longer read, or whose model is gone, is left out; the counts still include it.
func (e *Engine) MyTasks(ctx context.Context, a Actor, state string, limit, offset int) (*MyTasksPage, error) {
	if state == "" {
		state = "open"
	}
	if state != "open" && state != "closed" {
		return nil, badRequest("state: open or closed")
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	page := &MyTasksPage{Data: []Assignment{}}
	err := e.run(ctx, a, func(o *op) error {
		page.Data, page.Next = []Assignment{}, nil
		self, err := selfID(o.ctx, o.tx, a)
		if err != nil || self == 0 {
			return err
		}
		today := o.e.Today()
		if page.Open, page.Overdue, err = store.CountMyAssignments(o.ctx, o.tx, a.Org, self, today); err != nil {
			return err
		}
		rows, more, err := store.MyAssignments(o.ctx, o.tx, a.Org, self, state == "open", today, limit, offset)
		if err != nil {
			return err
		}
		names, err := o.assignNames(rows)
		if err != nil {
			return err
		}
		for i := range rows {
			m := o.registry().Model(rows[i].Model)
			if m == nil || m.IsChild {
				continue
			}
			rec, ok := o.readable(m, rows[i].Record)
			if !ok {
				continue
			}
			page.Data = append(page.Data, o.assignmentOut(&rows[i], names, self, o.recordTitle(m, rec)))
		}
		if more {
			nx := offset + limit
			page.Next = &nx
		}
		return nil
	})
	return page, err
}

// readable loads a record and reports whether the caller may read it (permission with its if:, row scope), as
// commentRecord checks it, without failing.
func (o *op) readable(m *meta.Model, name string) (store.Record, bool) {
	rec, err := o.load(m, name)
	if err != nil {
		return nil, false
	}
	rec = o.e.Output(m, copyRecord(rec))
	if o.e.readGrantOrShare(o.registry(), o.ctx, o.tx, o.links, o.actor, m, rec) != nil { // a share too (contract 0151 §4.2)
		return nil, false
	}
	return rec, true
}

// assignedTo is the set of record names of m with an open assignment of the caller (the list's assigned_to=me);
// empty for an actor that is no user.
func (e *Engine) assignedTo(ctx context.Context, a Actor, m *meta.Model) (map[string]bool, error) {
	self, err := selfID(ctx, e.DB, a)
	if err != nil || self == 0 {
		return map[string]bool{}, err
	}
	return store.AssignedRecords(ctx, e.DB, a.Org, m.Name, self)
}

// deleteAssignments is the assignments' delete step (contract 0104 §2): a record's assignments go with it, closed ones
// included (contract 0113 §6). It has no restore step.
func (o *op) deleteAssignments(m *meta.Model, cur store.Record) error {
	return store.DeleteRecordAssignments(o.ctx, o.tx, o.actor.Org, m.Name, str(cur["name"]))
}

// OverdueAssignments sends the overdue notices of §5: per organisation at most AssignOverduePerRun assignments due
// before today whose notice has not gone out, each in the organisation's own transaction, as the kernel. Each is marked
// told whether or not the notice reached the inbox. It returns how many were handled. ctx must not be limited to one
// org (pg.WithOrg(ctx, "")).
func (e *Engine) OverdueAssignments(ctx context.Context) (int, error) {
	today := e.Today()
	orgs, err := store.OverdueOrgs(ctx, e.DB, today)
	if err != nil {
		return 0, err
	}
	total := 0
	for _, org := range orgs {
		if ctx.Err() != nil {
			return total, ctx.Err()
		}
		n := 0
		err := e.run(pg.WithOrg(ctx, org), Actor{Org: org, ID: "system", System: true}, func(o *op) error {
			n = 0
			rows, err := store.TakeOverdue(o.ctx, o.tx, org, today, AssignOverduePerRun)
			if err != nil {
				return err
			}
			var members []assignMember
			if len(rows) > 0 {
				if members, err = o.assignMembers(); err != nil {
					return err
				}
			}
			byID := map[int64]assignMember{}
			for _, mb := range members {
				byID[mb.user] = mb
			}
			for i := range rows {
				r := &rows[i]
				m := o.registry().Model(r.Model)
				if mb, ok := byID[r.Assignee]; ok && m != nil && !m.IsChild {
					if err := o.notice(NoticeEvent{
						ID: OverdueNoticeKind + ":" + r.ID + ":" + r.DueOn, Kind: OverdueNoticeKind, Severity: "warn",
						To: NoticeTo{Emails: []string{mb.email}}, Title: "Tugas di " + r.Record + " lewat tenggat",
						Text: assignNoticeText(r.DueOn, r.Note, "Tenggatnya", r.ByKind == "assistant"),
						Local: func(l locale.Locale) (string, string) {
							return locale.T(l.Language(), "Tugas di {record} lewat tenggat", map[string]string{"record": r.Record}),
								assignNoticeTextIn(l.Language(), r.DueOn, r.Note, "Tenggatnya", r.ByKind == "assistant")
						},
						Link: "/app/#/r/" + m.Name + "/" + r.Record, Data: map[string]any{"model": m.Name, "name": r.Record, "assignment": r.ID},
					}, noticeOpts{record: &noticeRecord{model: m.Name, name: r.Record}, noMail: r.ByKind == "assistant"}); err != nil {
						return err
					}
				}
				if err := store.MarkOverdueTold(o.ctx, o.tx, org, r.ID); err != nil {
					return err
				}
				n++
			}
			return nil
		})
		if err != nil {
			return total, err
		}
		total += n
	}
	return total, nil
}
