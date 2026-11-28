package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/push"
	"github.com/rangka-os/rangka-os/kernel/internal/ratelimit"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// The person's own devices for push notifications (contract 0098 §2). Every query is bounded by the caller's org and
// user id; no route takes a user id, so nobody can target or read another person's devices.

// pushSubscribeRate is a burst of 10 subscriptions per member, then one a minute; past it 429 with Retry-After.
var pushSubscribeRate = ratelimit.Rate{RPS: 1.0 / 60, Burst: 10}

// pushRoutes registers the routes; a is s.authed.
func (s *Server) pushRoutes(mux *http.ServeMux, a func(func(http.ResponseWriter, *http.Request, *caller)) http.HandlerFunc) {
	mux.HandleFunc("GET /api/v1/me/push", a(s.getPush))
	mux.HandleFunc("POST /api/v1/me/push/devices", a(s.subscribePush))
	mux.HandleFunc("POST /api/v1/me/push/devices/remove", a(s.removePushEndpoint))
	mux.HandleFunc("DELETE /api/v1/me/push/devices/{id}", a(s.deletePushDevice))
}

// pushCaller refuses callers that are not a person holding their own devices: a members:write or secrets:host token
// (403 scope_limited) and a dev-open session without a user (409 no_user).
func pushCaller(w http.ResponseWriter, c *caller) bool {
	if noticeScopeLimited(w, c) {
		return false
	}
	if c.p.User.ID == 0 {
		writeError(w, http.StatusConflict, "no_user", "this session has no user to hold devices for")
		return false
	}
	return true
}

// pushDevice is a device as its owner sees it: never the endpoint or the token.
func pushDevice(d store.PushSubscription) map[string]any {
	host := ""
	if d.Kind == push.KindWebPush {
		host = push.Host(d.Endpoint)
	}
	return map[string]any{"id": d.ID, "kind": d.Kind, "platform": d.Platform, "label": d.Label, "host": host,
		"created_at": d.CreatedAt, "last_used_at": d.LastUsedAt, "failing": d.Failures > 0}
}

func (s *Server) pushEnabled() bool {
	return s.Push != nil && s.Push.Configured() && engine.PushSiteOn(s.Engine.Reg())
}

// getPush is GET /api/v1/me/push → {enabled, webpush: {available, public_key}, fcm: {available}, max_devices, devices}.
func (s *Server) getPush(w http.ResponseWriter, r *http.Request, c *caller) {
	if !pushCaller(w, c) {
		return
	}
	on := s.pushEnabled()
	wp := map[string]any{"available": on && s.Push.WebPush(), "public_key": ""}
	if on && s.Push.WebPush() {
		wp["public_key"] = s.Push.PublicKey()
	}
	devs, err := store.ListPushSubscriptions(r.Context(), s.DB, c.actor.Org, c.p.User.ID)
	if err != nil {
		fail(w, err)
		return
	}
	list := make([]any, 0, len(devs))
	for _, d := range devs {
		list = append(list, pushDevice(d))
	}
	writeJSON(w, 200, map[string]any{"enabled": on, "webpush": wp, "fcm": map[string]any{"available": on && s.Push.FCM()},
		"max_devices": store.MaxPushDevices, "devices": list})
}

// subscribePush is POST /api/v1/me/push/devices: {kind: webpush, endpoint, keys: {p256dh, auth}, label?} or
// {kind: fcm, token, platform, label?} → 201 (new) or 200 (known) with the device.
func (s *Server) subscribePush(w http.ResponseWriter, r *http.Request, c *caller) {
	if !pushCaller(w, c) {
		return
	}
	var in struct {
		Kind     string `json:"kind"`
		Endpoint string `json:"endpoint"`
		Keys     struct {
			P256dh string `json:"p256dh"`
			Auth   string `json:"auth"`
		} `json:"keys"`
		Token    string `json:"token"`
		Platform string `json:"platform"`
		Label    string `json:"label"`
	}
	if err := readJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", "body must be {kind, endpoint, keys} or {kind, token, platform}")
		return
	}
	if in.Kind == "" {
		in.Kind = push.KindWebPush
	}
	in.Label = strings.TrimSpace(in.Label)
	if utf8.RuneCountInString(in.Label) > 80 || !utf8.ValidString(in.Label) {
		writeError(w, http.StatusBadRequest, "bad_subscription", "label is at most 80 characters")
		return
	}
	if in.Kind != push.KindWebPush && in.Kind != push.KindFCM {
		writeError(w, http.StatusBadRequest, "bad_subscription", "kind must be webpush or fcm")
		return
	}
	if !s.pushEnabled() || (in.Kind == push.KindWebPush && !s.Push.WebPush()) || (in.Kind == push.KindFCM && !s.Push.FCM()) {
		writeError(w, http.StatusConflict, "push_unavailable", "Notifikasi push belum diatur di server ini.")
		return
	}
	// the bucket is taken before the checks, so probing endpoints costs the same as subscribing
	if _, err := s.pushSubs.Wait(r.Context(), "push:"+c.actor.Org+":"+strconv.FormatInt(c.p.User.ID, 10), pushSubscribeRate); err != nil {
		var refused *ratelimit.Refused
		if errors.As(err, &refused) {
			w.Header().Set("Retry-After", strconv.Itoa(refused.RetrySeconds()))
		}
		writeError(w, http.StatusTooManyRequests, "rate_limited", "Terlalu sering mendaftarkan perangkat. Coba lagi sebentar lagi.")
		return
	}
	sub := store.PushSubscription{Org: c.actor.Org, User: c.p.User.ID, Kind: in.Kind, Label: in.Label}
	switch in.Kind {
	case push.KindWebPush:
		if err := s.Push.CheckEndpoint(r.Context(), in.Endpoint); err != nil {
			writeError(w, http.StatusBadRequest, "bad_endpoint", err.Error())
			return
		}
		pub, auth, err := push.ParseKeys(in.Keys.P256dh, in.Keys.Auth)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_subscription", err.Error())
			return
		}
		sub.Endpoint, sub.P256dh, sub.Auth, sub.Platform = in.Endpoint, pub, auth, "web"
	case push.KindFCM:
		if err := push.CheckToken(in.Token); err != nil {
			writeError(w, http.StatusBadRequest, "bad_subscription", err.Error())
			return
		}
		switch in.Platform {
		case "android", "ios", "web":
		default:
			writeError(w, http.StatusBadRequest, "bad_subscription", "platform must be android, ios or web")
			return
		}
		sub.Endpoint, sub.Platform = in.Token, in.Platform
	}
	d, created, moved, err := store.SavePushSubscription(r.Context(), s.DB, sub)
	if err != nil {
		fail(w, err)
		return
	}
	if created || moved > 0 {
		if err := store.Audit(r.Context(), s.DB, c.actor.Org, c.actor.ID, "push.subscribed", "push/"+d.ID, "perangkat "+d.Kind+" didaftarkan",
			map[string]any{"device": d.ID, "kind": d.Kind, "platform": d.Platform, "moved": moved > 0}); err != nil && s.Log != nil {
			s.Log("push: audit: %v", err)
		}
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, pushDevice(d))
}

