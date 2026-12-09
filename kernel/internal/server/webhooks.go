package server

import (
	"context"
	"errors"
	"fmt"
	"github.com/rangka-os/rangka-os/kernel/internal/locale"
	"net/http"
	"strconv"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/connectors"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/jobs"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/webhooks"
	mrand "math/rand/v2"
)

// The "webhook" job (contract 0092 §7, §8, §10): one attempt of one delivery. The job decides its own retries
// (jobs.RetryAfter with the contract's waits) and ends completed whatever the delivery's outcome; the delivery row is
// the record of what happened.

// WebhookPolicy are the numbers of §7 and §8; tests shorten them.
type WebhookPolicy struct {
	Attempts     int
	DisableAfter int
	Backoff      func(attempt int) time.Duration
	// HTTP is the base client (tests: the receiver's TLS); nil = the default transport. Its transport dials
	// through the owner egress policy (§7).
	HTTP *http.Client
}

func defaultWebhookPolicy() WebhookPolicy {
	return WebhookPolicy{Attempts: webhooks.Attempts, DisableAfter: webhooks.DisableAfter, Backoff: webhooks.Backoff}
}

// SetWebhookEgress replaces the egress policy outbound webhooks dial through (tests: a resolver stub, an allow-list).
func (s *Server) SetWebhookEgress(e connectors.Egress) { s.webhookClients = e.ForOwner() }

func refusedByEgress(err error) bool { return errors.Is(err, connectors.ErrEgressRefused) }

// webhookSecrets opens the subscription's secrets, newest first: the current one and, until prev_until, the
// replaced one (§3).
func (s *Server) webhookSecrets(ctx context.Context, org, id string, r map[string]any) ([]string, error) {
	var out []string
	if ct, ok := r["secret_ct"].([]byte); ok {
		v, err := s.API.Secrets.Open(ctx, s.DB, org, str(r["secret_dek"]), ct, r["secret_nonce"].([]byte), webhookAAD(org, id, toInt(r["secret_version"])))
		if err != nil {
			return nil, err
		}
		out = append(out, string(v))
	}
	if ct, ok := r["prev_ct"].([]byte); ok {
		if until, ok := r["prev_until"].(time.Time); ok && until.After(s.Engine.Now()) {
			if v, err := s.API.Secrets.Open(ctx, s.DB, org, str(r["prev_dek"]), ct, r["prev_nonce"].([]byte), webhookAAD(org, id, toInt(r["prev_version"]))); err == nil {
				out = append(out, string(v))
			}
		}
	}
	return out, nil
}

func webhookAAD(org, id string, version int) string {
	return "rk_webhooks|" + org + "|" + id + "|" + strconv.Itoa(version)
}

func toInt(v any) int {
	switch n := v.(type) {
	case int64:
		return int(n)
	case int32:
		return int(n)
	case int:
		return n
	case float64:
		return int(n)
	}
	return 0
}

func str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// finishDelivery sets a delivery's final state.
func (s *Server) finishDelivery(ctx context.Context, org, id, status, why string) error {
	_, err := s.DB.Exec(ctx, `update rk_webhook_deliveries set status = $3, last_error = case when $4 = '' then last_error else $4 end,
		finished_at = $5, next_at = null where org_id = $1 and id = $2`, org, id, status, why, s.Engine.Now())
	return err
}

