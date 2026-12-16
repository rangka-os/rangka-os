package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Rename and merge records (contract 0124). A rename gives a record a new name and every reference follows it in the
// same transaction; a merge moves every reference of a record (the source) to another record of the model (the
// target) and deletes the source. The record uid (_rid) is the record's identity: a rename keeps it, so its history
// and timeline read on.

// mergePolicy is the kernel's own approval policy of a merge that rewrites submitted or cancelled documents (contract
// 0124 §5): the owner decides.
var mergePolicy = meta.Approval{Name: "owner", Approvers: []string{"owner"},
	Label: meta.Label{"id": "Penggabungan record (persetujuan pemilik)", "en": "Record merge (owner approval)"}}

// Rename renames record name of model to newName or, with merge, merges it into the existing record newName. A merge
// that waits for the owner's approval answers the source with Held set.
func (e *Engine) Rename(ctx context.Context, a Actor, model, name, newName string, merge bool) (*Result, error) {
	if err := e.VirtualRefusal(model, true); err != nil { // contract 0157 §5
		return nil, err
	}
	var res *Result
	err := e.run(ctx, a, func(o *op) error {
		var err error
		o.unbinned = nil
		res, err = o.rename(model, name, newName, merge)
		return err
	})
	var pe *pg.Error
	if errors.As(err, &pe) && pe.Code == "55P03" { // lock_timeout: a long write holds a referrer
		return nil, conflict("busy", "Data ini sedang dipakai proses lain, jadi namanya belum bisa diganti. Coba lagi sebentar lagi.")
	}
	return e.redactResult(a, model, res), err
}

func renameNotAllowed(m *meta.Model) error {
	return conflict("rename_not_allowed", "Nama "+lowerFirst(labelOrModel(m))+" tidak bisa diganti")
}

func renameInvalid(msg string) error {
	return validation([]Issue{{Field: "name", Code: "bad_value", Message: msg}}, nil)
}

// rename is Rename inside o's unit of work.
func (o *op) rename(model, name, to string, merge bool) (*Result, error) {
	m, err := o.model(model)
	if err != nil {
		return nil, err
	}
	if !m.AllowRename() {
		return nil, renameNotAllowed(m)
	}
	if msg := store.ValidRecordName(to); msg != "" {
		return nil, renameInvalid(msg)
	}
	if to == name {
		return nil, renameInvalid("Nama baru sama dengan nama sekarang.")
	}
	if merge && m.IsSubmittable {
		return nil, conflict("merge_submittable", "Dokumen tidak bisa digabung; hanya data induk seperti pelanggan atau barang yang bisa")
	}
	if _, err := o.tx.Exec(o.ctx, "select set_config('lock_timeout', $1, true)", deleteLockTimeout); err != nil {
		return nil, err
	}
	if err := o.lockTree(m); err != nil { // contract 0112 §2: the tree, then rows
		return nil, err
	}
	if merge {
		return o.merge(m, name, to)
	}
	// both names' advisory locks in name order, so a rename and a merge of the same two names queue
	if err := o.lockPair(m, name, to); err != nil {
		return nil, err
	}
	rec, err := o.lockLoad(m, name)
	if err != nil {
		return nil, err
	}
	if err := o.renameGrants(m, rec, "rename", "write"); err != nil {
		return nil, err
	}
	if taken, err := store.Exists(o.ctx, o.tx, o.actor.Org, m.Name, to); err != nil {
		return nil, err
	} else if taken {
		return nil, o.nameTaken(m, to)
	}
	before := cloneRecord(rec)
	held, err := o.heldReferrers(m.Name, name, to)
	if err != nil {
		return nil, err
	}
	rec["name"] = to
	if err := store.Update(o.ctx, o.tx, o.registry(), o.actor.Org, m, name, rec); err != nil {
		var pe *pg.Error
		if errors.As(err, &pe) && pe.Code == "23505" && pe.Constraint == store.TableName(m.Name)+"_pkey" {
			return nil, o.nameTaken(m, to)
		}
		return nil, dbIssue(m, err)
	}
	o.version(m, "renamed", before, rec)
	if err := o.moveReferences(m, name, to, str(rec[store.RIDKey]), false); err != nil {
		return nil, err
	}
	if err := o.restampReferrers(held); err != nil { // a corrected name does not void a request
		return nil, err
	}
	renameSelfLinks(o.registry(), m, rec, name, to)
	o.forgetLinks(m.Name, name, to)
	if err := o.eventWas(m, rec, "renamed", name); err != nil {
		return nil, err
	}
	return &Result{Record: o.e.Output(m, rec)}, nil
}

