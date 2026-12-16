package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/errlog"
	"github.com/rangka-os/rangka-os/kernel/internal/jobs"
	"github.com/rangka-os/rangka-os/kernel/internal/mail"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/plan"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

func sysStr(reg *meta.Registry, path, def string) string {
	if v, ok := reg.SystemConfig(path).(string); ok && v != "" {
		return v
	}
	return def
}

// Status is GET /system/status (the Console's system page).
func (s *Server) Status(ctx context.Context, org string) map[string]any {
	reg := s.Engine.Reg()
	caps := map[string]any{}
	lat, err := s.DB.Ping(ctx)
	open, idle := s.DB.Stats()
	caps["db"] = map[string]any{"driver": sysStr(reg, "db.driver", "postgres"), "ok": err == nil, "latency_ms": float64(lat.Microseconds()) / 1000, "pool": map[string]any{"open": open, "idle": idle}}
	if iso, ierr := store.IsolationOf(ctx, s.DB); ierr == nil { // contract 0160 §9: the recorded mode
		caps["db"].(map[string]any)["isolation"] = iso.Mode
	}
	cs := s.Engine.Cache.Stats()
	cc := map[string]any{"driver": cs.Driver, "ok": cs.OK, "hits": cs.Hits, "misses": cs.Misses, "keys": cs.Keys}
	if cs.Driver == "valkey" { // contract 0136 §2
		cc["fallback"], cc["skipped"] = cs.Fallback, cs.Skipped
		if cs.Error != "" {
			cc["error"] = cs.Error
		}
	}
	caps["cache"] = cc
	if s.Queue != nil {
		counts, qerr := s.Queue.Counts(ctx)
		caps["queue"] = map[string]any{"driver": sysStr(reg, "queue.driver", "postgres"), "ok": qerr == nil && s.Queue.Running(), "workers": s.Queue.Workers, "counts": counts}
	}
	if s.Sched != nil {
		sc := map[string]any{"driver": sysStr(reg, "scheduler.driver", "internal"), "ok": len(s.Sched.Bad) == 0, "timezone": s.Sched.Loc.String(), "schedules": s.Sched.Status(ctx, org)}
		if len(s.Sched.Bad) > 0 {
			sc["errors"] = s.Sched.Bad
		}
		if s.Sched.Q != nil && s.Sched.Q.DB != nil {
			if p, perr := jobs.ReadPause(ctx, s.Sched.Q.DB, s.Sched.Now()); perr == nil {
				sc["pause"] = p.JSON()
			}
		}
		caps["scheduler"] = sc
	}
	transports := meta.StrList(reg.SystemConfig("realtime.transports"))
	if transports == nil {
		transports = []string{"sse"}
	}
	// the driver in use (the operator's RANGKA_REALTIME_DRIVER, contract 0136 §1), and with valkey whether this
	// instance is the one relaying rk_events
	rt := map[string]any{"driver": s.Hub.Driver(), "ok": s.Hub.Listening(), "transports": transports, "connections": s.Hub.Connections()}
	if s.Hub.Driver() == "valkey" {
		rt["relay"] = s.Hub.Relaying()
	}
	caps["realtime"] = rt
	fc := map[string]any{"driver": sysStr(reg, "files.driver", "local"), "ok": s.Files != nil, "path": "", "max_upload_mb": s.maxUploadMB()}
	if s.Files != nil {
		fc["driver"] = s.Files.Driver() // the store in use (RANGKA_FILES_DRIVER wins, contract 0097 §1)
		if s.Files.Driver() == "local" {
			fc["path"] = s.Files.Root()
		} // the operator's bucket name is not shown to an org (review 18.14a I6)
	}
	if n, b, aerr := store.AttachmentTotals(ctx, s.DB, org); aerr == nil {
		fc["attachments"], fc["bytes"] = n, b
	} else {
		fc["ok"], fc["error"] = false, aerr.Error()
	}
	caps["files"] = fc
	caps["observability"] = s.observabilityStatus(ctx, reg, org)
	caps["search"] = map[string]any{"driver": sysStr(reg, "search.driver", "postgres"), "ok": err == nil}
	notify := map[string]any{}
	for _, ch := range []string{"email", "push", "sms", "whatsapp"} {
		cfg := meta.AsMap(reg.SystemConfig("notify." + ch))
		n := map[string]any{"driver": cfg["driver"]}
		if ch == "email" {
			// the driver mail is actually sent with: smtp only when it is configured enough to send (mail.Driver)
			d, why := mail.NotifyDriver(cfg)
			n["driver"], n["ok"] = d, why == ""
			if why != "" {
				n["error"] = why
			}
			if d == "smtp" {
				n["host"] = cfg["host"]
				if res, err := s.DB.Query(ctx, `select count(*) filter (where kind = 'notify.email.sent'), count(*) filter (where kind = 'notify.email.failed')
					from rk_audit where org_id = $1 and kind in ('notify.email.sent', 'notify.email.failed') and at > now() - interval '24 hours'`, org); err == nil && len(res.Rows) > 0 {
					n["sent_24h"], n["failed_24h"] = res.Rows[0][0], res.Rows[0][1] // the Console warns on failed_24h
				}
			}
		} else if ch == "sms" || ch == "whatsapp" {
			// a connector action sends (contract 0116 §10, 0136 §4) when call names one; otherwise the log driver.
			// sms driver and api_key (twilio, zenziva) are never read.
			if call := meta.Str(cfg, "call"); call != "" {
				n["driver"], n["call"] = "connector", call
				if c, _, _ := strings.Cut(call, "."); c != "" {
					n["connector"] = c
				}
			} else {
				n["driver"] = "log"
			}
		} else if n["driver"] == nil {
			if c, ok := cfg["connector"]; ok {
				n["driver"] = "connector:" + meta.Str(cfg, "connector")
				_ = c
			} else {
				n["driver"] = "log"
			}
		}
		if en, ok := cfg["enabled"].(bool); ok {
			n["enabled"] = en
		} else {
			n["enabled"] = cfg != nil
		}
		notify[ch] = n
	}
	notify["push"] = s.pushStatus(ctx, org)           // contract 0098 §3
	notify["notices"] = s.noticeStatus(ctx, reg, org) // contract 0066 §4.2
	caps["notify"] = notify
	clients := []any{}
	if s.Auth.Clients != nil {
		for _, c := range s.Auth.Clients() {
			clients = append(clients, map[string]any{"id": c.ID, "label": c.Label, "redirect_uris": c.RedirectURIs, "scopes": c.Scopes, "public": c.Public})
		}
	}
	// contracts 0099 §1, 0100 §8: the sign-in rules in force (a breach list is reported as set, never its path)
	tfRoles := []string{}
	if s.Auth.TwoFactorRoles != nil {
		tfRoles = append(tfRoles, s.Auth.TwoFactorRoles()...)
	}
	breach := map[string]any{"online": false, "list": false}
	if s.Auth.Breach != nil {
		if b := s.Auth.Breach(); b != nil {
			breach = map[string]any{"online": b.Online, "list": b.List != ""}
		}
	}
	caps["auth"] = map[string]any{"issuer": s.Auth.Issuer, "clients": clients, "dev_open": s.Auth.DevOpen, "two_factor": s.Auth.TwoFactorMode(),
		"two_factor_roles": tfRoles, "password_min_length": s.Auth.MinPasswordLength(), "breached_passwords": breach,
		"ip_allowlist": true,                       // contract 0114 §6: the feature, never an organisation's list
		"passkeys":     s.Auth.PasskeysAvailable(), // contract 0127 §8
		// contract 0099 §3: requests arrived with forwarding headers while RANGKA_TRUSTED_PROXIES is empty
		"untrusted_forwarding": s.proxies.untrusted.Load()}
	apps := []any{}
	for _, name := range reg.AppOrder() {
		a := reg.App[name]
		apps = append(apps, map[string]any{"name": a.Name, "kind": a.Kind, "version": a.Version, "models": len(a.Models), "dashboards": len(a.Dashboards)})
	}
	var orgs, members int64
	if res, err := s.DB.Query(ctx, "select (select count(*) from rk_orgs), (select count(*) from rk_members)"); err == nil {
		orgs, members = res.Rows[0][0].(int64), res.Rows[0][1].(int64)
	}
	unsigned, yanked := []string{}, []string{}
	if s.PackageWarnings != nil {
		unsigned, yanked = s.PackageWarnings()
	}
	target := s.DeployTarget
	if target == "" {
		target = "dev"
	}
	return map[string]any{"version": s.Version, "uptime_s": int64(time.Since(s.Started).Seconds()), "site": s.Site, "capabilities": caps,
		"apps": apps, "orgs": orgs, "members": members, "schema_version": "0.4",
		"deploy":     map[string]any{"target": target, "started_at": s.Started.UTC().Format(time.RFC3339)},
		"connectors": s.connectorHealth(ctx),
		// contract 0004 §2, §8: unsigned dev packages and yanked pinned versions, which the Console warns about
		"packages": map[string]any{"unsigned": unsigned, "yanked": yanked}}
}

