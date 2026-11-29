package engine

import (
	"context"
	"fmt"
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
	// CommentMentionsPerHour is the most mentions one author may write in a rolling hour (§5).
	CommentMentionsPerHour = 50
	// CommentNoticeKind is the built-in notice of a mention (§5).
	CommentNoticeKind = "kernel.comment.mentioned"

	commentExcerpt     = 140
	commentMentionable = 20
)

var (
	commentMention = regexp.MustCompile(`@\[([^\]\n]{0,80})\]\(user:([0-9]{1,18})\)`)
	commentLink    = regexp.MustCompile(`\[([^\]\n]+)\]\(\s*<?((?:[^\s()<>]|\([^\s()<>]*\))+)>?\s*\)`)
	commentEm      = regexp.MustCompile(`(^|[\s(])[*_]([^*_\s](?:[^*_\n]*[^*_\s])?)[*_]`)
	commentListMk  = regexp.MustCompile(`(?m)^[ \t]*([-*+]|\d{1,3}[.)])[ \t]+`)
	commentLabelX  = strings.NewReplacer("[", "", "]", "", "(", "", ")", "", "\n", " ")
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

// NormalizeCommentBody is a body as it is stored (§3): line breaks as \n, control characters other than \n and \t
// and invalid UTF-8 removed, trimmed.
func NormalizeCommentBody(s string) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) || r == ' ' || r == ' ' {
			return -1
		}
		return r
	}, s)
	return strings.TrimSpace(s)
}

// CommentPlain is a body as plain text for a notice or a mail (§5): mentions as @Name, links as their text, the
// markup removed, whitespace runs made one space, cut to max characters.
func CommentPlain(body string, max int) string {
	s := commentMention.ReplaceAllString(body, "@$1")
	s = commentLink.ReplaceAllString(s, "$1")
	s = commentListMk.ReplaceAllString(s, "")
	s = strings.NewReplacer("**", "", "__", "", "`", "").Replace(s)
	s = commentEm.ReplaceAllString(s, "$1$2")
	return NoticePlain(s, max)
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

// commentName is a member's name in a comment: the full name, else the part of the e-mail before @.
func commentName(full, email string) string {
	if n := strings.TrimSpace(full); n != "" {
		return n
	}
	if i := strings.IndexByte(email, '@'); i > 0 {
		return email[:i]
	}
	return email
}

func commentInvalid(code, msg string) error {
	return &ValidationError{Errors: []Issue{{Field: "body", Code: code, Message: msg}}, Warnings: []Issue{}}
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
			outlets: meta.StrList(r[4])}, name: commentName(str(r[5]), email)})
	}
	return out, nil
}

// commentRecord loads the record a comment belongs to and checks that the caller may read it (permission with its
// if:, and row scope), as GET /r/{model}/{name} does. lock takes a key-share lock on the row first, so a delete or a
// submit's rename waits for the unit of work. A child model has no comments (404). rec is the stored record with its
// status, before redaction: the check every reader goes through.
func (o *op) commentRecord(model, name string, lock bool) (*meta.Model, store.Record, error) {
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
	rec = o.e.Output(m, copyRecord(rec))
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
	return o.e.authorizeIn(o.registry(), o.ctx, o.tx, nil, a, m.Name, "read", rec) == nil &&
		o.e.guardIn(o.registry(), o.ctx, a, m.Name, rec, "read") == nil
}

