package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"strconv"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/locale"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Following a record (contract 0151 §2): a follower hears of the record's writes and comments through two kernel
// notices that name who and which record, never a field or a value. Both are on the auto budget, never told to the
// writer, and checked per follower against read access (a share included).

const (
	// FollowMax bounds the followers of one record (§2).
	FollowMax = 20
	// FollowChangedKind and FollowCommentedKind are the notices of §2.
	FollowChangedKind   = "kernel.follow.changed"
	FollowCommentedKind = "kernel.follow.commented"
)

// FollowState is a record's follow state for the caller.
type FollowState struct {
	Following bool `json:"following"`
	Followers int  `json:"followers"`
}

// followVerbs name a write in a change notice's title (§2).
var followVerbs = map[string]string{"updated": "mengubah", "submitted": "mengajukan", "cancelled": "membatalkan", "transitioned": "mengubah status"}

func (o *op) followState(m *meta.Model, name string) (*FollowState, error) {
	ids, err := store.Followers(o.ctx, o.tx, o.actor.Org, m.Name, name)
	if err != nil {
		return nil, err
	}
	self, err := selfID(o.ctx, o.tx, o.actor)
	if err != nil {
		return nil, err
	}
	st := &FollowState{Followers: len(ids)}
	for _, id := range ids {
		if id == self && self != 0 {
			st.Following = true
		}
	}
	return st, nil
}

// GetFollow is the caller's follow state of a record they may read.
func (e *Engine) GetFollow(ctx context.Context, a Actor, model, name string) (*FollowState, error) {
	var out *FollowState
	err := e.run(ctx, a, func(o *op) error {
		m, _, err := o.commentRecord(model, name, false)
		if err != nil {
			return err
		}
		out, err = o.followState(m, name)
		return err
	})
	return out, err
}

// SetFollow follows (on) or stops following a record the caller may read (§2).
func (e *Engine) SetFollow(ctx context.Context, a Actor, model, name string, on bool) (*FollowState, error) {
	if err := e.VirtualRefusal(model, false); err != nil { // contract 0157 §5
		return nil, err
	}
	var out *FollowState
	err := e.run(ctx, a, func(o *op) error {
		m, _, err := o.commentRecord(model, name, true)
		if err != nil {
			return err
		}
		self, err := selfID(o.ctx, o.tx, a)
		if err != nil {
			return err
		}
		if self == 0 {
			return &StatusError{Status: 403, Code: "not_allowed", Msg: "Hanya anggota tim yang bisa mengikuti data."}
		}
		if on {
			// the record's followers are counted under its key-share lock and a per-record advisory lock, so two
			// follows at once cannot pass the cap together
			if _, err := o.tx.Exec(o.ctx, "select pg_advisory_xact_lock(hashtext($1))", "rk_follows:"+a.Org+":"+m.Name+":"+name); err != nil {
				return err
			}
			ids, err := store.Followers(o.ctx, o.tx, a.Org, m.Name, name)
			if err != nil {
				return err
			}
			has := false
			for _, id := range ids {
				has = has || id == self
			}
			if !has && len(ids) >= FollowMax {
				return assignInvalid("follow", "too_many_followers", "Data ini sudah diikuti 20 orang.")
			}
			if _, err := store.Follow(o.ctx, o.tx, a.Org, m.Name, name, self, o.e.Now().UTC()); err != nil {
				return err
			}
		} else if err := store.Unfollow(o.ctx, o.tx, a.Org, m.Name, name, self); err != nil {
			return err
		}
		out, err = o.followState(m, name)
		return err
	})
	return out, err
}

// followerEmails are the addresses of the record's followers, without except.
func (o *op) followerEmails(m *meta.Model, name string, except map[string]bool) ([]string, error) {
	ids, err := store.Followers(o.ctx, o.tx, o.actor.Org, m.Name, name)
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	list := make([]string, 0, len(ids))
	for _, id := range ids {
		list = append(list, strconv.FormatInt(id, 10))
	}
	res, err := o.tx.Query(o.ctx, "select email from rk_users where id = any(($1::text[])::bigint[]) order by id", list)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range res.Rows {
		if e := strings.ToLower(str(r[0])); !except[e] {
			out = append(out, e)
		}
	}
	return out, nil
}

func followNoticeID(kind, model, name string) string {
	b := make([]byte, 6)
	rand.Read(b)
	return kind + ":" + model + ":" + name + ":" + hex.EncodeToString(b)
}

// followChanged tells a record's followers of a write (§2), once per record and unit of work. It runs from the
// record's event (eventWas).
func (o *op) followChanged(m *meta.Model, rec store.Record, opName string) error {
	verb, ok := followVerbs[opName]
	if !ok || !shareable(m) || o.dryRun {
		return nil
	}
	name := str(rec["name"])
	key := m.Name + "/" + name
	if o.followTold[key] {
		return nil
	}
	writer := strings.ToLower(o.actor.ID)
	to, err := o.followerEmails(m, name, map[string]bool{writer: true})
	if err != nil || len(to) == 0 {
		return err
	}
	if o.followTold == nil {
		o.followTold = map[string]bool{}
	}
	o.followTold[key] = true
	by := "Sistem"
	if !o.actor.System {
		by = o.commentAuthorName(o.actor.ID)
	}
	a := map[string]string{"by": by, "name": name}
	return o.notice(NoticeEvent{
		ID: followNoticeID(FollowChangedKind, m.Name, name), Kind: FollowChangedKind, Severity: "info",
		To: NoticeTo{Emails: to}, Title: by + " " + verb + " " + name, Text: "Buka " + name + " untuk melihat perubahannya.",
		Local: func(l locale.Locale) (string, string) {
			return locale.T(l.Language(), "{by} "+verb+" {name}", a), locale.T(l.Language(), "Buka {name} untuk melihat perubahannya.", a)
		},
		Link: "/app/#/r/" + m.Name + "/" + name, Data: map[string]any{"model": m.Name, "name": name, "op": opName},
	}, noticeOpts{record: &noticeRecord{model: m.Name, name: name}, except: []string{writer}, budget: store.NoticeBudgetAuto})
}

// followCommented tells a record's followers of a new comment (§2): not its author, not the members it mentions (they
// get the mention notice).
func (o *op) followCommented(m *meta.Model, name string, c *store.Comment, mentioned []commentMember) error {
	if !shareable(m) || o.dryRun {
		return nil
	}
	except := map[string]bool{strings.ToLower(o.actor.ID): true, strings.ToLower(c.Author): true}
	for _, mb := range mentioned {
		except[mb.email] = true
	}
	to, err := o.followerEmails(m, name, except)
	if err != nil || len(to) == 0 {
		return err
	}
	author := o.commentAuthorName(c.Author)
	text, opt := CommentPlain(c.Body, commentExcerpt), noticeOpts{record: &noticeRecord{model: m.Name, name: name}, budget: store.NoticeBudgetAuto}
	if c.AuthorKind == "assistant" {
		text, opt.noMail = CommentPlainNoLinks(c.Body, commentExcerpt), true
	}
	a := map[string]string{"author": author, "name": name}
	return o.notice(NoticeEvent{
		ID: FollowCommentedKind + ":" + c.ID, Kind: FollowCommentedKind, Severity: "info",
		To: NoticeTo{Emails: to}, Title: author + " berkomentar di " + name, Text: text,
		Local: func(l locale.Locale) (string, string) {
			return locale.T(l.Language(), "{author} berkomentar di {name}", a), text
		},
		Link: "/app/#/r/" + m.Name + "/" + name, Data: map[string]any{"model": m.Name, "name": name, "comment": c.ID},
	}, opt)
}
