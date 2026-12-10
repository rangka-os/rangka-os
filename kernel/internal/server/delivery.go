package server

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/jobs"
	"github.com/rangka-os/rangka-os/kernel/internal/locale"
	"github.com/rangka-os/rangka-os/kernel/internal/mail"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// deliveryKeep is how long a schedule's sends are kept (contract 0121 §3).
const deliveryKeep = 30 * 24 * time.Hour

// runDeliveryJob runs one delivery (contract 0121 §6): for each recipient without an outcome for this slot yet, it
// resolves their membership now, renders the source as them and sends it by e-mail, WhatsApp or SMS, and claims the
// outcome in rk_delivery_sends. A transient failure (SMTP unavailable, a database error) leaves that recipient
// unclaimed and fails the job, so the queue's retry sends only to them; on the last attempt they are claimed failed.
func (s *Server) runDeliveryJob(ctx context.Context, j *jobs.Job) (any, error) {
	org := j.Org
	ctx = pg.WithOrg(ctx, org)
	id := meta.Str(j.Args, "schedule")
	slot, err := time.Parse(time.RFC3339, meta.Str(j.Args, "slot"))
	if err != nil {
		return nil, &jobs.Permanent{Err: fmt.Errorf("delivery: bad slot %q", meta.Str(j.Args, "slot"))}
	}
	sch, err := store.GetSchedule(ctx, s.DB, org, id)
	if errors.Is(err, store.ErrNotFound) {
		return map[string]any{"schedule": id, "gone": true}, nil
	}
	if err != nil {
		return nil, err
	}
	if !sch.Enabled && meta.Str(j.Args, "by") == "" { // paused after the tick enqueued it; a send-now still goes
		return map[string]any{"schedule": id, "paused": true}, nil
	}
	if err := store.PruneSends(ctx, s.DB, org, id, slot.Add(-deliveryKeep)); err != nil {
		return nil, err
	}
	done, err := store.RunSends(ctx, s.DB, org, id, slot)
	if err != nil {
		return nil, err
	}
	src := engine.SourceOf(sch)
	last := j.Attempt >= j.MaxAttempts
	var pending []error
	for _, to := range sch.Recipients {
		if _, ok := done[to]; ok {
			continue
		}
		send, err := s.deliverOne(ctx, sch, src, slot, to)
		if err != nil {
			var fatal *deliveryFatal
			if errors.As(err, &fatal) {
				return nil, fatal.err // a misconfigured channel fails the run (§6)
			}
			if !last && !mail.Permanent(err) {
				pending = append(pending, fmt.Errorf("%s: %w", to, err))
				continue
			}
			send = store.Send{State: "failed", Reason: shortReason(err)}
		}
		send.Recipient, send.At = to, s.Engine.Now()
		if _, err := store.ClaimSend(ctx, s.DB, org, id, slot, send); err != nil {
			return nil, err
		}
		if send.State == "failed" {
			s.Cfg.Logf("delivery %s: %s: %s", id, to, send.Reason)
		}
	}
	res, err := s.finishScheduleRun(ctx, sch, slot, len(pending) == 0)
	if err != nil {
		return nil, err
	}
	if len(pending) > 0 {
		return nil, errors.Join(pending...)
	}
	return res, nil
}

// deliveryFatal is an error that fails the whole run, not one recipient.
type deliveryFatal struct{ err error }

func (f *deliveryFatal) Error() string { return f.err.Error() }

func shortReason(err error) string {
	r := err.Error()
	if len(r) > 300 {
		r = r[:300]
	}
	return r
}

