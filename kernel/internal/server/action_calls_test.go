package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/jobs"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// Contract 0139: action calls. testdata/action-calls holds mock Biteship and Flip connectors (their real actions'
// shapes on test hosts) and crm models and flows that use their answers: a shipment's "Cek ongkir" and "Pesan kurir"
// buttons (flow actions), a payout line's "Cek rekening" button, and a payout batch whose save checks each line in
// turn (a call with answer: in a top-level for_each). The vendors are a fake transport routed by path.

const (
	biteshipKey = "biteship_test.kunci-rahasia-0139"
	flipKey     = "JDJ5JDEzJGZsaXAtcmFoYXNpYS0wMTM5"
)

type vendorReq struct {
	path string
	body map[string]any
	auth string
}

// routeVendor answers each request with answer(path, body, n), n counting the requests to that path from 0; a delay
// waits (or ends with the request's context, as a real network would).
type routeVendor struct {
	mu     sync.Mutex
	reqs   []vendorReq
	answer func(path string, body map[string]any, n int) (status int, answer string, delay time.Duration)
}

func (*routeVendor) EgressExempt() {}

func (v *routeVendor) RoundTrip(r *http.Request) (*http.Response, error) {
	var body map[string]any
	if r.Body != nil {
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &body)
	}
	v.mu.Lock()
	n := 0
	for _, q := range v.reqs {
		if q.path == r.URL.Path {
			n++
		}
	}
	v.reqs = append(v.reqs, vendorReq{path: r.URL.Path, body: body, auth: r.Header.Get("Authorization")})
	fn := v.answer
	v.mu.Unlock()
	status, answer, delay := fn(r.URL.Path, body, n)
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(answer)), Request: r}, nil
}

func (v *routeVendor) set(fn func(path string, body map[string]any, n int) (int, string, time.Duration)) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.answer = fn
}

func (v *routeVendor) sentTo(path string) []vendorReq {
	v.mu.Lock()
	defer v.mu.Unlock()
	var out []vendorReq
	for _, q := range v.reqs {
		if q.path == path {
			out = append(out, q)
		}
	}
	return out
}

const ratesPath, ordersPath, inquiryPath = "/v1/rates/couriers", "/v1/orders", "/v2/disbursement/bank-account-inquiry"

// ratesAnswer is Biteship's rates answer; a courier name carries the API key, which must never reach a record.
func ratesAnswer() string {
	return `{"success": true, "object": "courier_pricing", "pricing": [
		{"courier_code": "jne", "courier_service_code": "reg", "courier_name": "JNE ` + biteshipKey + `", "price": 18000, "duration": "2 - 3 hari"},
		{"courier_code": "sicepat", "courier_service_code": "best", "courier_name": "SiCepat", "price": 21500, "duration": "1 hari"}]}`
}

func actionCallsEnv(t *testing.T) (*env, *routeVendor) {
	t.Helper()
	return actionCallsEnvCfg(t, nil)
}

