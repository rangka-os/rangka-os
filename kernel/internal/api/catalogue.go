package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// The catalogue (contract 0036 §3): every module, app and connector this kernel can install without a download,
// with plain words for the owner. Read only in this phase: installing (§4) and connecting (§5) come later.
// Agents read the catalogue through MCP rangka_catalogue (contract 0035, meta.Registry.Catalogue); this route serves
// the screens of the web app and the Console.

// ErrCatalogueForbidden is the answer for a caller who may not propose change sets.
var ErrCatalogueForbidden = errors.New("Katalog hanya untuk yang boleh mengusulkan perubahan")

// mayReadCatalogue is the read rule of §3: /meta.changesets.propose, or a delegated assistant token (auth Via ai)
// whose person may propose. Plain API tokens, OIDC clients and PIN sessions get 403. human is a full sign-in, or
// the person a delegated assistant acts for.
func (s *Server) mayReadCatalogue(a engine.Actor, human bool) bool {
	if a.Org == "" {
		return false
	}
	return s.changesetsMeta(a, human)["propose"] == true
}

func (s *Server) getCatalogue(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.mayReadCatalogue(c.actor, c.p.Human() || c.p.Via == "ai") {
		writeError(w, 403, "forbidden", ErrCatalogueForbidden.Error())
		return
	}
	writeJSON(w, 200, s.Catalogue(r.Context()))
}

// Catalogue builds {modules, apps, connectors}. It holds no secret values and no file contents.
func (s *Server) Catalogue(ctx context.Context) map[string]any {
	reg := s.Engine.Reg()
	return map[string]any{"modules": catalogueUnits(reg, false), "apps": catalogueUnits(reg, true),
		"connectors": s.catalogueConnectors(ctx, reg)}
}

// catalogueKeys reads summary, category and icon from a manifest (or from experimental: until the schema ships, 0000 §4).
func catalogueKeys(raw map[string]any) (summary, category, icon any) {
	exp := meta.AsMap(raw["experimental"])
	pick := func(k string) any {
		if v, ok := raw[k]; ok && v != nil {
			return v
		}
		return exp[k]
	}
	return pick("summary"), pick("category"), pick("icon")
}

func catalogueUnits(reg *meta.Registry, apps bool) []any {
	_, listed := reg.SiteConfig("apps").([]any)
	plan, _ := reg.SiteConfig("plan").(string)
	planApps := reg.PlanApps()
	inPlan := map[string]bool{}
	for _, n := range reg.Closure(planApps) {
		inPlan[n] = true
	}
	// a module is in the plan when the plan allows it (contract 0032 §6): every module when the plan names neither
	// apps nor modules
	planMods := reg.PlanModules()
	mods := reg.ConfigModules()
	out := []any{}
	for _, a := range reg.Apps {
		// a 0.4 unit is both a module and an app: it is listed once, as an app
		if (apps && !a.IsApp()) || (!apps && a.Kind != meta.KindModule) || a.Kind == meta.KindSite {
			continue
		}
		kind := "module"
		if apps {
			kind = "app"
		}
		installed := reg.IsInstalled(a.Name)
		by := []string{}
		if installed {
			// the same resolution as /meta (meta.Registry.InstalledBy): config, then the installed apps that bring it;
			// an app installed by the plan's or the default fallback says so
			by = reg.InstalledBy(a.Name)
			composed := mods != nil
			switch {
			case len(by) > 0 && by[0] == "config":
			case !listed && !composed && planApps != nil && a.IsApp():
				by = append([]string{"plan"}, by...)
			case !listed && !composed && planApps == nil && a.IsApp():
				by = append([]string{"default"}, by...)
			}
		}
		inPlanNow := planApps == nil || inPlan[a.Name]
		if a.Kind == meta.KindModule {
			inPlanNow = planMods == nil || planMods[a.Name]
		}
		requires := []string{}
		requires = append(requires, meta.OrderedKeys(a, "modules")...)
		for _, n := range meta.OrderedKeys(a, "requires") {
			if reg.App[n] != nil {
				requires = append(requires, n)
			}
		}
		requiredBy := []string{}
		for _, b := range reg.Apps {
			if b.Name == a.Name || !reg.IsInstalled(b.Name) {
				continue
			}
			if _, ok := b.Modules[a.Name]; ok {
				requiredBy = append(requiredBy, b.Name)
			} else if _, ok := b.Requires[a.Name]; ok {
				requiredBy = append(requiredBy, b.Name)
			}
		}
		models := []any{}
		for _, mn := range a.Models {
			if m := reg.Models[mn]; m != nil && !m.IsChild {
				models = append(models, map[string]any{"name": mn, "label": m.Label})
			}
		}
		summary, category, icon := catalogueKeys(a.Raw)
		title := any(a.Title)
		if a.Title == nil {
			title = map[string]any{"id": a.Name}
		}
		extends, extendedBy := catalogueExtensions(reg, a)
		out = append(out, map[string]any{
			"name": a.Name, "kind": kind, "title": title, "summary": summary, "category": categoryOr(category), "icon": icon,
			"version": a.Version, "installed": installed, "installed_by": by, "requires": requires, "required_by": requiredBy,
			"models": models, "in_plan": inPlanNow, "plan": plan, "source": sourceOf(a),
			"extends": extends, "extended_by": extendedBy,
		})
	}
	return out
}

