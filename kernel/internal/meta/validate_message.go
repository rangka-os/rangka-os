package meta

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"
)

// Contract 0116: flow triggers on: <model>.changed and on: <model>.date (§1, §3), message files and their company
// overlays (§5, §7), and notify steps that name a message (§6). Mirrors rangka_validate.py check_flow_trigger,
// check_messages and check_flow_notices.

var (
	messageIdent    = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)
	messageField    = regexp.MustCompile(`^\.\s*([A-Za-z_][A-Za-z0-9_]*)`)
	messageLoopVar  = regexp.MustCompile(`\.(?:all|exists_one|exists|map|filter)\(\s*([A-Za-z_][A-Za-z0-9_]*)\s*,`)
	messageSingleQ  = regexp.MustCompile(`'[^']*'`)
	messageDoubleQ  = regexp.MustCompile(`"[^"]*"`)
	messageKeywords = map[string]bool{"true": true, "false": true, "null": true, "in": true}
	// MessageNames are the names a message placeholder may read besides record (contract 0116 §5)
	MessageNames = map[string]bool{"org": true, "tax": true}
)

// MessageRef is one name a placeholder reads: Kind "field" for record.<Name>, "name" for any other free name.
type MessageRef struct{ Kind, Name string }

// MessageRefs lists the names placeholder expression expr reads, in order (rangka_validate.py message_names).
func MessageRefs(expr string) []MessageRef {
	s := messageDoubleQ.ReplaceAllString(messageSingleQ.ReplaceAllString(expr, "''"), `""`)
	loop := map[string]bool{}
	for _, m := range messageLoopVar.FindAllStringSubmatch(s, -1) {
		loop[m[1]] = true
	}
	var out []MessageRef
	for _, ix := range messageIdent.FindAllStringIndex(s, -1) {
		n := s[ix[0]:ix[1]]
		if ix[0] > 0 && s[ix[0]-1] >= '0' && s[ix[0]-1] <= '9' { // the tail of a number (1e5)
			continue
		}
		before := strings.TrimRightFunc(s[:ix[0]], unicode.IsSpace)
		after := strings.TrimLeftFunc(s[ix[1]:], unicode.IsSpace)
		if strings.HasSuffix(before, ".") || strings.HasPrefix(after, "(") || messageKeywords[n] || loop[n] || MessageNames[n] {
			continue
		}
		if n == "record" {
			if m := messageField.FindStringSubmatch(after); m != nil {
				out = append(out, MessageRef{"field", m[1]})
			}
			continue
		}
		out = append(out, MessageRef{"name", n})
	}
	return out
}

// modelFieldNames are the names of a model's fields as other files see it (overlay fields included), or nil.
func modelFieldNames(all map[string]vis, mn string) map[string]bool {
	x, ok := all[mn]
	if !ok {
		return nil
	}
	out := map[string]bool{}
	for _, f := range asList(x.m.Raw["fields"]) {
		if n, ok := asMap(f)["name"].(string); ok {
			out[n] = true
		}
	}
	return out
}

// modelNoValueFields maps the fields of model mn that hold no value a placeholder may read (a heading, a password,
// contract 0111 §2) to their type; nil when mn is not a model.
func modelNoValueFields(all map[string]vis, mn string) map[string]string {
	x, ok := all[mn]
	if !ok {
		return nil
	}
	out := map[string]string{}
	for _, f := range asList(x.m.Raw["fields"]) {
		fm := asMap(f)
		if n, ok := fm["name"].(string); ok {
			if t := str(fm, "type"); noValueType(t) {
				out[n] = t
			} else {
				delete(out, n)
			}
		}
	}
	return out
}

// modelFieldMap maps a model's field names to their definitions (the later of two of one name wins, like fields_of).
func modelFieldMap(x vis) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, f := range asList(x.m.Raw["fields"]) {
		fm := asMap(f)
		if n, ok := fm["name"].(string); ok {
			out[n] = fm
		}
	}
	return out
}

