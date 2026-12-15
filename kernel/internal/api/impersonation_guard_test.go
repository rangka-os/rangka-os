package api

import (
	"net/http/httptest"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
)

// Contract 0152 §4: what a session viewing as a member may do, read only and with writes.
func TestImpersonationGuard(t *testing.T) {
	ro := &auth.Principal{Via: "session", Impersonation: &auth.Impersonation{ID: "imp_1"}}
	rw := &auth.Principal{Via: "session", Impersonation: &auth.Impersonation{ID: "imp_2", Writes: true}}
	cases := []struct {
		method, path string
		ro, rw       string // "" = allowed, else the refusal code
	}{
		{"GET", "/api/v1/r/deal/DEAL-1", "", ""},
		{"GET", "/api/v1/meta", "", ""},
		{"GET", "/auth/me", "", ""},
		{"GET", "/api/v1/me/sessions", "impersonation_forbidden", "impersonation_forbidden"},
		{"GET", "/api/v1/me/security", "impersonation_forbidden", "impersonation_forbidden"},
		{"GET", "/api/v1/me/passkeys", "impersonation_forbidden", "impersonation_forbidden"},
		{"GET", "/api/v1/integration-keys", "impersonation_forbidden", "impersonation_forbidden"},
		{"GET", "/api/v1/connectors/oauth/callback", "impersonation_forbidden", "impersonation_forbidden"},
		{"GET", "/api/v1/me/push", "impersonation_forbidden", "impersonation_forbidden"},
		{"GET", "/auth/device/staff", "impersonation_forbidden", "impersonation_forbidden"},
		{"DELETE", "/api/v1/impersonation", "", ""},
		{"POST", "/api/v1/compute/deal", "", ""},
		{"POST", "/mcp", "", ""},
		{"POST", "/api/v1/r/deal", "impersonation_read_only", ""},
		{"PATCH", "/api/v1/r/deal/DEAL-1", "impersonation_read_only", ""},
		{"POST", "/api/v1/r/deal/DEAL-1/submit", "impersonation_read_only", ""},
		{"DELETE", "/api/v1/attachments/att_1", "impersonation_read_only", ""},
		{"POST", "/api/v1/trash/deal/u1/restore", "impersonation_read_only", ""},
		{"POST", "/api/v1/trash/purge", "impersonation_read_only", "impersonation_forbidden"},
		{"DELETE", "/api/v1/trash/deal/u1", "impersonation_read_only", "impersonation_forbidden"},
		{"POST", "/api/v1/approvals/a1/approve", "impersonation_read_only", "impersonation_forbidden"},
		{"POST", "/api/v1/changesets", "impersonation_read_only", "impersonation_forbidden"},
		{"POST", "/api/v1/tokens", "impersonation_read_only", "impersonation_forbidden"},
		{"POST", "/api/v1/impersonations", "impersonation_read_only", "impersonation_forbidden"},
		{"POST", "/api/v1/support-grants", "impersonation_read_only", "impersonation_forbidden"},
		{"POST", "/api/v1/ai/chat", "impersonation_read_only", "impersonation_forbidden"},
		{"POST", "/auth/org", "impersonation_read_only", "impersonation_forbidden"},
		{"PUT", "/auth/pin", "impersonation_read_only", "impersonation_forbidden"},
		{"PUT", "/api/v1/me/locale", "impersonation_read_only", "impersonation_forbidden"},
		{"POST", "/api/v1/push/subscriptions", "impersonation_read_only", "impersonation_forbidden"},
		{"PATCH", "/api/v1/team/3", "impersonation_read_only", "impersonation_forbidden"},
	}
	code := func(err error) string {
		if err == nil {
			return ""
		}
		return err.(*impRefusal).code
	}
	for _, c := range cases {
		r := httptest.NewRequest(c.method, c.path, nil)
		if got := code(impersonationGuard(ro, r)); got != c.ro {
			t.Errorf("read only %s %s = %q, want %q", c.method, c.path, got, c.ro)
		}
		if got := code(impersonationGuard(rw, r)); got != c.rw {
			t.Errorf("writes %s %s = %q, want %q", c.method, c.path, got, c.rw)
		}
	}
}
