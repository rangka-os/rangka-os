package meta

import "fmt"

// Field masking (contract 0143): mask_for: [roles] sends those roles the value with its middle replaced by ****
// (****1234), never the value; mask: {first, last} says how much stays readable.

// MaskTypes are the field types mask_for may be set on: a value that reads as one line of text. A select (labels,
// a workflow), a link (a code to open), a file, a table, rich text and structured values are not masked.
var MaskTypes = map[string]bool{"data": true, "text": true, "phone": true, "npwp": true, "email": true, "url": true,
	"barcode": true, "int": true, "float": true, "currency": true, "percent": true, "date": true, "datetime": true}

// MaskNumberTypes are the mask types whose default mask keeps nothing readable (last: 0): a figure or a date.
var MaskNumberTypes = map[string]bool{"int": true, "float": true, "currency": true, "percent": true, "date": true, "datetime": true}

// maskCheck reports mask_for on a type the kernel does not mask (mask_type), mask without mask_for
// (mask_without_roles), and a role named in both hidden_for and mask_for (mask_hidden_overlap: hidden wins).
func maskCheck(add func(level, path, where, code, msg string), p string, i int, f map[string]any) {
	roles := StrList(f["mask_for"])
	_, hasMask := f["mask"]
	if len(roles) == 0 {
		if hasMask {
			add("error", p, fmt.Sprintf("fields/%d/mask", i), "mask_without_roles", "mask without mask_for: name the roles that see this field masked (contract 0143)")
		}
		return
	}
	if t := pyStr(f["type"]); !MaskTypes[t] {
		add("error", p, fmt.Sprintf("fields/%d/mask_for", i), "mask_type", fmt.Sprintf("mask_for on a %s field: masking shows part of a one-line value (data, text, phone, npwp, email, url, barcode, a number or a date); use hidden_for to keep this field from those roles (contract 0143)", t))
		return
	}
	hidden := map[string]bool{}
	for _, r := range StrList(f["hidden_for"]) {
		hidden[r] = true
	}
	for _, r := range roles {
		if hidden[r] {
			add("warn", p, fmt.Sprintf("fields/%d/mask_for", i), "mask_hidden_overlap", fmt.Sprintf(`role "%s" is in hidden_for and mask_for: the field is hidden from it, not masked (contract 0143)`, r))
		}
	}
}
