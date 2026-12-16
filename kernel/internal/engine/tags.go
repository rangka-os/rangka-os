package engine

import (
	"context"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Free tags on records (contract 0151 §3): labels of the organisation, lowercased, read with the record and set by who
// may write it; tag= on lists, aggregates, exports and pivots keeps the tagged records.

const (
	// TagMaxLen, TagMaxPerRecord and TagMaxPerOrg are the limits of §3.
	TagMaxLen       = 32
	TagMaxPerRecord = 10
	TagMaxPerOrg    = 1000
)

// TagList is a record's tags and whether the caller may change them.
type TagList struct {
	Data    []string `json:"data"`
	CanEdit bool     `json:"can_edit"`
}

// NormalizeTag is a tag as stored: trimmed, inner whitespace one space, lowercased. ok is false when it is empty,
// longer than TagMaxLen or has a character other than a letter, a digit, a space, - or _.
func NormalizeTag(s string) (string, bool) {
	t := strings.ToLower(strings.Join(strings.Fields(s), " "))
	if t == "" || utf8.RuneCountInString(t) > TagMaxLen {
		return t, false
	}
	for _, r := range t {
		if !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == ' ' || r == '-' || r == '_') {
			return t, false
		}
	}
	return t, true
}

// parseTagFilter reads the tag= of a list (§3): one or more tags separated by commas, each normalised.
func parseTagFilter(raw string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, p := range strings.Split(raw, ",") {
		t, ok := NormalizeTag(p)
		if !ok {
			return nil, badRequest("tag: a label of up to 32 letters, digits, spaces, - or _")
		}
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	if len(out) > TagMaxPerRecord {
		return nil, badRequest("tag: at most 10 labels")
	}
	return out, nil
}

// taggedWith is the set of record names of m carrying every tag of raw (nil when raw is empty).
func (e *Engine) taggedWith(ctx context.Context, a Actor, m *meta.Model, raw string) (map[string]bool, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	tags, err := parseTagFilter(raw)
	if err != nil {
		return nil, err
	}
	return store.TaggedRecords(ctx, e.DB, a.Org, m.Name, tags)
}

// mayTag reports whether the caller may change the record's tags: write by role, or a write share (§3).
func (o *op) mayTag(m *meta.Model, rec store.Record) bool {
	if o.actor.System {
		return true
	}
	return o.writeByRole(m, rec) || o.e.shareAllows(o.ctx, o.tx, o.actor, m, str(rec["name"]), "write")
}

// GetTags is a record's tags for a caller who may read it.
func (e *Engine) GetTags(ctx context.Context, a Actor, model, name string) (*TagList, error) {
	var out *TagList
	err := e.run(ctx, a, func(o *op) error {
		m, rec, err := o.commentRecord(model, name, false)
		if err != nil {
			return err
		}
		tags, err := store.RecordTags(o.ctx, o.tx, a.Org, m.Name, name)
		if err != nil {
			return err
		}
		out = &TagList{Data: tags, CanEdit: o.mayTag(m, rec)}
		return nil
	})
	return out, err
}

func tagInvalid(code, msg string) error { return assignInvalid("tags", code, msg) }

// SetTags makes a record's tags exactly tags (§3), audited as tags.changed with what was added and removed.
func (e *Engine) SetTags(ctx context.Context, a Actor, model, name string, tags []string) (*TagList, error) {
	if err := e.VirtualRefusal(model, false); err != nil { // contract 0157 §5
		return nil, err
	}
	var clean []string
	seen := map[string]bool{}
	for _, raw := range tags {
		t, ok := NormalizeTag(raw)
		if !ok {
			return nil, tagInvalid("bad_tag", "Label paling panjang 32 karakter: huruf, angka, spasi, - atau _.")
		}
		if !seen[t] {
			seen[t] = true
			clean = append(clean, t)
		}
	}
	if len(clean) > TagMaxPerRecord {
		return nil, tagInvalid("too_many_tags", "Satu data paling banyak punya 10 label.")
	}
	sort.Strings(clean)
	var out *TagList
	err := e.run(ctx, a, func(o *op) error {
		m, rec, err := o.commentRecord(model, name, true)
		if err != nil {
			return err
		}
		if !o.mayTag(m, rec) {
			return o.e.denyIn(o.registry(), m.Name, "write")
		}
		if err := o.e.planReadOnlyIn(o.registry(), a, m, "tag", rec); err != nil {
			return err
		}
		if len(clean) > 0 { // the organisation's vocabulary is bounded (§3), counted under a per-org lock
			if _, err := o.tx.Exec(o.ctx, "select pg_advisory_xact_lock(hashtext($1))", "rk_record_tags:"+a.Org); err != nil {
				return err
			}
			known, err := store.OrgTagExists(o.ctx, o.tx, a.Org, clean)
			if err != nil {
				return err
			}
			fresh := 0
			for _, t := range clean {
				if !known[t] {
					fresh++
				}
			}
			if fresh > 0 {
				n, err := store.OrgTagCount(o.ctx, o.tx, a.Org)
				if err != nil {
					return err
				}
				if n+int64(fresh) > TagMaxPerOrg {
					return tagInvalid("too_many_org_tags", "Tim ini sudah punya 1000 label. Pakai label yang sudah ada.")
				}
			}
		}
		added, removed, err := store.SetRecordTags(o.ctx, o.tx, a.Org, m.Name, name, clean, strings.ToLower(a.ID), o.e.Now().UTC())
		if err != nil {
			return err
		}
		if len(added)+len(removed) > 0 {
			if err := store.Audit(o.ctx, o.tx, a.Org, a.ID, "tags.changed", m.Name+"/"+name, "tags changed",
				map[string]any{"added": orEmptyList(added), "removed": orEmptyList(removed)}); err != nil {
				return err
			}
		}
		if clean == nil {
			clean = []string{}
		}
		out = &TagList{Data: clean, CanEdit: true}
		return nil
	})
	return out, err
}

// OrgTags lists the organisation's tags on the models the caller may read (one model when model is set), most used
// first, at most 50, those containing q when it is set (§3).
func (e *Engine) OrgTags(ctx context.Context, a Actor, model, q string) ([]string, error) {
	var models []string
	if model != "" {
		m, err := e.model(model)
		if err != nil {
			return nil, err
		}
		if !e.decide(a, m, "read").maybe() {
			return nil, e.Deny(m.Name, "read")
		}
		models = []string{m.Name}
	} else {
		for _, m := range e.Reg().InstalledModels() {
			if shareable(m) && e.decide(a, m, "read").maybe() {
				models = append(models, m.Name)
			}
		}
	}
	if len(models) == 0 {
		return []string{}, nil
	}
	return store.OrgTags(ctx, e.DB, a.Org, models, strings.TrimSpace(q), 50)
}

// TagsOfRows is the tags of the listed rows of model, by name (the list's tags=1, §3); the rows are ones the caller
// was allowed to list.
func (e *Engine) TagsOfRows(ctx context.Context, a Actor, model string, rows []store.Record) (map[string][]string, error) {
	names := make([]string, 0, len(rows))
	for _, r := range rows {
		names = append(names, str(r["name"]))
	}
	return store.TagsOf(ctx, e.DB, a.Org, model, names)
}
