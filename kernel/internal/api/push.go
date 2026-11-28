package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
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
	mux.HandleFunc("POST /api/v1/me/push/devices/check", a(s.checkPushEndpoint))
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

// pushCredential is the credential a device is tied to (contract 0098 §2): a person's own browser session, or a
// personal API token without scopes. PIN sessions, sessions on a paired (shared) device, system sessions, OIDC
// access tokens (no revocable row in the kernel), the assistant and dev-open cannot register a device: 403
// push_credential.
func pushCredential(w http.ResponseWriter, c *caller) (session string, token int64, ok bool) {
	p := c.p
	switch {
	case p.Via == "session" && p.Session != "" && p.Device == nil && !p.System:
		return p.Session, 0, true
	case p.Via == "token" && p.TokenID != 0 && p.Scope == "":
		return "", p.TokenID, true
	}
	writeError(w, http.StatusForbidden, "push_credential",
		"Notifikasi push hanya bisa dinyalakan dari sesi masuk pribadimu (bukan PIN atau perangkat bersama) atau token API pribadi.")
	return "", 0, false
}

// badEndpointMessage is the one answer for every endpoint the kernel refuses (review 18.14b I3: no DNS oracle).
const badEndpointMessage = "endpoint is not accepted: it must be an https URL of a known push service on a public address"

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
	session, token, ok := pushCredential(w, c)
	if !ok {
		return
	}
	key := in.Endpoint
	if in.Kind == push.KindFCM {
		key = in.Token
	}
	// re-registering a device the member already holds (the app opening, a refreshed subscription) is free; a new
	// one takes the bucket before the checks, so probing endpoints costs the same as subscribing
	known, err := store.OwnsPushEndpoint(r.Context(), s.DB, c.actor.Org, c.p.User.ID, key)
	if err != nil {
		fail(w, err)
		return
	}
	if !known {
		if _, err := s.pushSubs.Wait(r.Context(), "push:"+c.actor.Org+":"+strconv.FormatInt(c.p.User.ID, 10), pushSubscribeRate); err != nil {
			var refused *ratelimit.Refused
			if errors.As(err, &refused) {
				w.Header().Set("Retry-After", strconv.Itoa(refused.RetrySeconds()))
			}
			writeError(w, http.StatusTooManyRequests, "rate_limited", "Terlalu sering mendaftarkan perangkat. Coba lagi sebentar lagi.")
			return
		}
	}
	sub := store.PushSubscription{Org: c.actor.Org, User: c.p.User.ID, Kind: in.Kind, Label: in.Label, Session: session, TokenID: token}
	switch in.Kind {
	case push.KindWebPush:
		if err := s.Push.CheckEndpoint(r.Context(), in.Endpoint); err != nil {
			writeError(w, http.StatusBadRequest, "bad_endpoint", badEndpointMessage)
			return
		}
		pub, auth, err := push.ParseKeys(in.Keys.P256dh, in.Keys.Auth)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_subscription", err.Error())
			return
		}
		sub.Endpoint, sub.P256dh, sub.Auth, sub.Platform, sub.VAPIDKey = in.Endpoint, pub, auth, "web", s.Push.KeyID()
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
	if pg.IsCode(err, "23503") { // the session or token went (a sign-out racing this request) or the membership did
		writeError(w, http.StatusUnauthorized, "unauthenticated", auth.ErrUnauthenticated.Error())
		return
	}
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

// checkPushEndpoint is POST /api/v1/me/push/devices/check {endpoint, auth?} or {token} → {mine, expired, stale}:
// whether this browser's subscription is the caller's in this organisation and delivered to now (the menu shows
// "on" only then, contract 0098 §5). For a caller that may register a device, other people's rows for the same
// browser are removed: in this organisation always, in other organisations only Web Push rows whose auth secret
// matches the one sent (re-review 2 R2). A row of the caller's made with another key is removed (stale: subscribe
// again); one past its grace is expired; the caller's row is tied to the current session (a token re-attaches only
// token devices).
func (s *Server) checkPushEndpoint(w http.ResponseWriter, r *http.Request, c *caller) {
	if !pushCaller(w, c) {
		return
	}
	var in struct {
		Endpoint string `json:"endpoint"`
		Auth     string `json:"auth"`
		Token    string `json:"token"`
	}
	if err := readJSON(r, &in); err != nil || (in.Endpoint == "") == (in.Token == "") {
		writeError(w, http.StatusBadRequest, "bad_json", "body must be {endpoint, auth} or {token}")
		return
	}
	p := c.p
	q := store.PushCheckIn{Org: c.actor.Org, User: p.User.ID, Endpoint: in.Endpoint + in.Token, Now: s.Engine.Now()}
	switch {
	case p.Via == "session" && p.Session != "" && p.Device == nil && !p.System:
		q.Session, q.MayEnd = p.Session, true
	case p.Via == "token" && p.TokenID != 0 && p.Scope == "":
		q.Token, q.MayEnd = p.TokenID, true
	}
	if in.Endpoint != "" && in.Auth != "" {
		q.Auth, _ = push.ParseAuth(in.Auth) // unreadable: no proof, so nothing of another organisation ends
	}
	if s.Push != nil {
		q.KeyID, q.Kinds = s.Push.KeyID(), s.Push.Kinds()
	}
	chk, err := store.CheckPushEndpoint(r.Context(), s.DB, q)
	if pg.IsCode(err, "23503") { // the session or token went meanwhile (a sign-out racing this request)
		writeError(w, http.StatusUnauthorized, "unauthenticated", auth.ErrUnauthenticated.Error())
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	if len(chk.Others) > 0 && s.Log != nil {
		// who ended other people's subscriptions, for the operator (the other organisations' audits say system)
		s.Log("push: devices/check by user %d in %s removed other people's subscriptions of this browser: %v", p.User.ID, c.actor.Org, chk.Others)
	}
	for org, n := range chk.Others {
		// in the caller's org the caller is the actor; in another org the caller is nobody there, so the kernel is
		actor := "system"
		if org == c.actor.Org {
			actor = c.actor.ID
		}
		if aerr := store.Audit(pg.WithOrg(r.Context(), org), s.DB, org, actor, "push.unsubscribed", "push/shared",
			"perangkat bersama: orang lain masuk di peramban ini, langganannya dihapus", map[string]any{"removed": n}); aerr != nil && s.Log != nil {
			s.Log("push: audit: %v", aerr)
		}
	}
	writeJSON(w, 200, map[string]any{"mine": chk.Mine, "expired": chk.Expired, "stale": chk.Stale})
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
		out["error"] = "not configured"
		return out
	}
	// every member reads the status (and the assistant, over MCP): a fixed text, the detail is in the server log
	out["webpush_healthy"], out["fcm_healthy"] = ps.Healthy(push.KindWebPush), ps.Healthy(push.KindFCM)
	if why := ps.StatusError(); why != "" {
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
