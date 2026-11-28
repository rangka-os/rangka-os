package server

import (
	"context"
	"errors"
	"fmt"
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
	res, err := s.DB.Query(ctx, `select d.webhook_id, d.body, d.status, d.attempts, d.test, w.id is not null as has_webhook, w.source, w.name, w.label,
		w.url, w.enabled, w.rate_per_minute, w.secret_ct, w.secret_nonce, w.secret_dek, w.secret_version, w.prev_ct, w.prev_nonce, w.prev_dek,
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
	if wait, ok, err := s.webhookSlot(ctx, org, whID, rate, now); err != nil {
		return nil, err
	} else if !ok { // over the rate: wait for the next minute, not counted as an attempt (§8)
		return nil, &jobs.RetryAfter{Err: fmt.Errorf("webhook %s: rate limit of %d per minute", whID, rate), After: wait}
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

// webhookSlot takes one attempt of the subscription's minute (§8); when the minute is full it says how long until
// the next one.
func (s *Server) webhookSlot(ctx context.Context, org, webhook string, rate int, now time.Time) (time.Duration, bool, error) {
	minute := now.UTC().Truncate(time.Minute)
	res, err := s.DB.Query(ctx, `insert into rk_webhook_rate (org_id, webhook_id, minute, n) values ($1, $2, $3, 1)
		on conflict (org_id, webhook_id, minute) do update set n = rk_webhook_rate.n + 1 where rk_webhook_rate.n < $4 returning n`,
		org, webhook, minute, rate)
	if err != nil {
		return 0, false, err
	}
	if len(res.Rows) > 0 {
		return 0, true, nil
	}
	return minute.Add(time.Minute).Sub(now) + time.Second, false, nil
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
		Data: map[string]any{"webhook": webhook, "failures": n}}
	if err := s.Engine.KernelNotice(ctx, org, ev); err != nil {
		s.Cfg.Logf("webhooks: notice for %s: %v", webhook, err) // the disable stands; the audit entry records it
	}
	return nil
}

// pruneWebhookLog removes deliveries past the retention (§10) and old rate rows.
func (s *Server) pruneWebhookLog(ctx context.Context) {
	now := s.Engine.Now()
	if _, err := s.DB.Exec(ctx, "delete from rk_webhook_deliveries where created_at < $1 and status not in ('pending', 'retrying')", now.Add(-webhooks.Retention)); err != nil {
		s.Cfg.Logf("webhooks: prune: %v", err)
	}
	if _, err := s.DB.Exec(ctx, "delete from rk_webhook_rate where minute < $1", now.Add(-time.Hour)); err != nil {
		s.Cfg.Logf("webhooks: prune rate: %v", err)
	}
}
