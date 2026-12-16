package engine

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/locale"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Sharing one record with one person (contract 0151 §4). A live share lets its member read (and, for write, change)
// exactly that record: the engine checks it only at the entry points of §4.2, after the role's grant or row scope
// refused, and only for the exact (org, model, name, person). It is never part of the permission evaluator, so no
// list, aggregate, export, search or link lookup can pick it up.

const (
	// ShareMaxPerRecord bounds the live shares of one record (§4.1).
	ShareMaxPerRecord = 50
	// ShareGrantedKind is the notice the person a record is shared with gets (§4.1).
	ShareGrantedKind = "kernel.share.granted"
	// ShareRead and ShareWrite are the two accesses.
	ShareRead  = "read"
	ShareWrite = "write"
)

// SharePerson is a member as a share shows them.
type SharePerson struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// ShareOut is a share as the API and MCP show it (§5).
type ShareOut struct {
	ID        string          `json:"id"`
	Model     string          `json:"model"`
	Record    string          `json:"record"`
	Title     string          `json:"title"`
	User      SharePerson     `json:"user"`
	Access    string          `json:"access"`
	SharedBy  AssignmentActor `json:"shared_by"`
	CreatedAt string          `json:"created_at"`
	RevokedAt *string         `json:"revoked_at"`
	CanRevoke bool            `json:"can_revoke"`
}

// ShareList is a record's live shares for who may share it; Mine is the caller's own live share's access, or nil,
// and MineID its id (to give it back).
type ShareList struct {
	Data     []ShareOut `json:"data"`
	CanShare bool       `json:"can_share"`
	Mine     *string    `json:"mine"`
	MineID   *string    `json:"mine_id"`
}

// SharedPage is a page of what is shared with the caller.
type SharedPage struct {
	Data []ShareOut `json:"data"`
	Next *int       `json:"next"`
}

// shareable reports whether a model's records may be shared, followed and tagged: a document model, not a child.
func shareable(m *meta.Model) bool { return m != nil && !m.IsChild && !m.IsVirtual() }

// isPermissionErr reports whether err is a refusal by grant or row scope (the only refusals a share can lift).
func isPermissionErr(err error) bool {
	var pe *PermissionError
	return errors.As(err, &pe)
}

// shareAllows reports whether a live share of model/name to the actor gives action ("read" or "write"): a write share
// gives both. q is the transaction (or the pool).
func (e *Engine) shareAllows(ctx context.Context, q pg.Querier, a Actor, m *meta.Model, name, action string) bool {
	if a.System || a.ID == "" || !shareable(m) || name == "" {
		return false
	}
	access, err := store.ShareAccess(ctx, q, a.Org, m.Name, name, a.ID)
	if err != nil {
		e.Log("share: %v", err)
		return false
	}
	return access == ShareWrite || (access == ShareRead && action == "read")
}

// userShareAllows is shareAllows for a member by user id (notices, pickers).
func (o *op) userShareAllows(m *meta.Model, name string, user int64, action string) bool {
	if user == 0 || !shareable(m) || name == "" {
		return false
	}
	access, err := store.UserShareAccess(o.ctx, o.tx, o.actor.Org, m.Name, name, user)
	if err != nil {
		o.e.Log("share: %v", err)
		return false
	}
	return access == ShareWrite || (access == ShareRead && action == "read")
}

// readGrantOrShare is the read check of the record entry points of §4.2: the role's grant and row scope, else a live
// share of exactly this record.
func (e *Engine) readGrantOrShare(reg *meta.Registry, ctx context.Context, q pg.Querier, links map[string]map[string]any, a Actor, m *meta.Model, rec store.Record) error {
	err := e.authorizeIn(reg, ctx, q, links, a, m.Name, "read", rec)
	if err == nil {
		err = e.guardIn(reg, ctx, a, m.Name, rec, "read")
	}
	if err != nil && isPermissionErr(err) && e.shareAllows(ctx, q, a, m, str(rec["name"]), "read") {
		return nil
	}
	return err
}

// writeByRole reports whether the actor may write rec by their role's grant and row scope (not through a share).
func (o *op) writeByRole(m *meta.Model, rec store.Record) bool {
	return o.e.authorizeIn(o.registry(), o.ctx, o.tx, o.links, o.actor, m.Name, "write", rec) == nil &&
		o.e.guardIn(o.registry(), o.ctx, o.actor, m.Name, rec, "write") == nil
}

