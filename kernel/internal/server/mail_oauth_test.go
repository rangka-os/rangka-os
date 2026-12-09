package server

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/mail/mailtest"
)

// mailOAuthConnector is a Google-style mailbox over XOAUTH2 (contract 0091); the servers are auth fields so the test
// can point them at its in-process servers.
const mailOAuthConnector = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/connector.json
name: mail_oauth_test
label: {id: Email OAuth uji}
summary: {id: Kotak surat uji lewat OAuth2.}
version: 1.0.0
auth:
  type: oauth2
  token_url: https://auth.example.com/token
  fields:
    - {name: receive_protocol, required: false}
    - {name: receive_host, required: false}
    - {name: receive_port, required: false}
    - {name: smtp_host, required: false}
    - {name: smtp_port, required: false}
    - {name: username}
    - {name: client_id}
    - {name: client_secret, secret: true}
    - {name: refresh_token, secret: true}
    - {name: access_token, secret: true, required: false}
    - {name: expires_at, required: false}
mail:
  auth: MECH
  receive: {protocol: '{auth.receive_protocol}', host: '{auth.receive_host}', port: '{auth.receive_port}'}
  send: {host: '{auth.smtp_host}', port: '{auth.smtp_port}'}
  username: '{auth.username}'
  from: '{auth.username}'
triggers:
  - {name: email_received, via: poll, every: 2m, action: fetch_email, input: {cursor: cursor}, cursor: cursor,
     for_each: 'messages[]', emit: {message_id: item.message_id}}
actions:
  - {name: fetch_email, mail: fetch, input: [{name: cursor}]}
  - name: send_email
    mail: send
    input: [{name: to, required: true}, {name: subject, required: true}, {name: text}]