// lockPair takes the advisory locks of two records of m in name order (approvals' lockRecord, re-entrant).
func (o *op) lockPair(m *meta.Model, a, b string) error {
	if b < a {
		a, b = b, a
	}
	if err := o.lockRecord(m.Name, a); err != nil {
		return err
	}
	return o.lockRecord(m.Name, b)
}

// nameTaken is the refusal of a new name a live record already has (contract 0124 §2).
func (o *op) nameTaken(m *meta.Model, to string) error {
	msg := "Nama " + to + " sudah dipakai record lain"
	if !m.IsSubmittable {
		msg += ". Pilih Gabungkan untuk menyatukan keduanya"
	}
	return conflict("name_taken", msg)
}

// renameGrants checks what a rename or a merge asks of the caller on one stored record: it may read the record (else
// 403 read, as every record route answers), holds action on it (the grant's if: evaluated on it) and the record is
// inside its row scope for scope (contract 0124 §2, 0010 §5).
func (o *op) renameGrants(m *meta.Model, rec store.Record, action, scope string) error {
	out := o.e.Output(m, copyRecord(rec))
	if err := o.authorize(m, "read", out); err != nil {
		return err
	}
	if err := o.guard(m, rec, "read"); err != nil {
		return err
	}
	if err := o.authorize(m, action, out); err != nil {
		return err
	}
	return o.guard(m, rec, scope)
}