// deliverOne renders and sends sch to one recipient as that recipient; the outcome is a send to claim (skipped with
// its reason, or sent), or an error for a failure.
func (s *Server) deliverOne(ctx context.Context, sch store.Schedule, src engine.ScheduleSource, slot time.Time, to string) (store.Send, error) {
	org := pg.OrgFrom(ctx)
	a, ok, err := s.Engine.MemberActor(ctx, org, to)
	if err != nil {
		return store.Send{}, err
	}
	if !ok {
		return store.Send{State: "skipped", Reason: engine.SkipNotMember}, nil
	}
	if why := s.Engine.SourceSkip(ctx, a, src, sch.Format); why != "" {
		return store.Send{State: "skipped", Reason: why}, nil
	}
	phone := ""
	if sch.Channel == "whatsapp" || sch.Channel == "sms" { // contract 0121 §3, 0136 §4: the member record's phone
		if phone = s.Engine.MemberPhone(ctx, a); phone == "" {
			return store.Send{State: "skipped", Reason: engine.SkipNoPhone}, nil
		}
	}
	// the recipient's language and zone (contract 0125); the copy is an access.export of theirs (contract 0123)
	l := s.Engine.MemberLocale(ctx, org, to)
	content, err := s.API.RenderDelivery(ctx, a, l, sch.Name, src, sch.Format, slot, map[string]any{"via": "delivery", "delivery": "send",
		"schedule": sch.ID, "channel": sch.Channel})
	if err != nil {
		var se *engine.StatusError
		var pe *engine.PermissionError
		switch {
		case errors.As(err, &pe), errors.As(err, &se) && (se.Status == 403 || se.Status == 409):
			return store.Send{State: "skipped", Reason: engine.SkipCannotOpen}, nil
		case errors.As(err, &se) && se.Status == 404:
			return store.Send{State: "skipped", Reason: engine.SkipSourceGone}, nil
		case errors.As(err, &se) && se.Status == 422: // a report's parameters no longer fit it: retrying will not help
			return store.Send{State: "failed", Reason: se.Msg}, nil
		}
		return store.Send{}, err
	}
	if sch.Channel == "whatsapp" || sch.Channel == "sms" {
		job, queued, err := s.Engine.QueueDeliveryText(ctx, sch.Channel, org, phone, content.Text, sch.ID,
			engine.DeliveryMessageRef(org, sch.ID, sch.Channel, slot, phone))
		if err != nil {
			return store.Send{}, &deliveryFatal{err}
		}
		if !queued {
			s.Cfg.Logf("delivery[%s/log] %s %s: %s", sch.Channel, sch.ID, phone, content.Text)
			return store.Send{State: "sent", Reason: "log"}, nil
		}
		return store.Send{State: "sent", Job: &job}, nil
	}
	cfg := meta.AsMap(s.Engine.Reg().SystemConfig("notify.email"))
	body := content.Text + "\n\n" + locale.T(l.Language(), "Kamu menerima ini karena terdaftar di kiriman terjadwal \"{name}\". Berhenti menerima: {link}",
		map[string]string{"name": sch.Name, "link": s.Engine.Notices.BaseURL + "/app/#/kiriman"})
	if d, why := mail.NotifyDriver(cfg); d != "smtp" {
		s.Cfg.Logf("delivery[email/log] %s %s: %s (%s)", sch.ID, a.ID, content.Subject, why)
		return store.Send{State: "sent", Reason: joinReason("log", content.Note)}, nil
	}
	var files []mail.Attachment
	if f := content.File; f != nil {
		files = []mail.Attachment{{Filename: f.Name, ContentType: f.ContentType, Data: f.Data}}
	}
	if err := s.sendNotifyEmail(ctx, cfg, a.ID, content.Subject, body, files); err != nil {
		return store.Send{}, err
	}
	return store.Send{State: "sent", Reason: content.Note}, nil
}

func joinReason(a, b string) string {
	if b == "" {
		return a
	}
	return a + "," + b
}

// finishScheduleRun records the run's counts on the schedule and, once every recipient has an outcome (audit), writes
// the audit entry delivery.run with every skip.
func (s *Server) finishScheduleRun(ctx context.Context, sch store.Schedule, slot time.Time, audit bool) (map[string]any, error) {
	org := pg.OrgFrom(ctx)
	sends, err := store.RunSends(ctx, s.DB, org, sch.ID, slot)
	if err != nil {
		return nil, err
	}
	counts := map[string]int{"sent": 0, "skipped": 0, "failed": 0}
	var skips []map[string]any
	for _, r := range sch.Recipients {
		x, ok := sends[r]
		if !ok {
			continue
		}
		counts[x.State]++
		if x.State != "sent" {
			skips = append(skips, map[string]any{"recipient": r, "state": x.State, "reason": x.Reason})
		}
	}
	result := map[string]any{"slot": slot.UTC().Format(time.RFC3339), "sent": counts["sent"], "skipped": counts["skipped"], "failed": counts["failed"]}
	if err := store.FinishScheduleRun(ctx, s.DB, org, sch.ID, s.Engine.Now(), result); err != nil {
		return nil, err
	}
	if !audit {
		return result, nil
	}
	data := map[string]any{"slot": result["slot"], "channel": sch.Channel, "format": sch.Format, "sent": counts["sent"],
		"skipped": counts["skipped"], "failed": counts["failed"], "skips": skips}
	summary := fmt.Sprintf("%q: %d sent, %d skipped, %d failed", sch.Name, counts["sent"], counts["skipped"], counts["failed"])
	if err := store.Audit(ctx, s.DB, org, "system", "delivery.run", "delivery/"+sch.ID, summary, data); err != nil {
		s.Cfg.Logf("delivery: audit: %v", err)
	}
	if counts["failed"] > 0 {
		s.Cfg.Logf("delivery %s: %s", sch.ID, strings.TrimSpace(summary))
	}
	return result, nil
}