// commentBody checks a body (§3, §5) and returns it as stored, with every mention's label set to the member's name,
// and the members it mentions. Every mentioned id must be a member who may read the record.
func (o *op) commentBody(m *meta.Model, rec store.Record, name, raw string) (string, []commentMember, error) {
	body := NormalizeCommentBody(raw)
	if body == "" {
		return "", nil, commentInvalid("required", "Tulis komentarnya dulu.")
	}
	ids := commentMentionIDs(body)
	if len(ids) > CommentMaxMentions {
		return "", nil, commentInvalid("too_many_mentions", fmt.Sprintf("Satu komentar paling banyak menyebut %d orang.", CommentMaxMentions))
	}
	var mentioned []commentMember
	if len(ids) > 0 {
		members, err := o.commentMembers()
		if err != nil {
			return "", nil, err
		}
		byID := map[int64]commentMember{}
		for _, mb := range members {
			byID[mb.user] = mb
		}
		for _, id := range ids {
			mb, ok := byID[id]
			if !ok { // no such user, or a user of another organisation: one answer for both
				return "", nil, commentInvalid("mention_unknown", "Orang yang disebut tidak ada di tim ini.")
			}
			if !o.memberCanRead(m, rec, mb) {
				return "", nil, commentInvalid("mention_no_access", mb.name+" tidak bisa membuka "+name+", jadi tidak bisa disebut.")
			}
			mentioned = append(mentioned, mb)
		}
		body = commentMention.ReplaceAllStringFunc(body, func(tok string) string {
			sm := commentMention.FindStringSubmatch(tok)
			id, _ := strconv.ParseInt(sm[2], 10, 64)
			return "@[" + commentLabelX.Replace(byID[id].name) + "](user:" + sm[2] + ")"
		})
	}
	if utf8.RuneCountInString(body) > CommentMaxChars {
		return "", nil, commentInvalid("too_long", fmt.Sprintf("Komentar paling panjang %d karakter.", CommentMaxChars))
	}
	return body, mentioned, nil
}

// mentionRate refuses a write that would take the author past CommentMentionsPerHour (§5). except is the comment
// being edited (its stored mentions are replaced).
func (o *op) mentionRate(adding int, except string) error {
	if adding == 0 {
		return nil
	}
	n, err := store.MentionsSince(o.ctx, o.tx, o.actor.Org, o.actor.ID, o.e.Now().Add(-time.Hour), except)
	if err != nil {
		return err
	}
	if n+int64(adding) > CommentMentionsPerHour {
		return &StatusError{429, "mention_rate", fmt.Sprintf("Kamu sudah menyebut %d orang dalam satu jam terakhir. Coba lagi nanti.", n)}
	}
	return nil
}

// commentNotices tells each mentioned member not in before (and not the author) about the comment (§5).
func (o *op) commentNotices(m *meta.Model, name string, c *store.Comment, mentioned []commentMember, before []int64) error {
	told := map[int64]bool{}
	for _, id := range before {
		told[id] = true
	}
	author := o.commentAuthorName(c.Author)
	if c.AuthorKind == "assistant" {
		author = "Asisten untuk " + author
	}
	text := CommentPlain(c.Body, commentExcerpt)
	mail := true
	for _, mb := range mentioned {
		if told[mb.user] || strings.EqualFold(mb.email, o.actor.ID) {
			continue
		}
		told[mb.user] = true
		err := o.notice(NoticeEvent{
			ID: CommentNoticeKind + ":" + c.ID + ":" + itoa(mb.user), Kind: CommentNoticeKind, Severity: "info",
			To:    NoticeTo{Emails: []string{mb.email}},
			Title: author + " menyebutmu di " + name, Text: text,
			Link: "/app/#/r/" + m.Name + "/" + name, Data: map[string]any{"model": m.Name, "name": name, "comment": c.ID},
		}, noticeOpts{record: &noticeRecord{model: m.Name, name: name}, mail: &mail})
		if err != nil {
			return err
		}
	}
	return nil
}

