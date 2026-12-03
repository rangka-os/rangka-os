package meta

import (
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/rk"
)

// A portal print reads related lists as the kernel, so each must be matched on the document's name (contract 0073 §2).
func TestPortalPrintAnchored(t *testing.T) {
	for _, c := range []struct {
		rel  map[string]Related
		want bool
	}{
		{nil, true},
		{map[string]Related{"cara_bayar": {Model: "cb", Match: map[string]string{"faktur": "name"}}}, true},
		{map[string]Related{"sehari": {Model: "faktur", Range: map[string][2]string{"posting_date": {"posting_date", "posting_date"}}}}, false},
		{map[string]Related{"lain": {Model: "faktur", Match: map[string]string{"customer": "customer"}}}, false},
		{map[string]Related{"a": {Match: map[string]string{"x": "name"}}, "b": {Match: map[string]string{"y": "customer"}}}, false},
	} {
		if got := PortalPrintAnchored(&Print{Related: c.rel}); got != c.want {
			t.Errorf("%v = %v, want %v", c.rel, got, c.want)
		}
	}
}

const katalogRK = `type: catalogue
index: true
model: web_order
label: {id: Katalog, en: Catalogue}
anchor: {model: outlet, field: outlet, title: outlet_name}
menu:
  model: item
  title: item_name
  price: rate
  description: web_description
lines: {field: items, item: item, qty: qty, note: note}
visitor:
  name:  {field: customer_name, required: true}
  phone: {field: customer_phone, required: true}
fulfilment:
  field: fulfilment
  values: [pickup, delivery]
  address: {field: delivery_address, when: delivery}
receipt: [total]
`

const kontakRK = `type: intake
model: lead
label: {id: Hubungi kami, en: Contact us}
intro: {id: "Ceritakan kebutuhan Anda."}
visitor:
  name:  {field: lead_name, required: true}
  email: {field: email}
fields:
  - {field: subject, required: true}
  - {field: message, required: true}
  - {field: budget}
prefill: [subject]
thanks: {id: "Terima kasih."}
daily_max: 200
`

const guestRK = `type: order_page
model: order
anchor: {model: table, field: table}
menu: {model: item}
guest: tamu
`

func loadPortalDoc(t *testing.T, src string) *Portal {
	t.Helper()
	d, err := rk.LoadBytes("p.rk", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	return parsePortal("app", "p", "app/portal/p.rk", d)
}

// Open pages carry the visitor, fulfilment and intake slots of contract 0109.
func TestParsePortalOpen(t *testing.T) {
	k, c, o := loadPortalDoc(t, katalogRK), loadPortalDoc(t, kontakRK), loadPortalDoc(t, guestRK)
	if !k.Open() || !k.Anchored() || k.LinkModel() != "outlet" || !k.Index || k.Visitor.Phone != (PortalVisitorKey{"customer_phone", true}) {
		t.Fatalf("catalogue = %+v", k)
	}
	if k.Fulfil.Field != "fulfilment" || len(k.Fulfil.Values) != 2 || k.Fulfil.AddressField != "delivery_address" || k.Fulfil.AddressWhen != "delivery" || k.MenuDescription != "web_description" {
		t.Fatalf("fulfil = %+v", k.Fulfil)
	}
	if c.DailyMax != 200 || len(c.Inputs) != 3 || !c.Inputs[0].RequiredSet || c.Inputs[2].RequiredSet || c.Prefill[0] != "subject" || c.Thanks.Text() == "" {
		t.Fatalf("intake = %+v", c)
	}
	if c.LinkModel() != "" || c.Anchored() {
		t.Fatal("unanchored intake names no model")
	}
	if o.Visitor.Name != (PortalVisitorKey{Field: "tamu"}) {
		t.Fatalf("guest alias = %+v", o.Visitor)
	}
	if len(c.Fields) != 0 || !c.Visitor.Declared() || o.Open() || o.LinkModel() != "table" {
		t.Fatalf("fields/declared/order_page: %+v", c)
	}
	for _, n := range []int{0, -1, 2001} {
		c.Raw["daily_max"] = n
		if p := parsePortal("a", "p", "f", &rk.Doc{Data: c.Raw}); p.DailyMax != 200 {
			t.Errorf("daily_max %d parsed as %d", n, p.DailyMax)
		}
	}
}