// flowTrigger checks fields:, field: and offset_days: against the flow's on: (§1, §3).
func (v *validator) flowTrigger(p string, f map[string]any, all map[string]vis) {
	on, _ := f["on"].(string)
	head, ev, _ := strings.Cut(on, ".")
	x, isModel := all[head]
	isModel = isModel && strings.Contains(on, ".")
	changed, date := isModel && ev == "changed", isModel && ev == "date"
	if _, has := f["fields"]; has && !changed {
		v.rep.extra("error", p, "fields", "trigger_key_misplaced", "fields: is for on: <model>.changed")
	}
	for _, k := range []string{"field", "offset_days"} {
		if _, has := f[k]; has && !date {
			v.rep.extra("error", p, k, "trigger_key_misplaced", k+": is for on: <model>.date")
		}
	}
	if !isModel {
		return
	}
	fields := modelFieldMap(x)
	if changed {
		for i, n := range asList(f["fields"]) {
			s, ok := n.(string)
			if !ok {
				continue
			}
			w := fmt.Sprintf("fields/%d", i)
			if fd, known := fields[s]; !known {
				v.rep.extra("error", p, w, "trigger_field_unknown", fmt.Sprintf(`"%s" is not a field of %s%s`, s, head, suggest(s, keys(fields))))
			} else if fd["type"] == "table" {
				v.rep.extra("error", p, w, "trigger_field_kind", fmt.Sprintf(`"%s" is a table field; its rows change on every save, so it cannot be watched`, s))
			}
		}
	}
	if date {
		n, has := f["field"]
		if !has {
			v.rep.extra("error", p, "(root)", "date_field_missing", fmt.Sprintf("on: %s needs field: (a date field of %s)", on, head))
		} else if s, ok := n.(string); ok {
			if fd, known := fields[s]; !known {
				v.rep.extra("error", p, "field", "trigger_field_unknown", fmt.Sprintf(`"%s" is not a field of %s%s`, s, head, suggest(s, keys(fields))))
			} else if fd["type"] != "date" {
				v.rep.extra("error", p, "field", "trigger_field_kind", fmt.Sprintf(`"%s" is a %s field; on: %s needs a date field`, s, pyStr(fd["type"]), on))
			}
		}
	}
}

// messageText checks the placeholders of a subject or body (§5): CEL syntax and methods, record.<field> against the
// model's fields (fields nil: the model is unknown), and no other free name.
func (v *validator) messageText(p, where string, x any, fields map[string]bool, mn string, all map[string]vis) {
	novalue := modelNoValueFields(all, mn)
	seen := map[MessageRef]bool{}
	for _, t := range noticeTexts(x) {
		for _, part := range noticeExprPart.FindAllString(t, -1) {
			inner := part[1 : len(part)-1]
			v.parens(p, where, inner)
			for _, ref := range MessageRefs(inner) {
				if seen[ref] {
					continue
				}
				seen[ref] = true
				if ref.Kind == "field" {
					if fields != nil && !fields[ref.Name] && !SystemFields[ref.Name] {
						v.rep.extra("error", p, where, "message_unknown_field", fmt.Sprintf(`record.%s: "%s" is not a field of %s%s`, ref.Name, ref.Name, mn, suggest(ref.Name, keys(fields))))
					} else if t := novalue[ref.Name]; fields != nil && t != "" { // contract 0111 §2: a password never reaches a message
						v.rep.extra("error", p, where, "no_value_field", noValueMsg("record."+ref.Name, t))
					}
					continue
				}
				v.rep.extra("error", p, where, "message_unknown_name", fmt.Sprintf(`"%s" is not known in a message; read the record as record.<field> (org and tax are the other names)`, ref.Name))
			}
		}
	}
}

// messageLength applies the notice limits to a push or in_app message's texts (§5).
func (v *validator) messageLength(p string, ch any, subject, body any) {
	c, _ := ch.(string)
	if c != "push" && c != "in_app" {
		return
	}
	if n := noticeLiteral(subject); n > noticeTitleMax {
		v.rep.extra("error", p, "subject", "message_too_long", fmt.Sprintf("the subject is %d characters; %s messages take a subject of at most %d", n, c, noticeTitleMax))
	}
	if n := noticeLiteral(body); n > noticeTextMax {
		v.rep.extra("error", p, "body", "message_too_long", fmt.Sprintf("the body is %d characters; %s messages take a body of at most %d", n, c, noticeTextMax))
	}
}

// validateMessages checks every message file, then the site's message overlays.
func (v *validator) validateMessages() {
	all := v.allModels()
	seen := map[string]string{}
	units := map[string]bool{}
	for _, m := range v.reg.messageFiles {
		if m.App != "" {
			units[m.Name] = true
		}
	}
	for _, m := range v.reg.messageFiles {
		first, dup := "", false
		if m.App != "" {
			first, dup = seen[m.Name]
			if !dup {
				seen[m.Name] = m.App
			}
		}
		if v.skip(m.App) {
			continue
		}
		p := m.Doc.Path
		if dup {
			v.rep.extra("error", p, "(root)", "duplicate_message", fmt.Sprintf(`message "%s" is already shipped by %s; the company changes its text in custom/message.%s.rk, a second unit may not ship it`, m.Name, first, m.Name))
			continue
		}
		if m.App == "" && units[m.Name] {
			v.rep.extra("error", p, "(root)", "message_shadowed", fmt.Sprintf(`a unit ships message "%s"; change its text in custom/message.%s.rk instead`, m.Name, m.Name))
			continue
		}
		v.message(p, m, all)
	}
	if v.reg.Site != nil {
		v.messageOverlays(all)
	}
}

