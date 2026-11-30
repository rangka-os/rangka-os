package engine

import (
	"errors"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// The body as stored and as plain text (contract 0103 §3, §5): markup and HTML never reach a notice as anything but
// text, and control characters are gone.
func TestCommentBodyAndPlain(t *testing.T) {
	for in, want := range map[string]string{
		"  halo\r\ndunia\r ":        "halo\ndunia",
		"a\x00b\x07c\td e":          "abc\tde",
		"bad \xff utf8":             "bad  utf8",
		"<script>alert(1)</script>": "<script>alert(1)</script>",
		"cek \u202Egnp.exe\u202C \u2066x\u2069 a\u200Bb\uFEFF \U0001F468\u200D\U0001F373": "cek gnp.exe x ab \U0001F468\u200D\U0001F373",
	} {
		if got := NormalizeCommentBody(in); got != want {
			t.Errorf("NormalizeCommentBody(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"@[Budi Santoso](user:7) tolong cek **stok** _besok_ ya":       "@Budi Santoso tolong cek stok besok ya",
		"lihat [di sini](https://contoh.id/x) dan `kode`":              "lihat di sini dan kode",
		"[klik](javascript:alert(1))":                                  "klik",
		"- satu\n- dua\n1. tiga":                                       "satu dua tiga",
		"<img src=x onerror=alert(1)> **x**":                           "<img src=x onerror=alert(1)> x",
		strings.Repeat("panjang ", 40):                                 NoticePlain(strings.Repeat("panjang ", 40), 140),
		"2 * 3 * 4":                                                    "2 * 3 * 4",
		"[a](<https://contoh.id>) @[x](user:abc) @[y](user:12)":        "a @x @y",
		"**[tebal](https://contoh.id)** dan *[miring](mailto:a@b.id)*": "tebal dan miring",
	} {
		if got := CommentPlain(in, 140); got != want {
			t.Errorf("CommentPlain(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"buka https://evil.example/login?x=1 atau www.evil.example dan mailto:a@b.id [klik](https://x.id)": "buka [tautan] atau [tautan] dan [tautan] klik",
		"**penting** ftp://x.y/z":                              "penting [tautan]",
		"masuk di contoh.com/masuk atau Login.Contoh.co.id ya": "masuk di [tautan] atau [tautan] ya",
		"bayar Rp 1.250.000 hari ini, dll. ok":                 "bayar Rp 1.250.000 hari ini, dll. ok",
	} {
		if got := CommentPlainNoLinks(in, 140); got != want {
			t.Errorf("CommentPlainNoLinks(%q) = %q, want %q", in, got, want)
		}
	}
	if got := NoticePlain("\u0645\u06CC\u200C\u062E a\u00ADb\U000E0041", 80); got != "\u0645\u06CC\u200C\u062E ab" {
		t.Errorf("ZWNJ stays, soft hyphen and tag characters go: %q", got)
	}
	if got := NoticePlain("Ri\u202Ena \u200Bx", 80); got != "Rina x" {
		t.Errorf("NoticePlain drops format characters: %q", got)
	}
	for full, want := range map[string]string{"  ": "Anggota #7", "\u202E\u200B": "Anggota #7", "Rina\u2066": "Rina"} {
		if got := commentName(full, 7); got != want {
			t.Errorf("commentName(%q) = %q, want %q", full, got, want)
		}
	}
	if _, err := precheckCommentBody(strings.Repeat("@[x](user:1) ", 21)); err == nil || !strings.Contains(err.Error(), "paling banyak") {
		t.Errorf("21 mention tokens: %v", err)
	}
	if _, err := precheckCommentBody(strings.Repeat("a", 20000)); err == nil {
		t.Error("an oversize body passes the precheck")
	}
	if ids := commentMentionIDs("@[a](user:3) @[b](user:5) @[c](user:3) @[d](user:x) @[e](user:1234567890123456789)"); len(ids) != 2 || ids[0] != 3 || ids[1] != 5 {
		t.Errorf("mention ids: %v", ids)
	}
}

// A comment belongs to the record, not to its name (contract 0103 §6): a submit moves it to the number, an amended
// copy starts empty, and a deleted record takes its comments along, so the same name created again shows none.
func TestCommentsFollowTheRecord(t *testing.T) {
	e, a := setup(t)
	ctx := pg.WithOrg(t.Context(), a.Org)
	res, err := e.Create(ctx, a, "sales_invoice", map[string]any{"customer": "CUST-0012", "outlet": "OUT-01",
		"items": []any{map[string]any{"item": "BRG-0044", "qty": 2}}})
	if err != nil {
		t.Fatal(err)
	}
	draft := str(res.Record["name"])
	if _, err := e.AddComment(ctx, a, "sales_invoice", draft, "cek harga dulu", CommentOpts{}); err != nil {
		t.Fatal(err)
	}
	sub, err := e.Submit(ctx, a, "sales_invoice", draft, true)
	if err != nil {
		t.Fatal(err)
	}
	inv := str(sub.Record["name"])
	if inv == draft {
		t.Fatalf("submit kept the draft name %s", inv)
	}
	page, err := e.ListComments(ctx, a, "sales_invoice", inv, 50, "")
	if err != nil || len(page.Data) != 1 || page.Data[0].Record != inv || page.Data[0].Body != "cek harga dulu" {
		t.Fatalf("comments after submit: %+v, %v", page, err)
	}
	if _, err := e.ListComments(ctx, a, "sales_invoice", draft, 50, ""); !IsNotFound(err) {
		t.Fatalf("the draft name is gone: %v", err)
	}
	// cancel keeps them, and commenting goes on; an amended copy is a new record
	if _, err := e.Cancel(ctx, a, "sales_invoice", inv); err != nil {
		t.Fatal(err)
	}
	if _, err := e.AddComment(ctx, a, "sales_invoice", inv, "dibatalkan karena salah harga", CommentOpts{}); err != nil {
		t.Fatal(err)
	}
	am, err := e.Amend(ctx, a, "sales_invoice", inv)
	if err != nil {
		t.Fatal(err)
	}
	if page, err := e.ListComments(ctx, a, "sales_invoice", str(am.Record["name"]), 50, ""); err != nil || len(page.Data) != 0 {
		t.Fatalf("amended copy: %+v, %v", page, err)
	}
	if page, _ := e.ListComments(ctx, a, "sales_invoice", inv, 50, ""); len(page.Data) != 2 {
		t.Fatalf("the cancelled original keeps its comments: %+v", page)
	}

	// delete, then the same name again
	deal, err := e.Create(ctx, a, "deal", map[string]any{"deal_name": "Kopi kantor", "customer": "CUST-0012"})
	if err != nil {
		t.Fatal(err)
	}
	name := str(deal.Record["name"])
	c, err := e.AddComment(ctx, a, "deal", name, "rahasia lama", CommentOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.DeleteComment(ctx, a, "deal", name, c.ID); err != nil { // a tombstone goes too
		t.Fatal(err)
	}
	if _, err := e.AddComment(ctx, a, "deal", name, "rahasia kedua", CommentOpts{}); err != nil {
		t.Fatal(err)
	}
	if err := e.Delete(ctx, a, "deal", name); err != nil {
		t.Fatal(err)
	}
	if res, err := e.DB.Query(ctx, "select count(*) from rk_comments where model = 'deal' and record = $1", name); err != nil || res.Rows[0][0].(int64) != 0 {
		t.Fatalf("comments left after the delete: %v %v", res, err)
	}
	if err := e.run(ctx, a, func(o *op) error {
		_, err := o.create("deal", map[string]any{"name": name, "deal_name": "Peluang baru", "customer": "CUST-0012"}, CreateOpts{KeepName: true})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if page, err := e.ListComments(ctx, a, "deal", name, 50, ""); err != nil || len(page.Data) != 0 {
		t.Fatalf("a record created again under %s shows old comments: %+v, %v", name, page, err)
	}

	// a child model has no comments
	if _, err := e.ListComments(ctx, a, "sales_invoice_item", "x", 50, ""); !IsNotFound(err) {
		t.Fatalf("child model: %v", err)
	}
	var se *StatusError
	if _, err := e.AddComment(ctx, a, "deal", "DEAL-404", "x", CommentOpts{}); !errors.As(err, &se) || se.Status != 404 {
		t.Fatalf("unknown record: %v", err)
	}
}