// readByRole reports whether the actor may read rec by their role's grant and row scope.
func (o *op) readByRole(m *meta.Model, rec store.Record) bool {
	return o.e.authorizeIn(o.registry(), o.ctx, o.tx, o.links, o.actor, m.Name, "read", rec) == nil &&
		o.e.guardIn(o.registry(), o.ctx, o.actor, m.Name, rec, "read") == nil
}

// mayShare: who may grant, list and pick for a record's shares (§4.1): read and write by role, or the owner.
func (o *op) mayShare(m *meta.Model, rec store.Record) bool {
	if o.actor.System {
		return false
	}
	return unrestricted(o.actor) || (o.readByRole(m, rec) && o.writeByRole(m, rec))
}

// shareRecord loads a record the caller may read (role or share), for the share endpoints; it answers as GET would.
func (o *op) shareRecord(model, name string, lock bool) (*meta.Model, store.Record, error) {
	m, rec, err := o.commentRecord(model, name, lock)
	if err != nil {
		return nil, nil, err
	}
	return m, rec, nil
}

// shareOut is a stored share as the caller sees it.
func (o *op) shareOut(s *store.Share, names assignNames, title string, canManage bool, self int64) ShareOut {
	out := ShareOut{ID: s.ID, Model: s.Model, Record: s.Record, Title: title, User: SharePerson{ID: s.User, Name: names.user(s.User)}, Access: s.Access,
		SharedBy: AssignmentActor{ID: s.SharedBy, Name: names.email(s.SharedBy)}, CreatedAt: s.CreatedAt.UTC().Format(time.RFC3339)}
	if s.RevokedAt != nil {
		v := s.RevokedAt.UTC().Format(time.RFC3339)
		out.RevokedAt = &v
	}
	live := s.RevokedAt == nil
	out.CanRevoke = live && (canManage || (strings.EqualFold(s.SharedBy, o.actor.ID) && !o.actor.System) || (self != 0 && self == s.User))
	return out
}

// shareNames reads the names a list of shares shows.
func (o *op) shareNames(rows []store.Share) (assignNames, error) {
	as := make([]store.Assignment, 0, len(rows))
	for _, s := range rows {
		as = append(as, store.Assignment{Assignee: s.User, AssignedBy: s.SharedBy})
	}
	return o.assignNames(as)
}

// ListShares is a record's live shares for who may share it (else an empty list), and the caller's own share (§5).
func (e *Engine) ListShares(ctx context.Context, a Actor, model, name string) (*ShareList, error) {
	var out *ShareList
	err := e.run(ctx, a, func(o *op) error {
		m, rec, err := o.shareRecord(model, name, false)
		if err != nil {
			return err
		}
		self, err := selfID(o.ctx, o.tx, a)
		if err != nil {
			return err
		}
		out = &ShareList{Data: []ShareOut{}, CanShare: o.mayShare(m, rec)}
		rows, err := store.LiveShares(o.ctx, o.tx, a.Org, m.Name, name)
		if err != nil {
			return err
		}
		for i := range rows {
			if self != 0 && rows[i].User == self {
				acc, id := rows[i].Access, rows[i].ID
				out.Mine, out.MineID = &acc, &id
			}
		}
		if !out.CanShare {
			return nil
		}
		names, err := o.shareNames(rows)
		if err != nil {
			return err
		}
		title := o.recordTitle(m, rec)
		for i := range rows {
			out.Data = append(out.Data, o.shareOut(&rows[i], names, title, true, self))
		}
		return nil
	})
	return out, err
}

// ShareInput is a new share or a changed access (§4.1).
type ShareInput struct {
	User   int64
	Access string
}

