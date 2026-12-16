package engine

import (
	"context"
	"fmt"
	"github.com/rangka-os/rangka-os/kernel/internal/locale"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Record comments and @mentions (contract 0103). A comment belongs to a document record by (model, name): reading and
// adding need read permission on the record (row scope included), edits and deletes are the author's within
// CommentEditWindow (the owner may delete any), and a mention tells a member who may read the record through a
// kernel notice (0066).

const (
	// CommentMaxChars is the longest body, in characters after trimming (§3).
	CommentMaxChars = 4000
	// CommentEditWindow is how long the author may edit or delete a comment (§2).
	CommentEditWindow = 15 * time.Minute
	// CommentMaxMentions is the most members one comment may mention (§5).
	CommentMaxMentions = 10
	// CommentMaxMentionTokens is the most mention tokens a body may hold, repeats included (§3).
	CommentMaxMentionTokens = 20
	// CommentMentionsPerHour is the most mention notices one author's comments may send in a rolling hour (§5).
	CommentMentionsPerHour = 50
	// CommentAssistantMentionsPerHour is the most mention notices the assistant's comments may send in a rolling hour,
	// per organisation (§5).
	CommentAssistantMentionsPerHour = 5
	// CommentMentionsPerMinute is one author's share of the organisation's mention budget per minute (§5), so one
	// member never uses up the budget of everyone else.
	CommentMentionsPerMinute = 10
	// CommentNoticeKind is the built-in notice of a mention (§5).
	CommentNoticeKind = "kernel.comment.mentioned"

	commentExcerpt       = 140
	commentMentionable   = 20
	commentMentionableMx = 50
)

var (
	commentMention = regexp.MustCompile(`@\[([^\]\n]{0,80})\]\(user:([0-9]{1,18})\)`)
	commentLink    = regexp.MustCompile(`\[([^\]\n]+)\]\(\s*<?((?:[^\s()<>]|\([^\s()<>]*\))+)>?\s*\)`)
	commentEm      = regexp.MustCompile(`(^|[\s(])[*_]([^*_\s](?:[^*_\n]*[^*_\s])?)[*_]`)
	commentListMk  = regexp.MustCompile(`(?m)^[ \t]*([-*+]|\d{1,3}[.)])[ \t]+`)
	commentURL     = regexp.MustCompile(`(?i)(?:\b[a-z][a-z0-9+.-]*://|\bwww\.|\bmailto:)\S*`)
	// a bare domain with an optional path: contoh.com, login.contoh.co.id/masuk (letters after the last dot, so
	// amounts such as 1.250.000 stay)
	commentDomain = regexp.MustCompile(`(?i)\b(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,24}\b(?:/\S*)?`)
	commentLabelX = strings.NewReplacer("[", "", "]", "", "(", "", ")", "", "\n", " ")
)

// CommentAuthor is who wrote a comment, as the API shows it.
type CommentAuthor struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"` // user | assistant | system
}

// Comment is a comment as the API and MCP show it (§8).
type Comment struct {
	ID        string        `json:"id"`
	Model     string        `json:"model"`
	Record    string        `json:"record"`
	Author    CommentAuthor `json:"author"`
	Body      string        `json:"body"`
	Mentions  []int64       `json:"mentions"`
	CreatedAt string        `json:"created_at"`
	EditedAt  *string       `json:"edited_at"`
	Edited    bool          `json:"edited"`
	Deleted   bool          `json:"deleted"`
	CanEdit   bool          `json:"can_edit"`
	CanDelete bool          `json:"can_delete"`
}

// CommentPage is one page of a record's comments, newest first; Next is the id to pass as before for older ones.
type CommentPage struct {
	Data []Comment `json:"data"`
	Next *string   `json:"next"`
}

// Mentionable is a member who may be mentioned on a record: one who may read it.
type Mentionable struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// MentionablePage is one page of the members who may be mentioned; Next is the offset of the next page.
type MentionablePage struct {
	Data []Mentionable `json:"data"`
	Next *int          `json:"next"`
}