// deletePushDevice is DELETE /api/v1/me/push/devices/{id} → 204; another person's or org's id is 404.
func (s *Server) deletePushDevice(w http.ResponseWriter, r *http.Request, c *caller) {
	if !pushCaller(w, c) {
		return
	}
	id := r.PathValue("id")
	ok, err := store.DeletePushSubscription(r.Context(), s.DB, c.actor.Org, c.p.User.ID, id)
	if err != nil {
		fail(w, err)
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "no such device")
		return
	}
	s.auditUnsubscribe(r, c, []string{id})
	w.WriteHeader(http.StatusNoContent)
}

// removePushEndpoint is POST /api/v1/me/push/devices/remove {endpoint} or {token} → {removed}: a browser forgets its
// own subscription without knowing the id.
func (s *Server) removePushEndpoint(w http.ResponseWriter, r *http.Request, c *caller) {
	if !pushCaller(w, c) {
		return
	}
	var in struct {
		Endpoint string `json:"endpoint"`
		Token    string `json:"token"`
	}
	if err := readJSON(r, &in); err != nil || (in.Endpoint == "") == (in.Token == "") {
		writeError(w, http.StatusBadRequest, "bad_json", "body must be {endpoint} or {token}")
		return
	}
	key := in.Endpoint + in.Token
	ids, err := store.DeletePushEndpoint(r.Context(), s.DB, c.actor.Org, c.p.User.ID, key)
	if err != nil {
		fail(w, err)
		return
	}
	s.auditUnsubscribe(r, c, ids)
	writeJSON(w, 200, map[string]any{"removed": len(ids)})
}

func (s *Server) auditUnsubscribe(r *http.Request, c *caller, ids []string) {
	for _, id := range ids {
		if err := store.Audit(r.Context(), s.DB, c.actor.Org, c.actor.ID, "push.unsubscribed", "push/"+id, "perangkat dihapus",
			map[string]any{"device": id}); err != nil && s.Log != nil {
			s.Log("push: audit: %v", err)
		}
	}
}

// pushStatus is /system/status capabilities.notify.push (contract 0098 §3).
func (s *Server) pushStatus(ctx context.Context, org string) map[string]any {
	ps := s.Push
	site := engine.PushSiteOn(s.Engine.Reg())
	out := map[string]any{"driver": "log", "ok": false, "webpush": ps.WebPush(), "fcm": ps.FCM(), "enabled": site}
	if ps == nil {
		out["error"] = "push is not available in this kernel"
		return out
	}
	if why := ps.Problem(); why != "" {
		out["error"] = why
	} else {
		out["ok"] = true
		if site {
			out["driver"] = "push"
		}
	}
	if h := ps.Hosts(); h != nil {
		out["endpoint_hosts"] = h
	} else {
		out["endpoint_hosts"] = "any"
	}
	if s.DB == nil {
		return out
	}
	if n, err := store.CountPushSubscriptions(ctx, s.DB, org); err == nil {
		out["devices"] = n
	}
	since := time.Now().Add(-24 * time.Hour)
	if res, err := s.DB.Query(ctx, `select count(*) filter (where kind = 'notify.push.sent'), count(*) filter (where kind = 'notify.push.failed')
		from rk_audit where ($1 = '' or org_id = $1) and kind in ('notify.push.sent', 'notify.push.failed') and at > $2`, org, since); err == nil && len(res.Rows) > 0 {
		out["sent_24h"], out["failed_24h"] = res.Rows[0][0], res.Rows[0][1]
	}
	return out
}

// ResetPushLimiter forgets every member's subscribe bucket (tests).
func (s *Server) ResetPushLimiter() { s.pushSubs = ratelimit.Limiter{} }