// sourceOf is where a unit was read from (contract 0004 §3): directory, or a package's bundled, index or local.
func sourceOf(a *meta.App) string {
	if a.Source == "" {
		return meta.SourceDirectory
	}
	return a.Source
}

func categoryOr(c any) any {
	if s, ok := c.(string); ok && s != "" {
		return s
	}
	return "other"
}

func (s *Server) catalogueConnectors(ctx context.Context, reg *meta.Registry) []any {
	return s.catalogueConnectorList(ctx, reg, s.connectorHealth(ctx))
}

// catalogueConnectorList builds the connector entries from the registry and the 24 hour health rows.
func (s *Server) catalogueConnectorList(ctx context.Context, reg *meta.Registry, healthRows []any) []any {
	org := pg.OrgFrom(ctx)
	installed := map[string]bool{}
	for _, n := range InstalledConnectors(reg) {
		installed[n] = true
	}
	health := map[string]map[string]any{}
	for _, x := range healthRows {
		h := meta.AsMap(x)
		health[meta.Str(h, "name")] = h
	}
	users := connectorUsers(reg)
	ports := meta.AsMap(reg.SystemConfig("ports"))
	chosen := map[string]string{} // the stored active environments (contract 0079 §2)
	if s.DB != nil && org != "" {
		if m, err := store.ConnectorEnvironmentsOf(ctx, s.DB, org); err == nil {
			chosen = m
		}
	}
	names := make([]string, 0, len(reg.Connectors))
	for n := range reg.Connectors {
		names = append(names, n)
	}
	sort.Strings(names)
	out := []any{}
	for _, name := range names {
		c := meta.AsMap(reg.Connectors[name].Data)
		exp := meta.AsMap(c["experimental"])
		summary, category, icon := catalogueKeys(c)
		// auth fields: name, label, secret and set, from the same answer as GET /connectors/{c}/auth (contract 0017
		// §3). No value is ever included. A connector needs auth while a required field is unset.
		// a host connector (contract 0063 §2) gets its fields from the host: each says source: host, and the entry
		// says provided_by: host so the web app marks it ◆ "Disediakan Rangka Cloud"
		host := meta.ProvidedBy(c) == "host"
		var providedBy, source any
		if host {
			providedBy, source = "host", "host"
		}
		auth, needsAuth := []any{}, false
		set := map[string]bool{}
		if s.Secrets != nil {
			set = s.Secrets.SetMap(ctx, org, name)
		}
		for _, x := range meta.AsList(meta.AsMap(c["auth"])["fields"]) {
			f := meta.AsMap(x)
			fn := meta.Str(f, "name")
			required := f["required"] != false // an auth field is needed unless it says required: false
			field := map[string]any{"name": fn, "label": f["label"], "secret": f["secret"] == true,
				"required": required, "set": set[fn]}
			if host {
				field["source"] = source
			}
			auth = append(auth, field)
			needsAuth = needsAuth || (required && !set[fn])
		}
		// a consent connector (contract 0090 §2) needs auth until it holds a token; consent says which app a
		// "Sambungkan" would use now (null: none) and whether it is connected
		var consent any
		if s.Connectors != nil && !host {
			if cs := s.Connectors.ConsentSummary(ctx, org, name); cs != nil {
				consent = cs
				needsAuth = needsAuth || cs["connected"] != true
			}
		}
		provides := []string{}
		pv := meta.AsMap(c["provides"])
		if pv == nil {
			pv = meta.AsMap(exp["provides"])
		}
		for p := range pv {
			provides = append(provides, p)
		}
		sort.Strings(provides)
		selected := []string{}
		for p, v := range ports {
			if v == name {
				selected = append(selected, p)
			}
		}
		sort.Strings(selected)
		// hosts as text: fixed hosts and account host patterns ({auth.subdomain}.zendesk.com, contract 0082 §7)
		var hosts []string
		if _, declared := meta.HostsDeclared(c); declared {
			hosts = []string{}
			for _, r := range meta.HostRules(c) {
				if t := r.Text(); t != "" {
					hosts = append(hosts, t)
				}
			}
		} else {
			hosts = requestHosts(c)
		}
		var hostRisk any
		if meta.AnyDomainHosts(c) {
			hostRisk = "any_domain" // the keys go to a domain the owner types (contract 0082 §4)
		}
		money := c["money"] == true || exp["money"] == true
		usedBy := users[name]
		if usedBy == nil {
			usedBy = []string{}
		}
		h := health[name]
		errs, last := any(int64(0)), any(nil)
		if h != nil {
			errs, last = h["errors_24h"], h["last_event_at"]
		}
		state := "available"
		if host && !s.HostConnectors[name] {
			// not served by this kernel (RANGKA_HOST_CONNECTORS): it cannot be installed, and an installed one is
			// left without its host
			state = "host_unavailable"
		} else if installed[name] {
			switch {
			case h != nil && h["ok"] == false:
				state = "error"
			case needsAuth:
				state = "needs_auth"
			default:
				state = "ready"
			}
		}
		entry := map[string]any{
			"name": name, "label": c["label"], "summary": summary, "category": categoryOr(category), "icon": icon,
			"vendor": c["vendor"], "docs": c["docs"], "version": c["version"], "company": strings.HasPrefix(name, "x_"),
			"money": money, "hosts": hosts, "provides": provides, "ports_selected": selected, "used_by": usedBy,
			"auth": auth, "installed": installed[name], "state": state, "errors_24h": errs, "last_event_at": last,
			"provided_by": providedBy, "host_risk": hostRisk, "consent": consent,
		}
		if risk := meta.ConnectorRisk(c); risk != nil { // an unofficial API the vendor may ban (contract 0079 §1)
			entry["risk"] = risk
		}
		cert := meta.ConnectorCertification(c)
		entry["tier"] = cert.Tier
		if cert.VerifiedAt != "" {
			entry["verified_at"] = cert.VerifiedAt
		}
		// environments (contract 0079 §2): the list, and the one this org's calls go to
		entry["environments"], entry["environment"] = nil, nil
		if envs := meta.ConnectorEnvironments(c); len(envs) > 0 {
			active := meta.DefaultEnvironment(envs)
			if e := meta.FindEnvironment(envs, chosen[name]); e != nil {
				active = e.Name
			}
			entry["environments"], entry["environment"] = meta.CatalogueEnvironments(c), active
		}
		out = append(out, entry)
	}
	return out
}

