package api

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// App keys (contract 0164): integration keys limited per installed app.

// appKeyUser is u with the site's ordinary roles in place of the key's reserved one. The engine decides with them,
// never as owner; the key's scopes (appKeyGuard) narrow further.
func appKeyUser(reg *meta.Registry, u *auth.User) *auth.User {
	cp := *u
	cp.Roles = reg.OrdinaryRoles()
	return &cp
}

// appKeyAllows reports whether the key may do action ("read", "write" or "submit") on model through an installed app
// that has the model in its menu. A sensitive model (contract 0123) also needs that app's own right (0164 §6).
func appKeyAllows(reg *meta.Registry, p *auth.Principal, action, model string) bool {
	m := reg.Model(model)
	for _, app := range reg.AppOrder() {
		if m != nil && m.Sensitive && !p.AppAllows("sensitive", app) {
			continue
		}
		if p.AppAllows(action, app) && contains(reg.MenuModels(app), model) {
			return true
		}
	}
	return false
}

// appKeyReach works out what the key's scopes come to on the installed apps.
func appKeyReach(reg *meta.Registry, p *auth.Principal) *auth.KeyReach {
	out := &auth.KeyReach{Reads: map[string]bool{}, Sensitive: map[string]bool{}, Apps: map[string]bool{}}
	for _, app := range reg.AppOrder() {
		open := p.AppAllows("sensitive", app)
		out.Apps[app] = open
		for _, n := range reg.MenuModels(app) {
			m := reg.Model(n)
			if p.AppAllows("read", app) && (open || !m.Sensitive) {
				out.Reads[n] = true
			}
			if !open {
				continue
			}
			out.Sensitive[n] = true
			for _, f := range m.Fields {
				if f.Type == "table" {
					out.Sensitive[f.Of] = true
				}
			}
		}
	}
	return out
}

// appKeyRoute classifies a record request an app key may make. Unlike keyRoute, submit and cancel are an action of
// their own, and deleting, renaming, amending, workflow steps and a model's actions are refused.
func appKeyRoute(r *http.Request) (action, model string, ok bool) {
	path := r.URL.EscapedPath()
	if m, found := strings.CutPrefix(path, "/api/v1/compute/"); found {
		m, err := url.PathUnescape(m)
		return "write", m, err == nil && r.Method == http.MethodPost
	}
	action, model, ok = keyRoute(r)
	if !ok || model == "" {
		return "", "", false
	}
	if action == "read" {
		return action, model, true
	}
	seg := strings.Split(strings.TrimPrefix(path, "/api/v1/"), "/") // r/{model}[/{name}[/{verb}]]
	switch {
	case r.Method == http.MethodDelete || len(seg) > 4:
		return "", "", false
	case len(seg) == 4:
		return "submit", model, seg[3] == "submit" || seg[3] == "cancel"
	case len(seg) == 3 && r.Method == http.MethodPost: // submit many
		return "submit", model, true
	}
	return "write", model, true
}

// appKeyGuard refuses an app key outside the routes and apps its scopes name.
func appKeyGuard(reg *meta.Registry, p *auth.Principal, r *http.Request) error {
	if len(reg.OrdinaryRoles()) == 0 { // the engine hides fields by role, so a key never acts with none
		return errKeyLimited
	}
	path := r.URL.EscapedPath()
	switch {
	case path == "/api/v1/meta" && r.Method == http.MethodGet:
		return nil // appKeyMeta describes only what the key reaches
	case path == "/mcp" && r.Method == http.MethodPost && p.HasScope(auth.ScopeChangesPropose):
		return nil // the handler offers mcp's appKeyTools only
	}
	action, model, ok := appKeyRoute(r)
	if !ok {
		return errKeyLimited
	}
	if !appKeyAllows(reg, p, action, model) {
		if m := reg.Model(model); m != nil && m.Sensitive {
			return &keyLimited{msg: fmt.Sprintf("%s berisi data gaji atau data pribadi. Kunci integrasi ini perlu izin khusus api:sensitive:app:<app>.", m.Label.Text())}
		}
		return &keyLimited{msg: fmt.Sprintf("Kunci integrasi ini tidak punya izin %s untuk %s.", action, model)}
	}
	return nil
}

// appKeyMeta is GET /api/v1/meta for an app key: the apps its scopes name, and the models it reaches in them (with
// their tables' models) with can: narrowed to its scopes. full is the body metaFor built for this request.
func appKeyMeta(reg *meta.Registry, p *auth.Principal, full map[string]any) map[string]any {
	apps := []any{}
	for _, x := range meta.AsList(full["apps"]) {
		name := meta.Str(meta.AsMap(x), "name")
		if p.AppAllows("read", name) || p.AppAllows("write", name) || p.AppAllows("submit", name) {
			held := []any{}
			for _, n := range reg.MenuModels(name) {
				if m := reg.Model(n); m.Sensitive && !p.AppAllows("sensitive", name) {
					held = append(held, map[string]any{"name": n, "label": m.Label})
				}
			}
			if len(held) > 0 {
				meta.AsMap(x)["no_access"] = held // section 6: named, never described or read
			}
			meta.AsMap(x)["sensitive_marked"] = reg.SensitiveMarked(name) // section 6: whether its modules were checked
			apps = append(apps, x)
		}
	}
	all := meta.AsMap(full["models"])
	models := map[string]any{}
	for name, x := range all {
		allowed := map[string]bool{"read": appKeyAllows(reg, p, "read", name), "create": appKeyAllows(reg, p, "write", name)}
		allowed["write"] = allowed["create"]
		allowed["submit"] = appKeyAllows(reg, p, "submit", name)
		allowed["cancel"] = allowed["submit"]
		if !allowed["read"] && !allowed["write"] && !allowed["submit"] {
			continue
		}
		raw := meta.AsMap(x)
		role, _ := raw["can"].(map[string]bool)
		can := map[string]bool{}
		for action, ok := range role {
			can[action] = ok && allowed[action]
		}
		raw["can"] = can
		models[name] = raw
		for _, f := range meta.AsList(raw["fields"]) {
			if fm := meta.AsMap(f); meta.Str(fm, "type") == "table" {
				if child := meta.AsMap(all[meta.Str(fm, "of")]); child != nil {
					if models[meta.Str(fm, "of")] == nil {
						child["can"] = map[string]bool{} // rows are read and written with their parent
						models[meta.Str(fm, "of")] = child
					}
				}
			}
		}
	}
	return map[string]any{"apps": apps, "models": models, "org": full["org"], "today": full["today"], "currency": full["currency"]}
}