`

// mailTokens is the token endpoint: each refresh hands out the next numbered access token.
type mailTokens struct {
	mu        sync.Mutex
	refreshes int
}

func (*mailTokens) EgressExempt() {}

func (v *mailTokens) RoundTrip(r *http.Request) (*http.Response, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	b, _ := io.ReadAll(r.Body)
	answer, status := `{"error":"invalid_grant"}`, 400
	if r.URL.Host == "auth.example.com" && strings.Contains(string(b), "refresh_token=rt-0091-refresh-token") {
		v.refreshes++
		answer, status = fmt.Sprintf(`{"access_token":"%s","expires_in":3600}`, freshToken(v.refreshes)), 200
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(answer)), Request: r}, nil
}

func (v *mailTokens) count() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.refreshes
}

func freshToken(n int) string { return fmt.Sprintf("ya29.fresh-0091-access-token-%d", n) }

const (
	staleToken = "ya29.stale-0091-access-token"
	mailbox    = "toko@kopisenja.id"
)

// Contract 0091 gate: a mailbox connector logs in with the exact XOAUTH2 (or OAUTHBEARER) initial response, refreshes a
// refused token once and tries again, ends connector_needs_auth (token dropped, mail_oauth_refused) when the fresh
// token is refused too, and leaves no token or SASL string in the audit trail, the jobs or the log.
func TestMailConnectorOAuth(t *testing.T) {
	for _, mech := range []string{"xoauth2", "oauthbearer"} {
		t.Run(mech, func(t *testing.T) { testMailOAuth(t, mech) })
	}
}

func testMailOAuth(t *testing.T, mech string) {
	t.Setenv("RANGKA_MASTER_KEY", testKEK(t))
	t.Setenv("RANGKA_MASTER_KEY_FILE", "")
	e := newEnv(t, false, func(apps, site string) {
		p := filepath.Join(site, "system.rk")
		b, _ := os.ReadFile(p)
		os.WriteFile(p, []byte(strings.Replace(string(b), "secrets: {driver: env}", "secrets: {driver: db}", 1)), 0o644)
		dir := filepath.Join(filepath.Dir(apps), "rangka-connectors", "mail_oauth_test")
		os.MkdirAll(dir, 0o755)
		if err := os.WriteFile(filepath.Join(dir, "connector.rk"), []byte(strings.Replace(mailOAuthConnector, "MECH", mech, 1)), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	e.login()
	stopScheduledPolls(t, e)
	ctx := context.Background()
	tokens := &mailTokens{}
	e.s.Connectors.HTTP = &http.Client{Transport: tokens}
	var logMu sync.Mutex
	var logs strings.Builder
	e.s.Connectors.Log = func(format string, args ...any) {
		logMu.Lock()
		defer logMu.Unlock()
		fmt.Fprintf(&logs, format+"\n", args...)
	}
	certs := mailtest.NewTLS(t)
	e.s.Connectors.MailTLS = certs.Client
	box := mailtest.StartIMAP(t, certs, false, mailbox, "unused-imap-password", func(s *mailtest.IMAP) { s.OAuth = true })
	smtp := mailtest.StartSMTP(t, certs, false, mailbox, "unused-smtp-password", func(s *mailtest.SMTP) { s.OAuth = true })
	pop := mailtest.StartPOP3(t, certs, false, mailbox, "unused-pop-password", mailtest.POP3Message{UIDL: "p1", Raw: mailMessage("p1@x.id", "a <a@x.id>", "a", false)})
	box.SetTokens(freshToken(1))
	smtp.SetTokens(freshToken(1))
	pop.SetTokens(freshToken(1))

	set := func(f, v string) {
		e.must(204, "PUT", "/api/v1/connectors/mail_oauth_test/auth/"+f, map[string]any{"value": v})
	}
	for f, v := range map[string]string{"receive_host": "127.0.0.1", "receive_port": fmt.Sprint(box.Port), "smtp_host": "127.0.0.1",
		"smtp_port": fmt.Sprint(smtp.Port), "username": mailbox, "client_id": "client-0091", "client_secret": "cs-0091-client-secret",
		"refresh_token": "rt-0091-refresh-token", "access_token": staleToken, "expires_at": "2099-01-01T00:00:00Z"} {
		set(f, v)
	}
	sasl := func(tok, host string, port int) string {
		if mech == "oauthbearer" {
			return "n,a=" + mailbox + ",\x01host=" + host + "\x01port=" + fmt.Sprint(port) + "\x01auth=Bearer " + tok + "\x01\x01"
		}
		return "user=" + mailbox + "\x01auth=Bearer " + tok + "\x01\x01"
	}

	// the stale token (not yet expired by its date) is refused: one refresh, the same poll logs in with the new one
	res, err := e.s.Connectors.Poll(ctx, "kopi-senja", "mail_oauth_test", "email_received")
	if err != nil || !res.Cursor {
		t.Fatalf("poll: %+v %v", res, err)
	}
	if got, want := box.SASL(), []string{sasl(staleToken, "127.0.0.1", box.Port), sasl(freshToken(1), "127.0.0.1", box.Port)}; fmt.Sprint(got) != fmt.Sprint(want) || tokens.count() != 1 {
		t.Fatalf("imap exchange %q (want %q), refreshes %d", got, want, tokens.count())
	}
	// the fresh token is kept: a send logs in once with it, no refresh
	if st, errs := waitJob(t, e, callJob(t, e, "mail_oauth_test", "send_email", map[string]any{"to": "budi@pelanggan.id", "subject": "PO 77", "text": "Terima kasih"})); st != "completed" {
		t.Fatalf("send: %s %s", st, errs)
	}
	if got := smtp.SASL(); len(got) != 1 || got[0] != sasl(freshToken(1), "127.0.0.1", smtp.Port) || tokens.count() != 1 {
		t.Fatalf("smtp exchange %q, refreshes %d", got, tokens.count())
	}
	if sent := smtp.Sent(); len(sent) != 1 || sent[0].Auth != mailbox || sent[0].From != mailbox {
		t.Fatalf("sent %+v", sent)
	}
	// POP3 with the same token: AUTH, never USER/PASS
	set("receive_protocol", "pop3")
	set("receive_port", fmt.Sprint(pop.Port))
	if res, err := e.s.Connectors.Poll(ctx, "kopi-senja", "mail_oauth_test", "email_received"); err != nil || !res.Cursor {
		t.Fatalf("pop3 poll: %+v %v", res, err)
	}
	if got := pop.SASL(); len(got) != 1 || got[0] != sasl(freshToken(1), "127.0.0.1", pop.Port) {
		t.Fatalf("pop3 exchange %q", got)
	}
	for _, c := range pop.Commands() {
		if strings.HasPrefix(c, "USER") || strings.HasPrefix(c, "PASS") {
			t.Fatalf("pop3 password login: %v", pop.Commands())
		}
	}
	// the server refuses every token (scope removed, SMTP AUTH turned off): refresh once, then needs_auth
	smtp.SetTokens()
	st, errs := waitJob(t, e, callJob(t, e, "mail_oauth_test", "send_email", map[string]any{"to": "budi@pelanggan.id", "subject": "x", "text": "y"}))
	if st != "discarded" || !strings.Contains(errs, "connector_needs_auth") || tokens.count() != 2 {
		t.Fatalf("refused twice: %s %s, refreshes %d", st, errs, tokens.count())
	}
	if got := smtp.SASL(); len(got) != 3 || got[1] != sasl(freshToken(1), "127.0.0.1", smtp.Port) || got[2] != sasl(freshToken(2), "127.0.0.1", smtp.Port) {
		t.Fatalf("smtp exchanges %q", got)
	}
	if !strings.Contains(errs, "[redacted:access_token]") { // the server echoed the SASL response
		t.Fatalf("echoed SASL response not scrubbed: %s", errs)
	}
	if f := authField(t, e.must(200, "GET", "/api/v1/connectors/mail_oauth_test/auth", nil), "access_token"); f["set"] != false {
		t.Fatalf("access token after a second refusal: %v", f)
	}
	if a := dump(t, e, "select kind, coalesce(data::text, '') from rk_audit where kind = 'connector.needs_auth'"); !strings.Contains(a, "mail_oauth_refused") {
		t.Fatalf("no mail_oauth_refused audit: %q", a)
	}
	// nothing leaks: neither a token nor a SASL string, in any form
	all := dump(t, e, "select kind, coalesce(summary, ''), coalesce(data::text, '') from rk_audit") +
		dump(t, e, "select args::text, coalesce(errors::text, ''), coalesce(result::text, '') from rk_jobs")
	logMu.Lock()
	all += logs.String()
	logMu.Unlock()
	secrets := []string{staleToken, "rt-0091-refresh-token", "cs-0091-client-secret"}
	for i := 1; i <= 2; i++ {
		secrets = append(secrets, freshToken(i))
		for _, port := range []int{box.Port, smtp.Port, pop.Port} {
			secrets = append(secrets, base64.StdEncoding.EncodeToString([]byte(sasl(freshToken(i), "127.0.0.1", port))))
		}
	}
	noLeak(t, "audit, jobs and log", []byte(all), secrets...)
}