// CommentOpts say how a comment is written.
type CommentOpts struct {
	// Assistant marks a comment the embedded assistant writes for the person (author kind assistant).
	Assistant bool
}

// commentMember is a member of the organisation as comments see them.
type commentMember struct {
	noticeMember
	name string
}

// NormalizeCommentBody is a body as it is stored (§3): line breaks as \n, control characters other than \n and \t,
// hidden format characters (bidi controls, zero-width characters; IsHiddenFormat) and invalid UTF-8 removed, trimmed.
func NormalizeCommentBody(s string) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) || r == ' ' || r == ' ' || IsHiddenFormat(r) {
			return -1
		}
		return r
	}, s)
	return strings.TrimSpace(s)
}

// CommentPlain is a body as plain text for a notice or a mail (§5): mentions as @Name, links as their text, the
// markup removed, whitespace runs made one space, cut to max characters.
func CommentPlain(body string, max int) string {
	return NoticePlain(commentPlain(body), max)
}

// CommentPlainNoLinks is CommentPlain with every address (scheme://…, www.…, mailto:…, a bare domain such as
// contoh.com/masuk) replaced by "[tautan]": the excerpt of an assistant's comment (§5), so text it was led to write
// cannot carry a link into an inbox.
func CommentPlainNoLinks(body string, max int) string {
	s := commentURL.ReplaceAllString(commentPlain(body), "[tautan]")
	return NoticePlain(commentDomain.ReplaceAllString(s, "[tautan]"), max)
}

func commentPlain(body string) string {
	s := commentMention.ReplaceAllString(body, "@$1")
	s = commentLink.ReplaceAllString(s, "$1")
	s = commentListMk.ReplaceAllString(s, "")
	s = strings.NewReplacer("**", "", "__", "", "`", "").Replace(s)
	return commentEm.ReplaceAllString(s, "$1$2")
}

// commentMentionIDs lists the distinct user ids a body mentions, in order.
func commentMentionIDs(body string) []int64 {
	out := []int64{}
	seen := map[int64]bool{}
	for _, m := range commentMention.FindAllStringSubmatch(body, -1) {
		id, err := strconv.ParseInt(m[2], 10, 64)
		if err != nil || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// commentName is a member's name in a comment: the full name without hidden format characters, else "Anggota #<id>"
// (never any part of an e-mail address).
func commentName(full string, id int64) string {
	full = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || IsHiddenFormat(r) {
			return -1
		}
		return r
	}, full)
	if n := strings.TrimSpace(full); n != "" {
		return n
	}
	if id > 0 {
		return "Anggota #" + itoa(id)
	}
	return "Anggota"
}

func commentInvalid(code, msg string) error {
	return &ValidationError{Errors: []Issue{{Field: "body", Code: code, Message: msg}}, Warnings: []Issue{}}
}

// precheckCommentBody runs the checks that need no database, before any lock is taken (§3): the normalised body, at
// most CommentMaxChars characters (counted before mentions are relabelled), at most CommentMaxMentionTokens mention
// tokens and CommentMaxMentions distinct members.
func precheckCommentBody(raw string) (string, error) {
	if len(raw) > 4*CommentMaxChars+1024 { // more bytes than any body within the limit can have
		return "", commentInvalid("too_long", fmt.Sprintf("Komentar paling panjang %d karakter.", CommentMaxChars))
	}
	body := NormalizeCommentBody(raw)
	if body == "" {
		return "", commentInvalid("required", "Tulis komentarnya dulu.")
	}
	if utf8.RuneCountInString(body) > CommentMaxChars {
		return "", commentInvalid("too_long", fmt.Sprintf("Komentar paling panjang %d karakter.", CommentMaxChars))
	}
	if len(commentMention.FindAllStringIndex(body, CommentMaxMentionTokens+1)) > CommentMaxMentionTokens ||
		len(commentMentionIDs(body)) > CommentMaxMentions {
		return "", commentInvalid("too_many_mentions", fmt.Sprintf("Satu komentar paling banyak menyebut %d orang.", CommentMaxMentions))
	}
	return body, nil
}

