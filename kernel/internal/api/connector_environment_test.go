package api

import (
	"net/http/httptest"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// Review L6: the environment endpoint checks the caller like a secret write, but does not need secrets configured:
// a kernel without a secrets service still switches environments, while the auth routes answer 501.
func TestConnectorEnvironmentGuardWithoutSecrets(t *testing.T) {
	s := &Server{Engine: engine.New(nil, &meta.Registry{})}
	owner := &caller{p: &auth.Principal{Via: "session", User: &auth.User{}}, actor: engine.Actor{ID: "o@x.id", Org: "o1", Roles: []string{"owner"}}}
	if w := httptest.NewRecorder(); !s.connectorCallerGuard(w, owner, true) {
		t.Fatalf("caller guard refused the owner: %d %s", w.Code, w.Body)
	}
	if w := httptest.NewRecorder(); s.connectorAuthGuard(w, owner, true) || w.Code != 501 {
		t.Fatalf("auth guard without secrets: %d %s", w.Code, w.Body)
	}
	rep := &caller{p: &auth.Principal{Via: "session", User: &auth.User{}}, actor: engine.Actor{ID: "r@x.id", Org: "o1", Roles: []string{"sales_rep"}}}
	if w := httptest.NewRecorder(); s.connectorCallerGuard(w, rep, true) || w.Code != 403 {
		t.Fatalf("caller guard let a sales_rep in: %d", w.Code)
	}
}