func (s *Server) runWebhookJob(ctx context.Context, j *jobs.Job) (any, error) {
	org, id := j.Org, str(j.Args["delivery"])
	res, err := s.DB.Query(ctx, `select d.webhook_id, d.body, d.status, d.attempts, d.test, d.decl_hash as d_decl, d.created_at, w.decl_hash as w_decl,
		w.id is not null as has_webhook, w.source, w.name, w.label, w.url, w.enabled, w.rate_per_minute, w.secret_ct, w.secret_nonce, w.secret_dek, w.secret_version, w.prev_ct, w.prev_nonce, w.prev_dek,
		w.prev_version, w.prev_until from rk_webhook_deliveries d left join rk_webhooks w on w.org_id = d.org_id and w.id = d.webhook_id
		where d.org_id = $1 and d.id = $2`, org, id)
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		return map[string]any{"status": "gone"}, nil // the subscription and its log were deleted
	}
	r := res.Maps()[0]
	switch st := str(r["status"]); st {
	case "pending", "retrying":
	default:
		return map[string]any{"status": st}, nil // a stale job: the delivery already ended
	}
	whID, test := str(r["webhook_id"]), r["test"] == true
	if r["has_webhook"] != true || (r["enabled"] != true && !test) || r["secret_ct"] == nil {
		return map[string]any{"status": "skipped"}, s.finishDelivery(ctx, org, id, "skipped", "webhook dimatikan, dihapus, atau belum punya rahasia")
	}
	target, rate, label := str(r["url"]), toInt(r["rate_per_minute"]), str(r["label"])
	if str(r["source"]) == "site" {
		d := engine.SiteWebhook(s.Engine.Reg(), str(r["name"]))
		if d == nil {
			return map[string]any{"status": "skipped"}, s.finishDelivery(ctx, org, id, "skipped", "deklarasi webhook sudah tidak ada di system.rk")
		}
		// the declaration must be the one this org's owner activated, and the one the delivery was made under (§1)
		if h := engine.DeclarationHash(d); h != str(r["w_decl"]) || h != str(r["d_decl"]) {
			s.checkDeclaredWebhooks(ctx, org)
			return map[string]any{"status": "skipped"}, s.finishDelivery(ctx, org, id, "skipped", "deklarasi webhook di system.rk berubah; pemilik perlu mengonfirmasi ulang")
		}
		target, rate, label = meta.Str(d, "url"), webhooks.DefaultRate, meta.Str(d, "label")
		if n := toInt(d["rate_per_minute"]); n > 0 {
			rate = n
		}
		if label == "" {
			label = str(r["name"])
		}
	}
	if sb, err := store.IsSandbox(ctx, s.DB, org); err != nil {
		return nil, err
	} else if sb { // the ruang coba sends nothing (contract 0052 §2)
		return map[string]any{"status": "simulated"}, s.finishDelivery(ctx, org, id, "simulated", "ruang coba: tidak dikirim")
	}
	now := s.Engine.Now()
	created, _ := r["created_at"].(time.Time)
	if df, done, err := s.webhookWait(ctx, org, whID, id, label, rate, created); err != nil || df != nil || done {
		if done {
			return map[string]any{"status": "skipped"}, err
		}
		return nil, errOr(err, df) // over the rate: waits without counting as an attempt (§8)
	}
	secrets, err := s.webhookSecrets(ctx, org, whID, r)
	if err != nil || len(secrets) == 0 {
		return map[string]any{"status": "failed"}, s.finishDelivery(ctx, org, id, "failed", "rahasia webhook tidak bisa dibuka (kunci induk berubah?)")
	}
	pol := s.webhookPolicy
	client := s.webhookClients.Client(pol.HTTP, webhooks.Timeout)
	// the signature's timestamp is the wall clock: the receiver compares it with its own (§3)
	a := webhooks.Send(ctx, client, target, id, time.Now(), []byte(str(r["body"])), secrets, nil, refusedByEgress)
	n := toInt(r["attempts"]) + 1
	entry := map[string]any{"at": now.UTC().Format(time.RFC3339), "code": a.Code, "ms": a.Ms, "error": a.Error}
	var code any
	if a.Code != 0 {
		code = a.Code
	}
	status, final := "retrying", false
	switch {
	case a.OK():
		status, final = "delivered", true
	case a.Refused || test || n >= pol.Attempts:
		status, final = "failed", true
	}
	entry["status"] = status
	var next any
	var wait time.Duration
	if !final {
		wait = pol.Backoff(n)
		next = now.Add(wait)
	}
	var finished any
	if final {
		finished = now
	}
	if _, err := s.DB.Exec(ctx, `update rk_webhook_deliveries set status = $3, attempts = $4,
		attempt_log = (select coalesce(jsonb_agg(e order by i), '[]') from (select e, i from jsonb_array_elements(attempt_log || $5::jsonb) with ordinality as x(e, i)
			order by i desc limit 20) t),
		last_code = $6, last_error = $7, last_response = $8, next_at = $9, finished_at = $10 where org_id = $1 and id = $2`,
		org, id, status, n, pg.JSON{V: []any{entry}}, code, a.Error, a.Body, next, finished); err != nil {
		return nil, err
	}
	if final {
		s.Engine.Log("webhooks: delivery %s %s after %d attempt(s)", id, status, n)
	}
	if !test {
		if err := s.webhookOutcome(ctx, org, whID, label, status); err != nil {
			return nil, err
		}
	}
	if final {
		s.pruneWebhookLog(ctx)
		return map[string]any{"status": status, "attempts": n, "code": code}, nil
	}
	return nil, &jobs.RetryAfter{Err: fmt.Errorf("webhook %s attempt %d: %s", id, n, a.Error), After: wait}
}

