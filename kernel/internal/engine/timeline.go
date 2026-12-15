package engine

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// The record timeline (contract 0105): one newest-first list of what happened to a record, merged from the sources
// that already hold it (versions 0101, comments 0103, approvals 0007, attachments, the caller's own notices 0066).
// Each source keeps its own visibility rule; the merge reads every source with a LIMIT and only answers entries no
// unread row can come before, so a page is bounded whatever the history holds.

// Timeline bounds (contract 0105 §4).
const (
	TimelineDefaultLimit = 30
	TimelineMaxLimit     = 100
	// timelineVersionBytes and timelineVersionRows cap the stored history one page reads (each version charged
	// historyRowCost on top), as 0101 §7 caps one history page
	timelineVersionBytes = historyReadBytes
	timelineVersionRows  = historyReadRows
	// timelineVersionBatch is how many versions one query reads, whatever the page's limit
	timelineVersionBatch = 50 // like 0101's history reads: 50 × 64 KiB stays near the 2 MiB read cap
)

// timelineVersionQueries counts the version queries of timeline reads (a test bounds them per request).
var timelineVersionQueries atomic.Int64

// TimelineStatus is what a status entry changed: a submit or cancel (Op submitted, cancelled), or an update of the
// model's status field (Op changed, with the field's old and new stored values).
type TimelineStatus struct {
	Op    string          `json:"op"`
	Field string          `json:"field,omitempty"`
	Label string          `json:"label,omitempty"`
	From  json.RawMessage `json:"from,omitempty"`
	To    json.RawMessage `json:"to,omitempty"`
}

// TimelineApproval is one step of a document approval request: requested, approved or rejected.
type TimelineApproval struct {
	ID     string `json:"id"`
	Event  string `json:"event"` // requested, approved, rejected
	State  string `json:"state"` // the request's state now: pending, approved, rejected, void
	Verb   string `json:"verb"`
	Policy string `json:"policy"`
	Label  string `json:"label"`
	By     string `json:"by"`               // who asked (requested) or decided
	Reason string `json:"reason,omitempty"` // a rejection's reason
}

