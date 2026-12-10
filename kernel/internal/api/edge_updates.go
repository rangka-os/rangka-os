package api

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// rangka-edge self-update per outlet (contract 0138 §2). The owner or head office says per outlet whether its Edge
// devices take every signed release as it comes (rollout) or stay at one version (hold); /edge/config carries it as
// update: {manifest_url, version}. The signature, the version order and the staged rollout stay with rangka-edge: the
// kernel only names where releases come from and which version to hold.
//
//	GET    /api/v1/devices/updates            {items: [{outlet, mode, manifest_url, version, updated_by, updated_at}]}
//	PUT    /api/v1/devices/updates/{outlet}   {mode: rollout | hold, version?, manifest_url?} → the setting
//	DELETE /api/v1/devices/updates/{outlet}   → 204: the outlet's devices follow their own source again

const (
	maxManifestURL     = 500
	msgUpdateMode      = "Pilih cara pembaruan: ikuti rilis terbaru (rollout) atau tahan di satu versi (hold)."
	msgUpdateVersion   = "Tulis versi yang ditahan seperti 1.4.2 (boleh diawali v)."
	msgUpdateManifest  = "Alamat manifest harus https://, paling panjang 500 karakter."
	msgUpdateNoVersion = "Versi hanya diisi saat outlet ditahan di satu versi."
)

// reEdgeVersion is a release version as rangka-edge orders them: v1.2.3, 1.2.3, 1.2.3-rc.1.
var reEdgeVersion = regexp.MustCompile(`^v?[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}(-[0-9A-Za-z.-]{1,40})?$`)

func edgeUpdateOut(u store.EdgeUpdate) map[string]any {
	mode := "rollout"
	if u.Version != "" {
		mode = "hold"
	}
	return map[string]any{"outlet": u.Outlet, "mode": mode, "manifest_url": u.ManifestURL, "version": u.Version,
		"updated_by": u.UpdatedBy, "updated_at": u.UpdatedAt}
}

func (s *Server) listEdgeUpdates(w http.ResponseWriter, r *http.Request, c *caller) {
	if !mayPairDevices(c) {
		writeError(w, http.StatusForbidden, "forbidden", msgDevicesForbidden)
		return
	}
	list, err := store.EdgeUpdates(r.Context(), s.DB, c.actor.Org, "")
	if err != nil {
		fail(w, err)
		return
	}
	items := make([]map[string]any, len(list))
	for i, u := range list {
		items[i] = edgeUpdateOut(u)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// edgeUpdateOutlet answers whether the path's outlet exists (an org without an outlet model takes any name); false
// means it has answered.
func (s *Server) edgeUpdateOutlet(w http.ResponseWriter, r *http.Request, c *caller) (string, bool) {
	if !mayManageDevices(c) {
		writeError(w, http.StatusForbidden, "forbidden", msgDevicesForbidden)
		return "", false
	}
	outlet := strings.TrimSpace(r.PathValue("outlet"))
	if outlet == "" || len(outlet) > 140 {
		writeError(w, http.StatusUnprocessableEntity, "unknown_outlet", msgUnknownOutlet)
		return "", false
	}
	if s.Engine != nil && s.Engine.Reg().Model("outlet") != nil {
		ok, err := store.Exists(r.Context(), s.DB, c.actor.Org, "outlet", outlet)
		if err != nil {
			fail(w, err)
			return "", false
		}
		if !ok {
			writeError(w, http.StatusUnprocessableEntity, "unknown_outlet", msgUnknownOutlet)
			return "", false
		}
	}
	return outlet, true
}

func (s *Server) putEdgeUpdate(w http.ResponseWriter, r *http.Request, c *caller) {
	outlet, ok := s.edgeUpdateOutlet(w, r, c)
	if !ok {
		return
	}
	var body struct {
		Mode        string `json:"mode"`
		Version     string `json:"version"`
		ManifestURL string `json:"manifest_url"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, 400, "bad_json", err.Error())
		return
	}
	u := store.EdgeUpdate{Outlet: outlet, ManifestURL: strings.TrimSpace(body.ManifestURL), Version: strings.TrimSpace(body.Version), UpdatedBy: c.actor.ID}
	switch body.Mode {
	case "rollout":
		if u.Version != "" {
			writeError(w, http.StatusUnprocessableEntity, "update_invalid", msgUpdateNoVersion)
			return
		}
	case "hold":
		if !reEdgeVersion.MatchString(u.Version) {
			writeError(w, http.StatusUnprocessableEntity, "update_invalid", msgUpdateVersion)
			return
		}
	default:
		writeError(w, http.StatusUnprocessableEntity, "update_invalid", msgUpdateMode)
		return
	}
	if u.ManifestURL != "" {
		p, err := url.Parse(u.ManifestURL)
		if err != nil || p.Scheme != "https" || p.Host == "" || p.User != nil || len(u.ManifestURL) > maxManifestURL {
			writeError(w, http.StatusUnprocessableEntity, "update_invalid", msgUpdateManifest)
			return
		}
	}
	ctx := r.Context()
	if err := store.SetEdgeUpdate(ctx, s.DB, c.actor.Org, u); err != nil {
		fail(w, err)
		return
	}
	store.Audit(ctx, s.DB, c.actor.Org, c.actor.ID, "device.update_set", "outlet/"+outlet, "edge update "+body.Mode,
		map[string]any{"mode": body.Mode, "version": u.Version, "manifest_url": u.ManifestURL})
	saved, err := store.EdgeUpdateOf(ctx, s.DB, c.actor.Org, outlet)
	if err != nil {
		fail(w, err)
		return
	}
	if saved != nil {
		u = *saved
	}
	writeJSON(w, http.StatusOK, edgeUpdateOut(u))
}

func (s *Server) deleteEdgeUpdate(w http.ResponseWriter, r *http.Request, c *caller) {
	outlet, ok := s.edgeUpdateOutlet(w, r, c)
	if !ok {
		return
	}
	ctx := r.Context()
	if err := store.DeleteEdgeUpdate(ctx, s.DB, c.actor.Org, outlet); err != nil {
		fail(w, err)
		return
	}
	store.Audit(ctx, s.DB, c.actor.Org, c.actor.ID, "device.update_cleared", "outlet/"+outlet, "edge update cleared", nil)
	w.WriteHeader(http.StatusNoContent)
}
