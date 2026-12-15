package engine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// Contract 0143 §2: the masked form keeps first and last characters, a fixed **** between, and tells no length.
func TestMaskValue(t *testing.T) {
	text := &meta.Field{Name: "phone", Type: "phone", Raw: map[string]any{"mask_for": []any{"r"}}}
	nik := &meta.Field{Name: "nik", Type: "data", Raw: map[string]any{"mask_for": []any{"r"}, "mask": map[string]any{"first": 2, "last": 2}}}
	pay := &meta.Field{Name: "pay", Type: "currency", Raw: map[string]any{"mask_for": []any{"r"}}}
	payLast := &meta.Field{Name: "pay", Type: "currency", Raw: map[string]any{"mask_for": []any{"r"}, "mask": map[string]any{"last": 3.0}}}
	for _, c := range []struct {
		f    *meta.Field
		in   any
		want any
	}{
		{text, "081234567890", "****7890"},
		{text, "1234", "****"},
		{text, "12", "****"},
		{text, "", ""},
		{text, nil, nil},
		{text, "０８１２３４５", "****２３４５"}, // characters, not bytes
		{nik, "3171234567890001", "31****01"},
		{nik, "3171", "****"},
		{pay, 5250000.0, "****"},
		{pay, int64(7), "****"},
		{payLast, 5250000.0, "****000"},
		{payLast, 1.5, "****"},
		{text, "****7890", "****7890"}, // masking again changes nothing
		{text, "****", "****"},
		{nik, "31****01", "31****01"},
	} {
		if got := MaskValue(nil, c.f, c.in); got != c.want {
			t.Errorf("MaskValue(%s, %v) = %v, want %v", c.f.Name, c.in, got, c.want)
		}
	}
	if !maskedInput("****7890") || maskedInput("081234") || maskedInput(5) {
		t.Error("maskedInput: a value holding **** is a masked form, nothing else")
	}
}

// staff carries a phone and a NIK masked for sales reps, a salary masked with nothing readable, and rows with a masked
// account number (contract 0143).
var maskFiles = map[string]string{
	"crm/models/staff.rk": `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: staff
label: {id: Staf}
naming: STF-{####}
title_field: staff_name
fields:
  - {name: staff_name, type: data, label: {id: Nama}, in_list: true}
  - {name: phone, type: phone, label: {id: Telepon}, in_list: true, mask_for: [sales_rep]}
  - {name: nik, type: data, label: {id: NIK}, mask_for: [sales_rep], mask: {first: 2, last: 2}}
  - {name: salary, type: currency, label: {id: Gaji}, mask_for: [sales_rep]}
  - {name: secret, type: data, label: {id: Rahasia}, mask_for: [sales_rep], hidden_for: [sales_rep]}
  - {name: accounts, type: table, of: staff_account, label: {id: Rekening}}
permissions:
  - {role: sales_rep, read: true, create: true, write: true, import: true}
  - {role: sales_manager, read: true, create: true, write: true}
`,
	"crm/models/staff_account.rk": `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: staff_account
label: {id: Rekening staf}
is_child: true
fields:
  - {name: bank, type: data, label: {id: Bank}}
  - {name: number, type: data, label: {id: Nomor}, mask_for: [sales_rep]}
`,
	"crm/dashboards/staff_overview.rk": `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.4/dashboard.json
name: staff_overview
label: {id: Staf}
widgets:
  - {name: staff_pay, type: number, label: {id: Total gaji}, model: staff, aggregate: sum, field: salary, span: 3}
  - {name: staff_list, type: list, label: {id: Daftar}, model: staff, columns: [staff_name, phone], span: 6}
`,
}

