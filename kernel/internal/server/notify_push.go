package server

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/connectors"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/jobs"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/push"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// pushParallel is how many of one member's devices are sent to at once.
const pushParallel = 4

// newPush builds the push service from the operator's environment (contract 0098 §1): Web Push endpoints dial
// through the strict egress policy (client-supplied URLs), FCM through the platform's. A bad or missing value leaves
// that transport off and is logged; the kernel starts either way.
func newPush(cfg Config, reg *meta.Registry, egress connectors.Egress) *push.Service {
	pc, err := push.FromEnv(os.Getenv, nil)
	ps := push.New(pc)
	if err != nil {
		ps = push.New(push.Config{})
		ps.WebPushErr = err.Error()
	}
	strict := egress.Strict()
	ps.PushHTTP = strict.Guard(&http.Client{Timeout: 30 * time.Second, CheckRedirect: push.NoRedirect})
	ps.Allowed = strict.Allowed
	ps.FCMHTTP = egress.Guard(&http.Client{Timeout: 30 * time.Second})
	ps.Now = cfg.Now
	for _, why := range []string{ps.WebPushErr, ps.FCMErr} {
		if why != "" {
			cfg.Logf("push: %s; that transport stays off", why)
		}
	}
	if ps.Configured() {
		cfg.Logf("push: web push %v, fcm %v", ps.WebPush(), ps.FCM())
	}
	if c := meta.AsMap(reg.SystemConfig("notify.push")); c["project"] != nil || c["credentials"] != nil {
		cfg.Logf("push: system.rk notify.push project and credentials are never read; the operator sets %s (contract 0098 §1)", push.EnvFCMCredentials)
	}
	return ps
}

// runNoticePushJob pushes one notice to one member's devices in the job's org (engine.NoticePushJob, contract 0098
// §3), loaded now: a device added or removed since the step counts. A device the push service no longer knows is
// deleted; a refused one counts a failure (deleted at store.PushRemoveAfter in a row). The job fails, and the queue
// retries it, only when every device failed with a retryable answer, so nobody gets the same push twice. Audit
// notify.push.sent / notify.push.failed with counts, never an endpoint, a token or the text.
func (s *Server) runNoticePushJob(ctx context.Context, j *jobs.Job) (any, error) {
	ctx = pg.WithOrg(ctx, j.Org)
	user := argInt(j.Args["user"])
	id, kind := meta.Str(j.Args, "id"), meta.Str(j.Args, "kind")
	if s.Push == nil || !s.Push.Configured() || !engine.PushSiteOn(s.Engine.Reg()) {
		s.Cfg.Logf("notify[push/log] user %d: %s (push is off)", user, kind)
		return map[string]any{"driver": "log"}, nil
	}
	devs, err := store.ListPushSubscriptions(ctx, s.DB, j.Org, user)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"devices": len(devs), "sent": 0, "removed": 0, "refused": 0, "failed": 0}
	if len(devs) == 0 {
		return out, nil
	}
	p := push.NewPayload(meta.Str(j.Args, "title"), meta.Str(j.Args, "text"), meta.Str(j.Args, "link"), id, meta.Str(j.Args, "severity"))
	results := make([]push.Result, len(devs))
	var wg sync.WaitGroup
	sem := make(chan struct{}, pushParallel)
	for i, d := range devs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[i] = s.Push.Send(ctx, push.Device{ID: d.ID, Kind: d.Kind, Endpoint: d.Endpoint, P256dh: d.P256dh, Auth: d.Auth}, p)
		}()
	}
	wg.Wait()
	now := s.Engine.Now()
	bg := context.WithoutCancel(ctx)
	sent, removed, refused, failed := 0, 0, 0, 0
	codes := map[string]int{}
	for i, r := range results {
		d := devs[i]
		if r.Outcome != push.Sent {
			codes[string(r.Outcome)+":"+r.Code]++
		}
		var err error
		switch r.Outcome {
		case push.Sent:
			sent++
			err = store.PushDelivered(bg, s.DB, d.ID, now)
		case push.Gone:
			removed++
			err = store.PushGone(bg, s.DB, d.ID)
		case push.Refused:
			refused++
			var gone bool
			gone, err = store.PushRefused(bg, s.DB, d.ID, fmt.Sprintf("%d %s", r.Status, r.Code))
			if gone {
				removed++
			}
		default:
			failed++
		}
		if err != nil {
			s.Cfg.Logf("push: device %s: %v", d.ID, err)
		}
	}
	out["sent"], out["removed"], out["refused"], out["failed"] = sent, removed, refused, failed
	keys := make([]string, 0, len(codes))
	for k := range codes {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	data := map[string]any{"job": j.ID, "user": user, "id": id, "kind": kind, "devices": len(devs), "sent": sent, "removed": removed,
		"refused": refused, "failed": failed, "codes": codes, "attempt": j.Attempt}
	audit := func(k, summary string) {
		if aerr := store.Audit(bg, s.DB, j.Org, "system", k, "notice/"+id, summary, data); aerr != nil {
			s.Cfg.Logf("push: audit %s: %v", k, aerr)
		}
	}
	if sent > 0 {
		audit("notify.push.sent", fmt.Sprintf("kabar %s sampai ke %d dari %d perangkat", kind, sent, len(devs)))
		return out, nil
	}
	// nothing delivered: retry only when every device may still take it
	if failed == len(devs) && j.Attempt < j.MaxAttempts {
		return nil, fmt.Errorf("push: every device failed: %v", keys)
	}
	if removed < len(devs) {
		audit("notify.push.failed", fmt.Sprintf("kabar %s tidak sampai ke %d perangkat: %v", kind, len(devs)-removed, keys))
	}
	return out, nil
}

// argInt reads an integer job argument (JSON numbers decode as int64 or float64).
func argInt(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case float64:
		return int64(n)
	case int:
		return int64(n)
	}
	return 0
}
