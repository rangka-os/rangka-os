package meta

import (
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

// Contract 0157 §1: a connector source and a query source load with no problem and parse into Model.Virtual; a link
// from a stored model to a virtual model is a plain link.
func TestVirtualModelsValid(t *testing.T) {
	reg, rep := ValidateOpts(Options{AppsDir: "../../testdata/virtual-models/apps", SiteDir: "../../testdata/virtual-models/site",
		ConnectorsDir: "../../testdata/virtual-models/connectors"}, nil, schema.Embedded())
	if all := rep.All(); len(all) != 0 {
		t.Fatalf("expected no problems, got %v", all)
	}
	s := reg.Model("stok_marketplace")
	if !s.IsVirtual() || s.Virtual.Source != "connector" || s.Virtual.Connector != "shop_mock" || s.Virtual.Key != "sku" {
		t.Fatalf("stok_marketplace virtual = %+v", s.Virtual)
	}
	v := s.Virtual
	if v.List.Action != "list_products" || v.List.Rows != "products" || v.List.Input["search"] != "q" || v.Get == nil || v.Get.Rows != "product" {
		t.Errorf("calls: %+v %+v", v.List, v.Get)
	}
	if v.Page == nil || v.Page.Input != "page" || v.Page.SizeInput != "per_page" || v.Page.Size != 2 || v.Page.Max != 3 || v.Page.Offset {
		t.Errorf("page: %+v", v.Page)
	}
	if v.Fields["stok"] != "stock.available" || v.Cache != 60*time.Second {
		t.Errorf("fields %v cache %v", v.Fields, v.Cache)
	}
	q := reg.Model("saldo_pelanggan").Virtual
	if q == nil || q.Source != "query" || len(q.Models) != 2 || q.Cache != VirtualDefaultCache {
		t.Fatalf("saldo_pelanggan virtual = %+v", q)
	}
	if reg.Model("faktur").IsVirtual() {
		t.Error("faktur is stored")
	}
}

// The broken fixture raises every virtual model code and Python prints the same.
func TestVirtualModelsBroken(t *testing.T) {
	golden(t, "testdata/broken-virtual-models.expected.txt", Options{AppsDir: "testdata/broken-virtual-models/apps",
		SiteDir: "testdata/broken-virtual-models/site", ConnectorsDir: "testdata/broken-virtual-models/connectors"})
	_, rep := ValidateOpts(Options{AppsDir: "../../testdata/broken-virtual-models/apps", SiteDir: "../../testdata/broken-virtual-models/site",
		ConnectorsDir: "../../testdata/broken-virtual-models/connectors"}, nil, schema.Embedded())
	seen := map[string]int{}
	for _, is := range rep.All() {
		seen[is.Code]++
	}
	for code, n := range map[string]int{"virtual_conflict": 2, "virtual_field": 2, "virtual_key": 2, "virtual_fields": 1, "virtual_input": 3,
		"virtual_connector": 5, "virtual_query": 4, "virtual_link": 3, "virtual_write": 3, "schema": 2} {
		if seen[code] != n {
			t.Errorf("%s raised %d times, want %d", code, seen[code], n)
		}
	}
}

// Input words (contract 0157 §1).
func TestVirtualInputWord(t *testing.T) {
	for in, want := range map[any]string{"q": "q", "name": "name", "filter.status": "filter", "'aktif'": "fixed", int64(3): "fixed", true: "fixed",
		"filter.": "", "cari": "", "'a'b'": "", 2.5: "fixed"} {
		if k, _ := VirtualInputWord(in); k != want {
			t.Errorf("%v: %q, want %q", in, k, want)
		}
	}
	if VirtualFixed("'aktif'") != "aktif" || VirtualFixed(int64(3)) != int64(3) {
		t.Error("VirtualFixed")
	}
}
