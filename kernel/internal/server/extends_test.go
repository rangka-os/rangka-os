package server

import (
	"path/filepath"
	"testing"
)

// Contract 0156: extension points between apps. crm and sales both require core; each extends customer.created with
// a flow and customer's before_save and validate with a script. crm says after: [sales], so although "crm" sorts
// first, sales' extensions run before crm's, both after core's own on: flow. ekstra (not installed) extends the same
// event and never runs.

const extFlowHead = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/flow.json\n"

func extFlow(name, trigger, order, tag string) string {
	return extFlowHead + "name: " + name + "\n" + trigger + "\n" + order + "if: event.customer_name == 'Uji perluasan'\nsteps:\n" +
		"  - {find: customer, where: name == event.name, as: c}\n" +
		"  - update: c\n    set: {city: \"c.city + '>" + tag + "'\"}\n"
}

func extScripts(unit, order string) map[string]string {
	tag := unit[:1]
	return map[string]string{
		"tambal_" + unit + ".rk": scriptHead + "script: tambal_" + unit + "\nextends: customer.before_save\n" + order,
		"tambal_" + unit + ".js": `function before_save(doc, ctx) {
  if (doc.customer_name === "Tambal berurutan") return { city: doc.city + "+` + tag + `" };
}`,
		"tolak_" + unit + ".rk": scriptHead + "script: tolak_" + unit + "\nextends: customer.validate\n" + order,
		"tolak_" + unit + ".js": `function validate(doc, ctx) {
  if (doc.customer_name === "Dua penolak") return { error: "Ditolak ` + unit + `.", field: "customer_name" };
}`,
	}
}

func extendsEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t, false, func(apps, site string) {
		writeTree(t, filepath.Join(apps, "core", "flows"), map[string]string{
			"ext_core.rk": extFlow("ext_core", "on: customer.created", "", "core")})
		writeTree(t, filepath.Join(apps, "crm", "flows"), map[string]string{
			"ext_crm.rk": extFlow("ext_crm", "extends: customer.created", "after: [sales]\n", "crm")})
		writeTree(t, filepath.Join(apps, "sales", "flows"), map[string]string{
			"ext_sales.rk": extFlow("ext_sales", "extends: customer.created", "", "sales")})
		writeTree(t, filepath.Join(apps, "crm", "scripts"), extScripts("crm", "after: [sales]\n"))
		writeTree(t, filepath.Join(apps, "sales", "scripts"), extScripts("sales", ""))
		writeTree(t, filepath.Join(apps, "ekstra"), map[string]string{
			"app.rk": "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.4/app.json\nname: ekstra\nversion: 1.0.0\n" +
				"title: {id: Ekstra}\nrequires: {rangka: '>=0.4', core: ^1.0}\n",
			"flows/ext_ekstra.rk": extFlow("ext_ekstra", "extends: customer.created", "", "ekstra")})
	})
	e.login()
	return e
}

// The acceptance of #367: two apps extending the same event run in declared order, after the model's own flow.
func TestExtensionsRunInDeclaredOrder(t *testing.T) {
	e := extendsEnv(t)
	c := e.must(201, "POST", "/api/v1/r/customer", map[string]any{"customer_name": "Uji perluasan", "city": "Awal"}).JSON
	got := e.scalar("select city from r_customer where org_id = 'kopi-senja' and name = $1", c["name"])
	if got != "Awal>core>sales>crm" {
		t.Fatalf("city after the created flows: %v, want Awal>core>sales>crm (own flow, then sales, then crm after: [sales]; ekstra not installed)", got)
	}
	// before_save extensions chain their patches in the same order
	p := e.must(201, "POST", "/api/v1/r/customer", map[string]any{"customer_name": "Tambal berurutan", "city": "X"}).JSON
	if p["city"] != "X+s+c" {
		t.Fatalf("before_save extensions: city %v, want X+s+c", p["city"])
	}
	// validate extensions: the first in order refuses, so the refusal is sales', and nothing is saved
	er := scriptFailed(t, e.do("POST", "/api/v1/r/customer", map[string]any{"customer_name": "Dua penolak"}), "tolak_sales")
	if er["message"] != "Ditolak sales." {
		t.Fatalf("validate refusal: %v", er)
	}
	if n := e.scalar("select count(*) from r_customer where org_id = 'kopi-senja' and customer_name = 'Dua penolak'"); n != int64(0) {
		t.Fatalf("a refused save wrote %v rows", n)
	}
	info := e.must(200, "GET", "/api/v1/scripts/tolak_crm", nil).JSON
	if info["extends"] != "customer.validate" || info["model"] != "customer" || info["on"] != "validate" {
		t.Fatalf("script info: %v", info)
	}
}