// commentAuthorName is the name shown for an author id.
func (o *op) commentAuthorName(id string) string {
	if id == "system" || id == "" {
		return "Sistem"
	}
	res, err := o.tx.Query(o.ctx, "select coalesce(full_name, '') from rk_users where email = $1", strings.ToLower(id))
	if err == nil && len(res.Rows) == 1 {
		return commentName(str(res.Rows[0][0]), id)
	}
	return commentName("", id)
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
		m, _, err := o.commentRecord(model, name, false)
		if err != nil {
			return err
		}
		rows, next, err := store.ListComments(o.ctx, o.tx, a.Org, m.Name, name, limit, before)
		if err != nil {
			return err
		}
		emails := []string{}
		for _, c := range rows {
			emails = append(emails, strings.ToLower(c.Author))
		}
		names := map[string]string{"system": "Sistem"}
		if len(emails) > 0 {
			res, err := o.tx.Query(o.ctx, "select email, coalesce(full_name, '') from rk_users where email = any($1)", emails)
			if err != nil {
				return err
			}
			for _, r := range res.Rows {
				names[strings.ToLower(str(r[0]))] = commentName(str(r[1]), str(r[0]))
			}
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
	var out *Comment
	err := e.run(ctx, a, func(o *op) error {
		m, rec, err := o.commentRecord(model, name, true)
		if err != nil {
			return err
		}
		if err := o.e.planReadOnlyIn(o.registry(), a, m, "comment", rec); err != nil {
			return err
		}
		text, mentioned, err := o.commentBody(m, rec, name, body)
		if err != nil {
			return err
		}
		if err := o.mentionRate(len(mentioned), ""); err != nil {
			return err
		}
		kind := "user"
		switch {
		case a.System:
			kind = "system"
		case opt.Assistant:
			kind = "assistant"
		}
		c := &store.Comment{Org: a.Org, Model: m.Name, Record: name, Author: strings.ToLower(a.ID), AuthorKind: kind, Body: text,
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
		if err := o.commentNotices(m, name, c, mentioned, nil); err != nil {
			return err
		}
		v := o.commentOut(c, nil)
		out = &v
		return nil
	})
	return out, err
}

// EditComment replaces the body of the caller's own comment within CommentEditWindow (§4); members it newly mentions
// are told.
func (e *Engine) EditComment(ctx context.Context, a Actor, model, name, id, body string) (*Comment, error) {
	var out *Comment
	err := e.run(ctx, a, func(o *op) error {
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
			return &StatusError{403, "not_author", "Hanya penulisnya yang bisa mengubah komentar ini."}
		}
		if o.e.Now().Sub(c.CreatedAt) >= CommentEditWindow {
			return conflict("edit_window_passed", "Komentar hanya bisa diubah dalam 15 menit setelah dikirim.")
		}
		if err := o.e.planReadOnlyIn(o.registry(), a, m, "comment", rec); err != nil {
			return err
		}
		text, mentioned, err := o.commentBody(m, rec, name, body)
		if err != nil {
			return err
		}
		if err := o.mentionRate(len(mentioned), c.ID); err != nil {
			return err
		}
		before := c.Mentions
		now := o.e.Now().UTC()
		c.Body, c.Mentions, c.EditedAt = text, memberIDs(mentioned), &now
		if err := store.EditComment(o.ctx, o.tx, a.Org, c.ID, c.Body, c.Mentions, now); err != nil {
			return err
		}
		if err := store.Audit(o.ctx, o.tx, a.Org, a.ID, "comment.edited", m.Name+"/"+name, "comment "+c.ID+" edited",
			map[string]any{"id": c.ID, "mentions": c.Mentions, "chars": utf8.RuneCountInString(text)}); err != nil {
			return err
		}
		if err := o.commentNotices(m, name, c, mentioned, before); err != nil {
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
		m, _, err := o.commentRecord(model, name, true)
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
			return &StatusError{403, "not_author", "Hanya penulisnya atau pemilik yang bisa menghapus komentar ini."}
		}
		if err := store.TombstoneComment(o.ctx, o.tx, a.Org, c.ID, strings.ToLower(a.ID), o.e.Now().UTC()); err != nil {
			return err
		}
		data := map[string]any{"id": c.ID, "mentions": c.Mentions, "chars": utf8.RuneCountInString(c.Body)}
		if !(own && open) {
			data["by_owner"], data["author"] = true, c.Author
		}
		return store.Audit(o.ctx, o.tx, a.Org, a.ID, "comment.deleted", m.Name+"/"+name, "comment "+c.ID+" deleted", data)
	})
}

// MentionableMembers lists the members who may read the record (at most 20, by name), for the composer's picker. q
// keeps the names that contain it, letter case ignored. Names only: never e-mails.
func (e *Engine) MentionableMembers(ctx context.Context, a Actor, model, name, q string) ([]Mentionable, error) {
	out := []Mentionable{}
	err := e.run(ctx, a, func(o *op) error {
		m, rec, err := o.commentRecord(model, name, false)
		if err != nil {
			return err
		}
		members, err := o.commentMembers()
		if err != nil {
			return err
		}
		q = strings.ToLower(strings.TrimSpace(q))
		sort.SliceStable(members, func(i, j int) bool { return strings.ToLower(members[i].name) < strings.ToLower(members[j].name) })
		for _, mb := range members {
			if q != "" && !strings.Contains(strings.ToLower(mb.name), q) {
				continue
			}
			if !o.memberCanRead(m, rec, mb) {
				continue
			}
			out = append(out, Mentionable{ID: mb.user, Name: mb.name})
			if len(out) >= commentMentionable {
				break
			}
		}
		return nil
	})
	return out, err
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
