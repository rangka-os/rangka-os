package server

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/connectors"
)

// Contract 0161: a connector sends its bot token in the URL path (Telegram Bot API). A mock Telegram listens on
// loopback TLS under the name of its test certificate (example.com, resolved to 127.0.0.1 by the egress guard's
// lookup), so the host checks and the company egress policy run as in production. The token reaches the vendor and nothing the kernel stores: not the call's audit, not the job's
// result or errors, not the owner's test result, not the request profiler's rows.

const tgPathToken = "7012345678:AAH-server_Token-0161-qqqq"

const tgPathConnector = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/connector.json
name: x_test
label: {id: Telegram uji}
summary: {id: Penghubung uji yang mengirim token bot di path URL.}
version: 0.1.0
hosts: [example.com]
experimental:
  source: {kind: owner_file}
auth:
  type: token
  fields:
    - {name: bot_token, label: {id: Bot token}, secret: true}
actions:
  - name: send_message
    label: {id: Kirim pesan}
    secret_in_path: auth.bot_token
    request:
      method: POST
      url: https://example.com:PORT/bot{auth.bot_token}/sendMessage
      body: {chat_id: '{input.chat_id}', text: '{input.text}'}
    input:
      - {name: chat_id, type: data, required: true}
      - {name: text, type: data, required: true}
    output: {message_id: result.message_id, chat_id: result.chat.id, via: result.via}
  - name: get_me
    label: {id: Profil bot}
    secret_in_path: auth.bot_token
    request: {method: GET, url: 'https://example.com:PORT/bot{auth.bot_token}/getMe'}
    output: {username: result.username, via: result.via}
`

// mockTelegram answers like the Bot API and echoes the URL it was called on (as a careless vendor might); any other
// token is a 404 whose description quotes the path.
func mockTelegram(t *testing.T) (*httptest.Server, func() []string) {
	var mu sync.Mutex
	seen := []string{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.Path)
		mu.Unlock()
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		via := "https://" + r.Host + r.URL.Path
		switch r.URL.Path {
		case "/bot" + tgPathToken + "/sendMessage":
			fmt.Fprintf(w, `{"ok":true,"result":{"message_id":501,"chat":{"id":42},"via":%q}}`, via)
		case "/bot" + tgPathToken + "/getMe":
			fmt.Fprintf(w, `{"ok":true,"result":{"id":7012345678,"is_bot":true,"username":"toko_bot","via":%q}}`, via)
		default:
			w.WriteHeader(404)
			fmt.Fprintf(w, `{"ok":false,"error_code":404,"description":"Not Found: %s"}`, r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string { mu.Lock(); defer mu.Unlock(); return append([]string{}, seen...) }
}

// toMock is a client that trusts srv's certificate (issued for example.com).
func toMock(srv *httptest.Server) *http.Client {
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
}

func TestConnectorPathSecretNeverStored(t *testing.T) {
	srv, seen := mockTelegram(t)
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	// a company connector (x_test): the owner's test endpoint runs it in the request (contract 0033 §3), through the
	// public egress policy; example.com resolves to the mock, and loopback is allowed for this test only
	e, _ := companyEnvWith(t, false, strings.ReplaceAll(tgPathConnector, "PORT", port), nil)
	_, loop, _ := net.ParseCIDR("127.0.0.1/32")
	e.s.Connectors.Egress = connectors.Egress{Allow: []*net.IPNet{loop}}.WithLookup(func(context.Context, string) ([]string, error) {
		return []string{"127.0.0.1"}, nil
	})
	e.s.Connectors.HTTP = toMock(srv)
	// the owner sets the token while the request profiler records: its value goes to the database as a parameter
	e.must(201, "POST", "/api/v1/system/profiles", map[string]any{"minutes": 5})
	e.must(204, "PUT", "/api/v1/connectors/x_test/auth/bot_token", map[string]any{"value": tgPathToken})

	// the owner's test (a GET, run in the request), still recorded
	res := e.must(200, "POST", "/api/v1/connectors/x_test/test", map[string]any{"action": "get_me"}).JSON
	if !strings.Contains(fmt.Sprint(res), "toko_bot") || strings.Contains(fmt.Sprint(res), tgPathToken) {
		t.Fatalf("test result %v", res)
	}
	e.flushProfiler()

	// a send through the queue, and one with a token the vendor refuses (its 404 quotes the path)
	id := callJob(t, e, "x_test", "send_message", map[string]any{"chat_id": "42", "text": "Pesanan siap"})
	if st, errs := waitJob(t, e, id); st != "completed" {
		t.Fatalf("send job %s: %s", st, errs)
	}
	result := dump(t, e, fmt.Sprintf("select result::text from rk_jobs where id = %d", id))
	if !strings.Contains(result, "501") || !strings.Contains(result, "/bot[redacted:bot_token]/sendMessage") {
		t.Fatalf("job result %s", result)
	}
	e.must(204, "PUT", "/api/v1/connectors/x_test/auth/bot_token", map[string]any{"value": "7012345678:AAH-revoked-0161-pppp"})
	bad := callJob(t, e, "x_test", "send_message", map[string]any{"chat_id": "42", "text": "Pesanan siap"})
	st, errs := waitJob(t, e, bad)
	if st != "discarded" || !strings.Contains(errs, "[redacted:bot_token]") {
		t.Fatalf("refused job %s: %s", st, errs)
	}
	// the vendor did get the token, in the path
	if got := seen(); len(got) != 3 || got[0] != "/bot"+tgPathToken+"/getMe" || got[1] != "/bot"+tgPathToken+"/sendMessage" {
		t.Fatalf("the vendor saw %v", got)
	}

	stored := map[string]string{
		"audit":     dump(t, e, "select kind || summary || coalesce(data::text, '') from rk_audit"),
		"jobs":      dump(t, e, "select args::text || errors::text || coalesce(result::text, '') from rk_jobs"),
		"checks":    dump(t, e, "select coalesce(last_result::text, '') from rk_connector_checks"),
		"profiler":  dump(t, e, "select route || coalesce(statements::text, '') from rk_profile_requests"),
		"dead_jobs": dump(t, e, "select coalesce(string_agg(errors::text, ' '), '') from rk_jobs where state = 'discarded'"),
	}
	if !strings.Contains(stored["audit"], "connector.call") || !strings.Contains(stored["audit"], "connector.error") {
		t.Fatalf("calls not audited: %.1500s", stored["audit"])
	}
	if !strings.Contains(stored["profiler"], "/api/v1/connectors/{connector}/test") || !strings.Contains(stored["profiler"], "/api/v1/connectors/{connector}/auth/{field}") {
		t.Fatalf("the test request was not recorded: %.1500s", stored["profiler"])
	}
	for where, text := range stored {
		for _, secret := range []string{tgPathToken, "AAH-revoked-0161-pppp", url.PathEscape(tgPathToken)} {
			if strings.Contains(text, secret) {
				t.Errorf("%s holds the token: %.2000s", where, text)
			}
		}
	}
}
