package meta

import "fmt"

// Personal data (contract 0128 §1): personal: true marks a field that holds data about a person, which a personal data
// request copies, corrects or replaces on erasure.

// PersonalTypes are the field types personal: true may be set on: an erasure can clear them or replace them with a
// marker (a password, contract 0111, is cleared: its hash is never copied out). Numbers and money are the business's records, a link is another record, a table's rows are marked on the
// child model, a heading has no value.
var PersonalTypes = map[string]bool{"data": true, "text": true, "phone": true, "npwp": true, "email": true, "url": true,
	"date": true, "datetime": true, "daterange": true, "select": true, "multiselect": true, "attach": true, "image": true,
	"signature": true, "geo": true, "json": true, "richtext": true, "markdown": true, "barcode": true, "password": true}

// PersonalRequiredTypes are the types a required personal field may have: an erasure leaves a marker they accept.
var PersonalRequiredTypes = map[string]bool{"data": true, "text": true, "email": true, "markdown": true, "richtext": true}

// personalCheck reports personal: true on a type an erasure cannot clear (personal_type) and on a required field an
// erasure cannot fill with a marker (personal_required).
func personalCheck(add func(level, path, where, code, msg string), p string, i int, f map[string]any) {
	if f["personal"] != true {
		return
	}
	t := pyStr(f["type"])
	switch {
	case !PersonalTypes[t]:
		add("error", p, fmt.Sprintf("fields/%d/personal", i), "personal_type", fmt.Sprintf("personal on a %s field: mark the fields that hold the person's own data (data, text, phone, email, a file, ...); a table's rows are marked on the child model's fields (contract 0128)", t))
	case f["required"] == true && !PersonalRequiredTypes[t]:
		add("error", p, fmt.Sprintf("fields/%d/personal", i), "personal_required", fmt.Sprintf("a required personal field must be data, text, email, markdown or richtext: an erasure replaces its value with a marker; this one is %s (contract 0128)", t))
	}
}