// TimelineAttachment is a file attached to the record.
type TimelineAttachment struct {
	ID          string `json:"id"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
	By          string `json:"by"`
	URL         string `json:"url"`
}

// TimelineNotice is one of the caller's own notices about the record, and whether the kernel mailed it to them.
type TimelineNotice struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Severity string `json:"severity"`
	Title    string `json:"title"`
	Text     string `json:"text"`
	Link     string `json:"link"`
	Read     bool   `json:"read"`
	Mail     string `json:"mail,omitempty"` // queued, sent, failed; "" when the kernel did not mail it
}

// TimelineEntry is one entry: Kind says which of the payloads is set (status entries carry their version too).
type TimelineEntry struct {
	ID         string              `json:"id"`
	Kind       string              `json:"kind"` // version, status, comment, approval, attachment, notice
	At         string              `json:"at"`
	Version    *VersionItem        `json:"version,omitempty"`
	Status     *TimelineStatus     `json:"status,omitempty"`
	Comment    *Comment            `json:"comment,omitempty"`
	Approval   *TimelineApproval   `json:"approval,omitempty"`
	Attachment *TimelineAttachment `json:"attachment,omitempty"`
	Notice     *TimelineNotice     `json:"notice,omitempty"`
	pos        store.TimelinePos
}

// TimelinePage is a page of the timeline, newest first; Next is the cursor of the following page (nil on the last).
type TimelinePage struct {
	Data []TimelineEntry `json:"data"`
	Next *string         `json:"next"`
}

// TimelineOpts are a timeline read's paging and the caller's inbox: User is the caller's rk_users id (0: no inbox,
// so no notice entries).
type TimelineOpts struct {
	Limit  int
	Before string
	User   int64
}

// timelineTags are the tags a cursor of r may carry: the incarnation's (its uid), and the name's, which a cursor made
// before the record had a uid carries (the backfill or a write may give it one between two pages, 0105 §4).
func timelineTags(r *store.TimelineRecord) (rid, name string) {
	tag := func(key string) string {
		h := sha256.Sum256([]byte(r.Org + "|" + r.Model + "|" + key))
		return hex.EncodeToString(h[:5])
	}
	name = tag("name:" + r.Name)
	if r.RID == "" {
		return name, name
	}
	return tag(r.RID), name
}

// timelineAEAD is the cipher that seals cursors: AES-256-GCM with the kernel's cursor key.
func timelineAEAD(key []byte) (cipher.AEAD, error) {
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

// encodeTimelineCursor is the sealed cursor of a position in r's timeline: "1.<µs>.<src>.<key>.<tag>" encrypted and
// authenticated with the kernel's cursor key, the org and model as additional data, so a client can neither read
// the position (when a version hidden from them was written) nor forge or move one (contract 0105 §4).
func encodeTimelineCursor(key []byte, r *store.TimelineRecord, p store.TimelinePos) string {
	aead, err := timelineAEAD(key)
	if err != nil {
		return ""
	}
	tag, _ := timelineTags(r)
	raw := fmt.Sprintf("1.%d.%d.%s.%s", p.At.UnixMicro(), p.Src, p.Key, tag)
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(aead.Seal(nonce, nonce, []byte(raw), []byte(r.Org+"|"+r.Model)))
}

// decodeTimelineCursor opens and checks a cursor of r's timeline: sealed with this kernel's key for this org and
// model, its version, a source, a key of that source's shape, a time in range and the record it was made for. A
// cursor is a position, never a grant: every entry below it is still filtered by its own rule.
func decodeTimelineCursor(key []byte, r *store.TimelineRecord, s string) (*store.TimelinePos, error) {
	bad := badRequest("before harus kursor next dari halaman sebelumnya")
	if len(s) > 400 {
		return nil, bad
	}
	sealed, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return nil, bad
	}
	aead, err := timelineAEAD(key)
	if err != nil || len(sealed) < aead.NonceSize()+aead.Overhead() {
		return nil, bad
	}
	raw, err := aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], []byte(r.Org+"|"+r.Model))
	if err != nil {
		return nil, bad
	}
	parts := strings.Split(string(raw), ".")
	ridTag, nameTag := timelineTags(r)
	if len(parts) != 5 || parts[0] != "1" || (parts[4] != ridTag && parts[4] != nameTag) {
		return nil, bad
	}
	us, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || us <= 0 || us > time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC).UnixMicro() {
		return nil, bad
	}
	src, err := strconv.Atoi(parts[2])
	if err != nil || src < store.TLVersion || src > store.TLNotice || !store.TimelineKeyOK(src, parts[3]) {
		return nil, bad
	}
	return &store.TimelinePos{At: time.UnixMicro(us).UTC(), Src: src, Key: parts[3]}, nil
}

// timelineCursorKey is the kernel's cursor key (rk_keys, kid timeline-cursor): made by the first kernel that needs it
// and shared by every instance through the database, cached after. It is not session state: any connection reads
// it, so it works behind a transaction pooler. A restore starts rk_keys empty, so cursors from before a restore are
// refused (400) and the client starts over at the first page. Read before the unit of work opens its transaction
// (one connection at a time), and committed on its own, so a cached key is always the stored one.
func (e *Engine) timelineCursorKey(ctx context.Context) ([]byte, error) {
	e.cursorMu.Lock()
	defer e.cursorMu.Unlock()
	if e.cursorKey != nil {
		return e.cursorKey, nil
	}
	fresh := make([]byte, 32)
	if _, err := rand.Read(fresh); err != nil {
		return nil, err
	}
	if _, err := e.DB.Exec(ctx, `insert into rk_keys (kid, alg, private_pem) values ('timeline-cursor', 'A256GCM', $1) on conflict (kid) do nothing`,
		hex.EncodeToString(fresh)); err != nil {
		return nil, err
	}
	res, err := e.DB.Query(ctx, `select private_pem from rk_keys where kid = 'timeline-cursor'`)
	if err != nil {
		return nil, err
	}
	if len(res.Rows) != 1 {
		return nil, fmt.Errorf("timeline: no cursor key")
	}
	key, err := hex.DecodeString(str(res.Rows[0][0]))
	if err != nil || len(key) != 32 {
		return nil, fmt.Errorf("timeline: bad cursor key")
	}
	e.cursorKey = key
	return key, nil
}

// tlSource is what one source read for a page: its visible entries, and the position of the last row it read when
// it may hold more (nil: it read everything below the cursor).
type tlSource struct {
	entries  []TimelineEntry
	frontier *store.TimelinePos
}

// Timeline is a page of the timeline of model/name for a (contract 0105). a must be able to read the record now (the
// same check and errors as GET /r/{model}/{name}); each entry then passes its source's rule (§3).
func (e *Engine) Timeline(ctx context.Context, a Actor, model, name string, opt TimelineOpts) (*TimelinePage, error) {
	limit := opt.Limit
	if limit <= 0 {
		limit = TimelineDefaultLimit
	}
	if limit > TimelineMaxLimit {
		limit = TimelineMaxLimit
	}
	key, err := e.timelineCursorKey(ctx)
	if err != nil {
		return nil, err
	}
	var page *TimelinePage
	err = e.run(ctx, a, func(o *op) error {
		m, _, err := o.readableRecord(model, name, false, false) // the read check of GET (never a share, contract 0151 §4.2), child models 404
		if err != nil {
			return err
		}
		rec, err := store.LoadTimelineRecord(o.ctx, o.tx, a.Org, m.Name, name)
		if err != nil {
			if err == store.ErrNotFound {
				return notFound(model + " " + name)
			}
			return err
		}
		var pos *store.TimelinePos
		if opt.Before != "" {
			if pos, err = decodeTimelineCursor(key, rec, opt.Before); err != nil {
				return err
			}
		}
		n := limit + 1
		var srcs []tlSource
		for _, read := range []func() (tlSource, error){
			func() (tlSource, error) { return o.timelineVersions(m, rec, pos, n) },
			func() (tlSource, error) { return o.timelineApprovals(rec, true, pos, n) },
			func() (tlSource, error) { return o.timelineApprovals(rec, false, pos, n) },
			func() (tlSource, error) { return o.timelineComments(rec, pos, n) },
			func() (tlSource, error) { return o.timelineAttachments(rec, pos, n) },
			func() (tlSource, error) { return o.timelineNotices(rec, opt.User, pos, n) },
		} {
			s, err := read()
			if err != nil {
				return err
			}
			srcs = append(srcs, s)
		}
		page = mergeTimeline(func(p store.TimelinePos) string { return encodeTimelineCursor(key, rec, p) }, srcs, limit)
		return nil
	})
	return page, err
}

// mergeTimeline merges the sources' entries newest first. A source that may hold more rows than it read bounds the
// page: an entry below its frontier could have an unread row of that source before it, so only entries at or above
// the highest frontier are answered, and the next page starts below the last one answered (a full page) or below
// that frontier (everything above it was answered or hidden). Every page reads at least one row below the cursor, so
// paging always moves on, also through rows the caller may not see.
func mergeTimeline(enc func(store.TimelinePos) string, srcs []tlSource, limit int) *TimelinePage {
	var bound *store.TimelinePos
	var all []TimelineEntry
	for _, s := range srcs {
		if s.frontier != nil && (bound == nil || bound.Less(*s.frontier)) {
			f := *s.frontier
			bound = &f
		}
		all = append(all, s.entries...)
	}
	sort.SliceStable(all, func(i, j int) bool { return all[j].pos.Less(all[i].pos) })
	page := &TimelinePage{Data: []TimelineEntry{}}
	for _, en := range all {
		if bound != nil && en.pos.Less(*bound) {
			break
		}
		page.Data = append(page.Data, en)
	}
	switch {
	case len(page.Data) > limit:
		page.Data = page.Data[:limit]
		next := enc(page.Data[limit-1].pos)
		page.Next = &next
	case bound != nil:
		next := enc(*bound)
		page.Next = &next
	}
	return page
}

func tlAt(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// timelineVersions: the record's versions, masked as GET …/versions masks them (contract 0101 §7): a version left
// with nothing the caller may see is left out (it still moves the page on). Submits, cancels and changes of the
// status field are status entries. It reads batches of n until it has n entries the caller sees, or has read
// timelineVersionRows versions or timelineVersionBytes of stored history (0101's per-request bounds), so a flood of
// versions hidden from the caller costs a bounded read per page and paging through it takes few pages.
func (o *op) timelineVersions(m *meta.Model, rec *store.TimelineRecord, pos *store.TimelinePos, n int) (tlSource, error) {
	var out tlSource
	if !m.TrackChanges {
		return out, nil
	}
	reg := o.registry()
	read, rows := 0, 0
	// batches of a fixed size, not of the page's: limit=1 over a flood of hidden versions reads timelineVersionRows in
	// a few queries, not a thousand (review M1)
	batch := max(n, timelineVersionBatch)
	for {
		vs, err := store.TimelineVersions(o.ctx, o.tx, rec, pos, batch)
		timelineVersionQueries.Add(1)
		if err != nil {
			return out, err
		}
		for i, v := range vs {
			p := store.TimelinePos{At: v.At, Src: store.TLVersion, Key: strconv.FormatInt(v.ID, 10)}
			pos = &p
			read += len(v.Changes) + historyRowCost
			rows++
			if item, ok := o.e.versionFor(reg, o.actor, m, v); ok {
				en := TimelineEntry{ID: "v:" + item.ID, Kind: "version", At: tlAt(v.At), Version: &item, pos: p}
				if st := versionStatus(m, &item); st != nil {
					en.Kind, en.Status = "status", st
				}
				out.entries = append(out.entries, en)
			}
			more := i < len(vs)-1 || len(vs) == batch
			if more && (len(out.entries) >= n || read >= timelineVersionBytes || rows >= timelineVersionRows) {
				out.frontier = &p // the last row read, seen or not: the rest waits for the next page
				return out, nil
			}
		}
		if len(vs) < batch {
			return out, nil
		}
	}
}

// versionStatus is the status change a version made, when it made one the caller may see: a submit or cancel, or an
// update of the model's status field (a field named status).
func versionStatus(m *meta.Model, v *VersionItem) *TimelineStatus {
	switch v.Op {
	case "submitted", "cancelled":
		return &TimelineStatus{Op: v.Op}
	case "updated":
		for _, f := range v.Fields {
			if f.Field == "status" && m.Field("status") != nil {
				return &TimelineStatus{Op: "changed", Field: f.Field, Label: f.Label, From: f.Old, To: f.New}
			}
		}
	}
	return nil
}

// timelineApprovals: the record's document approval requests (contract 0007: a reader of the record may see them,
// as GET /approvals/{id} allows). decided lists the decisions (approved, rejected) by their time, else the requests
// by theirs. Flow approvals are not in the timeline (contract 0105 §3).
func (o *op) timelineApprovals(rec *store.TimelineRecord, decided bool, pos *store.TimelinePos, n int) (tlSource, error) {
	var out tlSource
	aps, err := store.TimelineApprovals(o.ctx, o.tx, rec, decided, pos, n)
	if err != nil {
		return out, err
	}
	src := store.TLApprovalRequested
	if decided {
		src = store.TLApprovalDecided
	}
	for _, ap := range aps {
		ta := &TimelineApproval{ID: ap.ID, State: ap.State, Verb: ap.Verb, Policy: ap.Policy, Label: approvalLabel(&ap)}
		at := ap.RequestedAt
		id := "ar:" + ap.ID
		if decided {
			at, id = *ap.DecidedAt, "ad:"+ap.ID
			ta.Event, ta.By = ap.State, ap.DecidedBy
			if ap.State == "rejected" {
				ta.Reason = ap.Reason
			}
		} else {
			ta.Event, ta.By = "requested", ap.RequestedBy
		}
		p := store.TimelinePos{At: at, Src: src, Key: ap.ID}
		out.entries = append(out.entries, TimelineEntry{ID: id, Kind: "approval", At: tlAt(at), Approval: ta, pos: p})
	}
	if len(aps) == n {
		p := out.entries[len(out.entries)-1].pos
		out.frontier = &p
	}
	return out, nil
}

// timelineComments: the record's comments, tombstones included (contract 0103 §2: a reader of the record reads them).
func (o *op) timelineComments(rec *store.TimelineRecord, pos *store.TimelinePos, n int) (tlSource, error) {
	var out tlSource
	rows, err := store.TimelineComments(o.ctx, o.tx, rec, pos, n)
	if err != nil || len(rows) == 0 {
		return out, err
	}
	names, err := o.commentNames(rows)
	if err != nil {
		return out, err
	}
	for i := range rows {
		c := o.commentOut(&rows[i], names)
		p := store.TimelinePos{At: rows[i].CreatedAt, Src: store.TLComment, Key: strconv.FormatInt(rows[i].Seq, 10)}
		out.entries = append(out.entries, TimelineEntry{ID: "c:" + c.ID, Kind: "comment", At: tlAt(rows[i].CreatedAt), Comment: &c, pos: p})
	}
	if len(rows) == n {
		p := out.entries[len(out.entries)-1].pos
		out.frontier = &p
	}
	return out, nil
}

// timelineAttachments: the files attached to the record (a reader of the record lists them, GET …/attachments).
func (o *op) timelineAttachments(rec *store.TimelineRecord, pos *store.TimelinePos, n int) (tlSource, error) {
	var out tlSource
	rows, err := store.TimelineAttachments(o.ctx, o.tx, rec, pos, n)
	if err != nil {
		return out, err
	}
	for _, at := range rows {
		ta := &TimelineAttachment{ID: at.ID, Filename: at.Filename, ContentType: at.ContentType, Size: at.Size, By: at.CreatedBy,
			URL: "/api/v1/attachments/" + at.ID}
		p := store.TimelinePos{At: at.CreatedAt, Src: store.TLAttachment, Key: at.ID}
		out.entries = append(out.entries, TimelineEntry{ID: "a:" + at.ID, Kind: "attachment", At: tlAt(at.CreatedAt), Attachment: ta, pos: p})
	}
	if len(rows) == n {
		p := out.entries[len(out.entries)-1].pos
		out.frontier = &p
	}
	return out, nil
}

// timelineNotices: the caller's own notices about the record (contract 0066 §4.1: an inbox is its owner's alone),
// never another member's, and the state of the mail the kernel sent the caller for each.
func (o *op) timelineNotices(rec *store.TimelineRecord, user int64, pos *store.TimelinePos, n int) (tlSource, error) {
	var out tlSource
	if o.actor.System {
		return out, nil
	}
	rows, err := store.TimelineNotices(o.ctx, o.tx, rec, user, pos, n)
	if err != nil {
		return out, err
	}
	for _, x := range rows {
		tn := &TimelineNotice{ID: x.ID, Kind: x.Kind, Severity: x.Severity, Title: x.Title, Text: x.Text, Link: x.Link, Read: x.Read, Mail: x.Mail}
		p := store.TimelinePos{At: x.At, Src: store.TLNotice, Key: strconv.FormatInt(x.Seq, 10)}
		out.entries = append(out.entries, TimelineEntry{ID: "n:" + x.ID, Kind: "notice", At: tlAt(x.At), Notice: tn, pos: p})
	}
	if len(rows) == n {
		p := out.entries[len(out.entries)-1].pos
		out.frontier = &p
	}
	return out, nil
}

// ---------- live updates (contract 0105 §5)

// timelineEvent publishes that something was added to (or changed on) a record's timeline: the record's name and
// its row-scope fields, never the content. The SSE stream sends it as event timeline {model, name} to the viewers
// who may read the record (the record event's filter); they read the new entries through GET …/timeline.
func (o *op) timelineEvent(m *meta.Model, rec store.Record) error {
	return store.Notify(o.ctx, o.tx, store.Event{Type: "timeline", Org: o.actor.Org, Model: m.Name, Name: str(rec["name"]),
		Fields: o.e.eventFieldsIn(o.registry(), m, rec)})
}

// TimelineEvent is timelineEvent outside a unit of work (an attachment, written by the API): it reads the record
// and publishes on the pool. A record that is gone publishes nothing.
func (e *Engine) TimelineEvent(ctx context.Context, a Actor, model, name string) error {
	m := e.Reg().Model(model)
	if m == nil || m.IsChild {
		return nil
	}
	rec, err := store.Get(ctx, e.DB, e.Reg(), a.Org, m, name)
	if err != nil {
		if err == store.ErrNotFound {
			return nil
		}
		return err
	}
	return store.Notify(ctx, e.DB, store.Event{Type: "timeline", Org: a.Org, Model: m.Name, Name: name, Fields: e.eventFieldsIn(e.Reg(), m, rec)})
}

// stampDeletedRID is the timeline's delete step (contract 0105 §2): the record's approval requests and files without a
// uid get the deleted record's, so a later record of the name never lists them in its timeline, and a restore (same
// uid) finds them again. A row the uid backfill had not reached gets a uid no live record has.
func (o *op) stampDeletedRID(m *meta.Model, cur store.Record) error {
	gone := str(cur[store.RIDKey])
	if gone == "" {
		gone = newUUID()
	}
	return store.StampRecordRID(o.ctx, o.tx, o.actor.Org, m.Name, str(cur["name"]), gone)
}
