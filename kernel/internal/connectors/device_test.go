package connectors

import (
	"reflect"
	"testing"
)

// Contract 0138 §3: a device read is one event; emit sees the data by name and as body, item is the data's own item,
// and the kernel's variables win over a data key of the same name.
func TestDeviceEmit(t *testing.T) {
	tr := map[string]any{"name": "scale.weighed", "via": "device", "emit": map[string]any{
		"mg": "int(mg)", "item": "item", "qty": "double(qty)", "whole": "body.unit", "outlet": "outlet", "stable": "stable == true"}}
	data := map[string]any{"mg": 1234000.0, "unit": "kg", "item": "TAHU", "qty": 1.234, "stable": true, "outlet": "posed"}
	got, errs := DeviceEmit(tr, data, map[string]any{"outlet": "OUT-01", "device": "timbangan"})
	want := map[string]any{"mg": int64(1234000), "item": "TAHU", "qty": 1.234, "whole": "kg", "outlet": "OUT-01", "stable": true}
	if len(errs) != 0 || !reflect.DeepEqual(got, want) {
		t.Fatalf("emit = %#v %v, want %#v", got, errs, want)
	}
	// a field the read leaves out is null, with its error
	got, errs = DeviceEmit(tr, map[string]any{"mg": 5.0, "unit": "g", "stable": true}, nil)
	if got["qty"] != nil || got["item"] != nil || errs["qty"] == nil {
		t.Fatalf("missing fields: %#v %v", got, errs)
	}
	// without emit the data is the event (a copy)
	bare := map[string]any{"name": "scanner.scanned", "via": "device"}
	got, _ = DeviceEmit(bare, map[string]any{"code": "899"}, nil)
	if !reflect.DeepEqual(got, map[string]any{"code": "899"}) {
		t.Fatalf("bare = %#v", got)
	}
	// Events (rangka connector test) gives the same one event, never walking for_each
	ev := Events(tr, data, nil)
	if len(ev) != 1 || ev[0].Values["item"] != "TAHU" {
		t.Fatalf("events = %#v", ev)
	}
}
