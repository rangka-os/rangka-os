package connectors

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/jobs"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// Call sends an auth.tls connector's action with the client certificate; a broken pair fails as
// connector_key_invalid, is not retried and is audited without the key (contract 0077 §3, §6).
func TestCallPresentsClientCertificate(t *testing.T) {
	ctx := context.Background()
	db, err := pg.NewPool(ctx, testdb.New(t), 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if _, err := db.Exec(ctx, store.SystemSQL()); err != nil {
		t.Fatal(err)
	}
	p := newPKI(t)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"partner":"`+r.TLS.PeerCertificates[0].Subject.CommonName+`"}`)
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{p.server}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: p.pool}
	srv.StartTLS()
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "https://")
	conn := connWith(tlsAuth, srv.URL+"/balance", nil)
	conn["hosts"] = []any{"127.0.0.1"}
	run := func(vals map[string]any) (map[string]any, error) {
		r := signedResolver(conn, vals)
		rt := &Runtime{Resolver: *r, DB: db, HTTP: &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: p.pool, ServerName: "bank.example.com"}}}}
		return rt.Call(ctx, "o1", "c", "a", nil)
	}
	out, err := run(map[string]any{"client_cert": p.clientCert, "client_key": p.clientKey})
	if err != nil || out["partner"] != "partner-001" {
		t.Fatalf("call to %s: %v %v", host, out, err)
	}
	_, err = run(map[string]any{"client_cert": p.clientCert, "client_key": p.otherKey})
	var perm *jobs.Permanent
	if !errors.As(err, &perm) || !strings.HasPrefix(err.Error(), "connector_key_invalid: ") || strings.Contains(err.Error(), "PRIVATE KEY") {
		t.Fatalf("mismatched key: %v", err)
	}
	res, err := db.Query(ctx, "select summary, data->>'code' from rk_audit where kind = 'connector.error' order by at desc limit 1")
	if err != nil || len(res.Rows) != 1 || res.Rows[0][1] != "connector_key_invalid" {
		t.Fatalf("audit: %v %v", res, err)
	}
}