// commentMembers lists the organisation's members with their names.
func (o *op) commentMembers() ([]commentMember, error) {
	res, err := o.tx.Query(o.ctx, `select m.user_id, u.email, m.role, coalesce(m.record, ''), m.outlets, coalesce(u.full_name, '')
		from rk_members m join rk_users u on u.id = m.user_id where m.org_id = $1 order by m.user_id`, o.actor.Org)
	if err != nil {
		return nil, err
	}
	out := make([]commentMember, 0, len(res.Rows))
	for _, r := range res.Rows {
		id, _ := r[0].(int64)
		email := strings.ToLower(str(r[1]))
		out = append(out, commentMember{noticeMember: noticeMember{user: id, email: email, role: str(r[2]), record: str(r[3]),
			outlets: meta.StrList(r[4])}, name: commentName(str(r[5]), id)})
	}
	return out, nil
}

// commentRecord loads the record a comment belongs to and checks that the caller may read it (permission with its
// if:, and row scope), as GET /r/{model}/{name} does (clock fields refreshed first). lock takes a key-share lock on
// the row first, so a delete or a submit's rename waits for the unit of work. A child model has no comments (404). rec
// is the stored record with its status, before redaction: the check every reader goes through.
func (o *op) commentRecord(model, name string, lock bool) (*meta.Model, store.Record, error) {
	return o.readableRecord(model, name, lock, true)
}

// readableRecord is commentRecord; share says whether a live share of exactly this record lets a caller through whom the
// role's grant or row scope refuses (contract 0151 §4.2: comments, assignments, follows, tags and shares do; the
// timeline does not).
func (o *op) readableRecord(model, name string, lock, share bool) (*meta.Model, store.Record, error) {
	m := o.registry().Model(model)
	if m == nil || m.IsChild {
		return nil, nil, notFound("model " + model)
	}
	if lock {
		found, err := store.LockRecordKeyShare(o.ctx, o.tx, o.actor.Org, m.Name, name)
		if err != nil {
			return nil, nil, err
		}
		if !found {
			return nil, nil, notFound(model + " " + name)
		}
	}
	rec, err := o.load(m, name)
	if err != nil {
		return nil, nil, err
	}
	// clock computes as GET refreshes them, read in this transaction (never a second connection)
	if clock := o.e.clockFields(m); len(clock) > 0 || o.e.hasClockRows(m) {
		_ = o.e.newScope(o.ctx, o.tx, o.actor, m, rec, o.links).refreshClock(clock, true, false)
	}
	rec = o.e.Output(m, copyRecord(rec))
	if share {
		// the role's grant and row scope, else a live share of exactly this record (contract 0151 §4.2)
		if err := o.e.readGrantOrShare(o.registry(), o.ctx, o.tx, o.links, o.actor, m, rec); err != nil {
			return nil, nil, err
		}
		return m, rec, nil
	}
	if err := o.e.authorizeIn(o.registry(), o.ctx, o.tx, o.links, o.actor, m.Name, "read", rec); err != nil {
		return nil, nil, err
	}
	if err := o.e.guardIn(o.registry(), o.ctx, o.actor, m.Name, rec, "read"); err != nil {
		return nil, nil, err
	}
	return m, rec, nil
}

// memberCanRead reports whether a member may read rec, the check of §2 for them.
func (o *op) memberCanRead(m *meta.Model, rec store.Record, mb commentMember) bool {
	a := mb.actor(o.actor.Org)
	if o.e.authorizeIn(o.registry(), o.ctx, o.tx, nil, a, m.Name, "read", rec) == nil &&
		o.e.guardIn(o.registry(), o.ctx, a, m.Name, rec, "read") == nil {
		return true
	}
	return o.userShareAllows(m, str(rec["name"]), mb.user, "read") // contract 0151 §4.2
}