// The canvas draws the extensions on the customer stage with their place in the order, and the catalogue lists what
// each app extends and what extends core's models.
func TestExtensionsCanvasAndCatalogue(t *testing.T) {
	e := extendsEnv(t)
	g := e.must(200, "GET", "/api/v1/processes/core", nil).JSON
	type place struct {
		unit         string
		order, count float64
	}
	ext := map[string]place{}
	extEdges := 0
	for _, nv := range g["nodes"].([]any) {
		n := nv.(map[string]any)
		if x, ok := n["extension"].(map[string]any); ok {
			ext[n["id"].(string)] = place{x["unit"].(string), x["order"].(float64), x["of"].(float64)}
			if x["unit"] == "sales" && get(x, "unit_title", "id") != "Penjualan" {
				t.Errorf("unit title: %v", x)
			}
		}
	}
	for _, ev := range g["edges"].([]any) {
		if ev.(map[string]any)["kind"] == "extension" {
			extEdges++
		}
	}
	want := map[string]place{
		"apps/sales/scripts/tambal_sales.rk#/": {"sales", 1, 2}, "apps/crm/scripts/tambal_crm.rk#/": {"crm", 2, 2},
		"apps/sales/scripts/tolak_sales.rk#/": {"sales", 1, 2}, "apps/crm/scripts/tolak_crm.rk#/": {"crm", 2, 2},
		"apps/sales/flows/ext_sales.rk#/": {"sales", 1, 2}, "apps/crm/flows/ext_crm.rk#/": {"crm", 2, 2},
	}
	if len(ext) != len(want) || extEdges != 3 {
		t.Fatalf("extension nodes %v (%d edges), want %v (3 edges)", ext, extEdges, want)
	}
	for id, w := range want {
		if ext[id] != w {
			t.Errorf("%s: %v, want %v", id, ext[id], w)
		}
	}
	cat := e.must(200, "GET", "/api/v1/catalogue", nil).JSON
	units := map[string]map[string]any{}
	for _, v := range cat["apps"].([]any) {
		units[v.(map[string]any)["name"].(string)] = v.(map[string]any)
	}
	crm := units["crm"]["extends"].([]any)
	if len(crm) != 3 || get(crm, 0, "name") != "ext_crm" || get(crm, 0, "kind") != "flow" || get(crm, 0, "model") != "customer" ||
		get(crm, 0, "event") != "created" || get(crm, 0, "after", 0) != "sales" || get(crm, 0, "model_label", "id") != "Pelanggan" {
		t.Fatalf("crm extends: %v", crm)
	}
	if ek := units["ekstra"]; ek == nil || len(ek["extends"].([]any)) != 1 || ek["installed"] != false {
		t.Fatalf("ekstra: %v", ek)
	}
	by := units["core"]["extended_by"].([]any)
	var seq []string
	for _, x := range by {
		seq = append(seq, x.(map[string]any)["event"].(string)+":"+x.(map[string]any)["unit"].(string))
	}
	wantSeq := []string{"before_save:sales", "before_save:crm", "created:sales", "created:crm", "validate:sales", "validate:crm"}
	if len(seq) != len(wantSeq) {
		t.Fatalf("core extended_by: %v", seq)
	}
	for i := range wantSeq {
		if seq[i] != wantSeq[i] {
			t.Fatalf("core extended_by: %v, want %v", seq, wantSeq)
		}
	}
}
