package api

import (
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

func TestPortalPhone(t *testing.T) {
	for in, want := range map[string]string{"0812-3456-7890": "+6281234567890", "62 812 3456 7890": "+6281234567890",
		"(021) 555.1234": "+62215551234", "+44 20 7946 0958": "+442079460958", "+12345678": "+12345678",
		"+62 0812 3456 7890": "+6281234567890", "62 0812 3456 7890": "+6281234567890", "0062 812 3456 7890": "+6281234567890",
		"0062 0812 3456 7890": "+6281234567890", "0065 6123 4567": "+6561234567", "+62 00812 3456 7890": "+62081234567890"} {
		if got, ok := portalPhone(in); !ok || got != want {
			t.Errorf("%q = %q %v, want %q", in, got, ok, want)
		}
	}
	for _, bad := range []string{"", "812345678", "+1234567", "+0812345678", "+1234567890123456", "08x2", "０８１２３４５６７８", "00", "000812345678"} {
		if _, ok := portalPhone(bad); ok {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestPortalEmailName(t *testing.T) {
	if got, ok := portalEmail(" Budi@Contoh.ID "); !ok || got != "budi@contoh.id" {
		t.Errorf("email = %q %v", got, ok)
	}
	for _, bad := range []string{"a@b", "a@@b.id", "a b@c.id", "@c.id", "", strings.Repeat("a", 250) + "@b.id"} {
		if _, ok := portalEmail(bad); ok {
			t.Errorf("email %q accepted", bad)
		}
	}
	if got, ok := portalName("  Budi "); !ok || got != "Budi" {
		t.Errorf("name = %q %v", got, ok)
	}
	for _, bad := range []string{"B", "", strings.Repeat("x", 61), "Bu\x07di", "Bu\ndi"} {
		if _, ok := portalName(bad); ok {
			t.Errorf("name %q accepted", bad)
		}
	}
	if _, ok := portalName(strings.Repeat("é", 60)); !ok {
		t.Error("60 runes refused")
	}
}

func TestPortalVisitorInput(t *testing.T) {
	k := func(f string, req bool) meta.PortalVisitorKey { return meta.PortalVisitorKey{Field: f, Required: req} }
	p := &meta.Portal{Type: "catalogue", Visitor: meta.PortalVisitor{Name: k("customer_name", true), Phone: k("customer_phone", true)}}
	in := map[string]any{}
	if _, perr := portalVisitorInput(p, map[string]any{"visitor": map[string]any{"name": "Budi"}}, in); perr == nil || perr.code != "visitor_required" || perr.key != "phone" {
		t.Fatalf("missing phone: %+v", perr)
	}
	if _, perr := portalVisitorInput(p, map[string]any{"visitor": map[string]any{"name": "Budi", "phone": "12"}}, in); perr == nil || perr.code != "visitor_phone" || perr.key != "phone" {
		t.Fatalf("bad phone: %+v", perr)
	}
	in = map[string]any{}
	phone, perr := portalVisitorInput(p, map[string]any{"visitor": map[string]any{"name": "Budi", "phone": "0812-3456-7890"}}, in)
	if perr != nil || phone != "+6281234567890" || in["customer_phone"] != "+6281234567890" || in["customer_name"] != "Budi" {
		t.Fatalf("ok: %q %+v %v", phone, perr, in)
	}
	op := &meta.Portal{Type: "order_page", Visitor: meta.PortalVisitor{Name: k("tamu", false)}}
	in = map[string]any{}
	if _, perr := portalVisitorInput(op, map[string]any{"guest": "Budi"}, in); perr != nil || in["tamu"] != "Budi" {
		t.Fatalf("guest alias: %+v %v", perr, in)
	}
	in = map[string]any{}
	if _, perr := portalVisitorInput(op, map[string]any{}, in); perr != nil || len(in) != 0 {
		t.Fatalf("empty: %+v %v", perr, in)
	}
}

func TestPortalVisitorKept(t *testing.T) {
	k := func(f string, req bool) meta.PortalVisitorKey { return meta.PortalVisitorKey{Field: f, Required: req} }
	p := &meta.Portal{Type: "order_page", Visitor: meta.PortalVisitor{Name: k("tamu", true), Phone: k("hp", true), Email: k("surel", false)}}
	in := map[string]any{}
	portalVisitorKept(p, map[string]any{}, in) // required phone and name missing: nothing kept, nothing refused
	if len(in) != 0 {
		t.Fatalf("empty: %v", in)
	}
	in = map[string]any{}
	portalVisitorKept(p, map[string]any{"guest": "Budi", "visitor": map[string]any{"phone": "12", "email": 7}}, in)
	if len(in) != 1 || in["tamu"] != "Budi" {
		t.Fatalf("invalid left out: %v", in)
	}
	in = map[string]any{}
	portalVisitorKept(p, map[string]any{"visitor": map[string]any{"name": "Budi", "phone": "0812-3456-7890", "email": "B@c.id"}}, in)
	if in["hp"] != "+6281234567890" || in["surel"] != "b@c.id" || in["tamu"] != "Budi" {
		t.Fatalf("valid kept: %v", in)
	}
}