// commentBody resolves the mentions of a prechecked body (§5) and returns it as stored, with every mention's label set
// to the member's name, and the members it mentions. Every mentioned id must be a member who may read the record; an
// id that is not one, for whatever reason, gets one answer (mention_refused) that names nobody: a member who may not
// read the record is never in the caller's picker for it.
func (o *op) commentBody(m *meta.Model, rec store.Record, name, body string) (string, []commentMember, error) {
	ids := commentMentionIDs(body)
	if len(ids) == 0 {
		return body, nil, nil
	}
	members, err := o.commentMembers()
	if err != nil {
		return "", nil, err
	}
	byID := map[int64]commentMember{}
	for _, mb := range members {
		byID[mb.user] = mb
	}
	// every id gets the same work before the answer: an id that is no member is checked as the caller would be, so a
	// refusal takes about as long for a member who may not read the record as for nobody (§5)
	self := commentMember{noticeMember: noticeMember{email: strings.ToLower(o.actor.ID), role: firstRole(o.actor), record: o.actor.UserName, outlets: o.actor.Outlets}}
	var mentioned []commentMember
	refused := false
	for _, id := range ids {
		mb, ok := byID[id]
		if !ok {
			o.memberCanRead(m, rec, self)
			refused = true
			continue
		}
		if !o.memberCanRead(m, rec, mb) {
			refused = true
			continue
		}
		mentioned = append(mentioned, mb)
	}
	if refused {
		return "", nil, commentInvalid("mention_refused", "Ada orang yang disebut yang tidak bisa membuka "+name+" atau tidak ada di tim ini. Pilih orang dari daftar saat mengetik @.")
	}
	body = commentMention.ReplaceAllStringFunc(body, func(tok string) string {
		sm := commentMention.FindStringSubmatch(tok)
		id, _ := strconv.ParseInt(sm[2], 10, 64)
		return "@[" + commentLabelX.Replace(byID[id].name) + "](user:" + sm[2] + ")"
	})
	return body, mentioned, nil
}

// toNotify is the members of mentioned not yet told about the comment and not its author.
func (o *op) toNotify(mentioned []commentMember, notified []int64) []commentMember {
	told := map[int64]bool{}
	for _, id := range notified {
		told[id] = true
	}
	var out []commentMember
	for _, mb := range mentioned {
		if told[mb.user] || strings.EqualFold(mb.email, o.actor.ID) {
			continue
		}
		told[mb.user] = true
		out = append(out, mb)
	}
	return out
}

// mentionRate refuses a write whose notices would take the author past CommentMentionsPerHour or past their share of
// the organisation's mention budget this minute (CommentMentionsPerMinute), or the assistant past
// CommentAssistantMentionsPerHour in the organisation (§5). It counts the send ledger (rk_mention_sends, by send time:
// neither an edit nor a record delete resets it), under a transaction-level advisory lock per author (and per
// organisation for the assistant, taken first), so concurrent writes are counted one after another. The locks are
// tried, never waited for: while another write of the same author (or another assistant mention in the organisation)
// is being sent, this one is refused with 429 mention_busy, so a waiting request never holds a pool connection.
func (o *op) mentionRate(adding int, assistant bool) error {
	if adding == 0 {
		return nil
	}
	org, now := o.actor.Org, o.e.Now()
	busy := &StatusError{Status: 429, Code: "mention_busy", Msg: "Komentar dengan sebutan sebelumnya masih dikirim. Coba kirim lagi sebentar lagi."}
	if assistant {
		if ok, err := store.TryLockMentionRate(o.ctx, o.tx, org, ""); err != nil {
			return err
		} else if !ok {
			return busy
		}
		n, err := store.AssistantMentionSendsSince(o.ctx, o.tx, org, now.Add(-time.Hour))
		if err != nil {
			return err
		}
		if n+int64(adding) > CommentAssistantMentionsPerHour {
			return &StatusError{Status: 429, Code: "mention_rate", Msg: fmt.Sprintf("Asisten sudah menyebut %d orang dalam satu jam terakhir. Sebut orangnya sendiri di aplikasi.", n)}
		}
	}
	author := strings.ToLower(o.actor.ID)
	if ok, err := store.TryLockMentionRate(o.ctx, o.tx, org, author); err != nil {
		return err
	} else if !ok {
		return busy
	}
	n, err := store.MentionSendsSince(o.ctx, o.tx, org, author, now.Add(-time.Hour))
	if err != nil {
		return err
	}
	if n+int64(adding) > CommentMentionsPerHour {
		return &StatusError{Status: 429, Code: "mention_rate", Msg: fmt.Sprintf("Kamu sudah menyebut %d orang dalam satu jam terakhir. Coba lagi nanti.", n)}
	}
	m, err := store.MentionSendsSince(o.ctx, o.tx, org, author, now.UTC().Truncate(time.Minute))
	if err != nil {
		return err
	}
	if m+int64(adding) > CommentMentionsPerMinute {
		return &StatusError{Status: 429, Code: "mention_rate", Msg: fmt.Sprintf("Kamu sudah menyebut %d orang dalam semenit ini. Tunggu sebentar, lalu kirim lagi.", m)}
	}
	return nil
}