func errOr(err error, df *jobs.Defer) error {
	if err != nil {
		return err
	}
	return df
}

// The org-wide and backlog limits of §8.
const (
	webhookOrgRate    = 1200  // attempts per org and minute, over every subscription: one org's backlog cannot hold the queue
	webhookBacklogCap = 10000 // open deliveries per subscription before it is paused
)

// webhookWait applies §8 before an attempt: the org's minute, then the subscription's. When either is full the job
// is deferred (jobs.Defer, never an attempt) to the minute this delivery's place in the backlog can expect, with
// jitter, so a backlog does not wake every minute at once. A backlog past webhookBacklogCap pauses the subscription
// (disabled_reason backlog, audit, owner notice); done then reports the delivery skipped.
func (s *Server) webhookWait(ctx context.Context, org, webhook, id, label string, rate int, created time.Time) (*jobs.Defer, bool, error) {
	now := time.Now() // the rate is real time, whatever the business clock says
	if rate <= 0 {
		rate = webhooks.DefaultRate
	}
	okOrg, err := s.webhookSlot(ctx, org, "*", webhookOrgRate, now)
	if err != nil {
		return nil, false, err
	}
	okSub := false
	if okOrg {
		if okSub, err = s.webhookSlot(ctx, org, webhook, rate, now); err != nil {
			return nil, false, err
		}
	}
	if okOrg && okSub {
		return nil, false, nil
	}
	res, err := s.DB.Query(ctx, `select count(*) from (select 1 from rk_webhook_deliveries where org_id = $1 and webhook_id = $2
		and status in ('pending', 'retrying') and created_at < $3 limit $4) x`, org, webhook, created, webhookBacklogCap+1)
	if err != nil {
		return nil, false, err
	}
	ahead := int(toInt(res.Rows[0][0]))
	if ahead >= webhookBacklogCap {
		return nil, true, s.pauseForBacklog(ctx, org, webhook, id, label)
	}
	perMin := rate
	if !okOrg {
		perMin = webhookOrgRate
	}
	next := now.Truncate(time.Minute).Add(time.Minute)
	wait := next.Sub(now) + time.Duration(ahead/perMin)*time.Minute + time.Duration(mrand.Int64N(int64(30*time.Second)))
	return &jobs.Defer{After: wait, Reason: fmt.Sprintf("webhook %s: rate limit", webhook)}, false, nil
}