// observabilityStatus is capabilities.observability (contract 0131 §5): the log level in force, whether GET /metrics
// answers, whether OTLP export is on (never its endpoint or headers), and the organisation's open error groups.
func (s *Server) observabilityStatus(ctx context.Context, reg *meta.Registry, org string) map[string]any {
	level := sysStr(reg, "observability.log_level", "info")
	metricsOn := s.Telemetry != nil && s.MetricsToken != "" && reg.SystemConfig("observability.metrics") != false
	otlp := map[string]any{"enabled": false, "traces": false, "metrics": false}
	if s.Telemetry != nil && s.Telemetry.Exporter != nil {
		otlp["enabled"], otlp["traces"], otlp["metrics"] = true, s.Telemetry.Tracer != nil, s.Telemetry.Exporter.MetricsOn()
	}
	out := map[string]any{"ok": true, "log_level": level, "metrics": metricsOn, "otlp": otlp}
	if org != "" {
		if n, err := errlog.OpenCount(ctx, s.DB, org); err == nil {
			out["errors_open"] = n
		}
	}
	return out
}

// connectorHealth counts connector activity in the last 24 hours from the audit log
// (connector.event, connector.call, connector.error entries with target connector/<name>).
func (s *Server) connectorHealth(ctx context.Context) []any {
	out := []any{}
	for _, name := range InstalledConnectors(s.Engine.Reg()) {
		c := map[string]any{"name": name, "ok": true, "events_24h": int64(0), "calls_24h": int64(0), "errors_24h": int64(0), "last_event_at": nil}
		res, err := s.DB.Query(ctx, `select count(*) filter (where kind = 'connector.event'), count(*) filter (where kind = 'connector.call'),
			count(*) filter (where kind = 'connector.error'), max(at) filter (where kind = 'connector.event')
			from rk_audit where target = $1 and at > now() - interval '24 hours'`, "connector/"+name)
		if err == nil && len(res.Rows) > 0 {
			r := res.Rows[0]
			c["events_24h"], c["calls_24h"], c["errors_24h"] = r[0], r[1], r[2]
			if t, ok := r[3].(time.Time); ok {
				c["last_event_at"] = t.UTC().Format(time.RFC3339)
			}
			c["ok"] = r[2] == int64(0)
		} else if err != nil {
			c["ok"] = false
		}
		out = append(out, c)
	}
	return out
}