// commentNotices tells each member of notify about the comment (§5) and stores the grown notified set: only members
// whose notice was written join it. An assistant's comment is inbox only (never mail or the host) and its excerpt has
// no links.
func (o *op) commentNotices(m *meta.Model, name string, c *store.Comment, notify []commentMember) error {
	if len(notify) == 0 {
		return nil
	}
	author := o.commentAuthorName(c.Author)
	title, text, opt := author+" menyebutmu di "+name, CommentPlain(c.Body, commentExcerpt), noticeOpts{record: &noticeRecord{model: m.Name, name: name}}
	if c.AuthorKind == "assistant" {
		title = "Asisten (atas nama " + author + ") menyebutmu di " + name
		text, opt.noMail = CommentPlainNoLinks(c.Body, commentExcerpt), true
	} else {
		mail := true
		opt.mail = &mail
	}
	local := func(l locale.Locale) (string, string) { // contract 0125 §3: the words around the comment, not the comment
		a := map[string]string{"author": author, "name": name}
		if c.AuthorKind == "assistant" {
			return locale.T(l.Language(), "Asisten (atas nama {author}) menyebutmu di {name}", a), text
		}
		return locale.T(l.Language(), "{author} menyebutmu di {name}", a), text
	}
	grown := append([]int64{}, c.Notified...)
	for _, mb := range notify {
		sent, err := o.emit(NoticeEvent{
			ID: CommentNoticeKind + ":" + c.ID + ":" + itoa(mb.user), Kind: CommentNoticeKind, Severity: "info",
			To:    NoticeTo{Emails: []string{mb.email}},
			Title: title, Text: text, Local: local,
			Link: "/app/#/r/" + m.Name + "/" + name, Data: map[string]any{"model": m.Name, "name": name, "comment": c.ID},
		}, opt)
		if err != nil {
			return err
		}
		if sent > 0 {
			grown = append(grown, mb.user)
		}
	}
	sent := len(grown) - len(c.Notified)
	if sent == 0 {
		return nil
	}
	c.Notified = grown
	if err := store.RecordMentionSends(o.ctx, o.tx, c.Org, strings.ToLower(o.actor.ID), c.AuthorKind, sent, o.e.Now().UTC()); err != nil {
		return err
	}
	return store.SetCommentNotified(o.ctx, o.tx, c.Org, c.ID, grown)
}

// commentAuthorName is the name shown for an author id.
func (o *op) commentAuthorName(id string) string {
	if id == "system" || id == "" {
		return "Sistem"
	}
	res, err := o.tx.Query(o.ctx, "select id, coalesce(full_name, '') from rk_users where email = $1", strings.ToLower(id))
	if err == nil && len(res.Rows) == 1 {
		uid, _ := res.Rows[0][0].(int64)
		return commentName(str(res.Rows[0][1]), uid)
	}
	return commentName("", 0)
}

