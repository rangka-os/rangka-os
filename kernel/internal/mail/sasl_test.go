package mail_test

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/mail"
	"github.com/rangka-os/rangka-os/kernel/internal/mail/mailtest"
)

const (
	oauthUser = "toko@kopisenja.id"
	goodToken = "ya29.good-token-0091"
	badToken  = "ya29.stale-token-0091"
)

func TestSASLResponse(t *testing.T) {
	srv := mail.Server{Host: "imap.gmail.com", Port: 993, Security: "tls"}
	got, err := mail.SASLResponse(mail.Credentials{Mechanism: mail.MechXOAUTH2, Username: oauthUser, Token: goodToken}, srv)
	if err != nil || string(got) != "user=toko@kopisenja.id\x01auth=Bearer ya29.good-token-0091\x01\x01" {
		t.Fatalf("xoauth2 %q %v", got, err)
	}
	// the documented example (Google's XOAUTH2 page) encodes byte for byte
	ex, _ := mail.SASLResponse(mail.Credentials{Mechanism: mail.MechXOAUTH2, Username: "someuser@example.com", Token: "ya29.vF9dft4qmTc2Nvb3RlckBhdHRhdmlzdGEuY29tCg"}, srv)
	if base64.StdEncoding.EncodeToString(ex) != "dXNlcj1zb21ldXNlckBleGFtcGxlLmNvbQFhdXRoPUJlYXJlciB5YTI5LnZGOWRmdDRxbVRjMk52YjNSbGNrQmhkSFJoZG1semRHRXVZMjl0Q2cBAQ==" {
		t.Fatalf("google example %s", base64.StdEncoding.EncodeToString(ex))
	}
	got, err = mail.SASLResponse(mail.Credentials{Mechanism: mail.MechOAuthBearer, Username: "a,b=c@x.id", Token: goodToken}, srv)
	if err != nil || string(got) != "n,a=a=2Cb=3Dc@x.id,\x01host=imap.gmail.com\x01port=993\x01auth=Bearer ya29.good-token-0091\x01\x01" {
		t.Fatalf("oauthbearer %q %v", got, err)
	}
	for _, c := range []mail.Credentials{
		{Mechanism: mail.MechXOAUTH2, Username: oauthUser},
		{Mechanism: mail.MechXOAUTH2, Token: goodToken},
		{Mechanism: mail.MechXOAUTH2, Username: "a\x01b", Token: goodToken},
		{Mechanism: mail.MechXOAUTH2, Username: oauthUser, Token: "tok\r\nA1 LOGOUT"},
		{Mechanism: mail.MechPassword, Username: oauthUser, Password: "x"},
	} {
		if _, err := mail.SASLResponse(c, srv); !errors.Is(err, mail.ErrConfig) {
			t.Fatalf("%+v: %v", c, err)
		}
	}
}

func bearer(mech, tok string) mail.Credentials {
	return mail.Credentials{Mechanism: mech, Username: oauthUser, Token: tok}
}

func noToken(t *testing.T, err error) {
	t.Helper()
	if err != nil && (strings.Contains(err.Error(), badToken) || strings.Contains(err.Error(), goodToken)) {
		t.Fatalf("the token is in the error: %v", err)
	}
}

