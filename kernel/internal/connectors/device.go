package connectors

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// Device reads (contract 0138 §3): rangka-edge runs a site's device connectors (via: device) at the outlet and sends
// each read as a device.read event {device, connector, trigger, data}. The kernel maps it to the installed
// connector's trigger: emit over data, then the flows with on: <connector>.<trigger> start once per event.

// ErrDeviceTrigger is a device.read whose connector or trigger is not a device trigger the kernel knows.
var ErrDeviceTrigger = errors.New("unknown device trigger")

// DeviceTrigger returns a device trigger's definition (via: device), ok false when the connector is not loaded or has
// no such device trigger.
func (rt *Runtime) DeviceTrigger(connector, trigger string) (map[string]any, bool) {
	_, t, ok := rt.triggerVia(connector, trigger, "device")
	return t, ok
}

// DeviceEmit is what one device read becomes: emit over the read's data, its fields by name and body (all of it), with
// the kernel's own variables (extra: device, the device's name on the PC; outlet; edge, the paired Edge's code)
// winning over a data key of the same name. A device read is one event: there is no for_each, and item is not bound,
// so a scale's data.item stays the item it weighed. Without emit the data itself is the event.
func DeviceEmit(t map[string]any, data map[string]any, extra map[string]any) (map[string]any, map[string]error) {
	spec := meta.AsMap(t["emit"])
	if len(spec) == 0 {
		out := make(map[string]any, len(data))
		for k, v := range data {
			out[k] = v
		}
		return out, nil
	}
	vars := map[string]any{"body": data}
	for k, v := range data {
		vars[k] = v
	}
	for k, v := range extra {
		vars[k] = v
	}
	return evalMapping(spec, vars)
}

// DeviceResult is the outcome of a device read.
type DeviceResult struct {
	Flows     int  // flows started
	Duplicate bool // the read was mapped before (the same edge event key)
}

// DeviceRead maps one device read to the connector's device trigger and starts each listening flow once. key is the
// device event's key (unique per org): the same key never starts the flows twice, while two reads with the same
// data (the same code scanned twice) are two events. The caller checks that the connector is installed.
func (rt *Runtime) DeviceRead(ctx context.Context, org, connector, trigger, key string, data, extra map[string]any) (DeviceResult, error) {
	t, ok := rt.DeviceTrigger(connector, trigger)
	if !ok {
		return DeviceResult{}, ErrDeviceTrigger
	}
	ev, _ := DeviceEmit(t, data, extra)
	if scrub, err := rt.Scrubber(ctx, org, connector); err == nil {
		ev, _ = scrub.Value(ev).(map[string]any)
	}
	if ev == nil {
		ev = map[string]any{}
	}
	sum := sha256.Sum256([]byte(org + "|" + connector + "|" + trigger + "|device|" + key))
	flows := rt.flowsOn(connector + "." + trigger)
	fresh, err := rt.record(ctx, org, connector, trigger, hex.EncodeToString(sum[:16]), ev, flows)
	if err != nil {
		return DeviceResult{}, err
	}
	if !fresh {
		return DeviceResult{Duplicate: true}, nil
	}
	return DeviceResult{Flows: len(flows)}, nil
}