// commentNames reads the display names of the authors of rows in one query (by e-mail; "system" is Sistem).
func (o *op) commentNames(rows []store.Comment) (map[string]string, error) {
	emails := []string{}
	for _, c := range rows {
		emails = append(emails, strings.ToLower(c.Author))
	}
	names := map[string]string{"system": "Sistem"}
	if len(emails) > 0 {
		res, err := o.tx.Query(o.ctx, "select email, id, coalesce(full_name, '') from rk_users where email = any($1)", emails)
		if err != nil {
			return nil, err
		}
		for _, r := range res.Rows {
			uid, _ := r[1].(int64)
			names[strings.ToLower(str(r[0]))] = commentName(str(r[2]), uid)
		}
	}
	return names, nil
}

// commentOut is a stored comment as the caller sees it.
func (o *op) commentOut(c *store.Comment, names map[string]string) Comment {
	name, ok := names[strings.ToLower(c.Author)]
	if !ok {
		name = o.commentAuthorName(c.Author)
	}
	out := Comment{ID: c.ID, Model: c.Model, Record: c.Record, Author: CommentAuthor{ID: c.Author, Name: name, Kind: c.AuthorKind},
		Body: c.Body, Mentions: c.Mentions, CreatedAt: c.CreatedAt.UTC().Format(time.RFC3339), Edited: c.EditedAt != nil, Deleted: c.Deleted}
	if c.EditedAt != nil {
		s := c.EditedAt.UTC().Format(time.RFC3339)
		out.EditedAt = &s
	}
	if c.Deleted {
		out.Body, out.Mentions = "", []int64{}
		return out
	}
	if out.Mentions == nil {
		out.Mentions = []int64{}
	}
	own := strings.EqualFold(c.Author, o.actor.ID) && !o.actor.System
	open := o.e.Now().Sub(c.CreatedAt) < CommentEditWindow
	out.CanEdit = own && open
	out.CanDelete = (own && open) || hasRole(o.actor, "owner")
	return out
}

// ListComments is a page of the record's comments, newest first (§8), for a caller who may read the record.
func (e *Engine) ListComments(ctx context.Context, a Actor, model, name string, limit int, before string) (*CommentPage, error) {
	var page *CommentPage
	err := e.run(ctx, a, func(o *op) error {
		m, rec, err := o.commentRecord(model, name, false)
		if err != nil {
			return err
		}
		rows, next, err := store.ListComments(o.ctx, o.tx, a.Org, m.Name, name, str(rec[store.RIDKey]), limit, before)
		if err != nil {
			return err
		}
		names, err := o.commentNames(rows)
		if err != nil {
			return err
		}
		page = &CommentPage{Data: make([]Comment, 0, len(rows))}
		for i := range rows {
			page.Data = append(page.Data, o.commentOut(&rows[i], names))
		}
		if next != "" {
			page.Next = &next
		}
		return nil
	})
	return page, err
}

