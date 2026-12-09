package meta

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Outbound webhooks (contract 0092 §12): the checks of system.rk webhooks (check_webhooks in rangka_validate.py).
// The API applies the same rules to the subscriptions an owner creates.

// WebhookOps are the record ops a subscription can name (<model>.<op>).
var WebhookOps = map[string]bool{"created": true, "updated": true, "submitted": true, "cancelled": true, "deleted": true}

// WebhookFilterMax is the longest filter, in characters (§5).
const WebhookFilterMax = 1000

var (
	// WebhookName is a declared subscription's name and a custom event's name.
	WebhookName   = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)
	webhookQuoted = regexp.MustCompile(`'(?:[^'\\]|\\.)*'|"(?:[^"\\]|\\.)*"`)
	webhookCall   = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_]*)\s*\(`)
	webhookIPv4   = regexp.MustCompile(`^[0-9.]+$`)
)

// WebhookURLProblem says what is wrong with a subscription's target URL (§1), "" when it is fine: https only, a DNS
// host name (no IP literal, no localhost), no user info, fragment, ${VAR}, spaces or control characters.
func WebhookURLProblem(u string) string {
	if !strings.HasPrefix(u, "https://") {
		return "must start with https://"
	}
	for _, r := range u {
		if r <= ' ' || r == 0x7f {
			return "must not contain spaces or control characters"
		}
	}
	if strings.Contains(u, "${") {
		return "must not hold ${VAR}: every member can read it, and the body is signed instead"
	}
	if strings.Contains(u, "#") {
		return "must not have a fragment (#...)"
	}
	auth := u[len("https://"):]
	if i := strings.IndexAny(auth, "/?"); i >= 0 {
		auth = auth[:i]
	}
	if strings.Contains(auth, "@") {
		return "must not carry user info (user:password@)"
	}
	if strings.HasPrefix(auth, "[") {
		return "must name a DNS host, not an IP address"
	}
	host := strings.ToLower(strings.SplitN(auth, ":", 2)[0])
	switch {
	case host == "":
		return "has no host"
	case webhookIPv4.MatchString(host):
		return "must name a DNS host, not an IP address"
	case host == "localhost" || strings.HasSuffix(host, ".localhost"):
		return "must not point at localhost"
	}
	return ""
}

// WebhookEventProblem says what is wrong with one events item (§1), "" when it is fine. isModel reports the models
// a subscription may name.
func WebhookEventProblem(ev string, isModel func(string) bool, models []string) string {
	bad := fmt.Sprintf(`event "%s" is not <model>.<op> (created, updated, submitted, cancelled, deleted), <model>.* or custom:<name>`, ev)
	if name, ok := strings.CutPrefix(ev, "custom:"); ok {
		if !WebhookName.MatchString(name) {
			return bad
		}
		return ""
	}
	i := strings.LastIndex(ev, ".")
	if i <= 0 {
		return bad
	}
	model, op := ev[:i], ev[i+1:]
	if op != "*" && !WebhookOps[op] {
		return bad
	}
	if !isModel(model) {
		return fmt.Sprintf(`event "%s": "%s" is not a model%s`, ev, model, suggest(model, models))
	}
	return ""
}

// WebhookFilterProblem says what is wrong with a filter (§5) as the validators see it, "" when it is fine: at most
// 1,000 characters, balanced parentheses, and no function or method call (has() is allowed).
func WebhookFilterProblem(f string) string {
	if utf8.RuneCountInString(f) > WebhookFilterMax {
		return "filter is longer than 1,000 characters (contract 0092 §5)"
	}
	if strings.Count(f, "(") != strings.Count(f, ")") {
		return fmt.Sprintf("unbalanced parentheses in `%s`", f)
	}
	for _, m := range webhookCall.FindAllStringSubmatch(webhookQuoted.ReplaceAllString(f, "''"), -1) {
		if m[1] != "has" && m[1] != "in" {
			return fmt.Sprintf("filter calls %s(): webhook filters allow no function or method calls (contract 0092 §5)", m[1])
		}
	}
	return ""
}

// webhooks checks system.rk webhooks (§12).
func (v *validator) webhooks(all map[string]vis) {
	d := v.reg.Site.Docs["system.rk"]
	if d == nil {
		return
	}
	list, ok := asMap(d.Data)["webhooks"].([]any)
	if !ok {
		return
	}
	roles := map[string]bool{"owner": true}
	for _, a := range v.reg.Apps {
		for _, r := range a.Roles {
			roles[r] = true
		}
	}
	models := keys(all)
	isModel := func(m string) bool { _, ok := all[m]; return ok }
	seen := map[string]bool{}
	for i, x := range list {
		w, ok := x.(map[string]any)
		if !ok {
			continue
		}
		at := fmt.Sprintf("webhooks/%d", i)
		if n, ok := w["name"].(string); ok {
			if seen[n] {
				v.rep.extra("error", d.Path, at+"/name", "webhook_duplicate", fmt.Sprintf(`webhook "%s" is declared twice; names are unique`, n))
			}
			seen[n] = true
		}
		if u, ok := w["url"].(string); ok {
			if why := WebhookURLProblem(u); why != "" {
				v.rep.extra("error", d.Path, at+"/url", "webhook_url_invalid", "webhook url "+why+" (contract 0092 §1)")
			}
		}
		for j, e := range asList(w["events"]) {
			if s, ok := e.(string); ok {
				if why := WebhookEventProblem(s, isModel, models); why != "" {
					v.rep.extra("error", d.Path, fmt.Sprintf("%s/events/%d", at, j), "webhook_event_unknown", why)
				}
			}
		}
		if r, ok := w["role"].(string); ok && !roles[r] {
			v.rep.extra("error", d.Path, at+"/role", "webhook_role_unknown", fmt.Sprintf(`role "%s" is not a role of any module or app%s`, r, suggest(r, keys(roles))))
		}
		if f, ok := w["filter"].(string); ok {
			if why := WebhookFilterProblem(f); why != "" {
				v.rep.extra("error", d.Path, at+"/filter", "webhook_filter_invalid", why)
			}
		}
	}
}