func (v *validator) message(p string, m *Message, all map[string]vis) {
	v.schemaErr("message", m.Doc)
	d, ok := m.Doc.Data.(map[string]any)
	if !ok {
		return
	}
	if got, ok := d["name"].(string); !ok || got != m.Name {
		v.rep.extra("error", p, "name", "name_mismatch", fmt.Sprintf(`message name "%s" must match the file name "%s"`, pyStr(d["name"]), m.Name))
	}
	mn, isStr := d["model"].(string)
	var fields map[string]bool
	if isStr {
		if fields = modelFieldNames(all, mn); fields == nil {
			v.rep.extra("error", p, "model", "unknown_model", fmt.Sprintf(`"%s" is not a model%s`, mn, suggest(mn, keys(all))))
		}
	}
	for _, k := range []string{"subject", "body"} {
		v.messageText(p, k, d[k], fields, mn, all)
	}
	v.messageLength(p, d["channel"], d["subject"], d["body"])
	a := asMap(d["attach"])
	pn, ok := a["print"].(string)
	if !ok {
		return
	}
	if d["channel"] != "email" {
		v.rep.extra("error", p, "attach", "message_attach_channel", fmt.Sprintf("only an email message can attach a print format; this one is %s", pyStr(d["channel"])))
	}
	var found []*Print
	names := map[string]bool{}
	for _, pf := range v.reg.printFiles {
		names[pf.Name] = true
		if pf.Name == pn {
			found = append(found, pf)
		}
	}
	if len(found) == 0 {
		v.rep.extra("error", p, "attach/print", "unknown_print", fmt.Sprintf(`"%s" is not a print format%s`, pn, suggest(pn, keys(names))))
		return
	}
	if !isStr {
		return
	}
	for _, pf := range found {
		if pf.Raw["model"] == mn {
			return
		}
	}
	v.rep.extra("error", p, "attach/print", "message_print_model", fmt.Sprintf(`print format "%s" is for %s, not %s`, pn, pyStr(found[0].Raw["model"]), mn))
}

// messageBases maps message names to their files' data as the kernel resolves them: units first, then a site name
// no unit uses.
func (v *validator) messageBases() map[string]any {
	by := map[string]any{}
	for _, m := range v.reg.messageFiles {
		if _, has := by[m.Name]; m.App != "" && !has {
			by[m.Name] = m.Doc.Data
		}
	}
	for _, m := range v.reg.messageFiles {
		if _, has := by[m.Name]; m.App == "" && !has {
			by[m.Name] = m.Doc.Data
		}
	}
	return by
}

// messageOverlays checks <site>/custom/message.<name>.rk (§7): it names a message, and its texts read that message's
// model.
func (v *validator) messageOverlays(all map[string]vis) {
	by := v.messageBases()
	names := make([]string, 0, len(v.reg.MessageOverlays))
	for n := range v.reg.MessageOverlays {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		d := v.reg.MessageOverlays[name]
		p := d.Path
		v.schemaErr("message-overlay", d)
		o := asMap(d.Data)
		if o == nil {
			o = map[string]any{}
		}
		if got, ok := o["message"].(string); !ok || got != name {
			v.rep.extra("error", p, "message", "name_mismatch", fmt.Sprintf(`message overlay message "%s" must match the file name "message.%s"`, pyStr(o["message"]), name))
		}
		base, ok := by[name]
		if !ok {
			v.rep.extra("error", p, "message", "unknown_message", fmt.Sprintf(`"%s" is not a message%s`, name, suggest(name, keys(by))))
			continue
		}
		bm := asMap(base)
		mn, _ := bm["model"].(string)
		var fields map[string]bool
		if _, isStr := bm["model"].(string); isStr {
			fields = modelFieldNames(all, mn)
		}
		for _, k := range []string{"subject", "body"} {
			v.messageText(p, k, o[k], fields, mn, all)
		}
		v.messageLength(p, bm["channel"], o["subject"], o["body"])
	}
}

// messageStep checks a notify step's message: (§6): known, alone, on its channel and on its model.
func (v *validator) messageStep(p, w string, st map[string]any, vars map[string]string) {
	name, ok := st["message"].(string)
	if !ok {
		return
	}
	if _, has := st["template"]; has {
		v.rep.extra("error", p, w+"/message", "message_and_template", "a step sends a message or a template, not both")
	}
	by := v.messageBases()
	base, known := by[name]
	if !known {
		v.rep.extra("error", p, w+"/message", "unknown_message", fmt.Sprintf(`"%s" is not a message%s`, name, suggest(name, keys(by))))
		return
	}
	md, isMap := base.(map[string]any)
	if !isMap {
		return
	}
	mch, mchOK := md["channel"].(string)
	if sch, ok := st["channel"].(string); ok && mchOK && sch != mch {
		v.rep.extra("error", p, w+"/channel", "message_channel_mismatch", fmt.Sprintf("message %s is sent by %s, not %s", name, mch, sch))
	}
	rm := vars["event"]
	if rv, ok := st["record"].(string); ok {
		rm = vars[rv]
	}
	if mm, ok := md["model"].(string); ok && rm != "" && rm != mm {
		v.rep.extra("error", p, w+"/message", "message_model_mismatch", fmt.Sprintf("message %s reads a %s record; this step gives it %s", name, mm, rm))
	}
}
