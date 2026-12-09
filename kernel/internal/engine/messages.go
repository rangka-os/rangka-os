package engine

import (
	"time"

	"context"
	"fmt"
	"github.com/rangka-os/rangka-os/kernel/internal/locale"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/rangka-os/rangka-os/kernel/internal/cel"
	"github.com/rangka-os/rangka-os/kernel/internal/docprint"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/richtext"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Message files (contract 0116 §5, §6, §9): rendering a message with a record, and the preview.

// MessageProblem is a placeholder that could not be evaluated: it stays in the text as written.
type MessageProblem struct {
	Part  string `json:"part"` // subject or body
	Expr  string `json:"expr"`
	Error string `json:"error"`
}

// wholeField is a placeholder that is one field of the record: formatted by the field's type.
var wholeField = regexp.MustCompile(`^\s*record\s*\.\s*([A-Za-z_][A-Za-z0-9_]*)\s*$`)

// messageEnv is the CEL environment of a message's placeholders: record, plus the globals (org, tax). loc is the
// reader's time zone (contract 0125 §3): clock() reads it; today() stays the business's day.
func (e *Engine) messageEnv(reg *meta.Registry, a Actor, rec map[string]any, loc *time.Location) *cel.Env {
	return &cel.Env{Today: e.Today, Now: e.Now, Loc: loc, Apps: reg.IsInstalled, Vars: func(n string) (any, bool) {
		if n == "record" {
			return rec, true
		}
		if meta.MessageNames[n] {
			return GlobalVar(reg, a, n)
		}
		return nil, false
	}}
}

// formatField renders a field's value for a message in locale l (contract 0125 §3): rupiah for currency and money (the
// same notation in every language), a long date in l's language, a datetime in l's zone, Ya/Tidak (Yes/No), an option's
// label in l's language, a richtext value as plain text, nothing for a password or a heading (contract 0111); anything
// else (a time as HH:MM) as notice texts are.
func formatField(reg *meta.Registry, l locale.Locale, m *meta.Model, fd *meta.Field, rec map[string]any) string {
	v := rec[fd.Name]
	if v == nil {
		return ""
	}
	switch fd.Type {
	case "password", "heading": // contract 0111 §2, §4: a hash nobody reads back, a heading holds nothing
		return ""
	case "multilink": // the record names, as an export writes them (contract 0115 §6)
		return strings.Join(store.MultilinkNames(v), ", ")
	case "richtext": // a message is plain text (an e-mail text part, WhatsApp, a notice): the words without the markup
		return richtext.Plain(str(v))
	case "currency", "money":
		code := ""
		if cf := str(fd.Raw["currency_field"]); cf != "" {
			code = str(rec[cf])
		}
		if s := docprint.Money(v, code); s != "" {
			return s
		}
	case "date":
		if l.Language() == locale.ID {
			if s := docprint.Date(v, "long"); s != "" {
				return s
			}
		} else if t, ok := locale.ParseInstant(v); ok {
			return locale.Date(l.Language(), t, true)
		} else if s := str(v); len(s) >= 10 {
			if t, err := time.Parse("2006-01-02", s[:10]); err == nil {
				return locale.Date(l.Language(), t, true)
			}
		}
	case "datetime":
		if t, ok := locale.ParseInstant(v); ok {
			return locale.DateTime(l.Language(), t, l.Zone())
		}
	case "check":
		if b, ok := v.(bool); ok {
			return locale.YesNo(l.Language(), b)
		}
	case "select":
		for _, o := range fd.Options {
			if o.Value == str(v) {
				if t := reg.In(l.Language(), o.Label); t != "" {
					return t
				}
			}
		}
	}
	return cel.Format(v)
}

// renderMessageText replaces the {expr} parts of tmpl, reading the record as record (m is its model, nil when
// unknown). A part that fails stays as written and is reported.
func (e *Engine) renderMessageText(reg *meta.Registry, l locale.Locale, a Actor, m *meta.Model, tmpl, part string, rec map[string]any) (string, []MessageProblem) {
	env := e.messageEnv(reg, a, rec, l.Zone())
	var sb strings.Builder
	var probs []MessageProblem
	for {
		i := strings.IndexByte(tmpl, '{')
		if i < 0 {
			sb.WriteString(tmpl)
			break
		}
		j := strings.IndexByte(tmpl[i:], '}')
		if j < 0 {
			sb.WriteString(tmpl)
			break
		}
		sb.WriteString(tmpl[:i])
		expr := tmpl[i+1 : i+j]
		if mt := wholeField.FindStringSubmatch(expr); mt != nil && m != nil && m.Field(mt[1]) != nil {
			sb.WriteString(formatField(reg, l, m, m.Field(mt[1]), rec))
		} else if v, err := cel.Eval(expr, env); err != nil {
			sb.WriteString(tmpl[i : i+j+1])
			probs = append(probs, MessageProblem{Part: part, Expr: expr, Error: err.Error()})
		} else {
			sb.WriteString(cel.Format(v))
		}
		tmpl = tmpl[i+j+1:]
	}
	return sb.String(), probs
}

// RenderedMessage is a message rendered with a record.
type RenderedMessage struct {
	Subject, Body string
	Problems      []MessageProblem
}

// RenderMessage renders msg's subject and body (the company overlay's words when it has some, §7) with rec, in the
// business's language and time zone. subject and body, when not nil, replace the texts (a preview of unsaved words).
func (e *Engine) RenderMessage(reg *meta.Registry, a Actor, msg *meta.Message, rec map[string]any, subject, body meta.Label) RenderedMessage {
	return e.RenderMessageIn(reg, e.BusinessLocale(), a, msg, rec, subject, body)
}

// RenderMessageIn is RenderMessage in locale l (contract 0125 §3): the texts' l language (their en:, else a
// translation file, else Indonesian), whole-field placeholders formatted for l.
func (e *Engine) RenderMessageIn(reg *meta.Registry, l locale.Locale, a Actor, msg *meta.Message, rec map[string]any, subject, body meta.Label) RenderedMessage {
	s, b, _ := reg.MessageTexts(msg)
	if subject != nil {
		s = subject
	}
	if body != nil {
		b = body
	}
	m := reg.Model(msg.Model)
	if m != nil && rec != nil && HasSecrets(reg, m) { // contract 0111 §2: a password never reaches a message
		rec = withoutSecrets(reg, m, rec)
	}
	var out RenderedMessage
	var p []MessageProblem
	out.Subject, p = e.renderMessageText(reg, l, a, m, reg.In(l.Language(), s), "subject", rec)
	out.Problems = append(out.Problems, p...)
	out.Body, p = e.renderMessageText(reg, l, a, m, reg.In(l.Language(), b), "body", rec)
	out.Problems = append(out.Problems, p...)
	return out
}

// messageRecord is the record a notify step renders its message with (§6): the variable record: names, else the
// trigger record.
func (r *flowRun) messageRecord(st map[string]any) map[string]any {
	if v := str(st["record"]); v != "" {
		return meta.AsMap(r.vars[v])
	}
	ev := meta.AsMap(r.vars["event"])
	if rec := meta.AsMap(ev["record"]); rec != nil {
		return rec
	}
	return ev
}

// stepMessage renders the message a notify step names (§6).
func (r *flowRun) stepMessage(st map[string]any) (*meta.Message, RenderedMessage, error) {
	name := str(st["message"])
	msg := r.registry().Message(name)
	if msg == nil {
		return nil, RenderedMessage{}, fmt.Errorf("message %s is not installed", name)
	}
	return msg, r.e.RenderMessage(r.registry(), r.a, msg, r.messageRecord(st), nil, nil), nil
}

// MessageInfo is one message as GET /messages and /meta list it.
type MessageInfo struct {
	Name       string     `json:"name"`
	Label      meta.Label `json:"label"`
	Model      string     `json:"model"`
	Channel    string     `json:"channel"`
	Subject    meta.Label `json:"subject"`
	Body       meta.Label `json:"body"`
	Attach     string     `json:"attach,omitempty"`
	App        string     `json:"app"`
	Overridden bool       `json:"overridden"`
	Path       string     `json:"path"`
	// Base holds the unit's own texts when an overlay changes them (what removing the overlay brings back)
	BaseSubject meta.Label `json:"base_subject,omitempty"`
	BaseBody    meta.Label `json:"base_body,omitempty"`
}

// Messages lists the installed messages whose model the caller may read (§9).
func (e *Engine) Messages(ctx context.Context, a Actor) []MessageInfo {
	reg := e.Reg()
	out := []MessageInfo{}
	for _, msg := range reg.MessageList() {
		if reg.Model(msg.Model) == nil || !e.Can(ctx, a, msg.Model, "read", nil) {
			continue
		}
		s, b, over := reg.MessageTexts(msg)
		mi := MessageInfo{Name: msg.Name, Label: msg.Label, Model: msg.Model, Channel: msg.Channel, Subject: s, Body: b,
			Attach: msg.Attach, App: msg.App, Overridden: over, Path: meta.MessagePath(msg)}
		if over {
			mi.BaseSubject, mi.BaseBody = msg.Subject, msg.Body
		}
		out = append(out, mi)
	}
	return out
}

// MessagePreviewInput is the body of POST /messages/{name}/preview (§9).
type MessagePreviewInput struct {
	Record  string
	Subject meta.Label
	Body    meta.Label
	// Language renders the preview in that language (contract 0125 §3); "" is the business's
	Language string
}

// MessagePreview is its answer.
type MessagePreview struct {
	Message  string           `json:"message"`
	Channel  string           `json:"channel"`
	Model    string           `json:"model"`
	Record   *string          `json:"record"`
	Sample   bool             `json:"sample"`
	Subject  string           `json:"subject"`
	Body     string           `json:"body"`
	Problems []MessageProblem `json:"problems"`
	Language string           `json:"language"`
}

// maxPreviewText bounds a preview's subject and body overrides (§9).
const maxPreviewText = 4000

// PreviewMessage renders a message with a sample record (§9): the record in.Record names (read with the caller's
// rights), else the newest record of the model the caller can read, else one made up from the model's fields. It
// writes nothing. The caller needs read permission on the message's model.
func (e *Engine) PreviewMessage(ctx context.Context, a Actor, name string, in MessagePreviewInput) (*MessagePreview, error) {
	reg := e.Reg()
	msg := reg.Message(name)
	if msg == nil {
		return nil, notFound("message " + name)
	}
	m := reg.Model(msg.Model)
	if m == nil {
		return nil, notFound("model " + msg.Model)
	}
	if !e.Can(ctx, a, m.Name, "read", nil) {
		return nil, Denied(m.Name, "read")
	}
	for _, l := range []meta.Label{in.Subject, in.Body} {
		for _, t := range l {
			if utf8.RuneCountInString(t) > maxPreviewText {
				return nil, badRequest(fmt.Sprintf("teks pratinjau paling panjang %d karakter", maxPreviewText))
			}
		}
	}
	var rec map[string]any
	sample := false
	if in.Record != "" {
		r, err := e.Get(ctx, a, m.Name, in.Record)
		if err != nil {
			return nil, err
		}
		rec = r
	} else {
		res, _, err := e.List(ctx, a, m.Name, ListOpts{Limit: 1, Sort: "-created_at", Children: true})
		if err != nil {
			return nil, err
		}
		if len(res) > 0 {
			rec = res[0]
		} else {
			rec, sample = sampleRecord(m, e.Today()), true
		}
	}
	l := e.BusinessLocale()
	if lang := locale.Lang(in.Language); lang != "" {
		l.Lang = lang
	}
	out := e.RenderMessageIn(reg, l, a, msg, rec, in.Subject, in.Body)
	p := &MessagePreview{Message: msg.Name, Channel: msg.Channel, Model: m.Name, Sample: sample, Subject: out.Subject, Body: out.Body,
		Problems: out.Problems, Language: l.Language()}
	if p.Problems == nil {
		p.Problems = []MessageProblem{}
	}
	if !sample {
		n := str(rec["name"])
		p.Record = &n
	}
	return p, nil
}

// sampleRecord is a made-up record of m for a preview when the caller can read none: a value per field type.
func sampleRecord(m *meta.Model, today string) map[string]any {
	rec := map[string]any{"name": strings.ToUpper(m.Name) + "-0001", "docstatus": int64(0)}
	names := make([]string, 0, len(m.Fields))
	for _, f := range m.Fields {
		names = append(names, f.Name)
	}
	sort.Strings(names)
	for _, n := range names {
		f := m.Field(n)
		label := f.Label.Text()
		if label == "" {
			label = f.Name
		}
		switch f.Type {
		case "int", "rating", "duration":
			rec[n] = int64(3)
		case "float", "percent":
			rec[n] = 11.0
		case "currency", "money":
			rec[n] = int64(1500000)
		case "check":
			rec[n] = true
		case "date":
			rec[n] = today
		case "datetime":
			rec[n] = today + "T09:00:00+07:00"
		case "select":
			if len(f.Options) > 0 {
				rec[n] = f.Options[0].Value
			}
		case "link":
			rec[n] = strings.ToUpper(f.To) + "-0001"
		case "phone":
			rec[n] = "+6281234567890"
		case "time":
			rec[n] = "09:00"
		case "richtext":
			rec[n] = "<p>Contoh " + strings.ToLower(label) + "</p>"
		case "password", "heading":
			// no value to show (contract 0111 §2, §4)
		case "table", "json", "attach", "image", "signature", "geo", "multiselect", "multilink", "daterange", "dynamic_link":
			// left out: no sensible one-line sample
		default:
			rec[n] = "Contoh " + strings.ToLower(label)
		}
	}
	return rec
}
