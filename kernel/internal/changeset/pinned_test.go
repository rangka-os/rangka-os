package changeset

import "testing"

// pinnedAfter narrows only a unit the ops do not write: the sandbox may delete a copy, never write a fork.
func TestPinnedAfterDeleteOnly(t *testing.T) {
	pkgs := map[string]bool{"contacts": true, "notes": true}
	lock := "lock: 1\nunits:\n  notes: {kind: module, version: 1.0.0, tree: \"sha256:" + sixtyFour + "\", manifest: \"sha256:" + sixtyFour + "\", source: index, key: k}\n"
	del := []Op{{Op: "replace", Path: LockPath, Content: lock}, {Op: "delete", Path: "modules/contacts/module.rk"}}
	if got := pinnedAfter(pkgs, del); got["contacts"] || !got["notes"] {
		t.Fatalf("delete only: %v", got)
	}
	write := []Op{{Op: "replace", Path: LockPath, Content: lock}, {Op: "create", Path: "modules/contacts/module.rk", Content: "name: contacts\n"}}
	if got := pinnedAfter(pkgs, write); !got["contacts"] || !got["notes"] {
		t.Fatalf("a written unit was narrowed: %v", got)
	}
}

const sixtyFour = "0000000000000000000000000000000000000000000000000000000000000000"
