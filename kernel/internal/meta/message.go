package meta

import (
	"path/filepath"
	"sort"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/rk"
)

// Message files (contract 0116 §5): messages/<name>.rk in a module, an app or the site, and the company's words for
// one in <site>/custom/message.<name>.rk (§7).

// MessageOverlayPrefix is the stem prefix of a message overlay in <site>/custom (a model name has no dot).
const MessageOverlayPrefix = "message."

// Message is one message file. App is "" for a site message.
type Message struct {
	Name, App, Model, Channel string
	Label                     Label
	Subject, Body             Label  // the file's own texts; Text applies the company overlay
	Attach                    string // print format name, "" when none
	Key                       string // docs key: modules/<m>/messages/<n>.rk, apps/<a>/messages/<n>.rk or messages/<n>.rk
	Raw                       map[string]any
	Doc                       *rk.Doc
}

// MessageText reads a subject or body value: a text or a label ({id, en}). A plain text is the Indonesian one.
func MessageText(v any) Label {
	switch x := v.(type) {
	case string:
		if x == "" {
			return nil
		}
		return Label{"id": x}
	case map[string]any:
		return label(x)
	}
	return nil
}

func parseMessage(app, stem, key string, doc *rk.Doc) *Message {
	raw := asMap(doc.Data)
	if raw == nil {
		raw = map[string]any{}
	}
	return &Message{Name: stem, App: app, Model: str(raw, "model"), Channel: str(raw, "channel"), Label: label(raw["label"]),
		Subject: MessageText(raw["subject"]), Body: MessageText(raw["body"]), Attach: str(asMap(raw["attach"]), "print"),
		Key: key, Raw: raw, Doc: doc}
}

// loadMessages reads dir/messages/*.rk of a unit (app "" for the site).
func (r *Registry) loadMessages(ld *loader, app, root, docPrefix string) {
	for _, e := range rk.ListDir(filepath.Join(root, "messages")) {
		if d := ld.load(e.Path); d != nil {
			key := docPrefix + "messages/" + e.Stem + ".rk"
			r.messageFiles = append(r.messageFiles, parseMessage(app, e.Stem, key, d))
			r.Docs[key] = d
		}
	}
}

// resolveMessages fills Messages: the first unit that ships a name keeps it (a second is duplicate_message); a site
// message takes a name no unit uses (one that a unit uses is message_shadowed and not loaded).
func (r *Registry) resolveMessages() {
	r.Messages = map[string]*Message{}
	for _, m := range r.messageFiles {
		if m.App != "" && r.Messages[m.Name] == nil {
			r.Messages[m.Name] = m
		}
	}
	for _, m := range r.messageFiles {
		if m.App == "" && r.Messages[m.Name] == nil {
			r.Messages[m.Name] = m
		}
	}
}

// Message returns a message of an installed unit or of the site, or nil.
func (r *Registry) Message(name string) *Message {
	m := r.Messages[name]
	if m == nil || (m.App != "" && !r.Installed[m.App]) {
		return nil
	}
	return m
}

// MessageList returns the messages Message returns, sorted by name.
func (r *Registry) MessageList() []*Message {
	var out []*Message
	for n := range r.Messages {
		if m := r.Message(n); m != nil {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// MessageOverlay is the company overlay of a message (custom/message.<name>.rk), or nil.
func (r *Registry) MessageOverlay(name string) map[string]any {
	d := r.MessageOverlays[name]
	if d == nil {
		return nil
	}
	return asMap(d.Data)
}

// Text is the message's subject and body as sent: the company overlay's, else the file's own (§7).
func (r *Registry) MessageTexts(m *Message) (subject, body Label, overridden bool) {
	subject, body = m.Subject, m.Body
	if o := r.MessageOverlay(m.Name); o != nil && str(o, "message") == m.Name {
		if s := MessageText(o["subject"]); s != nil {
			subject, overridden = s, true
		}
		if b := MessageText(o["body"]); b != nil {
			body, overridden = b, true
		}
	}
	return subject, body, overridden
}

// MessagePath is the change-set path the company edits a message's text in (§8): the site message itself, else the
// overlay custom/message.<name>.rk.
func MessagePath(m *Message) string {
	if m.App == "" {
		return m.Key
	}
	return "custom/" + MessageOverlayPrefix + m.Name + ".rk"
}

// MessageOverlayName is the message a custom/<stem>.rk overlay names by its stem, and whether it is one.
func MessageOverlayName(stem string) (string, bool) {
	return strings.CutPrefix(stem, MessageOverlayPrefix)
}