// actionCallsEnvCfg is actionCallsEnv with a last change to the kernel's Config (its business clock).
func actionCallsEnvCfg(t *testing.T, cfgMut func(*Config)) (*env, *routeVendor) {
	t.Helper()
	t.Setenv("RANGKA_MASTER_KEY", testKEK(t))
	t.Setenv("RANGKA_MASTER_KEY_FILE", "")
	e := newEnvCfg(t, false, func(dir string) (string, string) {
		for _, p := range []string{testdb.Catalogue("apps"), testdb.Catalogue("fixtures"), testdb.Catalogue("sites"), testdb.Sibling(t, "rangka-connectors")} {
			if out, err := exec.Command("cp", "-r", p, filepath.Join(dir, filepath.Base(p))).CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
		}
		apps, site := filepath.Join(dir, "apps"), filepath.Join(dir, "sites", "kopi-senja")
		p := filepath.Join(site, "system.rk")
		b, _ := os.ReadFile(p)
		os.WriteFile(p, []byte(strings.Replace(string(b), "secrets: {driver: env}", "secrets: {driver: db}", 1)), 0o644)
		for _, kind := range []string{"models", "flows"} {
			files, _ := filepath.Glob(filepath.Join("..", "..", "testdata", "action-calls", "crm", kind, "*.rk"))
			for _, f := range files {
				if out, err := exec.Command("cp", f, filepath.Join(apps, "crm", kind)).CombinedOutput(); err != nil {
					t.Fatalf("%v: %s", err, out)
				}
			}
		}
		for _, c := range []string{"biteship_mock", "flip_mock"} {
			src := filepath.Join("..", "..", "testdata", "action-calls", "connectors", c)
			if out, err := exec.Command("cp", "-r", src, filepath.Join(filepath.Dir(apps), "rangka-connectors", c)).CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
		}
		return apps, site
	}, cfgMut)
	v := &routeVendor{}
	v.set(func(path string, body map[string]any, n int) (int, string, time.Duration) {
		switch path {
		case ratesPath:
			return 200, ratesAnswer(), 0
		case ordersPath:
			return 200, `{"success": true, "id": "5dd599ebdefcd4158eb8470b", "reference_id": "` + sv(body["reference_id"]) + `", "price": 18500, "status": "confirmed",
				"courier": {"company": "` + sv(body["courier_company"]) + `", "type": "` + sv(body["courier_type"]) + `", "waybill_id": "JNE00123", "tracking_id": "trk1"}}`, 0
		case inquiryPath:
			return 200, `{"bank_code": "bca", "account_number": "` + sv(body["account_number"]) + `", "account_holder": "PT KOPI SENJA", "status": "SUCCESS"}`, 0
		}
		return 404, `{}`, 0
	})
	e.s.Connectors.HTTP = &http.Client{Transport: v, Timeout: 10 * time.Second}
	e.login()
	e.must(204, "PUT", "/api/v1/connectors/biteship_mock/auth/api_key", map[string]any{"value": biteshipKey})
	e.must(204, "PUT", "/api/v1/connectors/flip_mock/auth/secret_key", map[string]any{"value": flipKey})
	return e, v
}

func sv(v any) string {
	s, _ := v.(string)
	return s
}

func (e *env) shipment() string {
	e.t.Helper()
	return e.must(201, "POST", "/api/v1/r/shipment", map[string]any{"destination_postal_code": "40115", "parcel_weight": 1200, "package_value": 250000}).JSON["name"].(string)
}

func auditRows(e *env, kind string) []map[string]any {
	e.t.Helper()
	res := e.sql("select coalesce(data::text, '{}'), summary from rk_audit where kind = $1 order by id", kind)
	var out []map[string]any
	for _, r := range res.Rows {
		m := map[string]any{}
		json.Unmarshal([]byte(r[0].(string)), &m)
		m["_detail"] = r[1]
		out = append(out, m)
	}
	return out
}