func TestIMAPOAuth(t *testing.T) {
	c := mailtest.NewTLS(t)
	ctx := context.Background()
	for _, tc := range []struct {
		mech     string
		starttls bool
		noSASLIR bool
	}{{mail.MechXOAUTH2, false, false}, {mail.MechXOAUTH2, true, true}, {mail.MechOAuthBearer, false, false}} {
		t.Run(fmt.Sprint(tc), func(t *testing.T) {
			s := mailtest.StartIMAP(t, c, tc.starttls, oauthUser, "unused-password", func(s *mailtest.IMAP) { s.OAuth, s.NoSASLIR = true, tc.noSASLIR })
			s.SetTokens(goodToken)
			sec := "tls"
			if tc.starttls {
				sec = "starttls"
			}
			srv := mail.Server{Host: "127.0.0.1", Port: s.Port, Security: sec}
			o := mail.Options{TLS: c.Client}
			s.Append(t, "", sample("old@x.id", "lama"))
			res, err := mail.FetchIMAP(ctx, srv, bearer(tc.mech, goodToken), mail.IMAPRequest{Baseline: true}, o)
			if err != nil {
				t.Fatal(err)
			}
			if res.LastUID != 1 {
				t.Fatalf("baseline %+v", res)
			}
			want, _ := mail.SASLResponse(bearer(tc.mech, goodToken), srv)
			if got := s.SASL(); len(got) != 1 || got[0] != string(want) {
				t.Fatalf("sasl %q, want %q", got, want)
			}
			// a refused token: the error challenge is answered and the refusal is mail_auth, without the token
			_, err = mail.FetchIMAP(ctx, srv, bearer(tc.mech, badToken), mail.IMAPRequest{Baseline: true}, o)
			if !errors.Is(err, mail.ErrAuth) {
				t.Fatalf("refused token: %v", err)
			}
			noToken(t, err)
		})
	}
	// a server that does not offer the mechanism gets no token
	s := mailtest.StartIMAP(t, c, false, oauthUser, "pw-12345")
	_, err := mail.FetchIMAP(ctx, mail.Server{Host: "127.0.0.1", Port: s.Port, Security: "tls"}, bearer(mail.MechXOAUTH2, goodToken), mail.IMAPRequest{Baseline: true}, mail.Options{TLS: c.Client})
	if !errors.Is(err, mail.ErrConfig) || !strings.Contains(err.Error(), "XOAUTH2") {
		t.Fatalf("no AUTH=XOAUTH2: %v", err)
	}
}

func TestPOP3OAuth(t *testing.T) {
	c := mailtest.NewTLS(t)
	ctx := context.Background()
	for _, tc := range []struct {
		mech     string
		starttls bool
	}{{mail.MechXOAUTH2, false}, {mail.MechXOAUTH2, true}, {mail.MechOAuthBearer, false}} {
		t.Run(fmt.Sprint(tc), func(t *testing.T) {
			s := mailtest.StartPOP3(t, c, tc.starttls, oauthUser, "unused-password", mailtest.POP3Message{UIDL: "u1", Raw: sample("a@x.id", "a")})
			s.SetTokens(goodToken)
			sec := "tls"
			if tc.starttls {
				sec = "starttls"
			}
			srv := mail.Server{Host: "127.0.0.1", Port: s.Port, Security: sec}
			o := mail.Options{TLS: c.Client}
			res, err := mail.FetchPOP3(ctx, srv, bearer(tc.mech, goodToken), mail.POP3Request{Baseline: true}, o)
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Present) != 1 {
				t.Fatalf("baseline %+v", res)
			}
			want, _ := mail.SASLResponse(bearer(tc.mech, goodToken), srv)
			if got := s.SASL(); len(got) != 1 || got[0] != string(want) {
				t.Fatalf("sasl %q, want %q", got, want)
			}
			name := map[string]string{mail.MechXOAUTH2: "AUTH XOAUTH2", mail.MechOAuthBearer: "AUTH OAUTHBEARER"}[tc.mech]
			for _, cmd := range s.Commands() {
				if strings.HasPrefix(cmd, "USER") || strings.HasPrefix(cmd, "PASS") {
					t.Fatalf("password login with a token: %v", s.Commands())
				}
			}
			if cmds := s.Commands(); !contains(cmds, name) {
				t.Fatalf("commands %v", cmds)
			}
			_, err = mail.FetchPOP3(ctx, srv, bearer(tc.mech, badToken), mail.POP3Request{Baseline: true}, o)
			if !errors.Is(err, mail.ErrAuth) {
				t.Fatalf("refused token: %v", err)
			}
			noToken(t, err)
		})
	}
}

func contains(l []string, x string) bool {
	for _, y := range l {
		if y == x {
			return true
		}
	}
	return false
}

