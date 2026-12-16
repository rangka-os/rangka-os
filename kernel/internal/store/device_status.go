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

// SetDeviceStatus stores a device's last heartbeat, marks it seen, and closes its open device_offline exception, in
// one statement (audit F6).
func SetDeviceStatus(ctx context.Context, q pg.Querier, org, device string, status map[string]any, at time.Time) error {
	_, err := SwapDeviceStatus(ctx, q, org, device, status, at)
	return err
}

// DeviceBefore is a device as it was before a heartbeat: its outlet and name, and the status it had (nil before its
// first heartbeat, or when the device is not found).
type DeviceBefore struct {
	Found        bool
	Outlet, Name string
	Code         string
	Status       map[string]any
}

// SwapDeviceStatus is SetDeviceStatus that also returns the device as it was, read under the row's lock, so two
// heartbeats of one device at once each see the other's status, never the same one twice (contract 0162 §1: a printer
// whose paper runs out is told once).
func SwapDeviceStatus(ctx context.Context, q pg.Querier, org, device string, status map[string]any, at time.Time) (DeviceBefore, error) {
	res, err := q.Query(ctx, `with old as (
			select id, outlet, name, code, status from rk_devices where org_id = $1 and id = $2 for update),
		d as (
			update rk_devices set status = $3, status_at = $4, last_seen_at = $4 where org_id = $1 and id = $2 returning id),
		x as (
			update rk_exceptions set resolved_by = 'device', resolved_at = $4,
				detail = detail || jsonb_build_object('back_at', $4::timestamptz)
			where org_id = $1 and device = $2 and kind = 'device_offline' and resolved_at is null and exists (select 1 from d))
		select outlet, name, code, status from old`,
		org, device, pg.JSON{V: status}, at)
	if err != nil || len(res.Rows) == 0 {
		return DeviceBefore{}, err
	}
	r := res.Rows[0]
	b := DeviceBefore{Found: true, Outlet: str(r[0]), Name: str(r[1]), Code: str(r[2])}
	b.Status, _ = r[3].(map[string]any)
	return b, nil
}

// RaiseOfflineDevices records a device_offline exception for every paired device whose last heartbeat is older than
// DeviceOfflineAfter and said a shift was open or events were queued. One silence raises one exception: none while one
// is open (a partial unique index makes concurrent sweeps of several kernel processes safe, audit F3), and none again
// after head office resolved it until the device has sent a newer heartbeat (audit F4). A device that never sent a
// heartbeat, or went quiet with its shift closed and its queue empty (the outlet closed for the night), raises nothing.
// Counts are read as numeric, so no value a device sent can make the sweep fail for every organisation (audit F2).
func RaiseOfflineDevices(ctx context.Context, q pg.Querier, now time.Time) (int, error) {
	res, err := q.Query(ctx, `insert into rk_exceptions (org_id, outlet, device, kind, ref, detail)
		select d.org_id, d.outlet, d.id, 'device_offline', d.code,
		       jsonb_build_object('name', d.name, 'last_heartbeat_at', d.status_at,
		                          'pending', d.status->'queue'->'pending',
		                          'shift_open', d.status->'shift_open')
		from rk_devices d
		where d.revoked_at is null and d.status_at is not null and d.status_at < $1
		  and (d.status->'shift_open' = 'true'::jsonb
		       or (jsonb_typeof(d.status->'queue'->'pending') = 'number' and (d.status->'queue'->>'pending')::numeric > 0))
		  and not exists (select 1 from rk_exceptions x where x.org_id = d.org_id and x.device = d.id and x.kind = 'device_offline'
		                  and (x.resolved_at is null or x.created_at >= d.status_at))
		on conflict do nothing
		returning id`, now.Add(-DeviceOfflineAfter))
	if err != nil {
		return 0, err
	}
	return len(res.Rows), nil
}