// Biteship: "Cek ongkir" waits for the rates within the press and writes them as rows to pick from; the person picks
// one; "Pesan kurir" books that courier and writes Biteship's order back. Only declared output fields reach the flow,
// scrubbed: the API key in a courier name never lands on the record.
func TestActionCallBiteshipRatesThenBook(t *testing.T) {
	e, v := actionCallsEnv(t)
	s := e.shipment()
	r := e.must(200, "POST", "/api/v1/r/shipment/"+s+"/actions/cek_ongkir", map[string]any{})
	if r.JSON["message"] != "Ada 2 pilihan kurir" || r.JSON["waiting_call"] != nil {
		t.Fatalf("cek ongkir: %s", r.Body)
	}
	rates := get(r.JSON, "record", "rates").([]any)
	if len(rates) != 2 || get(rates[0], "courier_company") != "jne" || get(rates[0], "courier_service") != "reg" || get(rates[0], "price") != float64(18000) ||
		get(rates[1], "courier_company") != "sicepat" || get(rates[1], "price") != float64(21500) || get(rates[1], "duration") != "1 hari" {
		t.Fatalf("rates on the record: %v", rates)
	}
	steps := strings.Join(toStrings(get(r.JSON, "flow", "steps")), " | ")
	if !strings.Contains(steps, "1: call biteship_mock.get_rates (waiting for the answer, job") || !strings.Contains(steps, "3: update shipment") {
		t.Fatalf("steps: %s", steps)
	}
	sent := v.sentTo(ratesPath)
	if len(sent) != 1 || sent[0].auth != biteshipKey || sent[0].body["destination_postal_code"] != float64(40115) {
		t.Fatalf("rates request: %+v", sent)
	}
	if items, _ := sent[0].body["items"].([]any); len(items) != 1 || get(items[0], "weight") != float64(1200) || get(items[0], "value") != float64(250000) {
		t.Fatalf("items sent: %v", sent[0].body["items"])
	}
	// the answer, the resumed job's args and the audit never hold the key
	if n := e.scalar("select count(*) from rk_jobs where args::text like '%' || $1 || '%' or coalesce(result::text, '') like '%' || $1 || '%'", biteshipKey); n != int64(0) {
		t.Fatalf("%v jobs hold the API key", n)
	}
	if n := e.scalar("select count(*) from rk_audit where coalesce(data::text, '') like '%' || $1 || '%'", biteshipKey); n != int64(0) {
		t.Fatalf("%v audit rows hold the API key", n)
	}
	if a := auditRows(e, "flow.call_answered"); len(a) != 1 || a[0]["flow"] != "shipment_rates" || a[0]["call"] != "biteship_mock.get_rates" || a[0]["step"] != "1" {
		t.Fatalf("flow.call_answered: %v", a)
	}
	if a := auditRows(e, "connector.call"); len(a) != 1 || a[0]["action"] != "get_rates" {
		t.Fatalf("connector.call: %v", a)
	}
	// booking before picking does nothing
	if r := e.do("POST", "/api/v1/r/shipment/"+s+"/actions/pesan_kurir", map[string]any{}); r.Status != 409 {
		t.Fatalf("book without a courier: %d %s", r.Status, r.Body)
	}
	e.must(200, "PATCH", "/api/v1/r/shipment/"+s, map[string]any{"courier_company": "jne", "courier_service": "reg"})
	r = e.must(200, "POST", "/api/v1/r/shipment/"+s+"/actions/pesan_kurir", map[string]any{})
	rec := r.JSON["record"].(map[string]any)
	if r.JSON["message"] != "Kurir dipesan, resi JNE00123" || rec["shipment_ref"] != "5dd599ebdefcd4158eb8470b" || rec["waybill"] != "JNE00123" ||
		rec["price"] != float64(18500) || rec["quoted_price"] != float64(18000) || rec["status"] != "confirmed" {
		t.Fatalf("booked: %s", r.Body)
	}
	orders := v.sentTo(ordersPath)
	if len(orders) != 1 || orders[0].body["reference_id"] != s || orders[0].body["courier_company"] != "jne" || orders[0].body["courier_type"] != "reg" {
		t.Fatalf("order request: %+v", orders)
	}
	// booked: the button is gone (if:), and a press is refused
	if r := e.do("POST", "/api/v1/r/shipment/"+s+"/actions/pesan_kurir", map[string]any{}); r.Status != 409 || len(v.sentTo(ordersPath)) != 1 {
		t.Fatalf("second booking: %d %s", r.Status, r.Body)
	}
}