// listJobs is the job monitor's list (contract 0131 §2): GET /system/jobs with state, kind, queue, request_id, q
// (a substring of the id, kind or last error), since (RFC 3339), before (the next page's cursor) and limit; facets=1
// adds the counts per state and the kinds and queues for the filters.
func (s *Server) listJobs(w http.ResponseWriter, r *http.Request, c *caller) {
	if s.Queue == nil {
		writeJSON(w, 200, map[string]any{"data": []any{}, "next": nil})
		return
	}
	q := r.URL.Query()
	f := jobs.ListFilter{State: q.Get("state"), Kind: q.Get("kind"), Queue: q.Get("queue"), RequestID: q.Get("request_id"), Query: q.Get("q"),
		Limit: intParam(r, "limit", 50)}
	if v := q.Get("before"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			writeError(w, 400, "bad_filter", "before must be a job id")
			return
		}
		f.Before = n
	}
	if v := q.Get("since"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			writeError(w, 400, "bad_filter", "since must be an RFC 3339 time")
			return
		}
		f.Since = t
	}
	actor := s.jobActor(c)
	list, next, err := s.Queue.List(r.Context(), c.actor.Org, actor, f)
	if errors.Is(err, jobs.ErrBadFilter) {
		writeError(w, 400, "bad_filter", "state must be one of available, running, retryable, completed, discarded, cancelled")
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	out := map[string]any{"data": list, "next": nil}
	if next != 0 {
		out["next"] = next
	}
	if q.Get("facets") == "1" {
		counts, kinds, queues, err := s.Queue.Facets(r.Context(), c.actor.Org, actor)
		if err != nil {
			fail(w, err)
			return
		}
		out["counts"], out["kinds"], out["queues"] = counts, kinds, queues
	}
	writeJSON(w, 200, out)
}

