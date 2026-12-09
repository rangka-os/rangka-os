package engine

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// multilinkFiles: tags (ml_tag) on a note (ml_note) through a multilink that restricts a tag's delete, and the
// customers watching it through one that takes a deleted customer out of the list (contract 0115).
var multilinkFiles = map[string]string{
	"crm/models/ml_tag.rk": memoHeader + `name: ml_tag
label: {id: Label}
naming: TAG-{###}
title_field: tag_name
fields:
  - {name: tag_name, type: data, label: {id: Nama label}, required: true}
`,
	"crm/models/ml_must.rk": memoHeader + `name: ml_must
label: {id: Wajib berlabel}
naming: MUST-{###}
fields:
  - {name: tags, type: multilink, to: ml_tag, label: {id: Label}, required: true}
`,
	"crm/models/ml_note.rk": memoHeader + `name: ml_note
label: {id: Catatan berlabel}
naming: NOTE-{###}
title_field: title
fields:
  - {name: title, type: data, label: {id: Judul}, required: true}
  - {name: tags, type: multilink, to: ml_tag, label: {id: Label}, in_list: true}
  - {name: watchers, type: multilink, to: customer, label: {id: Pengamat}, on_delete: set_null}
rules:
  - name: promo_needs_title
    on: save
    check: "!tags.has('TAG-003') || title.startsWith('Promo')"
    message: {id: Catatan promo harus diawali Promo}
`,
}

func mlNames(t *testing.T, recs []store.Record) []string {
	t.Helper()
	var out []string
	for _, r := range recs {
		out = append(out, str(r["name"]))
	}
	sort.Strings(out)
	return out
}

func mlIssues(err error) []string {
	var ve *ValidationError
	if !errors.As(err, &ve) {
		return nil
	}
	var out []string
	for _, is := range ve.Errors {
		out = append(out, is.Field+":"+is.Code)
	}
	return out
}

