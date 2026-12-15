package engine

import (
	"net/http"

	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// ImpersonationReadOnlyMessage is the refusal of a write while viewing the app as a member read-only (contract 0152 §4).
const ImpersonationReadOnlyMessage = "Kamu sedang melihat sebagai anggota ini (hanya baca). Perubahan tidak disimpan."

// refuseImpersonatedWrite is the engine's backstop of contract 0152 §4: a unit of work that wrote a record, or would
// leave a record version, under a read-only impersonation is rolled back with 403 impersonation_read_only, whichever
// route started it. The REST and MCP guards refuse such writes before they reach the engine; this catches any path
// they missed.
func (o *op) refuseImpersonatedWrite() error {
	im, ok := store.ImpersonationFrom(o.ctx)
	if !ok || !im.ReadOnly || o.dryRun {
		return nil
	}
	if len(o.touched) == 0 && (o.hist == nil || len(o.hist.versions) == 0) {
		return nil
	}
	return &StatusError{Status: http.StatusForbidden, Code: "impersonation_read_only", Msg: ImpersonationReadOnlyMessage}
}