// pauseForBacklog disables a subscription whose backlog passed the cap and tells the owner once (§8).
func (s *Server) pauseForBacklog(ctx context.Context, org, webhook, id, label string) error {
	if err := s.finishDelivery(ctx, org, id, "skipped", "antrean webhook terlalu panjang; webhook dijeda"); err != nil {
		return err
	}
	res, err := s.DB.Query(ctx, `update rk_webhooks set enabled = false, disabled_reason = 'backlog', updated_at = $3
		where org_id = $1 and id = $2 and enabled returning id`, org, webhook, s.Engine.Now())
	if err != nil || len(res.Rows) == 0 {
		return err
	}
	msg := fmt.Sprintf("Lebih dari %d pengiriman menunggu. Webhook dijeda; naikkan batas per menit atau periksa penerima, lalu nyalakan lagi dan kirim ulang yang dilewati.", webhookBacklogCap)
	if err := store.Audit(ctx, s.DB, org, "system", "webhook.disabled", "webhook/"+webhook, "webhook "+label+" dijeda: "+msg, map[string]any{"reason": "backlog"}); err != nil {
		return err
	}
	ev := engine.NoticeEvent{ID: "kernel.webhook.disabled:" + webhook + ":backlog:" + s.Engine.Now().UTC().Format("20060102T150405"), Kind: "kernel.webhook.disabled",
		Severity: "high", To: engine.NoticeTo{Owner: true}, Title: "Webhook " + label + " dijeda", Text: msg, Link: "/console/#/webhooks/" + webhook,
		Data: map[string]any{"webhook": webhook, "reason": "backlog"},
		Local: func(l locale.Locale) (string, string) { // contract 0125 §3
			a := map[string]string{"label": label, "n": strconv.Itoa(webhookBacklogCap)}
			return locale.T(l.Language(), "Webhook {label} dijeda", a), locale.T(l.Language(), "Lebih dari {n} pengiriman menunggu. Webhook dijeda; naikkan batas per menit atau periksa penerima, lalu nyalakan lagi dan kirim ulang yang dilewati.", a)
		}}
	if err := s.Engine.KernelNotice(ctx, org, ev); err != nil {
		s.Cfg.Logf("webhooks: notice for %s: %v", webhook, err)
	}
	return nil
}

// checkDeclaredWebhooks tells the owner of every org (or only org, when given) whose activated declared subscription
// no longer matches system.rk (§1): once per changed declaration (decl_notified), with an audit entry and the notice
// kernel.webhook.declaration_changed. The subscription already sends nothing until the owner confirms.
func (s *Server) checkDeclaredWebhooks(ctx context.Context, org string) {
	ctx = pg.WithOrg(ctx, "")
	res, err := s.DB.Query(ctx, `select org_id, id, name, decl_hash, decl_notified from rk_webhooks
		where source = 'site' and secret_ct is not null and ($1 = '' or org_id = $1)`, org)
	if err != nil {
		s.Cfg.Logf("webhooks: declared check: %v", err)
		return
	}
	reg := s.Engine.Reg()
	for _, r := range res.Rows {
		o, id, name, activated, told := str(r[0]), str(r[1]), str(r[2]), str(r[3]), str(r[4])
		d := engine.SiteWebhook(reg, name)
		cur := engine.DeclarationHash(d)
		if cur == activated || cur == told || (cur == "" && told == "removed") {
			continue
		}
		mark := cur
		if cur == "" {
			mark = "removed"
		}
		up, err := s.DB.Query(ctx, "update rk_webhooks set decl_notified = $3 where org_id = $1 and id = $2 and decl_notified <> $3 returning id", o, id, mark)
		if err != nil || len(up.Rows) == 0 {
			continue
		}
		label := name
		if d != nil && meta.Str(d, "label") != "" {
			label = meta.Str(d, "label")
		}
		text := "Deklarasinya di system.rk berubah, jadi webhook ini berhenti mengirim. Periksa pengaturannya di Console, lalu konfirmasi ulang."
		if d == nil {
			text = "Deklarasinya dihapus dari system.rk, jadi webhook ini berhenti mengirim."
		}
		if err := store.Audit(ctx, s.DB, o, "system", "webhook.declaration_changed", "webhook/"+id, "webhook "+label+": "+text, nil); err != nil {
			s.Cfg.Logf("webhooks: audit: %v", err)
		}
		ev := engine.NoticeEvent{ID: "kernel.webhook.declaration_changed:" + id + ":" + mark[:min(len(mark), 16)], Kind: "kernel.webhook.declaration_changed",
			Severity: "high", To: engine.NoticeTo{Owner: true}, Title: "Webhook " + label + " perlu dikonfirmasi ulang", Text: text,
			Link: "/console/#/webhooks/" + id, Data: map[string]any{"webhook": id},
			Local: func(l locale.Locale) (string, string) {
				return locale.T(l.Language(), "Webhook {label} perlu dikonfirmasi ulang", map[string]string{"label": label}), text
			}}
		if err := s.Engine.KernelNotice(ctx, o, ev); err != nil {
			s.Cfg.Logf("webhooks: notice for %s: %v", id, err)
		}
	}
}

