package main

import (
	"bytes"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/changeset"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Contract 0134 §2, §5: the CLI prints the pending data patches of a dry run per patch with the number of orgs, what
// each run wrote, and the rehearsal in a package plan.
func TestPrintPatches(t *testing.T) {
	r, w, _ := os.Pipe()
	stdout := os.Stdout
	os.Stdout = w
	printPatches([]store.PatchRun{
		{Org: "a", Unit: "contacts", Name: "isi", Since: "1.1.0"},
		{Org: "b", Unit: "contacts", Name: "isi", Since: "1.1.0"},
		{Org: "a", Unit: "crm", Name: "tahap", Since: "0.2.0", Ran: true, Updated: 3},
	})
	w.Close()
	os.Stdout = stdout
	got, _ := io.ReadAll(r)
	want := "-- data patch crm/tahap (since 0.2.0) in a: 0 created, 3 updated, 0 deleted\n-- data patch contacts/isi (since 1.1.0): 2 org(s)\n"
	if string(got) != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	var buf bytes.Buffer
	cs := &changeset.ChangeSet{ID: "cs_1", Title: "Perbarui", Status: "previewed", Risk: "high", Preview: &changeset.Preview{Patches: []store.PatchRun{
		{Org: "a", Unit: "contacts", Name: "isi", Since: "1.1.0", Ran: true, Updated: 2, Idempotent: true},
		{Org: "a", Unit: "contacts", Name: "lagi", Since: "1.1.0", Ran: true, Created: 1},
		{Org: "a", Unit: "contacts", Name: "rusak", Since: "1.1.0", Error: "step 1: nama wajib diisi"},
	}}}
	printPlan(&buf, cs, nil)
	for _, line := range []string{"Perbaikan data (uji coba, tidak ada yang berubah):", "contacts/isi (sejak 1.1.0) di a: 0 dibuat, 2 diubah, 0 dihapus\n",
		"contacts/lagi (sejak 1.1.0) di a: 1 dibuat, 0 diubah, 0 dihapus; kalau dijalankan lagi masih mengubah data", "contacts/rusak (sejak 1.1.0) di a: gagal: step 1: nama wajib diisi"} {
		if !strings.Contains(buf.String(), line) {
			t.Errorf("plan lacks %q:\n%s", line, buf.String())
		}
	}
}