func TestMaskForReadsAndOracles(t *testing.T) {
	e, owner := approvalSetupFiles(t, maskFiles, "")
	ctx := context.Background()
	rep := Actor{Org: owner.Org, ID: "rep@example.test", UserName: "USR-801", Roles: []string{"sales_rep"}, Human: true}
	both := Actor{Org: owner.Org, ID: "lead@example.test", UserName: "USR-802", Roles: []string{"sales_rep", "sales_manager"}, Human: true}
	var names []string
	for i, pay := range []int{3000000, 1000000, 2000000} {
		res, err := e.Create(ctx, owner, "staff", map[string]any{"staff_name": []string{"Budi", "Citra", "Dani"}[i],
			"phone": []string{"081211110001", "081222220002", "081233330003"}[i], "nik": "3171234567890001", "salary": pay,
			"secret": "x", "accounts": []any{map[string]any{"bank": "BCA", "number": "1234567890"}}})
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, str(res.Record["name"]))
	}

	// Get: the rep reads the masked forms; the owner and someone with another role read the values
	r, err := e.Get(ctx, rep, "staff", names[0])
	if err != nil {
		t.Fatal(err)
	}
	if r["phone"] != "****0001" || r["nik"] != "31****01" || r["salary"] != "****" {
		t.Fatalf("rep reads: phone %v nik %v salary %v", r["phone"], r["nik"], r["salary"])
	}
	if v, ok := r["salary_idr"]; ok && v != nil && v != "****" {
		t.Fatalf("the IDR twin follows its field: %v", v)
	}
	if _, ok := r["secret"]; ok {
		t.Fatalf("hidden wins over masked: %v", r["secret"])
	}
	if row := r["accounts"].([]any)[0].(map[string]any); row["number"] != "****7890" || row["bank"] != "BCA" {
		t.Fatalf("rep reads the row: %v", row)
	}
	if r, _ := e.Get(ctx, owner, "staff", names[0]); r["phone"] != "081211110001" || toInt(r["salary"]) != 3000000 {
		t.Fatalf("owner reads values: %v", r)
	}
	if r, _ := e.Get(ctx, both, "staff", names[0]); r["phone"] != "081211110001" {
		t.Fatalf("a role that sees the field is enough: %v", r["phone"])
	}

	// List: masked rows; a sort by a masked field is ignored; q and a filter cannot test it
	rows, _, err := e.List(ctx, rep, "staff", ListOpts{Sort: "salary", Limit: 10})
	if err != nil || len(rows) != 3 {
		t.Fatalf("rep list: %d %v", len(rows), err)
	}
	for _, x := range rows {
		if !strings.HasPrefix(str(x["phone"]), MaskFill) || x["salary"] != MaskFill {
			t.Fatalf("list row unmasked: %v", x)
		}
	}
	if str(rows[0]["staff_name"]) == "Citra" && str(rows[1]["staff_name"]) == "Dani" {
		t.Fatal("rep list came back in salary order: the sort was applied")
	}
	if n, _, _ := e.List(ctx, rep, "staff", ListOpts{Q: "081222", Limit: 10}); len(n) != 0 {
		t.Fatalf("q matched a masked field: %d", len(n))
	}
	if n, _, _ := e.List(ctx, rep, "staff", ListOpts{Q: "Citra", Limit: 10}); len(n) != 1 {
		t.Fatalf("q on a visible field: %d", len(n))
	}
	for _, f := range []string{"salary > 1500000", "phone.startsWith('0812')", "accounts.exists(a, a.number == '1234567890')"} {
		if n, _, _ := e.List(ctx, rep, "staff", ListOpts{Filter: f, Limit: 10}); len(n) != 0 {
			t.Fatalf("rep filter %q matched %d rows", f, len(n))
		}
		if n, _, _ := e.List(ctx, owner, "staff", ListOpts{Filter: f, Limit: 10}); len(n) == 0 {
			t.Fatalf("owner filter %q matched nothing", f)
		}
	}

	// Aggregate: no total or group over a masked field
	var se *StatusError
	if _, err := e.Aggregate(ctx, rep, "staff", ListOpts{}, "", []AggFn{{Kind: "sum", Field: "salary"}}); !errors.As(err, &se) || se.Code != "field_hidden" {
		t.Fatalf("rep sum salary = %v", err)
	}
	if _, err := e.Aggregate(ctx, rep, "staff", ListOpts{}, "phone", nil); !errors.As(err, &se) || se.Code != "field_hidden" {
		t.Fatalf("rep group by phone = %v", err)
	}
	if _, err := e.Aggregate(ctx, owner, "staff", ListOpts{}, "", []AggFn{{Kind: "sum", Field: "salary"}}); err != nil {
		t.Fatalf("owner sum: %v", err)
	}

	// Dashboard: a total over a masked field is hidden; a list column shows the masked form
	d, _, err := e.Dashboard(ctx, rep, "staff_overview", 0)
	if err != nil {
		t.Fatal(err)
	}
	ws := d["widgets"].([]any)
	if ws[0].(map[string]any)["hidden"] != true {
		t.Fatalf("salary total shown to the rep: %v", ws[0])
	}
	lw := ws[1].(map[string]any)
	if lw["hidden"] == true {
		t.Fatalf("a list column of a masked field hides the widget: %v", lw)
	}
	for _, x := range lw["rows"].([]any) {
		if p := str(x.(map[string]any)["phone"]); !strings.HasPrefix(p, MaskFill) {
			t.Fatalf("list widget row shows the phone: %v", x)
		}
	}

	// history: a version shows the masked forms
	if _, err := e.Update(ctx, owner, "staff", names[0], map[string]any{"phone": "089900001111"}); err != nil {
		t.Fatal(err)
	}
	pg, err := e.Versions(ctx, rep, "staff", names[0], 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(pg)
	if s := string(b); strings.Contains(s, "081211110001") || strings.Contains(s, "089900001111") || strings.Contains(s, "3171234567890001") ||
		strings.Contains(s, "1234567890") || strings.Contains(s, "3000000") {
		t.Fatalf("a version shows a masked value: %s", s)
	}
	found := false
	for _, v := range pg.Data {
		for _, f := range v.Fields {
			if f.Field == "phone" && string(f.Old) == `"****0001"` && string(f.New) == `"****1111"` {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("the phone change is not shown masked: %s", b)
	}
}

func TestMaskForWrites(t *testing.T) {
	e, owner := approvalSetupFiles(t, maskFiles, "")
	ctx := context.Background()
	rep := Actor{Org: owner.Org, ID: "rep@example.test", UserName: "USR-801", Roles: []string{"sales_rep"}, Human: true}
	res, err := e.Create(ctx, owner, "staff", map[string]any{"staff_name": "Budi", "phone": "081211110001", "salary": 3000000,
		"accounts": []any{map[string]any{"bank": "BCA", "number": "1234567890"}}})
	if err != nil {
		t.Fatal(err)
	}
	name := str(res.Record["name"])

	// the rep opens the record and saves the form back as read: nothing masked overwrites a value
	got, err := e.Get(ctx, rep, "staff", name)
	if err != nil {
		t.Fatal(err)
	}
	got["staff_name"] = "Budi S"
	ls := got["accounts"].([]any)
	ls[0].(map[string]any)["bank"] = "BRI"
	ls = append(ls, map[string]any{"bank": "Mandiri", "number": "****7890"}) // a copied row, masked
	in := map[string]any{"staff_name": got["staff_name"], "phone": got["phone"], "salary": got["salary"], "nik": "3171000011112222", "accounts": ls}
	up, err := e.Update(ctx, rep, "staff", name, in)
	if err != nil {
		t.Fatal(err)
	}
	if up.Record["phone"] != "****0001" {
		t.Fatalf("the write result shows the masked form: %v", up.Record["phone"])
	}
	full, _ := e.Get(ctx, owner, "staff", name)
	if full["staff_name"] != "Budi S" || full["phone"] != "081211110001" || toInt(full["salary"]) != 3000000 {
		t.Fatalf("after the rep's save: %v", full)
	}
	if full["nik"] != "3171000011112222" {
		t.Fatalf("an empty masked field may be filled: %v", full["nik"])
	}
	rs := full["accounts"].([]any)
	if r0 := rs[0].(map[string]any); r0["bank"] != "BRI" || r0["number"] != "1234567890" {
		t.Fatalf("the stored row number stays: %v", r0)
	}
	if r1 := rs[1].(map[string]any); r1["bank"] != "Mandiri" || str(r1["number"]) != "" {
		t.Fatalf("a masked form in a new row is no value: %v", r1)
	}

	// a stored masked value is not changed by the rep, even with a plain value
	if _, err := e.Update(ctx, rep, "staff", name, map[string]any{"phone": "080000000000", "nik": "9999999999999999"}); err != nil {
		t.Fatal(err)
	}
	if full, _ := e.Get(ctx, owner, "staff", name); full["phone"] != "081211110001" || full["nik"] != "3171000011112222" {
		t.Fatalf("the rep changed a stored masked value: %v %v", full["phone"], full["nik"])
	}

	// create: a plain value is kept, a masked form is dropped (a copy of a record the rep only saw masked)
	c1, err := e.Create(ctx, rep, "staff", map[string]any{"staff_name": "Eka", "phone": "081255556666"})
	if err != nil {
		t.Fatal(err)
	}
	if c1.Record["phone"] != "****6666" {
		t.Fatalf("create result: %v", c1.Record["phone"])
	}
	if r, _ := e.Get(ctx, owner, "staff", str(c1.Record["name"])); r["phone"] != "081255556666" {
		t.Fatalf("the rep's new phone: %v", r["phone"])
	}
	c2, err := e.Create(ctx, rep, "staff", map[string]any{"staff_name": "Fajar", "phone": "****0001", "salary": "****"})
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := e.Get(ctx, owner, "staff", str(c2.Record["name"])); str(r["phone"]) != "" || toInt(r["salary"]) != 0 {
		t.Fatalf("a masked form was stored: %v %v", r["phone"], r["salary"])
	}

	// an import by the rep drops masked forms too
	mr, err := e.CreateMany(ctx, rep, "staff", []map[string]any{{"staff_name": "Impor", "phone": "****0001"}}, ManyOpts{})
	if err != nil || mr[0].Err != nil {
		t.Fatalf("import: %v %v", err, mr)
	}
	if r, _ := e.Get(ctx, owner, "staff", mr[0].Name); str(r["phone"]) != "" {
		t.Fatalf("import stored a masked form: %v", r["phone"])
	}

	// a precondition on a masked field is refused, like one on a hidden field
	if _, err := e.UpdateIf(ctx, rep, "staff", name, map[string]any{"staff_name": "X"}, map[string]any{"phone": "081211110001"}); err == nil {
		t.Fatal("_if on a masked field answered")
	}
}
