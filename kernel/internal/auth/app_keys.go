package auth

import (
	"regexp"
	"slices"
	"strings"
)

// App keys (contract 0164): integration keys whose scopes name installed apps instead of models, so an app installed
// later needs no new key.

// AppKeyRole is the membership role stored for an app key. No role file can have this name (a role name starts with a
// letter), so it is never assignable to a person and grants nothing by itself: the kernel puts the site's ordinary
// roles in its place per request.
const AppKeyRole = "_app_key"

// ScopeChangesPropose lets an app key read the catalogue and propose, validate and preview a change of the installed
// apps. Approving and applying stay with a signed-in person.
const ScopeChangesPropose = "api:changes:propose"

// api:sensitive:app:<app> takes no "*" (contract 0164 §6).
var appScopeRe = regexp.MustCompile(`^api:(?:(read|write|submit):app:([a-z][a-z0-9_]*|\*)|(sensitive):app:([a-z][a-z0-9_]*))$`)

// IsAppScope reports whether scope is one only an app key carries.
func IsAppScope(scope string) bool {
	return scope == ScopeChangesPropose || appScopeRe.MatchString(scope)
}

// SplitAppScope returns the action (read, write, submit or sensitive) and the app (or "*") of a scope that names an app.
func SplitAppScope(scope string) (action, app string, ok bool) {
	m := appScopeRe.FindStringSubmatch(scope)
	if m == nil {
		return "", "", false
	}
	return m[1] + m[3], m[2] + m[4], true
}

// IsAppKey reports whether the principal is an integration key with app scopes.
func (p *Principal) IsAppKey() bool {
	return p.IsIntegrationKey() && slices.ContainsFunc(strings.Fields(p.Scope), IsAppScope)
}

// AppAllows reports whether the key's scopes allow action ("read", "write", "submit" or "sensitive") on app. The last
// one is never covered by "*": pay and identity data is opened app by app.
func (p *Principal) AppAllows(action, app string) bool {
	return p.HasScope("api:"+action+":app:"+app) || p.HasScope("api:"+action+":app:*")
}

// KeyReach is what an app key's scopes come to on the installed apps, worked out once per request.
type KeyReach struct {
	Reads     map[string]bool // models it may read
	Sensitive map[string]bool // models whose sensitive fields it gets, their rows' models included
	Apps      map[string]bool // apps whose sensitive data it gets
}