// AddComment writes a comment on a record the caller may read (§2), checks its mentions (§5) and tells the members it
// mentions.
func (e *Engine) AddComment(ctx context.Context, a Actor, model, name, body string, opt CommentOpts) (*Comment, error) {
	if err := e.VirtualRefusal(model, false); err != nil { // contract 0157 §5
		return nil, err
	}
	pre, err := precheckCommentBody(body)
	if err != nil {
		return nil, err
	}
	var out *Comment
	err = e.run(ctx, a, func(o *op) error {
		m, rec, err := o.commentRecord(model, name, true)
		if err != nil {
			return err
		}
		if err := o.e.planReadOnlyIn(o.registry(), a, m, "comment", rec); err != nil {
			return err
		}
		text, mentioned, err := o.commentBody(m, rec, name, pre)
		if err != nil {
			return err
		}
		kind := "user"
		switch {
		case a.System:
			kind = "system"
		case opt.Assistant:
			kind = "assistant"
		}
		notify := o.toNotify(mentioned, nil)
		if err := o.mentionRate(len(notify), kind == "assistant"); err != nil {
			return err
		}
		// the record's incarnation, read under the key-share lock (contract 0103 §7); "" until its uid is filled
		c := &store.Comment{Org: a.Org, Model: m.Name, Record: name, RID: str(rec[store.RIDKey]), Author: strings.ToLower(a.ID), AuthorKind: kind, Body: text,
			Mentions: memberIDs(mentioned), CreatedAt: o.e.Now().UTC()}
		if a.System {
			c.Author = "system"
		}
		if err := store.InsertComment(o.ctx, o.tx, c); err != nil {
			return err
		}
		if err := store.Audit(o.ctx, o.tx, a.Org, a.ID, "comment.added", m.Name+"/"+name, "comment "+c.ID+" added",
			map[string]any{"id": c.ID, "mentions": c.Mentions, "chars": utf8.RuneCountInString(text), "kind": kind}); err != nil {
			return err
		}
		if err := o.commentNotices(m, name, c, notify); err != nil {
			return err
		}
		if err := o.followCommented(m, name, c, mentioned); err != nil { // the record's followers (contract 0151 §2)
			return err
		}
		if err := o.timelineEvent(m, rec); err != nil { // contract 0105 §5
			return err
		}
		v := o.commentOut(c, nil)
		out = &v
		return nil
	})
	return out, err
}

// EditComment replaces the body of the caller's own comment within CommentEditWindow (§4); members it mentions that
// were never told about this comment are told.
func (e *Engine) EditComment(ctx context.Context, a Actor, model, name, id, body string) (*Comment, error) {
	pre, err := precheckCommentBody(body)
	if err != nil {
		return nil, err
	}
	var out *Comment
	err = e.run(ctx, a, func(o *op) error {
		m, rec, err := o.commentRecord(model, name, true)
		if err != nil {
			return err
		}
		c, err := store.GetComment(o.ctx, o.tx, a.Org, m.Name, name, id, true)
		if err != nil {
			if IsNotFound(err) {
				return notFound("komentar")
			}
			return err
		}
		if c.Deleted {
			return conflict("deleted", "Komentar ini sudah dihapus.")
		}
		if !strings.EqualFold(c.Author, a.ID) || a.System {
			return &StatusError{Status: 403, Code: "not_author", Msg: "Hanya penulisnya yang bisa mengubah komentar ini."}
		}
		if o.e.Now().Sub(c.CreatedAt) >= CommentEditWindow {
			return conflict("edit_window_passed", "Komentar hanya bisa diubah dalam 15 menit setelah dikirim.")
		}
		if err := o.e.planReadOnlyIn(o.registry(), a, m, "comment", rec); err != nil {
			return err
		}
		text, mentioned, err := o.commentBody(m, rec, name, pre)
		if err != nil {
			return err
		}
		notify := o.toNotify(mentioned, c.Notified)
		if err := o.mentionRate(len(notify), c.AuthorKind == "assistant"); err != nil {
			return err
		}
		now := o.e.Now().UTC()
		c.Body, c.Mentions, c.EditedAt = text, memberIDs(mentioned), &now
		if err := store.EditComment(o.ctx, o.tx, a.Org, c.ID, c.Body, c.Mentions, now); err != nil {
			return err
		}
		if err := store.Audit(o.ctx, o.tx, a.Org, a.ID, "comment.edited", m.Name+"/"+name, "comment "+c.ID+" edited",
			map[string]any{"id": c.ID, "mentions": c.Mentions, "chars": utf8.RuneCountInString(text)}); err != nil {
			return err
		}
		if err := o.commentNotices(m, name, c, notify); err != nil {
			return err
		}
		if err := o.timelineEvent(m, rec); err != nil { // contract 0105 §5
			return err
		}
		v := o.commentOut(c, nil)
		out = &v
		return nil
	})
	return out, err
}

