package engine

import (
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// NoticePushJob is the job kind that pushes one notice to one member's devices (contract 0098 §3). Its args: user,
// id (the event id), kind, title, text, link, severity. The server registers the handler.
const NoticePushJob = "notice_push"

// NoticePushAttempts is how often the queue runs a notice_push job whose every device failed with a retryable answer.
const NoticePushAttempts = 4

// PushMaxRecipients bounds the members one notice is pushed to (contract 0098 §3); the rest keep the inbox.
const PushMaxRecipients = 50

// PushSiteOn reports whether system.rk lets the site push: no notify.push, or one without enabled: false and
// driver: log (contract 0098 §1).
func PushSiteOn(reg *meta.Registry) bool {
	cfg := meta.AsMap(reg.SystemConfig("notify.push"))
	if cfg == nil {
		return true
	}
	if en, ok := cfg["enabled"].(bool); ok && !en {
		return false
	}
	return meta.Str(cfg, "driver") != "log"
}

// pushOn reports whether a channel: push step queues pushes now.
func (r *flowRun) pushOn() bool {
	return r.e.Notices.Push && r.e.Queue != nil && PushSiteOn(r.registry())
}

// noticePush queues the push of a notice to one member who has a device, in the notice's transaction (unique per
// event and member).
func (o *op) noticePush(ev NoticeEvent, m noticeMember, t *pushTally) error {
	if t == nil {
		return nil
	}
	// most members have no device: no job for them (review 18.14b L3); the job still loads the devices at send time
	n := o.e.Notices
	if has, err := store.HasPushDevice(o.ctx, o.tx, ev.Org, m.user, o.e.Now(), n.PushKinds, n.PushKey); err != nil || !has {
		return err
	}
	if len(t.jobs) >= PushMaxRecipients {
		t.skipped++
		return nil
	}
	id, err := o.e.Queue.Enqueue(o.ctx, o.tx, NoticePushJob, ev.Org, map[string]any{"user": m.user, "id": ev.ID, "kind": ev.Kind,
		"title": ev.Title, "text": ev.Text, "link": ev.Link, "severity": ev.Severity},
		EnqueueOpts{MaxAttempts: NoticePushAttempts, UniqueKey: NoticePushJob + ":" + ev.Org + ":" + ev.ID + ":" + itoa(m.user)})
	if err != nil {
		return err
	}
	if id != 0 {
		t.jobs = append(t.jobs, id)
	}
	return nil
}