// moveReferences points every reference of model m's record from at to (contract 0124 §4): links (fields, x_ links,
// child rows, multilinks, dynamic links), attachments, comments, assignments, notices, portal links, flow keys, date
// flow claims, open personal data requests, the bulk edits still to run and the links stored in Sampah entries. A rename (merge false) keeps the record's approval requests with it; a merge gives
// the moved rows the target's uid rid, so its timeline lists them.
func (o *op) moveReferences(m *meta.Model, from, to, rid string, merge bool) error {
	ctx, tx, org, reg := o.ctx, o.tx, o.actor.Org, o.registry()
	now := o.e.Now()
	if merge {
		if err := store.MergeRecordAttachments(ctx, tx, org, m.Name, from, to, rid); err != nil {
			return err
		}
		if err := store.MergeRecordComments(ctx, tx, org, m.Name, from, to, rid); err != nil {
			return err
		}
		if err := store.MergeRecordAssignments(ctx, tx, org, m.Name, from, to, now); err != nil {
			return err
		}
		if err := o.renameRecordSchedules(m, from, to, true); err != nil { // contracts 0144 §7, 0145 §7
			return err
		}
		if err := store.MergeRecordFollowShare(ctx, tx, org, m.Name, from, to, now); err != nil { // contract 0151 §1
			return err
		}
	} else {
		if err := store.RenameRecordAttachments(ctx, tx, org, m.Name, from, to, rid); err != nil {
			return err
		}
		if err := store.RenameRecordApprovals(ctx, tx, org, m.Name, from, to, rid); err != nil {
			return err
		}
		if err := store.RenameRecordComments(ctx, tx, org, m.Name, from, to); err != nil {
			return err
		}
		if err := store.RenameRecordAssignments(ctx, tx, org, m.Name, from, to); err != nil {
			return err
		}
		if err := o.renameRecordSchedules(m, from, to, false); err != nil { // contracts 0144 §7, 0145 §7
			return err
		}
		if err := store.RenameRecordFollowShare(ctx, tx, org, m.Name, from, to); err != nil { // contract 0151 §1
			return err
		}
	}
	if err := store.RenameRecordLinks(ctx, tx, reg, org, m.Name, from, to); err != nil {
		var pe *pg.Error
		if errors.As(err, &pe) && pe.Code == "23505" { // a unique link field already holds the new name elsewhere
			return conflict("link_unique", "Tidak bisa: sebuah isian unik di record lain sudah menautkan "+to+", jadi tautan ke "+from+" tidak bisa ikut pindah. Ubah dulu salah satunya.")
		}
		return err
	}
	if err := store.RenameFlowKeyDocs(ctx, tx, org, m.Name, from, to); err != nil {
		return err
	}
	// date flows that already ran today (0116 §3) and bulk edits still to run (0119 §5) follow the name too
	if err := store.RenameFlowDateRuns(ctx, tx, org, m.Name, from, to); err != nil {
		return err
	}
	var bulkLinks []store.BulkEditLink
	for _, rm := range reg.InstalledModels() {
		if rm.IsVirtual() { // contract 0157: never bulk edited
			continue
		}
		for _, f := range rm.Fields {
			if (f.Type == "link" || f.Type == "multilink") && f.To == m.Name {
				bulkLinks = append(bulkLinks, store.BulkEditLink{Model: rm.Name, Field: f.Name})
			}
		}
	}
	if err := store.RenameBulkEdits(ctx, tx, org, m.Name, from, to, bulkLinks); err != nil {
		return err
	}
	noticeRID := ""
	if merge {
		noticeRID = rid
	}
	if err := store.RenameRecordNotices(ctx, tx, org, m.Name, from, to, noticeRID); err != nil {
		return err
	}
	if err := store.RenameRecordPortalLinks(ctx, tx, org, m.Name, from, to, now); err != nil {
		return err
	}
	// open personal data requests about the record follow it (0128)
	if err := store.RenameDataRequests(ctx, tx, org, m.Name, from, to, rid, merge); err != nil {
		return err
	}
	var binned []string
	for _, rm := range reg.InstalledModels() {
		if rm.IsChild || rm.IsVirtual() || !linksTo(reg, rm, m.Name) {
			continue
		}
		o.touched[rm.Name] = true // their cached lists and dashboards read the new names
		if rm.Trash {
			binned = append(binned, rm.Name)
		}
	}
	entries, err := store.TrashLinking(ctx, tx, org, binned, from)
	if err != nil {
		return err
	}
	for _, en := range entries {
		rm := reg.Model(en.Model)
		if rm == nil || !renameLinksIn(reg, rm, en.Record, m.Name, from, to) {
			continue
		}
		if err := store.SetTrashRecord(ctx, tx, org, en.ID, en.Record); err != nil {
			return err
		}
	}
	return nil
}