// DeleteComment makes a comment a tombstone (§4): the author's own within CommentEditWindow, or any comment for the
// owner. Deleting a tombstone again does nothing.
func (e *Engine) DeleteComment(ctx context.Context, a Actor, model, name, id string) error {
	return e.run(ctx, a, func(o *op) error {
		m, rec, err := o.commentRecord(model, name, true)
		if err != nil {
			return err
		}
		c, err := store.GetComment(o.ctx, o.tx, a.Org, m.Name, name, id, true)
		if err != nil {
			if IsNotFound(err) {
				return notFound("komentar")
			}
			return err
		}
		if c.Deleted {
			return nil
		}
		own := strings.EqualFold(c.Author, a.ID) && !a.System
		open := o.e.Now().Sub(c.CreatedAt) < CommentEditWindow
		owner := hasRole(a, "owner")
		switch {
		case own && open, owner:
		case own:
			return conflict("edit_window_passed", "Komentar hanya bisa dihapus dalam 15 menit setelah dikirim.")
		default:
			return &StatusError{Status: 403, Code: "not_author", Msg: "Hanya penulisnya atau pemilik yang bisa menghapus komentar ini."}
		}
		if err := store.TombstoneComment(o.ctx, o.tx, a.Org, c.ID, strings.ToLower(a.ID), o.e.Now().UTC()); err != nil {
			return err
		}
		data := map[string]any{"id": c.ID, "mentions": c.Mentions, "chars": utf8.RuneCountInString(c.Body)}
		if !(own && open) {
			data["by_owner"], data["author"] = true, c.Author
		}
		if err := store.Audit(o.ctx, o.tx, a.Org, a.ID, "comment.deleted", m.Name+"/"+name, "comment "+c.ID+" deleted", data); err != nil {
			return err
		}
		return o.timelineEvent(m, rec) // contract 0105 §5
	})
}

// MentionableMembers is a page of the members who may read the record, by name, for the composer's picker: those
// whose name contains q (letter case ignored), limit (1–50, default 20) from offset. Names only: never e-mails.
func (e *Engine) MentionableMembers(ctx context.Context, a Actor, model, name, q string, limit, offset int) (*MentionablePage, error) {
	if limit <= 0 {
		limit = commentMentionable
	}
	if limit > commentMentionableMx {
		limit = commentMentionableMx
	}
	if offset < 0 {
		offset = 0
	}
	page := &MentionablePage{Data: []Mentionable{}}
	err := e.run(ctx, a, func(o *op) error {
		page.Data, page.Next = []Mentionable{}, nil
		m, rec, err := o.commentRecord(model, name, false)
		if err != nil {
			return err
		}
		members, err := o.commentMembers()
		if err != nil {
			return err
		}
		q := strings.ToLower(strings.TrimSpace(NormalizeCommentBody(q)))
		sort.SliceStable(members, func(i, j int) bool { return strings.ToLower(members[i].name) < strings.ToLower(members[j].name) })
		seen := 0
		for _, mb := range members {
			if q != "" && !strings.Contains(strings.ToLower(mb.name), q) {
				continue
			}
			if !o.memberCanRead(m, rec, mb) {
				continue
			}
			if seen < offset {
				seen++
				continue
			}
			if len(page.Data) == limit {
				nx := offset + limit
				page.Next = &nx
				break
			}
			page.Data = append(page.Data, Mentionable{ID: mb.user, Name: mb.name})
		}
		return nil
	})
	return page, err
}

func memberIDs(ms []commentMember) []int64 {
	out := make([]int64, 0, len(ms))
	for _, m := range ms {
		out = append(out, m.user)
	}
	return out
}

// deleteComments is the record comments' delete step (contract 0104 §2): a record's comments go with it, cascaded
// rows included, so a record created again under this name starts without them (contract 0103 §6). It has no restore
// step: a restored record comes back without its comments until they are keyed by rid (contract 0103 §7).
func (o *op) deleteComments(m *meta.Model, cur store.Record) error {
	return store.DeleteRecordComments(o.ctx, o.tx, o.actor.Org, m.Name, str(cur["name"]))
}

// firstRole is the actor's first role ("" without one).
func firstRole(a Actor) string {
	if len(a.Roles) > 0 {
		return a.Roles[0]
	}
	return ""
}