func (s *Server) getJob(w http.ResponseWriter, r *http.Request, c *caller) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	j, err := s.Queue.Get(r.Context(), c.actor.Org, s.jobActor(c), id)
	if err != nil {
		fail(w, err)
		return
	}
	if j == nil {
		writeError(w, 404, "not_found", "job not found")
		return
	}
	writeJSON(w, 200, j)
}

// replayJob enqueues a dead-lettered job again (contract 0002 §A.5): POST /system/jobs/{id}/replay. A connector call
// is rendered again with the org's current keys, so the owner fixes the keys, then replays. Only the owner or a role
// named in config.rk connector_auth replays; the assistant and OIDC helpers never do (a replay can resend a payment).
func (s *Server) replayJob(w http.ResponseWriter, r *http.Request, c *caller) {
	if c.p.Via == "ai" || c.p.Via == "oidc" {
		writeError(w, 403, "ai_forbidden", "Zafdoz dan helper tidak bisa mengulang tugas yang gagal; minta pemilik usaha.")
		return
	}
	if !s.mayManageSecrets(c) {
		writeError(w, 403, "forbidden", "Tugas yang gagal hanya bisa diulang oleh pemilik atau peran yang diberi izin connector_auth")
		return
	}
	if s.Queue == nil {
		writeError(w, 501, "queue_disabled", "the queue is not running on this kernel")
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	ctx := r.Context()
	nid, err := s.Queue.Replay(ctx, c.actor.Org, id)
	switch {
	case errors.Is(err, jobs.ErrNotDead):
		writeError(w, 409, "job_not_dead", "Hanya tugas yang gagal permanen (dead letter) yang bisa diulang")
		return
	case err != nil:
		fail(w, err)
		return
	case nid == 0:
		writeError(w, 404, "not_found", "job not found")
		return
	}
	if err := store.Audit(ctx, s.DB, c.actor.Org, c.actor.ID, "job.replay", "job/"+strconv.FormatInt(id, 10),
		fmt.Sprintf("job %d diulang sebagai job %d", id, nid), map[string]any{"job": id, "replay": nid}); err != nil && s.Log != nil {
		s.Log("audit: %v", err)
	}
	writeJSON(w, 202, map[string]any{"id": nid, "replay_of": id})
}

// jobActor is "" for unscoped callers (every job of the org) and the caller's id for members with a row
// scope, who see only jobs they queued (job args name records of other outlets).
func (s *Server) jobActor(c *caller) string {
	if s.Engine.RowScope(c.actor) == nil {
		return ""
	}
	return c.actor.ID
}

func (s *Server) listAudit(w http.ResponseWriter, r *http.Request, c *caller) {
	q := r.URL.Query()
	// the current org by default; ?org= picks another org the caller belongs to, read with the role held there
	org, as := c.actor.Org, c.actor
	if o := q.Get("org"); o != "" && o != org {
		ms, err := s.memberships(r.Context(), c)
		if err != nil {
			fail(w, err)
			return
		}
		found := false
		for _, m := range ms {
			if m.ID == o {
				found, as.Org, as.Roles = true, o, m.Roles
			}
		}
		if !found {
			fail(w, engine.Denied("org", "read"))
			return
		}
		org = o
	}
	// members with a row scope do not see record entries of the models it narrows (contract 0010 §5)
	list, err := store.ListAudit(r.Context(), s.DB, store.AuditFilter{Orgs: []string{org}, Org: org, Kind: q.Get("kind"), Actor: q.Get("actor"),
		HideRecordsOf: s.Engine.ScopedModels(as), Limit: intParam(r, "limit", 50),
		HideAccess: !containsStr(as.Roles, "owner")}) // who read what is the owner's (contract 0123 §3.1)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"data": list})
}

func containsStr(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// orgUsage counts what an organisation uses (CONTRACTS v0.1 decision 8).
// The caller passes only orgs it is a member of (listOrgs); the counts run with that org's RLS setting.
func (s *Server) orgUsage(ctx context.Context, org string) map[string]any {
	ctx = pg.WithOrg(ctx, org)
	reg := s.Engine.Reg()
	var users, staff, records, outlets, ai int64
	if res, err := s.DB.Query(ctx, "select count(*) from rk_members where org_id = $1", org); err == nil {
		users = res.Rows[0][0].(int64)
	}
	// contract 0074 §5: of them, the members whose role works only from the phone (desk: false)
	if sr := plan.StaffRoles(reg); len(sr) > 0 {
		roles := make([]string, 0, len(sr))
		for r := range sr {
			roles = append(roles, r)
		}
		if res, err := s.DB.Query(ctx, "select count(*) from rk_members where org_id = $1 and role = any($2)", org, pg.Array(roles)); err == nil {
			staff = res.Rows[0][0].(int64)
		}
	}
	for _, m := range reg.InstalledModels() {
		if m.IsVirtual() { // contract 0157: no table, no stored records
			continue
		}
		if n, err := store.Count(ctx, s.DB, org, m.Name); err == nil {
			records += n
			if m.Name == "outlet" {
				outlets = n
			}
		}
	}
	if res, err := s.DB.Query(ctx, `select count(*) from rk_changesets where org_id = $1 and author->>'kind' = 'ai' and created_at >= date_trunc('month', now())`, org); err == nil {
		ai = res.Rows[0][0].(int64)
	}
	return map[string]any{"users": users, "staff": staff, "outlets": outlets, "records": records, "storage_mb": 0, "ai_credits_month": ai}
}

func (s *Server) listOrgs(w http.ResponseWriter, r *http.Request, c *caller) {
	orgs, err := s.memberships(r.Context(), c)
	if err != nil {
		fail(w, err)
		return
	}
	plan, _ := s.Engine.Reg().SiteConfig("plan").(string)
	out := []any{}
	for _, m := range orgs {
		role := ""
		if len(m.Roles) > 0 {
			role = m.Roles[0]
		}
		out = append(out, map[string]any{"id": m.ID, "name": m.Name, "code": m.Code, "plan": plan, "usage": s.orgUsage(r.Context(), m.ID), "role": role, "current": m.ID == c.actor.Org,
			"last_activity_at": s.lastActivity(r.Context(), m.ID)})
	}
	writeJSON(w, 200, map[string]any{"data": out})
}

// lastActivity is the newest rk_members.last_active_at in org as RFC 3339 UTC, or nil (contract 0055 §3).
func (s *Server) lastActivity(ctx context.Context, org string) any {
	res, err := s.DB.Query(ctx, "select max(last_active_at) from rk_members where org_id = $1", org)
	if err != nil || len(res.Rows) == 0 {
		return nil
	}
	if t, ok := res.Rows[0][0].(time.Time); ok {
		return t.UTC().Format(time.RFC3339)
	}
	return nil
}

func (s *Server) listMembers(w http.ResponseWriter, r *http.Request, c *caller) {
	orgs, err := s.memberships(r.Context(), c)
	if err != nil {
		fail(w, err)
		return
	}
	member := false
	for _, m := range orgs {
		member = member || m.ID == r.PathValue("id")
	}
	if !member {
		fail(w, engine.Denied("org", "read"))
		return
	}
	res, err := s.DB.Query(r.Context(), `select u.id, u.email, u.full_name, m.role, coalesce(m.record, ''),
		greatest(m.last_active_at, (select max(created_at) from rk_sessions x where x.user_id = u.id and not x.system), (select max(last_used_at) from rk_tokens t where t.user_id = u.id))
		from rk_members m join rk_users u on u.id = m.user_id where m.org_id = $1 and not u.service order by u.email`, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	tf, locked, err := s.memberSecurity(r.Context(), res.Rows)
	if err != nil {
		fail(w, err)
		return
	}
	open, err := s.openSessions(r.Context(), res.Rows)
	if err != nil {
		fail(w, err)
		return
	}
	out := []any{}
	for _, row := range res.Rows {
		var seen any
		if t, ok := row[5].(time.Time); ok {
			seen = t.UTC().Format(time.RFC3339)
		}
		out = append(out, map[string]any{"id": row[0], "email": row[1], "name": row[2], "roles": []any{row[3]}, "two_factor": tf[row[0].(int64)],
			"locked": locked[row[1].(string)], "status": "active", "last_seen_at": seen, "record": row[4], "sessions": open[row[0].(int64)]})
	}
	writeJSON(w, 200, map[string]any{"data": out})
}

// openSessions counts the full sessions open now of member rows whose first column is the user id (contract 0114 §3).
func (s *Server) openSessions(ctx context.Context, rows [][]any) (map[int64]int, error) {
	ids := make([]int64, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r[0].(int64))
	}
	return s.Auth.OpenSessionCounts(ctx, ids)
}

// memberSecurity reads, for member rows whose first column is the user id and second the email, which accounts have
// two-factor on (contract 0100 §8; a passkey counts, 0127 §8) and which are locked now (contract 0099 §3).
func (s *Server) memberSecurity(ctx context.Context, rows [][]any) (map[int64]bool, map[string]bool, error) {
	ids, emails := []int64{}, []string{}
	for _, r := range rows {
		ids = append(ids, r[0].(int64))
		emails = append(emails, r[1].(string))
	}
	tf, err := auth.EnabledUsers(ctx, s.DB, ids)
	if err != nil {
		return nil, nil, err
	}
	// a passkey is a second factor too while passkeys are available (contract 0127 §8)
	if s.Auth.PasskeysAvailable() {
		pk, err := auth.PasskeyUsers(ctx, s.DB, ids)
		if err != nil {
			return nil, nil, err
		}
		for id := range pk {
			tf[id] = true
		}
	}
	locked, err := auth.LockedEmails(ctx, s.DB, emails, s.Auth.Clock())
	return tf, locked, err
}