// A refused rates call runs on_fail (the reason lands on the shipment, the press answers 200); a refused booking has
// no on_fail, so the press fails with 502 call_failed, the run fails (flow.call_failed, error log) and the shipment
// keeps no order. An answer above 64 KB counts as failed (answer_too_large).
func TestActionCallBiteshipFailures(t *testing.T) {
	e, v := actionCallsEnv(t)
	s := e.shipment()
	v.set(func(path string, body map[string]any, n int) (int, string, time.Duration) {
		if path == ratesPath {
			return 400, `{"success": false, "error": "Kode pos tujuan tidak ditemukan", "code": 40001001}`, 0
		}
		return 422, `{"success": false, "error": "Kurir tidak melayani rute ini"}`, 0
	})
	r := e.must(200, "POST", "/api/v1/r/shipment/"+s+"/actions/cek_ongkir", map[string]any{})
	rec := r.JSON["record"].(map[string]any)
	if r.JSON["message"] != "Cek ongkir gagal" || !strings.Contains(sv(rec["rates_error"]), "HTTP 400") || !strings.Contains(sv(rec["rates_error"]), "Kode pos tujuan tidak ditemukan") ||
		get(r.JSON, "flow", "call_failed") != true {
		t.Fatalf("refused rates: %s", r.Body)
	}
	if a := auditRows(e, "flow.call_failed"); len(a) != 1 || a[0]["code"] != "call_failed" || a[0]["status"] != float64(400) || a[0]["resume_job"] == nil {
		t.Fatalf("flow.call_failed with on_fail: %v", a)
	}
	e.must(200, "PATCH", "/api/v1/r/shipment/"+s, map[string]any{"courier_company": "jne", "courier_service": "reg"})
	v.set(func(path string, body map[string]any, n int) (int, string, time.Duration) {
		if path == ratesPath {
			return 200, ratesAnswer(), 0
		}
		return 422, `{"success": false, "error": "Kurir tidak melayani rute ini"}`, 0
	})
	e.must(200, "POST", "/api/v1/r/shipment/"+s+"/actions/cek_ongkir", map[string]any{})
	r = e.do("POST", "/api/v1/r/shipment/"+s+"/actions/pesan_kurir", map[string]any{})
	if r.Status != 502 || errCode(r) != "call_failed" || !strings.Contains(get(r.JSON, "error", "message").(string), "Kurir tidak melayani rute ini") {
		t.Fatalf("refused booking: %d %s", r.Status, r.Body)
	}
	if rec := e.must(200, "GET", "/api/v1/r/shipment/"+s, nil).JSON; rec["shipment_ref"] != "" || rec["waybill"] != "" {
		t.Fatalf("a refused booking wrote the shipment: %v", rec)
	}
	if a := auditRows(e, "flow.call_failed"); len(a) != 2 || a[1]["flow"] != "shipment_book" || a[1]["resume_job"] != nil || !strings.Contains(sv(a[1]["_detail"]), "run dihentikan") {
		t.Fatalf("flow.call_failed without on_fail: %v", a)
	}
	if n := e.scalar("select count(*) from rk_error_groups where org_id = 'kopi-senja' and source = 'flow' and kind = 'shipment_book' and code = 'call_failed'"); n == int64(0) {
		t.Fatal("the failed run is not in the error log")
	}
	// an answer above 64 KB: answer_too_large, on_fail
	big := `{"pricing": [` + strings.Repeat(`{"courier_code": "jne", "courier_service_code": "reg", "price": 1, "duration": "`+strings.Repeat("x", 1000)+`"},`, 70) + `{}]}`
	v.set(func(path string, body map[string]any, n int) (int, string, time.Duration) { return 200, big, 0 })
	r = e.must(200, "POST", "/api/v1/r/shipment/"+e.shipment()+"/actions/cek_ongkir", map[string]any{})
	if !strings.Contains(sv(get(r.JSON, "record", "rates_error")), "lebih dari 64 KB") {
		t.Fatalf("too large: %s", r.Body)
	}
	// written back, an answer meets the field's type like any value: a price that is no number fails the resumed
	// part of the run, which the press answers as 422 flow_failed
	v.set(func(path string, body map[string]any, n int) (int, string, time.Duration) {
		return 200, `{"pricing": [{"courier_code": "jne", "courier_service_code": "reg", "price": "murah", "duration": "1 hari"}]}`, 0
	})
	s3 := e.shipment()
	r = e.do("POST", "/api/v1/r/shipment/"+s3+"/actions/cek_ongkir", map[string]any{})
	if r.Status != 422 || errCode(r) != "flow_failed" || !strings.Contains(sv(get(r.JSON, "error", "message")), "price needs a number") {
		t.Fatalf("a price that is no number: %d %s", r.Status, r.Body)
	}
	if rec := e.must(200, "GET", "/api/v1/r/shipment/"+s3, nil).JSON; len(rec["rates"].([]any)) != 0 {
		t.Fatalf("rates written: %v", rec["rates"])
	}
}

