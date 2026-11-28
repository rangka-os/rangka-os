package api

import (
	"net/http/httptest"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
)

// Review 18.14b M3/M4: only a person's own session or an unscoped personal API token can register a push device.
func TestPushCredential(t *testing.T) {
	u := &auth.User{ID: 7, Org: "kopi-senja"}
	for name, tc := range map[string]struct {
		p       auth.Principal
		ok      bool
		session string
		token   int64
	}{
		"session":         {auth.Principal{User: u, Via: "session", Session: "s1"}, true, "s1", 0},
		"token":           {auth.Principal{User: u, Via: "token", TokenID: 9}, true, "", 9},
		"pin":             {auth.Principal{User: u, Via: "pin", Session: "s2", Device: &auth.Device{ID: "d"}}, false, "", 0},
		"paired browser":  {auth.Principal{User: u, Via: "session", Session: "s3", Device: &auth.Device{ID: "d"}}, false, "", 0},
		"system session":  {auth.Principal{User: u, Via: "session", Session: "s4", System: true}, false, "", 0},
		"oidc":            {auth.Principal{User: u, Via: "oidc", Scope: "openid"}, false, "", 0},
		"scoped token":    {auth.Principal{User: u, Via: "token", TokenID: 9, Scope: "secrets:write"}, false, "", 0},
		"assistant":       {auth.Principal{User: u, Via: "ai", TokenID: 9, Scope: "assistant"}, false, "", 0},
		"dev":             {auth.Principal{User: u, Via: "dev"}, false, "", 0},
		"session, no row": {auth.Principal{User: u, Via: "session"}, false, "", 0},
	} {
		w := httptest.NewRecorder()
		p := tc.p
		s, tok, ok := pushCredential(w, &caller{p: &p})
		if ok != tc.ok || s != tc.session || tok != tc.token {
			t.Errorf("%s: %q %d %v", name, s, tok, ok)
		}
		if !ok && w.Code != 403 {
			t.Errorf("%s: status %d", name, w.Code)
		}
	}
}
