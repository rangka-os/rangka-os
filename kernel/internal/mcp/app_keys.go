package mcp

import (
	"context"
	"regexp"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// appKeyTools are the tools an app key with api:changes:propose may call (contract 0164 §5): what can be installed,
// and a change of the installed apps up to its preview. There is no tool that approves or applies a change set.
var appKeyTools = map[string]bool{"rangka_catalogue": true, "rangka_get_file": true, "rangka_changeset_propose": true,
	"rangka_changeset_validate": true, "rangka_changeset_preview": true, "rangka_changeset_status": true}

var appFile = regexp.MustCompile(`^apps/[a-z][a-z0-9_]*/app\.rk$`)

func appKeyRefusal(msg string) error {
	return &engine.StatusError{Status: 403, Code: "scope_limited", Msg: msg}
}

// appKeyCall refuses an app key's call outside the catalogue, the apps' own files and its own changes of config.apps.
func (h *Handler) appKeyCall(ctx context.Context, c *Caller, name string, args map[string]any) error {
	if !appKeyTools[name] {
		return appKeyRefusal("Kunci integrasi ini tidak bisa memakai alat " + name + ".")
	}
	switch name {
	case "rangka_get_file":
		if !appFile.MatchString(sarg(args, "path")) {
			return appKeyRefusal("Kunci integrasi ini hanya bisa membaca apps/<app>/app.rk.")
		}
	case "rangka_changeset_propose":
		delete(args, "author") // a key proposes as itself
		if !changesAppsOnly(args["ops"]) {
			return appKeyRefusal("Kunci integrasi ini hanya bisa mengusulkan perubahan daftar apps di config.rk.")
		}
	case "rangka_changeset_validate", "rangka_changeset_preview", "rangka_changeset_status":
		cs, err := h.Changes.Get(ctx, c.Change.Org, sarg(args, "id"))
		if err != nil {
			return err
		}
		if cs.Author.ID != c.Change.ID {
			return appKeyRefusal("Kunci integrasi ini hanya bisa membuka usulannya sendiri.")
		}
	}
	return nil
}

// changesAppsOnly reports whether every op patches config.rk, and only adds to or removes from its apps list.
func changesAppsOnly(v any) bool {
	ops, _ := v.([]any)
	for _, x := range ops {
		op, _ := x.(map[string]any)
		patch, _ := op["patch"].([]any)
		if op["op"] != "patch" || op["path"] != "config.rk" || len(patch) == 0 {
			return false
		}
		for _, y := range patch {
			p, _ := y.(map[string]any)
			path, _ := p["path"].(string)
			if (p["op"] != "add" && p["op"] != "remove") || !strings.HasPrefix(path, "/apps/") {
				return false
			}
		}
	}
	return len(ops) > 0
}

// appKeyCatalogue marks the apps whose sensitive data stays closed to this key (contract 0164 §6).
func appKeyCatalogue(c *Caller, out any) any {
	cat, ok := out.(meta.Catalogue)
	if !ok {
		return out
	}
	for i := range cat.Apps {
		cat.Apps[i].SensitiveClosed = cat.Apps[i].Sensitive && !c.SensitiveApps[cat.Apps[i].Name]
	}
	return cat
}
