package meta

import "sort"

// MenuModels are the installed models in app's menu, the records an app key (contract 0164) reaches through the app.
// A model the app only brings along for another module is not in its menu, so it stays closed. Empty for a unit that
// is not an installed app.
func (r *Registry) MenuModels(app string) []string {
	a := r.App[app]
	if a == nil || !a.IsApp() || !r.IsInstalled(app) {
		return nil
	}
	return r.menu(a, r.Model)
}

// menu lists the models model finds for a's menu entries, without child models.
func (r *Registry) menu(a *App, model func(string) *Model) []string {
	var out []string
	seen := map[string]bool{}
	var walk func(items []any)
	walk = func(items []any) {
		for _, it := range items {
			if n, ok := it.(string); ok {
				if m := model(n); m != nil && !m.IsChild && !seen[n] {
					seen[n] = true
					out = append(out, n)
				}
				continue
			}
			walk(asList(asMap(it)["items"]))
		}
	}
	walk(asList(a.Raw["menu"]))
	return out
}

// AppSensitive reports whether app, installed or not, has a sensitive model or field (contract 0164 §6) in its menu.
func (r *Registry) AppSensitive(app string) bool {
	a := r.App[app]
	if a == nil {
		return false
	}
	all := func(n string) *Model { return r.Models[n] }
	for _, n := range r.menu(a, all) {
		m := r.Models[n]
		if m.Sensitive {
			return true
		}
		for _, f := range m.Fields {
			if f.IsSensitive() {
				return true
			}
			if cm := r.Models[f.Of]; f.Type == "table" && cm != nil {
				for _, cf := range cm.Fields {
					if cf.IsSensitive() {
						return true
					}
				}
			}
		}
	}
	return false
}

// SensitiveMarked reports whether every module with a model in app's menu, or in a table of one, says its private data is
// marked (sensitive_marked, contract 0164 §6). False means nobody said so, not that something is wrong.
func (r *Registry) SensitiveMarked(app string) bool {
	a := r.App[app]
	if a == nil {
		return false
	}
	said := func(m *Model) bool { u := r.App[m.App]; return u != nil && u.Raw["sensitive_marked"] == true }
	for _, n := range r.menu(a, func(n string) *Model { return r.Models[n] }) {
		m := r.Models[n]
		if !said(m) {
			return false
		}
		for _, f := range m.Fields {
			if cm := r.Models[f.Of]; f.Type == "table" && cm != nil && !said(cm) {
				return false
			}
		}
	}
	return true
}

// OrdinaryRoles are the site's roles without owner and without a row scope, sorted. A role with a row scope is left
// out because holding one narrows what the other roles may see (engine.RowScope).
func (r *Registry) OrdinaryRoles() []string {
	out := []string{}
	for name := range r.Roles {
		if name != "owner" && name != MemberRole && r.RoleScope(name) == nil {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}
