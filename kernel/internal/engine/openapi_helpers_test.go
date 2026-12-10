package engine

import (
	"context"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// PersonTransitions lists what a person may run (contract 0133 §3): a role they hold or creator; never an auto-only
// transition.
func TestPersonTransitions(t *testing.T) {
	m := &meta.Model{Name: "p", Workflow: &meta.Workflow{Transitions: []meta.Transition{
		{Name: "ajukan", Roles: []string{"creator", "staff"}},
		{Name: "setujui", Roles: []string{"manager"}},
		{Name: "lunas", Auto: true},
	}}}
	names := func(a Actor) (out []string) {
		for _, tr := range PersonTransitions(a, m) {
			out = append(out, tr.Name)
		}
		return out
	}
	if got := names(Actor{Roles: []string{"manager"}}); len(got) != 2 || got[0] != "ajukan" || got[1] != "setujui" {
		t.Fatalf("manager: %v", got)
	}
	if got := names(Actor{Roles: []string{"staff"}}); len(got) != 1 || got[0] != "ajukan" {
		t.Fatalf("staff: %v", got)
	}
	if got := names(Actor{Roles: []string{"owner"}}); len(got) != 1 { // creator only: the owner holds no role here
		t.Fatalf("owner: %v", got)
	}
	if PersonTransitions(Actor{}, &meta.Model{}) != nil {
		t.Fatal("a model without workflow has transitions")
	}
}

// MayRunFlow is what RunFlow allows (contract 0133 §4): a connector flow only for the owner.
func TestMayRunFlow(t *testing.T) {
	e, owner := setup(t)
	reg := e.Reg()
	morning, wa := reg.Flows["morning_follow_up"], reg.Flows["whatsapp_to_lead"]
	if morning == nil || wa == nil {
		t.Fatal("the catalogue's flows moved")
	}
	mgr := Actor{Org: owner.Org, ID: "mgr@saga.co.id", UserName: "USR-002", Roles: []string{"sales_manager"}, Human: true}
	if !e.MayRunFlow(owner, morning) || !e.MayRunFlow(owner, wa) || !e.MayRunFlow(mgr, morning) || e.MayRunFlow(mgr, wa) || e.MayRunFlow(owner, nil) {
		t.Fatal("MayRunFlow")
	}
	if _, err := e.RunFlow(context.Background(), mgr, "whatsapp_to_lead", map[string]any{}); err == nil {
		t.Fatal("RunFlow ran a connector flow MayRunFlow refuses")
	}
	if _, _, ok := e.FlowRecordEvent(owner, morning); ok {
		t.Fatal("a scheduled flow takes its event from a record")
	}
}