// TestMultilinkSaveAndFilter: a multilink saves the names it is given (in order, without repeats), refuses a name that
// does not exist and more than the limit, reads in rules and is filtered with has / has_any in a list filter, its names
// searchable with q.
func TestMultilinkSaveAndFilter(t *testing.T) {
	e, owner := approvalSetupFiles(t, multilinkFiles, "")
	ctx := context.Background()
	tag := func(n string) string {
		res, err := e.Create(ctx, owner, "ml_tag", map[string]any{"tag_name": n})
		if err != nil {
			t.Fatal(err)
		}
		return str(res.Record["name"])
	}
	kopi, teh, promo := tag("Kopi"), tag("Teh"), tag("Promo")
	if kopi != "TAG-001" || promo != "TAG-003" {
		t.Fatalf("tag names %s %s %s", kopi, teh, promo)
	}
	note := func(title string, tags any) (string, error) {
		res, err := e.Create(ctx, owner, "ml_note", map[string]any{"title": title, "tags": tags})
		if err != nil {
			return "", err
		}
		return str(res.Record["name"]), nil
	}
	n1, err := note("Kopi pagi", []any{kopi, teh, kopi})
	if err != nil {
		t.Fatal(err)
	}
	got, err := e.Get(ctx, owner, "ml_note", n1)
	if err != nil || !reflect.DeepEqual(got["tags"], []any{kopi, teh}) {
		t.Fatalf("get: %v %v", got["tags"], err)
	}
	n2, err := note("Teh sore", teh+", ")
	if err != nil {
		t.Fatal(err)
	}
	n3, err := note("Tanpa label", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := note("Hilang", []any{kopi, "TAG-999"}); !reflect.DeepEqual(mlIssues(err), []string{"tags:link_not_found"}) {
		t.Fatalf("unknown tag: %v", err)
	}
	many := make([]any, store.MultilinkMax+1)
	for i := range many {
		many[i] = fmt.Sprintf("TAG-%03d", i+1)
	}
	if _, err := note("Banyak", many); !slices.Contains(mlIssues(err), "tags:multilink_too_many") {
		t.Fatalf("too many: %v", err)
	}
	if _, err := note("Bukan promo", []any{promo}); !reflect.DeepEqual(mlIssues(err), []string{":rule"}) {
		t.Fatalf("a rule reading has() did not refuse: %v", err)
	}
	if _, err := note("Promo akhir pekan", []any{promo}); err != nil {
		t.Fatal(err)
	}
	for _, empty := range []any{nil, []any{}, " , "} {
		if _, err := e.Create(ctx, owner, "ml_must", map[string]any{"tags": empty}); !reflect.DeepEqual(mlIssues(err), []string{"tags:required"}) {
			t.Fatalf("required multilink with %#v: %v", empty, err)
		}
	}
	if _, err := e.Create(ctx, owner, "ml_must", map[string]any{"tags": []any{kopi}}); err != nil {
		t.Fatal(err)
	}

	list := func(filter, q string) []string {
		t.Helper()
		rows, total, err := e.List(ctx, owner, "ml_note", ListOpts{Filter: filter, Q: q, Limit: 50})
		if err != nil {
			t.Fatalf("list %q: %v", filter, err)
		}
		if total != len(rows) {
			t.Fatalf("total %d rows %d", total, len(rows))
		}
		return mlNames(t, rows)
	}
	if got := list("tags.has('"+kopi+"')", ""); !reflect.DeepEqual(got, []string{n1}) {
		t.Fatalf("has kopi: %v", got)
	}
	if got := list("tags.has('"+teh+"')", ""); !reflect.DeepEqual(got, []string{n1, n2}) {
		t.Fatalf("has teh: %v", got)
	}
	if got := list("tags.has_any(['"+kopi+"', 'TAG-404'])", ""); !reflect.DeepEqual(got, []string{n1}) {
		t.Fatalf("has_any: %v", got)
	}
	if got := list("!tags.has('"+teh+"') && size(tags) == 0", ""); !reflect.DeepEqual(got, []string{n3}) {
		t.Fatalf("no tags: %v", got)
	}
	if got := list("", strings.ToLower(kopi)); !reflect.DeepEqual(got, []string{n1}) {
		t.Fatalf("q over the names: %v", got)
	}
	if _, _, err := e.List(ctx, owner, "ml_note", ListOpts{Filter: "tags.has_any('" + kopi + "')"}); err != nil {
		t.Fatalf("a has_any over text is a row that fails to evaluate, not an error: %v", err)
	}

	// an update replaces the list; an empty list empties it
	if _, err := e.Update(ctx, owner, "ml_note", n1, map[string]any{"tags": []any{promo}, "title": "Promo kopi"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.Get(ctx, owner, "ml_note", n1); !reflect.DeepEqual(got["tags"], []any{promo}) {
		t.Fatalf("after update: %v", got["tags"])
	}
	if _, err := e.Update(ctx, owner, "ml_note", n1, map[string]any{"tags": []any{}}); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.Get(ctx, owner, "ml_note", n1); !reflect.DeepEqual(got["tags"], []any{}) {
		t.Fatalf("after emptying: %v", got["tags"])
	}
}

// TestMultilinkDelete: a multilink restricts the delete of a record it holds (on_delete restrict, the default) and the
// refusal's filter opens the holders with has(); set_null takes the deleted record out of each list; a record deleted
// to Sampah comes back with its list.
func TestMultilinkDelete(t *testing.T) {
	e, owner := approvalSetupFiles(t, multilinkFiles, "")
	ctx := context.Background()
	res, err := e.Create(ctx, owner, "ml_tag", map[string]any{"tag_name": "Kopi"})
	if err != nil {
		t.Fatal(err)
	}
	kopi := str(res.Record["name"])
	cust := func(n string) string {
		res, err := e.Create(ctx, owner, "customer", map[string]any{"customer_name": n})
		if err != nil {
			t.Fatal(err)
		}
		return str(res.Record["name"])
	}
	ani, budi := cust("Ani"), cust("Budi")
	res, err = e.Create(ctx, owner, "ml_note", map[string]any{"title": "Kopi pagi", "tags": []any{kopi}, "watchers": []any{ani, budi}})
	if err != nil {
		t.Fatal(err)
	}
	note := str(res.Record["name"])

	groups, err := e.Links(ctx, owner, "ml_tag", kopi)
	if err != nil {
		t.Fatal(err)
	}
	var g *LinkGroup
	for i := range groups {
		if groups[i].Model == "ml_note" {
			g = &groups[i]
		}
	}
	if g == nil || g.Field != "tags" || g.Count != 1 || g.OnDelete != "restrict" || g.Filter != "tags.has('"+kopi+"')" {
		t.Fatalf("links: %+v", groups)
	}
	err = e.Delete(ctx, owner, "ml_tag", kopi)
	var le *LinkedError
	if !errors.As(err, &le) || len(le.Blockers) != 1 || le.Blockers[0].Filter != "tags.has('"+kopi+"')" {
		t.Fatalf("delete a tag in use = %v", err)
	}
	if rows, _, err := e.List(ctx, owner, "ml_note", ListOpts{Filter: le.Blockers[0].Filter}); err != nil || len(rows) != 1 || rows[0]["name"] != note {
		t.Fatalf("the refusal's filter: %v %v", rows, err)
	}

	// set_null: the deleted customer leaves the list, the other stays
	if err := e.Delete(ctx, owner, "customer", ani); err != nil {
		t.Fatalf("delete a watching customer: %v", err)
	}
	got, err := e.Get(ctx, owner, "ml_note", note)
	if err != nil || !reflect.DeepEqual(got["watchers"], []any{budi}) {
		t.Fatalf("after set_null: %v %v", got["watchers"], err)
	}

	// the note goes to Sampah with its list and comes back with it; then the tag deletes
	if err := e.Delete(ctx, owner, "ml_note", note); err != nil {
		t.Fatal(err)
	}
	if n, err := store.Count(ctx, e.DB, owner.Org, "ml_note"); err != nil || n != 0 {
		t.Fatalf("notes left: %d %v", n, err)
	}
	page, err := e.TrashList(ctx, owner, TrashQuery{Model: "ml_note"})
	if err != nil || len(page.Data) != 1 {
		t.Fatalf("trash: %+v %v", page, err)
	}
	if _, err := e.Restore(ctx, owner, "ml_note", page.Data[0].UID); err != nil {
		t.Fatal(err)
	}
	got, _ = e.Get(ctx, owner, "ml_note", note)
	if !reflect.DeepEqual(got["tags"], []any{kopi}) || !reflect.DeepEqual(got["watchers"], []any{budi}) {
		t.Fatalf("restored: %v %v", got["tags"], got["watchers"])
	}
	if _, err := e.Update(ctx, owner, "ml_note", note, map[string]any{"tags": []any{}}); err != nil {
		t.Fatal(err)
	}
	if err := e.Delete(ctx, owner, "ml_tag", kopi); err != nil {
		t.Fatalf("delete a tag no longer in use: %v", err)
	}
}

// TestViewRowHasAny: a saved view keeps a multilink quick filter as a has_any row, which compiles to has_any([...]) and
// is refused on a field that is not a multilink or without values (contract 0115 §4).
func TestViewRowHasAny(t *testing.T) {
	rows := []FilterRow{{Field: "tags", Op: "has_any", Value: []any{"kopi", "O'Neil"}}, {Field: "title", Op: "contains", Value: "pagi"}}
	if got := rowsCEL(rows); got != `tags.has_any(['kopi', 'O\'Neil']) && title.contains('pagi')` {
		t.Fatalf("rowsCEL = %s", got)
	}
	m := &meta.Model{Name: "ml_note", Fields: []*meta.Field{{Name: "title", Type: "data"}, {Name: "tags", Type: "multilink", To: "ml_tag"}}}
	all := func(string) bool { return true }
	if is := checkRows(m, rows, all); len(is) != 0 {
		t.Fatalf("valid rows: %+v", is)
	}
	for _, bad := range []FilterRow{{Field: "title", Op: "has_any", Value: []any{"x"}}, {Field: "tags", Op: "has_any", Value: []any{}},
		{Field: "tags", Op: "contains", Value: "kopi"}} {
		if is := checkRows(m, []FilterRow{bad}, all); len(is) != 1 || is[0].Code != "bad_value" {
			t.Fatalf("%+v: %+v", bad, is)
		}
	}
}