// Share shares a record with a member, or changes the access of their live share (§4.1). created reports a new share.
func (e *Engine) Share(ctx context.Context, a Actor, model, name string, in ShareInput) (out *ShareOut, created bool, err error) {
	if err := e.VirtualRefusal(model, false); err != nil { // contract 0157 §5
		return nil, false, err
	}
	if in.Access != ShareRead && in.Access != ShareWrite {
		return nil, false, assignInvalid("access", "invalid", "Akses harus read atau write.")
	}
	if in.User <= 0 {
		return nil, false, assignInvalid("user", "required", "Pilih orang yang diberi akses.")
	}
	err = e.run(ctx, a, func(o *op) error {
		created = false
		m, rec, err := o.shareRecord(model, name, true)
		if err != nil {
			return err
		}
		if !o.mayShare(m, rec) {
			return &StatusError{Status: 403, Code: "not_allowed", Msg: "Hanya yang boleh mengubah " + name + " atau pemilik yang bisa membagikannya."}
		}
		if err := o.e.planReadOnlyIn(o.registry(), a, m, "share", rec); err != nil {
			return err
		}
		members, err := o.assignMembers()
		if err != nil {
			return err
		}
		self, err := selfID(o.ctx, o.tx, a)
		if err != nil {
			return err
		}
		var to *assignMember
		for i := range members {
			if members[i].user == in.User {
				to = &members[i]
			}
		}
		if to == nil || in.User == self {
			return assignInvalid("user", "share_refused", "Orang ini tidak bisa diberi akses ke "+name+". Pilih orang dari daftar.")
		}
		live, err := store.LiveShares(o.ctx, o.tx, a.Org, m.Name, name)
		if err != nil {
			return err
		}
		has := false
		for _, s := range live {
			if s.User == in.User {
				has = true
			}
		}
		if !has && len(live) >= ShareMaxPerRecord {
			return assignInvalid("user", "too_many_shares", "Satu data paling banyak dibagikan ke 50 orang.")
		}
		now := o.e.Now().UTC()
		s := store.Share{Org: a.Org, Model: m.Name, Record: name, User: in.User, Access: in.Access, SharedBy: strings.ToLower(a.ID), CreatedAt: now}
		isNew, changed, err := store.PutShare(o.ctx, o.tx, &s)
		if err != nil {
			return err
		}
		created = isNew
		kind := ""
		switch {
		case isNew:
			kind = "share.granted"
		case changed:
			kind = "share.changed"
		}
		if kind != "" {
			if err := store.Audit(o.ctx, o.tx, a.Org, a.ID, kind, m.Name+"/"+name, kind+" "+s.ID,
				map[string]any{"id": s.ID, "user": s.User, "access": s.Access}); err != nil {
				return err
			}
		}
		if isNew || changed {
			if err := o.shareNotice(m, name, &s, *to); err != nil {
				return err
			}
		}
		names, err := o.shareNames([]store.Share{s})
		if err != nil {
			return err
		}
		v := o.shareOut(&s, names, o.recordTitle(m, rec), true, self)
		out = &v
		return nil
	})
	return out, created, err
}

// shareNotice tells the person a record was shared with them, or that their access changed (§4.1).
func (o *op) shareNotice(m *meta.Model, name string, s *store.Share, to assignMember) error {
	by := o.commentAuthorName(s.SharedBy)
	mail := true
	text := func(lang string) string {
		if s.Access == ShareWrite {
			return locale.T(lang, "Kamu bisa melihat dan mengubah {name}.", map[string]string{"name": name})
		}
		return locale.T(lang, "Kamu bisa melihat {name}.", map[string]string{"name": name})
	}
	return o.notice(NoticeEvent{
		ID: ShareGrantedKind + ":" + s.ID + ":" + s.Access, Kind: ShareGrantedKind, Severity: "info",
		To:    NoticeTo{Emails: []string{to.email}},
		Title: by + " membagikan " + name + " denganmu", Text: text(locale.ID),
		Local: func(l locale.Locale) (string, string) {
			return locale.T(l.Language(), "{by} membagikan {name} denganmu", map[string]string{"by": by, "name": name}), text(l.Language())
		},
		Link: "/app/#/r/" + m.Name + "/" + name, Data: map[string]any{"model": m.Name, "name": name, "share": s.ID},
	}, noticeOpts{record: &noticeRecord{model: m.Name, name: name}, mail: &mail})
}