// requestHosts lists the hosts of the connector's request URLs, skipping templated hosts (${...}, {{...}}).
func requestHosts(c map[string]any) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, list := range []any{c["actions"], c["triggers"]} {
		for _, x := range meta.AsList(list) {
			raw := meta.Str(meta.AsMap(meta.AsMap(x)["request"]), "url")
			u, err := url.Parse(raw)
			if err != nil || u.Host == "" || strings.ContainsAny(u.Host, "${}") || seen[u.Host] {
				continue
			}
			seen[u.Host] = true
			out = append(out, u.Hostname())
		}
	}
	sort.Strings(out)
	return out
}

// catalogueExtensions is a unit's extends (what it declares on other units' model events, installed or not, with
// the model's label) and extended_by (the installed extensions of other units on its models, by model and event in
// run order), contract 0156 §6.
func catalogueExtensions(reg *meta.Registry, a *meta.App) (extends, extendedBy []any) {
	extends, extendedBy = []any{}, []any{}
	for _, x := range reg.UnitExtensions(a.Name) {
		var label any
		if m := reg.Models[x.Model]; m != nil {
			label = m.Label
		}
		extends = append(extends, map[string]any{"kind": x.Kind, "name": x.Name, "model": x.Model, "model_label": label,
			"event": x.Event, "after": x.After, "before": x.Before})
	}
	if !reg.IsInstalled(a.Name) {
		return extends, extendedBy
	}
	own := map[string]bool{}
	for _, mn := range a.Models {
		own[mn] = true
	}
	type target struct{ model, event string }
	seen := map[target]bool{}
	var targets []target
	for _, x := range reg.Extensions() {
		t := target{x.Model, x.Event}
		if own[x.Model] && !seen[t] {
			seen[t] = true
			targets = append(targets, t)
		}
	}
	sort.Slice(targets, func(i, j int) bool {
		if targets[i].model != targets[j].model {
			return targets[i].model < targets[j].model
		}
		return targets[i].event < targets[j].event
	})
	for _, t := range targets {
		for _, x := range reg.ExtensionsOf(t.model, t.event) {
			extendedBy = append(extendedBy, map[string]any{"unit": x.Unit, "kind": x.Kind, "name": x.Name, "model": x.Model, "event": x.Event})
		}
	}
	return extends, extendedBy
}
