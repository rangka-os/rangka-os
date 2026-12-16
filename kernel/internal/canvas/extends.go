package canvas

import (
	"fmt"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// NodeExtension tells where an extension (contract 0156) comes from and where it runs: Order is 1-based among the
// Of extensions of Event on the node's model.
type NodeExtension struct {
	Unit      string     `json:"unit"`
	UnitTitle meta.Label `json:"unit_title"`
	Event     string     `json:"event"`
	Order     int        `json:"order"`
	Of        int        `json:"of"`
	After     []string   `json:"after"`
	Before    []string   `json:"before"`
}

// extensionEvents are the events an extension runs on, in the order of a write (contract 0156 §5).
var extensionEvents = []string{meta.ScriptBeforeSave, meta.ScriptValidate, "created", "updated", "submitted", "cancelled",
	"deleted", "transitioned", meta.ScriptAfterSave, meta.ScriptAfterSubmit, meta.ScriptAfterCancel}

// scriptEffect is the action label of an extension script by its event.
var scriptEffect = map[string]string{meta.ScriptBeforeSave: "Isian tambahan", meta.ScriptValidate: "Pemeriksaan tambahan"}

// extensions adds the installed extensions of m's events, event by event in write order and in run order within
// one, each trigger carrying its NodeExtension and joined to the next of its event by an extension edge.
func (b *builder) extensions(m *meta.Model) {
	for _, ev := range extensionEvents {
		list := b.reg.ExtensionsOf(m.Name, ev)
		prev := ""
		for i, x := range list {
			var id string
			switch x.Kind {
			case meta.ExtendFlow:
				if b.flows[x.Name] {
					continue
				}
				b.flows[x.Name] = true
				id = b.flow(x.Flow)
			case meta.ExtendScript:
				id = b.script(x.Script)
			}
			title := meta.Label{"id": x.Unit}
			if a := b.reg.App[x.Unit]; a != nil && a.Title != nil {
				title = a.Title
			}
			b.nodes[id].Extension = &NodeExtension{Unit: x.Unit, UnitTitle: title, Event: ev, Order: i + 1, Of: len(list),
				After: nonNil(x.After), Before: nonNil(x.Before)}
			b.edge(prev, id, EdgeExtension)
			prev = id
		}
	}
}

// script adds an extension script: its trigger (pointer "/", detail <model>.<event>) and one action, and returns the
// trigger's id.
func (b *builder) script(s *meta.Script) string {
	sr := src{file: s.Key, doc: s.Doc, data: s.Raw}
	trigger := b.node(KindTrigger, sr, "/", "/", labelOr(s.Raw["label"], nil, s.Name), s.Model+"."+s.On, nil)
	b.say(trigger, s.Raw["description"], nil)
	effect := scriptEffect[s.On]
	if effect == "" {
		effect = "Langkah tambahan"
	}
	act := b.node(KindAction, sr, "/", "/script", meta.Label{"id": effect}, fmt.Sprintf("script %s", s.Name), nil)
	b.edge(trigger, act, EdgeFlow)
	return trigger
}

func nonNil(l []string) []string {
	if l == nil {
		return []string{}
	}
	return l
}