// RevokeShare revokes a live share (§4.1): the person who shared it, the owner, who may write the record by role, or
// the person it is shared with.
func (e *Engine) RevokeShare(ctx context.Context, a Actor, model, name, id string) (*ShareOut, error) {
	var out *ShareOut
	err := e.run(ctx, a, func(o *op) error {
		m, rec, err := o.shareRecord(model, name, true)
		if err != nil {
			return err
		}
		s, err := store.GetShare(o.ctx, o.tx, a.Org, m.Name, name, id)
		if err != nil {
			if IsNotFound(err) {
				return notFound("akses")
			}
			return err
		}
		self, err := selfID(o.ctx, o.tx, a)
		if err != nil {
			return err
		}
		manage := o.mayShare(m, rec)
		if s.RevokedAt != nil {
			return conflict("revoked", "Akses ini sudah dicabut.")
		}
		if !manage && !(strings.EqualFold(s.SharedBy, a.ID) && !a.System) && !(self != 0 && self == s.User) {
			return &StatusError{Status: 403, Code: "not_allowed", Msg: "Kamu tidak bisa mencabut akses ini."}
		}
		now := o.e.Now().UTC()
		by := strings.ToLower(a.ID)
		if err := store.RevokeShare(o.ctx, o.tx, a.Org, s.ID, by, now); err != nil {
			return err
		}
		s.RevokedAt, s.RevokedBy = &now, by
		if err := store.Audit(o.ctx, o.tx, a.Org, a.ID, "share.revoked", m.Name+"/"+name, "share.revoked "+s.ID,
			map[string]any{"id": s.ID, "user": s.User, "access": s.Access}); err != nil {
			return err
		}
		names, err := o.shareNames([]store.Share{*s})
		if err != nil {
			return err
		}
		title := ""
		if manage || o.readByRole(m, rec) {
			title = o.recordTitle(m, rec)
		}
		v := o.shareOut(s, names, title, manage, self)
		out = &v
		return nil
	})
	return out, err
}

// ShareCandidates lists up to 20 members other than the caller whose name or address contains q, for who may share
// the record (§5). Integration keys' service users are left out.
func (e *Engine) ShareCandidates(ctx context.Context, a Actor, model, name, q string) ([]SharePerson, error) {
	out := []SharePerson{}
	err := e.run(ctx, a, func(o *op) error {
		out = out[:0]
		m, rec, err := o.shareRecord(model, name, false)
		if err != nil {
			return err
		}
		if !o.mayShare(m, rec) {
			return &StatusError{Status: 403, Code: "not_allowed", Msg: "Hanya yang boleh mengubah " + name + " atau pemilik yang bisa membagikannya."}
		}
		members, err := o.assignMembers()
		if err != nil {
			return err
		}
		q = strings.ToLower(strings.TrimSpace(q))
		me := strings.ToLower(a.ID)
		for _, mb := range members {
			if mb.email == me {
				continue
			}
			if q != "" && !strings.Contains(strings.ToLower(mb.name), q) && !strings.Contains(mb.email, q) {
				continue
			}
			out = append(out, SharePerson{ID: mb.user, Name: mb.name})
			if len(out) == 20 {
				break
			}
		}
		return nil
	})
	return out, err
}

// SharedWithMe is a page of the records shared with the caller, newest first (§5). A share whose model is gone is
// left out.
func (e *Engine) SharedWithMe(ctx context.Context, a Actor, limit, offset int) (*SharedPage, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	page := &SharedPage{Data: []ShareOut{}}
	err := e.run(ctx, a, func(o *op) error {
		page.Data, page.Next = []ShareOut{}, nil
		self, err := selfID(o.ctx, o.tx, a)
		if err != nil || self == 0 {
			return err
		}
		rows, more, err := store.SharedWith(o.ctx, o.tx, a.Org, self, limit, offset)
		if err != nil {
			return err
		}
		names, err := o.shareNames(rows)
		if err != nil {
			return err
		}
		for i := range rows {
			m := o.registry().Model(rows[i].Model)
			if !shareable(m) {
				continue
			}
			title := ""
			if rec, err := o.load(m, rows[i].Record); err == nil {
				title = o.recordTitle(m, o.e.Output(m, copyRecord(rec)))
			} else if !IsNotFound(err) {
				return err
			}
			page.Data = append(page.Data, o.shareOut(&rows[i], names, title, false, self))
		}
		if more {
			nx := offset + limit
			page.Next = &nx
		}
		return nil
	})
	return page, err
}

// deleteFollowShare is the delete step of 0151 (contract 0104 §2): a record's follows, tags and shares go with it.
func (o *op) deleteFollowShare(m *meta.Model, cur store.Record) error {
	return store.DeleteRecordFollowShare(o.ctx, o.tx, o.actor.Org, m.Name, str(cur["name"]))
}

func itoa64(n int64) string { return strconv.FormatInt(n, 10) }