// A vendor slower than the step's timeout (3s): the press answers 202 with waiting_call and the record as it is; the
// call goes on as a queued job and the run finishes in the background with the answer.
func TestActionCallSlowVendorGoesOnInBackground(t *testing.T) {
	e, v := actionCallsEnv(t)
	s := e.shipment()
	v.set(func(path string, body map[string]any, n int) (int, string, time.Duration) {
		if n == 0 {
			return 200, ratesAnswer(), 5 * time.Second
		}
		return 200, ratesAnswer(), 0
	})
	start := time.Now()
	r := e.must(202, "POST", "/api/v1/r/shipment/"+s+"/actions/cek_ongkir", map[string]any{})
	if r.JSON["waiting_call"] == nil || len(get(r.JSON, "record", "rates").([]any)) != 0 || !strings.HasPrefix(r.Header.Get("Location"), "/api/v1/system/jobs/") {
		t.Fatalf("slow press: %s", r.Body)
	}
	if d := time.Since(start); d > 6*time.Second {
		t.Fatalf("the press waited %s", d)
	}
	for i := 0; i < 400; i++ {
		if rec := e.must(200, "GET", "/api/v1/r/shipment/"+s, nil).JSON; len(rec["rates"].([]any)) == 2 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("the answer never reached the shipment")
}

// Flip: saving a batch checks its lines one call after the other (a call with answer: in a top-level for_each); a line
// Flip refuses gets the reason and the next line is still checked. "Cek rekening" on one line and a run by hand
// (POST /flows/{name}/run) wait for the answer within the request. The secret key never reaches a record.
func TestActionCallFlipInquiry(t *testing.T) {
	e, v := actionCallsEnv(t)
	v.set(func(path string, body map[string]any, n int) (int, string, time.Duration) {
		if body["account_number"] == "999" {
			return 422, `{"code": "VALIDATION_ERROR", "errors": [{"attribute": "account_number", "message": "Nomor rekening tidak valid"}]}`, 0
		}
		holder := map[string]string{"111": "BUDI SANTOSO", "222": "SITI " + flipKey}[sv(body["account_number"])]
		return 200, `{"bank_code": "bca", "account_number": "` + sv(body["account_number"]) + `", "account_holder": "` + holder + `", "status": "SUCCESS"}`, 0
	})
	var lines []string
	for _, acct := range []string{"111", "999", "222"} {
		lines = append(lines, e.must(201, "POST", "/api/v1/r/payout_line", map[string]any{"batch": "B1", "bank_code": "bca", "account_number": acct, "account_holder": "Budi"}).JSON["name"].(string))
	}
	batch := e.must(201, "POST", "/api/v1/r/payout_batch", map[string]any{"code": "B1"}).JSON["name"].(string)
	var recs []map[string]any
	for i := 0; i < 400; i++ {
		if b := e.must(200, "GET", "/api/v1/r/payout_batch/"+batch, nil).JSON; b["checked"] == float64(3) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	for _, l := range lines {
		recs = append(recs, e.must(200, "GET", "/api/v1/r/payout_line/"+l, nil).JSON)
	}
	if recs[0]["bank_holder"] != "BUDI SANTOSO" || recs[0]["inquiry_status"] != "SUCCESS" || recs[0]["payable"] != true {
		t.Fatalf("line 1: %v", recs[0])
	}
	if recs[1]["bank_holder"] != "" || recs[1]["inquiry_status"] != "gagal: call_failed" || recs[1]["payable"] != false {
		t.Fatalf("line 2 (refused): %v", recs[1])
	}
	if h := sv(recs[2]["bank_holder"]); strings.Contains(h, flipKey) || !strings.HasPrefix(h, "SITI ") {
		t.Fatalf("line 3 holder %q", h)
	}
	sent := v.sentTo(inquiryPath)
	if len(sent) != 3 || sent[0].body["inquiry_key"] != "INQ-"+lines[0] || sent[2].body["account_number"] != "222" || !strings.HasPrefix(sent[0].auth, "Basic ") {
		t.Fatalf("inquiries: %+v", sent)
	}
	if b := e.must(200, "GET", "/api/v1/r/payout_batch/"+batch, nil).JSON; b["checked"] != float64(3) {
		t.Fatalf("batch: %v", b)
	}
	// the button on one line
	e.sql("update r_payout_line set bank_holder = '', inquiry_status = '' where name = $1", lines[0])
	r := e.must(200, "POST", "/api/v1/r/payout_line/"+lines[0]+"/actions/cek_rekening", map[string]any{})
	if r.JSON["message"] != "Nama di bank: BUDI SANTOSO" || get(r.JSON, "record", "bank_holder") != "BUDI SANTOSO" {
		t.Fatalf("cek rekening: %s", r.Body)
	}
	// a run by hand of the same flow, the event written by the owner
	r = e.must(200, "POST", "/api/v1/flows/payout_line_check/run", map[string]any{"name": lines[2], "account_number": "111", "bank_code": "bca"})
	if r.JSON["returned"] != "Nama di bank: BUDI SANTOSO" || r.JSON["waiting_call"] != nil {
		t.Fatalf("run by hand: %s", r.Body)
	}
	// a member without write on payout_line may not press
	tok := linkToken(t, invite(e, "sari@example.com", "sales_rep"))
	b := browser(e)
	b.must(200, "POST", "/auth/link", map[string]any{"token": tok, "password": "kopi-pagi-123"})
	n := len(v.sentTo(inquiryPath))
	if r := b.do("POST", "/api/v1/r/payout_line/"+lines[0]+"/actions/cek_rekening", map[string]any{}); r.Status != 403 || len(v.sentTo(inquiryPath)) != n {
		t.Fatalf("member press: %d %s", r.Status, r.Body)
	}
}

// The call job's handler run twice for the same job (a worker that died after the answer, before the job was marked
// done) resumes the run once: the resuming flow job's unique key is the call job's.
func TestActionCallResumesOnce(t *testing.T) {
	e, _ := actionCallsEnv(t)
	line := e.must(201, "POST", "/api/v1/r/payout_line", map[string]any{"batch": "B9", "bank_code": "bca", "account_number": "111"}).JSON["name"].(string)
	e.s.Engine.RunJob = nil // the request does not drive: the call stays queued (due only after the press's grace)
	r := e.must(202, "POST", "/api/v1/r/payout_line/"+line+"/actions/cek_rekening", map[string]any{})
	id := int64(r.JSON["waiting_call"].(float64))
	res := e.sql("select args from rk_jobs where id = $1", id)
	j := &jobs.Job{ID: id, Kind: "call", Org: "kopi-senja", Args: res.Rows[0][0].(map[string]any), Attempt: 1, MaxAttempts: 3}
	ctx := context.Background()
	a, err := e.s.runCallJob(ctx, j)
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.s.runCallJob(ctx, j)
	if err != nil {
		t.Fatal(err)
	}
	if get(a, "resume_job") == nil || get(a, "resume_job") != get(b, "resume_job") {
		t.Fatalf("resume jobs %v and %v", get(a, "resume_job"), get(b, "resume_job"))
	}
	if n := e.scalar("select count(*) from rk_jobs where kind = 'flow' and args->>'flow' = 'payout_line_check'"); n != int64(1) {
		t.Fatalf("%v resuming jobs", n)
	}
	if a := auditRows(e, "flow.call_answered"); len(a) == 0 {
		t.Fatal("no flow.call_answered")
	}
}

// Contract 0139 §3 with 0025: the transaction of each part of a run loses a race once (SQLSTATE 40001 raised by a
// trigger the first time, counted by a sequence, which a rollback does not undo): the press's part when it queues the
// call, the resumed part when it writes the answer back. Each part runs again from scratch; the vendor is asked once,
// one call job and one resuming flow job exist, the run resumes once, and the press answers as without the retries.
func TestActionCallRetriedTransactions(t *testing.T) {
	e, v := actionCallsEnv(t)
	line := e.must(201, "POST", "/api/v1/r/payout_line", map[string]any{"batch": "B7", "bank_code": "bca", "account_number": "111"}).JSON["name"].(string)
	e.sql(`create sequence lose_call_seq`)
	e.sql(`create sequence lose_resume_seq`)
	e.sql(`create function lose_once() returns trigger language plpgsql as $$
		begin
			if nextval(tg_argv[0]::regclass) = 1 then
				raise exception 'lost the race (test)' using errcode = '40001';
			end if;
			return new;
		end $$`)
	e.sql(`create trigger lose_call before insert on rk_jobs for each row when (new.kind = 'call') execute function lose_once('lose_call_seq')`)
	e.sql(`create trigger lose_resume before update on r_payout_line for each row when (new.bank_holder <> '') execute function lose_once('lose_resume_seq')`)
	r := e.must(200, "POST", "/api/v1/r/payout_line/"+line+"/actions/cek_rekening", map[string]any{})
	if r.JSON["message"] != "Nama di bank: PT KOPI SENJA" || get(r.JSON, "record", "bank_holder") != "PT KOPI SENJA" || r.JSON["waiting_call"] != nil {
		t.Fatalf("press: %s", r.Body)
	}
	for _, seq := range []string{"lose_call_seq", "lose_resume_seq"} {
		if n := e.scalar("select last_value from " + seq); n != int64(2) {
			t.Fatalf("%s at %v: the part did not lose once and run again", seq, n)
		}
	}
	if n := len(v.sentTo(inquiryPath)); n != 1 {
		t.Fatalf("the vendor was asked %d times", n)
	}
	if n := e.scalar("select count(*) from rk_jobs where kind = 'call'"); n != int64(1) {
		t.Fatalf("%v call jobs", n)
	}
	if n := e.scalar("select count(*) from rk_jobs where kind = 'flow' and args->>'flow' = 'payout_line_check'"); n != int64(1) {
		t.Fatalf("%v resuming jobs", n)
	}
	for kind, want := range map[string]int{"connector.queued": 1, "connector.call": 1, "flow.call_answered": 1} {
		if a := auditRows(e, kind); len(a) != want {
			t.Fatalf("%s: %d rows, want %d: %v", kind, len(a), want, a)
		}
	}
	if l := e.must(200, "GET", "/api/v1/r/payout_line/"+line, nil).JSON; l["bank_holder"] != "PT KOPI SENJA" || l["inquiry_status"] != "SUCCESS" || l["payable"] != true {
		t.Fatalf("line: %v", l)
	}
}

// serve --dev-open --today with action calls: the business clock runs from 3 November (10:00 WIB, ticking), the
// database's from today. The jobs a run queues (the call, the flow job that resumes it) are due on the database's
// clock, so a person's press still waits for its answer and a call left to the workers is not due before the press's
// grace; the resumed part writes the business date (today()), as the first part would.
func TestActionCallBusinessClockToday(t *testing.T) {
	anchor, start := time.Date(2026, 11, 3, 3, 0, 0, 0, time.UTC), time.Now()
	e, v := actionCallsEnvCfg(t, func(c *Config) { c.Now = func() time.Time { return anchor.Add(time.Since(start)) } })
	if got := e.s.Engine.Today(); got != "2026-11-03" {
		t.Fatalf("Engine.Today = %s", got)
	}
	line := func(acct string) string {
		return e.must(201, "POST", "/api/v1/r/payout_line", map[string]any{"batch": "B3", "bank_code": "bca", "account_number": acct}).JSON["name"].(string)
	}
	// a press the request drives: answered within it, the date of the business day on the line
	a := line("111")
	r := e.must(200, "POST", "/api/v1/r/payout_line/"+a+"/actions/cek_rekening", map[string]any{})
	if r.JSON["waiting_call"] != nil || get(r.JSON, "record", "checked_on") != "2026-11-03" || get(r.JSON, "record", "bank_holder") != "PT KOPI SENJA" {
		t.Fatalf("press: %s", r.Body)
	}
	// a press the request does not drive: the call is due after the press's wait and grace on the database's clock,
	// not at once (a due time on the business clock, weeks ago, would hand it to the workers straight away)
	b := line("222")
	e.s.Engine.RunJob = nil
	r = e.must(202, "POST", "/api/v1/r/payout_line/"+b+"/actions/cek_rekening", map[string]any{})
	id := int64(r.JSON["waiting_call"].(float64))
	if late := e.scalar("select scheduled_at > now() + interval '5 seconds' and scheduled_at < now() + interval '1 minute' from rk_jobs where id = $1", id); late != true {
		t.Fatalf("call job %d due at %v", id, e.scalar("select scheduled_at::text from rk_jobs where id = $1", id))
	}
	ctx := context.Background()
	if o, err := e.s.Queue.RunNow(ctx, id, 5*time.Second); err != nil || o.State != "completed" {
		t.Fatalf("call job: %+v %v", o, err)
	}
	res := e.sql("select id, scheduled_at <= now() + interval '1 second' from rk_jobs where kind = 'flow' and args->>'flow' = 'payout_line_check' and args->'event'->>'name' = $1", b)
	if len(res.Rows) != 1 || res.Rows[0][1] != true {
		t.Fatalf("resuming job: %v", res.Rows)
	}
	if o, err := e.s.Queue.RunNow(ctx, res.Rows[0][0].(int64), 5*time.Second); err != nil || o.State != "completed" {
		t.Fatalf("resuming job: %+v %v", o, err)
	}
	if l := e.must(200, "GET", "/api/v1/r/payout_line/"+b, nil).JSON; l["checked_on"] != "2026-11-03" || l["bank_holder"] != "PT KOPI SENJA" {
		t.Fatalf("line resumed by the queue: %v", l)
	}
	if n := len(v.sentTo(inquiryPath)); n != 2 {
		t.Fatalf("the vendor was asked %d times", n)
	}
}
