package store

import (
	"context"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Device heartbeats (contract 0058 §11).

// DeviceOfflineAfter is how long a device may be silent while it had a shift open or events queued before head
// office is told (rangka-edge#8: "offline > 15 min raises a notice").
const DeviceOfflineAfter = 15 * time.Minute

// SetDeviceStatus stores a device's last heartbeat, marks it seen, and closes its open device_offline exception.
func SetDeviceStatus(ctx context.Context, q pg.Querier, org, device string, status map[string]any, at time.Time) error {
	if _, err := q.Query(ctx, `update rk_devices set status = $3, status_at = $4, last_seen_at = $4 where org_id = $1 and id = $2`,
		org, device, pg.JSON{V: status}, at); err != nil {
		return err
	}
	_, err := q.Query(ctx, `update rk_exceptions set resolved_by = 'device', resolved_at = $3,
		detail = detail || jsonb_build_object('back_at', $3::timestamptz)
		where org_id = $1 and device = $2 and kind = 'device_offline' and resolved_at is null`, org, device, at)
	return err
}

// RaiseOfflineDevices records a device_offline exception for every paired device whose last heartbeat is older than
// DeviceOfflineAfter and said a shift was open or events were queued, unless one is already open for it. A device that
// never sent a heartbeat, or went quiet with its shift closed and its queue empty (the outlet closed for the night),
// raises nothing. It returns how many it raised.
func RaiseOfflineDevices(ctx context.Context, q pg.Querier, now time.Time) (int, error) {
	res, err := q.Query(ctx, `insert into rk_exceptions (org_id, outlet, device, kind, ref, detail)
		select d.org_id, d.outlet, d.id, 'device_offline', d.code,
		       jsonb_build_object('name', d.name, 'last_heartbeat_at', d.status_at,
		                          'pending', coalesce((d.status->'queue'->>'pending')::int, 0),
		                          'shift_open', coalesce((d.status->>'shift_open')::boolean, false))
		from rk_devices d
		where d.revoked_at is null and d.status_at is not null and d.status_at < $1
		  and (coalesce((d.status->>'shift_open')::boolean, false) or coalesce((d.status->'queue'->>'pending')::int, 0) > 0)
		  and not exists (select 1 from rk_exceptions x where x.org_id = d.org_id and x.device = d.id
		                  and x.kind = 'device_offline' and x.resolved_at is null)
		returning id`, now.Add(-DeviceOfflineAfter))
	if err != nil {
		return 0, err
	}
	return len(res.Rows), nil
}
