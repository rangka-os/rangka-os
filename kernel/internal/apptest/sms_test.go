package apptest

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
	"github.com/rangka-os/rangka-os/kernel/internal/server"
)

// Contract 0137 beside 0136 §4: a flow's sms step in a test file queues its call job, run_jobs runs it in the sandbox
// organisation (simulated, nothing sent), and notice: sees the step's notice to the members it names.
func TestSMSInATestFile(t *testing.T) {
	apps, site := copySite(t, map[string]string{
		"modules/kontak/models/customer.rk": `name: customer
label: {id: Pelanggan}
naming: CUST-{####}
title_field: customer_name
fields:
  - {name: customer_name, type: data, label: {id: Nama pelanggan}, required: true, in_list: true}
  - {name: city, type: data, label: {id: Kota}, in_list: true}
  - {name: phone, type: phone, label: {id: Telepon}}
permissions:
  - {role: sales_rep, read: true, create: true, write: true}
  - {role: viewer, read: true}
`,
		"modules/kontak/flows/sms_kota.rk": `name: sms_kota
on: customer.changed
fields: [city]
steps:
  - {notify: phone, channel: sms, template: 'Halo {event.customer_name}, kota kamu kini {event.city}.'}
  - {notify: owner, channel: sms, title: {id: 'SMS ke {event.customer_name}'}, template: 'Kota {event.customer_name} diubah.'}
`,
		"site/system.rk": "db: {driver: postgres}\nnotify:\n  sms: {call: sms_mock.send_sms}\n",
		"rangka-connectors/sms_mock/connector.rk": `name: sms_mock
label: {id: SMS tiruan}
summary: {id: Penghubung SMS tiruan untuk uji.}
version: 1.0.0
hosts: [sms.example.com]
auth:
  type: token
  fields:
    - {name: api_key, label: {id: API key}, secret: true}
actions:
  - name: send_sms
    request:
      method: POST
      url: https://sms.example.com/v1/sms
      headers: {Authorization: 'Bearer {auth.api_key}'}
      body: {to: '{input.to}', message: '{input.text}'}
    input:
      - {name: to, type: phone, required: true}
      - {name: text, type: data, required: true}
`,
		"sms.rk": `name: sms
today: '2026-03-16'
records:
  customer:
    - {name: CUST-S1, customer_name: Bu Sri, city: Bogor, phone: 0812-3456-7890}
cases:
  - name: sms ke pelanggan saat kota berubah
    steps:
      - update: customer/CUST-S1
        set: {city: Depok}
      - run_jobs: true
      - notice: app.kontak.sms_kota
        to: owner
        text: Bu Sri
        equals: 1
`})
	conns := filepath.Join(filepath.Dir(apps), "rangka-connectors")
	reg, rep := meta.ValidateOpts(meta.Options{AppsDir: apps, SiteDir: site, ConnectorsDir: conns}, nil, schema.Embedded())
	if rep.Errors() > 0 {
		var b bytes.Buffer
		rep.Print(&b)
		t.Fatalf("metadata errors:\n%s", b.String())
	}
	type seen struct {
		calls, completed, simulated int64
		input                       string
	}
	var got seen
	fileDone = func(ctx context.Context, x *fileRun) {
		if x.t.Name != "sms" {
			return
		}
		q := func(sql string) any {
			r, err := x.s.DB.Query(ctx, sql, x.org)
			if err != nil || len(r.Rows) == 0 {
				t.Errorf("%s: %v", sql, err)
				return nil
			}
			return r.Rows[0][0]
		}
		got.calls, _ = q("select count(*) from rk_jobs where org_id = $1 and kind = 'call' and args->>'connector' = 'sms_mock'").(int64)
		got.completed, _ = q("select count(*) from rk_jobs where org_id = $1 and kind = 'call' and state = 'completed'").(int64)
		got.simulated, _ = q("select count(*) from rk_audit where org_id = $1 and kind = 'connector.simulated'").(int64)
		got.input, _ = q("select coalesce(string_agg((args->'input')::text, ' '), '') from rk_jobs where org_id = $1 and kind = 'call'").(string)
	}
	defer func() { fileDone = nil }()
	var out bytes.Buffer
	res, err := Run(context.Background(), Options{Registry: reg, Out: &out, DB: dbServer(t), Run: "sms",
		Config: server.Config{AppsDir: apps, SiteDir: site, ConnectorsDir: conns, Schemas: schema.Embedded(), DeployTarget: "dev"}})
	if err != nil {
		t.Fatalf("run: %v\n%s", err, out.String())
	}
	if res.Bad() || res.OK != 1 {
		t.Fatalf("result:\n%s", out.String())
	}
	// one call for the customer's number (the owner's step names no number), run and simulated in the sandbox
	if got.calls != 1 || got.completed != 1 || got.simulated != 1 || !strings.Contains(got.input, `"081234567890"`) || !strings.Contains(got.input, "kota kamu kini Depok") {
		t.Errorf("sms in the sandbox: %+v", got)
	}
}