// merge moves every reference of m's record name to the existing record into and deletes name (contract 0124 §5).
func (o *op) merge(m *meta.Model, name, into string) (*Result, error) {
	if err := o.lockPair(m, name, into); err != nil {
		return nil, err
	}
	// rows in name order too, so two merges of one pair in opposite directions never wait on each other's row
	first, second := name, into
	if into < name {
		first, second = into, name
	}
	locked := map[string]store.Record{}
	for _, n := range []string{first, second} {
		rec, err := o.lockLoad(m, n)
		if err != nil {
			return nil, err
		}
		locked[n] = rec
	}
	src, dst := locked[name], locked[into]
	if err := o.renameGrants(m, src, "rename", "write"); err != nil {
		return nil, err
	}
	if err := o.renameGrants(m, dst, "rename", "write"); err != nil {
		return nil, err
	}
	if err := o.authorize(m, "delete", o.e.Output(m, copyRecord(src))); err != nil {
		return nil, err
	}
	if err := o.guard(m, src, "delete"); err != nil {
		return nil, err
	}
	if err := o.treeMergeIssues(m, name, into); err != nil {
		return nil, err
	}
	// a merge that rewrites submitted or cancelled documents waits for the owner (contract 0124 §5); an approved
	// request is marked used here when the approval runs it
	ref, err := store.SubmittedLinking(o.ctx, o.tx, o.registry(), o.actor.Org, m.Name, name)
	if err != nil {
		return nil, err
	}
	if ref != "" || o.approving {
		pending, all, err := o.holdWith(m, []meta.Approval{mergePolicy}, src, Snapshot(m, src), "merge", map[string]any{"into": into})
		if err != nil {
			return nil, err
		}
		if len(pending) > 0 {
			return &Result{Record: o.e.Output(m, src), Held: true, Approvals: all}, nil
		}
	}
	rid := str(dst[store.RIDKey])
	if rid == "" { // a row the uid backfill has not reached: the moved rows need the target's uid
		if rid, err = store.FillRID(o.ctx, o.tx, o.actor.Org, m.Name, into); err != nil {
			return nil, err
		}
		dst[store.RIDKey] = rid
	}
	if err := o.moveReferences(m, name, into, rid, true); err != nil {
		return nil, err
	}
	if m.Tree != nil {
		if err := store.TreeRepath(o.ctx, o.tx, o.actor.Org, m, into); err != nil {
			return nil, dbIssue(m, err)
		}
		if d, err := store.TreeDepth(o.ctx, o.tx, o.actor.Org, m, into); err != nil {
			return nil, err
		} else if d > store.MaxTreeDepth {
			return nil, dbIssue(m, store.ErrTreeDepth)
		}
	}
	o.forgetLinks(m.Name, name, into)
	if o.mergeInto == nil {
		o.mergeInto = map[string]string{}
	}
	o.mergeInto[m.Name+"/"+name] = into
	err = o.deleteRecord(m.Name, name) // into Sampah like any delete; nothing links it any more
	delete(o.mergeInto, m.Name+"/"+name)
	if err != nil {
		return nil, err
	}
	after, err := o.load(m, into)
	if err != nil {
		return nil, err
	}
	o.versionNote(m, "merged", dst, after, &MergeNote{From: name})
	if err := o.eventWas(m, after, "merged", name); err != nil { // was: a viewer of the source follows to the target
		return nil, err
	}
	return &Result{Record: o.e.Output(m, after)}, nil
}

// treeMergeIssues are a tree merge's checks on the stored tree (contract 0124 §6): the target is not the source or
// below it, a source with children goes into a group, and a source something posts to goes into a leaf.
func (o *op) treeMergeIssues(m *meta.Model, name, into string) error {
	if m.Tree == nil {
		return nil
	}
	pf := m.Field(m.Tree.Parent)
	below, err := store.TreeRelatives(o.ctx, o.tx, o.actor.Org, m, name, true)
	if err != nil {
		return err
	}
	if below[into] {
		return validation([]Issue{{Field: "name", Code: "tree_cycle", Message: fmt.Sprintf("%s ada di bawah %s, jadi tidak bisa menjadi tempat penggabungannya", into, name)}}, nil)
	}
	if m.Tree.LeafField == "" {
		return nil
	}
	group, err := store.TreeIsGroup(o.ctx, o.tx, o.actor.Org, m, into)
	if err != nil {
		return err
	}
	if !group {
		has, err := store.TreeHasChildren(o.ctx, o.tx, o.actor.Org, m, name)
		if err != nil {
			return err
		}
		if has {
			return validation([]Issue{{Field: "name", Code: "tree_parent_not_group", Message: fmt.Sprintf("%s: %s bukan kelompok, jadi tidak bisa menampung anak %s", labelOr(pf), into, name)}}, nil)
		}
		return nil
	}
	used, err := o.treePosted(m, name)
	if err != nil {
		return err
	}
	if used != "" {
		return validation([]Issue{{Field: "name", Code: "tree_group_posting", Message: fmt.Sprintf("%s adalah kelompok, sedangkan %s masih dipakai di %s", into, name, used)}}, nil)
	}
	return nil
}
