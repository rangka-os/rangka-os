package api

import (
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/rk"
)

func TestAppScopes(t *testing.T) {
	for s, want := range map[string]bool{"api:read:app:sales": true, "api:write:app:sales": true, "api:submit:app:*": true, "api:changes:propose": true,
		"api:read:customer": false, "api:delete:app:sales": false, "api:changes:apply": false, "api:read:app:": false, "api:read:app:Sales": false} {
		if got := auth.IsAppScope(s); got != want {
			t.Errorf("IsAppScope(%q) = %v", s, got)
		}
		if want && auth.IsAPIScope(s) {
			t.Errorf("%q is a model scope too", s)
		}
	}
	p := &auth.Principal{Via: "token", Scope: "api:read:app:* api:write:app:sales"}
	if !p.IsAppKey() || !p.IsIntegrationKey() || !p.AppAllows("read", "crm") || !p.AppAllows("write", "sales") || p.AppAllows("write", "crm") || p.AppAllows("submit", "sales") {
		t.Error("app scopes: read everywhere, write in sales only, no submit")
	}
	if (&auth.Principal{Via: "token", Scope: "api:read:*"}).IsAppKey() {
		t.Error("a model key is no app key")
	}
}

func TestAppKeyRoute(t *testing.T) {
	for _, c := range []struct {
		method, path, action string
		ok                   bool
	}{
		{"GET", "/api/v1/r/customer", "read", true},
		{"GET", "/api/v1/aggregate/customer", "read", true},
		{"POST", "/api/v1/r/customer", "write", true},
		{"PUT", "/api/v1/r/customer", "write", true},
		{"PATCH", "/api/v1/r/customer/C-1", "write", true},
		{"POST", "/api/v1/compute/customer", "write", true},
		{"POST", "/api/v1/r/customer/submit", "submit", true},
		{"POST", "/api/v1/r/customer/C-1/submit", "submit", true},
		{"POST", "/api/v1/r/customer/C-1/cancel", "submit", true},
		{"DELETE", "/api/v1/r/customer/C-1", "", false},
		{"GET", "/api/v1/compute/customer", "", false},
		{"POST", "/api/v1/r/customer/C-1/rename", "", false},
		{"POST", "/api/v1/r/customer/C-1/amend", "", false},
		{"POST", "/api/v1/r/customer/C-1/transition", "", false},
		{"POST", "/api/v1/r/customer/C-1/actions/send", "", false},
		{"GET", "/api/v1/openapi.json", "", false},
		{"GET", "/api/v1/tokens", "", false},
	} {
		action, _, ok := appKeyRoute(httptest.NewRequest(c.method, c.path, nil))
		if ok != c.ok || (ok && action != c.action) {
			t.Errorf("%s %s = (%q, %v), want (%q, %v)", c.method, c.path, action, ok, c.action, c.ok)
		}
	}
}

// A role with a row scope would narrow the others, and owner is never a key's.
func TestOrdinaryRoles(t *testing.T) {
	reg := &meta.Registry{Roles: map[string]*rk.Doc{
		"owner": {Data: map[string]any{}}, "finance": {Data: map[string]any{}}, "clerk": {Data: map[string]any{}},
		"cashier": {Data: map[string]any{"scope": map[string]any{"field": "outlet", "from": "user.outlets"}}}}}
	if got := reg.OrdinaryRoles(); !slices.Equal(got, []string{"clerk", "finance"}) {
		t.Errorf("OrdinaryRoles = %v", got)
	}
}