// webhookSlot takes one attempt of the subscription's (or, as "*", the org's) minute (§8).
func (s *Server) webhookSlot(ctx context.Context, org, webhook string, rate int, now time.Time) (bool, error) {
	minute := now.UTC().Truncate(time.Minute)
	res, err := s.DB.Query(ctx, `insert into rk_webhook_rate (org_id, webhook_id, minute, n) values ($1, $2, $3, 1)
		on conflict (org_id, webhook_id, minute) do update set n = rk_webhook_rate.n + 1 where rk_webhook_rate.n < $4 returning n`,
		org, webhook, minute, rate)
	if err != nil {
		return false, err
	}
	return len(res.Rows) > 0, nil
}

// webhookOutcome keeps the consecutive failures of a subscription (§8): a delivered resets, a failed adds one, and at
// DisableAfter the subscription is disabled, audited, and the owner gets kernel.webhook.disabled.
func (s *Server) webhookOutcome(ctx context.Context, org, webhook, label, status string) error {
	switch status {
	case "delivered":
		_, err := s.DB.Exec(ctx, "update rk_webhooks set consecutive_failures = 0 where org_id = $1 and id = $2 and consecutive_failures <> 0", org, webhook)
		return err
	case "failed":
	default:
		return nil
	}
	res, err := s.DB.Query(ctx, `update rk_webhooks set consecutive_failures = consecutive_failures + 1,
		enabled = case when consecutive_failures + 1 >= $3 then false else enabled end,
		disabled_reason = case when enabled and consecutive_failures + 1 >= $3 then 'failures' else disabled_reason end
		where org_id = $1 and id = $2 returning consecutive_failures, enabled, disabled_reason`, org, webhook, s.webhookPolicy.DisableAfter)
	if err != nil || len(res.Rows) == 0 {
		return err
	}
	n, enabled, reason := toInt(res.Rows[0][0]), res.Rows[0][1] == true, str(res.Rows[0][2])
	if enabled || reason != "failures" || n != s.webhookPolicy.DisableAfter {
		return nil // still on, or already disabled before this failure
	}
	msg := fmt.Sprintf("%d pengiriman berturut-turut gagal. Periksa alamat penerima lalu nyalakan lagi.", n)
	if err := store.Audit(ctx, s.DB, org, "system", "webhook.disabled", "webhook/"+webhook, "webhook "+label+" dimatikan: "+msg,
		map[string]any{"reason": "failures", "failures": n}); err != nil {
		return err
	}
	ev := engine.NoticeEvent{ID: "kernel.webhook.disabled:" + webhook + ":" + s.Engine.Now().UTC().Format("20060102T150405"), Kind: "kernel.webhook.disabled",
		Severity: "high", To: engine.NoticeTo{Owner: true}, Title: "Webhook " + label + " dimatikan", Text: msg, Link: "/console/#/webhooks/" + webhook,
		Data: map[string]any{"webhook": webhook, "failures": n},
		Local: func(l locale.Locale) (string, string) {
			a := map[string]string{"label": label, "n": strconv.Itoa(n)}
			return locale.T(l.Language(), "Webhook {label} dimatikan", a), locale.T(l.Language(), "{n} pengiriman berturut-turut gagal. Periksa alamat penerima lalu nyalakan lagi.", a)
		}}
	if err := s.Engine.KernelNotice(ctx, org, ev); err != nil {
		s.Cfg.Logf("webhooks: notice for %s: %v", webhook, err) // the disable stands; the audit entry records it
	}
	return nil
}

// pruneWebhookLog removes deliveries past the retention (§10) and old rate rows.
func (s *Server) pruneWebhookLog(ctx context.Context) {
	now := s.Engine.Now()
	if _, err := s.DB.Exec(ctx, "delete from rk_webhook_deliveries where created_at < $1", now.Add(-webhooks.Retention)); err != nil {
		s.Cfg.Logf("webhooks: prune: %v", err)
	}
	if _, err := s.DB.Exec(ctx, "delete from rk_webhook_rate where minute < $1", now.Add(-time.Hour)); err != nil {
		s.Cfg.Logf("webhooks: prune rate: %v", err)
	}
}
