package meta

import (
	"fmt"
	"sort"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/rk"
)

// deviceTriggerKeys are the keys a device trigger (via: device) reads: rangka-edge sends the read's data, which emit
// maps (contract 0138 §1).
var deviceTriggerKeys = map[string]bool{"name": true, "label": true, "via": true, "emit": true}

// IsDeviceConnector reports whether a connector has a device trigger (via: device): rangka-edge runs it at the
// outlet and the kernel sends it to the paired Edge devices of the site (contracts 0003 §1, 0006 §4, 0138).
func IsDeviceConnector(c map[string]any) bool {
	for _, x := range asList(c["triggers"]) {
		if t, ok := x.(map[string]any); ok && t["via"] == "device" {
			return true
		}
	}
	return false
}

// deviceTriggers is contract 0138 §1 (check_device_triggers in rangka_validate.py): a dotted trigger name is a device
// trigger's only; a device trigger has name, label, via and emit; a connector with device triggers has no trigger the
// kernel runs, no actions, and auth type none (rangka-edge never holds the organisation's keys).
func (v *validator) deviceTriggers(d *rk.Doc, c map[string]any) {
	device := IsDeviceConnector(c)
	for i, x := range asList(c["triggers"]) {
		t, ok := x.(map[string]any)
		if !ok {
			continue
		}
		name, _ := t["name"].(string)
		if t["via"] != "device" {
			if strings.Contains(name, ".") {
				v.rep.extra("error", d.Path, fmt.Sprintf("triggers/%d/name", i), "trigger_name_dotted", fmt.Sprintf(`trigger "%s" has a dot in its name: only a device trigger (via: device) names its device and event as <device>.<event> (contract 0138 §1)`, name))
			}
			if device {
				v.rep.extra("error", d.Path, fmt.Sprintf("triggers/%d/via", i), "device_connector_mixed", fmt.Sprintf(`trigger "%s" runs in the kernel (via: %s), but connector %s has device triggers, which run in rangka-edge: split them into two connectors (contract 0138 §1)`, pyStr(t["name"]), pyStr(t["via"]), pyStr(c["name"])))
			}
			continue
		}
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if !deviceTriggerKeys[k] {
				v.rep.extra("error", d.Path, fmt.Sprintf("triggers/%d/%s", i, k), "device_trigger_key", fmt.Sprintf(`%s: is not read on a device trigger: rangka-edge sends the read's data, which emit maps (contract 0138 §1)`, k))
			}
		}
	}
	if !device {
		return
	}
	if len(asList(c["actions"])) > 0 {
		v.rep.extra("error", d.Path, "actions", "device_connector_mixed", fmt.Sprintf(`connector %s has device triggers, which run in rangka-edge: it cannot have actions the kernel sends (contract 0138 §1)`, pyStr(c["name"])))
	}
	if a, ok := c["auth"].(map[string]any); ok && a["type"] != "none" {
		v.rep.extra("error", d.Path, "auth/type", "device_connector_auth", fmt.Sprintf(`connector %s has device triggers: rangka-edge never holds the organisation's keys, so its auth type must be none (contract 0138 §1)`, pyStr(c["name"])))
	}
}