func TestSMTPOAuth(t *testing.T) {
	c := mailtest.NewTLS(t)
	ctx := context.Background()
	msg := []byte("Subject: x\r\n\r\nhi\r\n")
	for _, tc := range []struct {
		mech     string
		starttls bool
	}{{mail.MechXOAUTH2, false}, {mail.MechXOAUTH2, true}, {mail.MechOAuthBearer, true}} {
		t.Run(fmt.Sprint(tc), func(t *testing.T) {
			s := mailtest.StartSMTP(t, c, tc.starttls, oauthUser, "unused-password", func(s *mailtest.SMTP) { s.OAuth = true })
			s.SetTokens(goodToken)
			sec := "tls"
			if tc.starttls {
				sec = "starttls"
			}
			srv := mail.Server{Host: "127.0.0.1", Port: s.Port, Security: sec}
			o := mail.Options{TLS: c.Client}
			if err := mail.Send(ctx, srv, bearer(tc.mech, goodToken), oauthUser, []string{"a@b.id"}, msg, o); err != nil {
				t.Fatal(err)
			}
			want, _ := mail.SASLResponse(bearer(tc.mech, goodToken), srv)
			if got := s.SASL(); len(got) != 1 || got[0] != string(want) {
				t.Fatalf("sasl %q, want %q", got, want)
			}
			if sent := s.Sent(); len(sent) != 1 || sent[0].Auth != oauthUser {
				t.Fatalf("sent %+v", sent)
			}
			err := mail.Send(ctx, srv, bearer(tc.mech, badToken), oauthUser, []string{"a@b.id"}, msg, o)
			if !errors.Is(err, mail.ErrAuth) || len(s.Sent()) != 1 {
				t.Fatalf("refused token: %v", err)
			}
			noToken(t, err)
		})
	}
	// a server that does not offer the mechanism gets no token; nor does one that does not offer STARTTLS
	s := mailtest.StartSMTP(t, c, false, oauthUser, "pw-12345", nil)
	err := mail.Send(ctx, mail.Server{Host: "127.0.0.1", Port: s.Port, Security: "tls"}, bearer(mail.MechXOAUTH2, goodToken), oauthUser, []string{"a@b.id"}, msg, mail.Options{TLS: c.Client})
	if !errors.Is(err, mail.ErrConfig) || !strings.Contains(err.Error(), "XOAUTH2") || len(s.SASL()) != 0 {
		t.Fatalf("no XOAUTH2: %v", err)
	}
	plain := mailtest.StartSMTP(t, c, true, oauthUser, "pw-12345", func(s *mailtest.SMTP) { s.OAuth, s.NoStartTLS = true, true })
	plain.SetTokens(goodToken)
	err = mail.Send(ctx, mail.Server{Host: "127.0.0.1", Port: plain.Port, Security: "starttls"}, bearer(mail.MechXOAUTH2, goodToken), oauthUser, []string{"a@b.id"}, msg, mail.Options{TLS: c.Client})
	if !errors.Is(err, mail.ErrTLSRequired) || len(plain.SASL()) != 0 {
		t.Fatalf("no starttls: %v", err)
	}
}

// Review 18.8: a POP3 server that refuses the bare AUTH command (no token sent yet) is mail_config, not mail_auth, so
// the runtime neither refreshes nor drops the token.
func TestPOP3OAuthMechanismRefused(t *testing.T) {
	c := mailtest.NewTLS(t)
	s := mailtest.StartPOP3(t, c, false, oauthUser, "pw-12345") // no SetTokens: AUTH answers -ERR
	srv := mail.Server{Host: "127.0.0.1", Port: s.Port, Security: "tls"}
	_, err := mail.FetchPOP3(context.Background(), srv, bearer(mail.MechXOAUTH2, goodToken), mail.POP3Request{Baseline: true}, mail.Options{TLS: c.Client})
	if !errors.Is(err, mail.ErrConfig) || errors.Is(err, mail.ErrAuth) || len(s.SASL()) != 0 {
		t.Fatalf("refused mechanism: %v (sasl %q)", err, s.SASL())
	}
}

// Review 18.8: a bearer credential with an empty user name never sends the message unauthenticated.
func TestSMTPOAuthNoUsername(t *testing.T) {
	c := mailtest.NewTLS(t)
	s := mailtest.StartSMTP(t, c, false, oauthUser, "pw-12345", func(s *mailtest.SMTP) { s.OAuth = true })
	s.SetTokens(goodToken)
	srv := mail.Server{Host: "127.0.0.1", Port: s.Port, Security: "tls"}
	err := mail.Send(context.Background(), srv, mail.Credentials{Mechanism: mail.MechXOAUTH2, Token: goodToken}, oauthUser, []string{"a@b.id"}, []byte("Subject: x\r\n\r\nhi\r\n"), mail.Options{TLS: c.Client})
	if !errors.Is(err, mail.ErrConfig) || len(s.Sent()) != 0 {
		t.Fatalf("empty user name: %v, sent %d", err, len(s.Sent()))
	}
}
