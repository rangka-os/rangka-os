package connectors

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5"

	"github.com/rangka-os/rangka-os/kernel/internal/jobs"
)

// dbConnector is a company's read-only connector to its old warehouse database (contract 0094 §1).
const dbConnector = `name: gudang_db
label: {id: Gudang lama}
summary: {id: Membaca stok gudang lama.}
version: 1.0.0
auth:
  type: basic
  fields:
    - {name: host}
    - {name: port, required: false}
    - {name: database}
    - {name: username}
    - {name: password, secret: true}
    - {name: ca_cert, required: false}
    - {name: server_name, required: false}
db:
  driver: postgres
  host: '{auth.host}'
  port: '{auth.port}'
  database: '{auth.database}'
  username: '{auth.username}'
  password: '{auth.password}'
  ca: '{auth.ca_cert}'
  server_name: '{auth.server_name}'
triggers:
  - {name: item_changed, via: poll, every: 5m, action: changed_items, input: {since: cursor},
     cursor: 'rows.size() > 0 ? rows[rows.size() - 1].updated_at : null',
     for_each: 'rows[]', emit: {item_id: item.id, sku: item.sku, price: item.price, updated_at: item.updated_at}}
actions:
  - name: changed_items
    db:
      query: >-
        SELECT id, sku, "name", price, updated_at, meta, photo, on_hand::float8 AS on_hand, "update"
        FROM items WHERE updated_at > :since ORDER BY updated_at, id
      max_rows: 3
    input: [{name: since, default: "'1970-01-01T00:00:00Z'"}]
  - name: by_sku
    db: {query: 'SELECT id, sku FROM items WHERE sku = :sku OR "name" = :sku', timeout: 5s}
    input: [{name: sku, required: true}]
  - name: sneaky_write
    db: {query: 'SELECT rk_ext_touch() AS touched'}
  - name: two_statements
    db: {query: 'SELECT 1; DELETE FROM items'}
  - name: huge
    db: {query: 'SELECT repeat(sku, 1000000) AS big FROM items WHERE id = 1'}
  - name: twice
    db: {query: 'SELECT id, sku AS id FROM items'}
    output: {first: 'rows[0]'}
`

// extDB makes the "company's" database on the test server: a separate database, a read-only role (SELECT only)
// and a role that may write one table, to prove the read-only transaction holds when the grants do not.
func extDB(t *testing.T) (host string, port int, name string) {
	t.Helper()
	base := os.Getenv("RANGKA_TEST_DATABASE_URL")
	if base == "" {
		t.Skip("RANGKA_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	b := make([]byte, 4)
	rand.Read(b)
	name = "rk_ext_" + hex.EncodeToString(b)
	for _, q := range []string{
		"create database " + name,
		`do $$ begin if not exists (select from pg_roles where rolname = 'ext_reader') then create role ext_reader login; end if;
		  if not exists (select from pg_roles where rolname = 'ext_writer') then create role ext_writer login; end if; end $$`,
		"alter role ext_reader password 'reader-pass-0094'",
		"alter role ext_writer password 'writer-pass-0094'",
	} {
		if _, err := admin.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		a, err := pgx.Connect(context.Background(), base)
		if err == nil {
			a.Exec(context.Background(), "drop database if exists "+name+" with (force)")
			a.Close(context.Background())
		}
	})
	u, _ := url.Parse(base)
	u.Path = "/" + name
	ext, err := pgx.Connect(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer ext.Close(ctx)
	for _, q := range []string{
		`create table items (id bigint primary key, sku text, "name" text, price numeric(14,2), updated_at timestamptz,
		  meta jsonb, photo bytea, on_hand numeric, "update" text)`,
		`insert into items values
		  (1, 'KOPI-1', 'Kopi Gayo 250g', 12500.50, '2026-11-01T01:00:00Z', '{"origin": "Gayo"}', '\x0102ff', 3, 'u1'),
		  (2, 'KOPI-2', 'Kopi Toraja 250g', 99999999999.99, '2026-11-02T01:00:00Z', null, null, 0.5, null),
		  (3, 'TEH-1', 'Teh Melati', 7000, '2026-11-03T01:00:00Z', '[1,2]', null, 10, null),
		  (4, 'GULA-1', 'Gula Aren', 15000, '2026-11-04T01:00:00Z', null, null, 1, null)`,
		"create table touches (n int)",
		"create function rk_ext_touch() returns int language sql as 'insert into touches values (1) returning n'",
		"grant connect on database " + name + " to ext_reader, ext_writer",
		"grant select on items to ext_reader, ext_writer",
		"grant insert, select on touches to ext_writer",
		"grant execute on function rk_ext_touch() to ext_writer",
	} {
		if _, err := ext.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	h, p, _ := net.SplitHostPort(u.Host)
	fmt.Sscan(p, &port)
	return h, port, name
}

func dbAuth(host string, port int, db, user, pass, ca string) map[string]map[string]any {
	return map[string]map[string]any{"o1": {"gudang_db": map[string]any{"host": host, "port": fmt.Sprint(port), "database": db,
		"username": user, "password": pass, "ca_cert": ca}}}
}

// Contract 0094 §1 against a real Postgres: rows and values, polls with a cursor, bound parameters, the statement
// checked again at send time, the read-only transaction, TLS required and verified, a refused login, egress, and no
// password in the audit trail.
func TestDBPostgres(t *testing.T) {
	host, port, name := extDB(t)
	ca := newTestCA(t, "127.0.0.1", "db.test")
	front := pgTLSFront(t, ca, net.JoinHostPort(host, fmt.Sprint(port)))
	ctx := context.Background()
	rt := transportRT(t, map[string]string{"gudang_db": dbConnector}, dbAuth("127.0.0.1", front, name, "ext_reader", "reader-pass-0094", ca.PEM))

	out, err := rt.Call(ctx, "o1", "gudang_db", "changed_items", nil)
	if err != nil {
		t.Fatal(err)
	}
	rows := out["rows"].([]any)
	if len(rows) != 3 || out["truncated"] != true || out["count"] != 3 {
		t.Fatalf("rows: %d truncated %v count %v", len(rows), out["truncated"], out["count"])
	}
	r0 := rows[0].(map[string]any)
	for k, want := range map[string]any{"id": int64(1), "sku": "KOPI-1", "price": "12500.50", "updated_at": "2026-11-01T01:00:00Z",
		"photo": "AQL/", "on_hand": float64(3), "update": "u1"} {
		if r0[k] != want {
			t.Errorf("%s = %#v, want %#v", k, r0[k], want)
		}
	}
	if m, ok := r0["meta"].(map[string]any); !ok || m["origin"] != "Gayo" {
		t.Errorf("meta = %#v", r0["meta"])
	}
	if p := rows[1].(map[string]any)["price"]; p != "99999999999.99" { // every digit of money kept
		t.Errorf("price = %#v", p)
	}

	// a poll: the cursor moves over the last row; the next poll reads the rest; then nothing
	res, err := rt.Poll(ctx, "o1", "gudang_db", "item_changed")
	if err != nil || res.Events != 3 || !res.Cursor {
		t.Fatalf("poll 1: %+v %v", res, err)
	}
	if res, err = rt.Poll(ctx, "o1", "gudang_db", "item_changed"); err != nil || res.Events != 1 {
		t.Fatalf("poll 2: %+v %v", res, err)
	}
	if res, err = rt.Poll(ctx, "o1", "gudang_db", "item_changed"); err != nil || res.Events != 0 || res.Dupes != 0 {
		t.Fatalf("poll 3: %+v %v", res, err)
	}

	// inputs are bound, never joined into the text: an injection attempt matches nothing
	out, err = rt.Call(ctx, "o1", "gudang_db", "by_sku", map[string]any{"sku": "x' OR '1'='1"})
	if err != nil || len(out["rows"].([]any)) != 0 {
		t.Fatalf("injection: %v %v", out, err)
	}
	if out, err = rt.Call(ctx, "o1", "gudang_db", "by_sku", map[string]any{"sku": "TEH-1"}); err != nil || len(out["rows"].([]any)) != 1 {
		t.Fatalf("by sku: %v %v", out, err)
	}
	var perm *jobs.Permanent
	if _, err := rt.Call(ctx, "o1", "gudang_db", "by_sku", map[string]any{"sku": []any{"a"}}); !errors.As(err, &perm) || !strings.Contains(err.Error(), "db_input") {
		t.Fatalf("a list input: %v", err)
	}
	if _, err := rt.Call(ctx, "o1", "gudang_db", "by_sku", nil); !errors.As(err, &perm) || !strings.Contains(err.Error(), "db_input") {
		t.Fatalf("missing input: %v", err)
	}
	// the kernel checks the statement again: a file forced past the validator sends nothing
	if _, err := rt.Call(ctx, "o1", "gudang_db", "two_statements", nil); !errors.As(err, &perm) || !strings.Contains(err.Error(), "db_query: a ; ends the statement") {
		t.Fatalf("two statements: %v", err)
	}
	if _, err := rt.Call(ctx, "o1", "gudang_db", "twice", nil); !errors.As(err, &perm) || !strings.Contains(err.Error(), "db_columns") {
		t.Fatalf("duplicate column: %v", err)
	}
	// review M4: a 6 MB row is refused by the protocol reader before it is buffered
	if _, err := rt.Call(ctx, "o1", "gudang_db", "huge", nil); !errors.As(err, &perm) || !strings.Contains(err.Error(), "db_too_large: a row is over") {
		t.Fatalf("huge row: %v", err)
	}

	// a user that may write still cannot: the transaction is read-only (layer 2)
	rt2 := transportRT(t, map[string]string{"gudang_db": dbConnector}, dbAuth("127.0.0.1", front, name, "ext_writer", "writer-pass-0094", ca.PEM))
	if _, err := rt2.Call(ctx, "o1", "gudang_db", "sneaky_write", nil); !errors.As(err, &perm) || !strings.Contains(err.Error(), "db_read_only") {
		t.Fatalf("write through a function: %v", err)
	}

	// TLS: a server without TLS, a CA that did not sign the certificate, a name the certificate does not hold
	direct := transportRT(t, map[string]string{"gudang_db": dbConnector}, dbAuth(host, port, name, "ext_reader", "reader-pass-0094", ca.PEM))
	if _, err := direct.Call(ctx, "o1", "gudang_db", "by_sku", map[string]any{"sku": "x"}); !errors.As(err, &perm) || !strings.Contains(err.Error(), "db_tls_required") {
		t.Fatalf("plain server: %v", err)
	}
	other := newTestCA(t, "127.0.0.1")
	wrongCA := transportRT(t, map[string]string{"gudang_db": dbConnector}, dbAuth("127.0.0.1", front, name, "ext_reader", "reader-pass-0094", other.PEM))
	if _, err := wrongCA.Call(ctx, "o1", "gudang_db", "by_sku", map[string]any{"sku": "x"}); !errors.As(err, &perm) || !strings.Contains(err.Error(), "db_tls") {
		t.Fatalf("wrong CA: %v", err)
	}
	a := dbAuth("127.0.0.1", front, name, "ext_reader", "reader-pass-0094", ca.PEM)
	a["o1"]["gudang_db"].(map[string]any)["server_name"] = "elsewhere.test"
	wrongName := transportRT(t, map[string]string{"gudang_db": dbConnector}, a)
	if _, err := wrongName.Call(ctx, "o1", "gudang_db", "by_sku", map[string]any{"sku": "x"}); !errors.As(err, &perm) || !strings.Contains(err.Error(), "db_tls") {
		t.Fatalf("wrong name: %v", err)
	}
	// verify-ca checks the chain only: the address-only server with a certificate for another name passes
	vca := transportRT(t, map[string]string{"gudang_db": strings.Replace(dbConnector, "  ca: '{auth.ca_cert}'", "  ca: '{auth.ca_cert}'\n  tls: verify-ca", 1)}, a)
	if _, err := vca.Call(ctx, "o1", "gudang_db", "by_sku", map[string]any{"sku": "x"}); err != nil {
		t.Fatalf("verify-ca: %v", err)
	}

	// a refused login is db_auth, never retried, and the wrong password appears nowhere
	const wrong = "wrong-pass-0094-zzzz"
	bad := transportRT(t, map[string]string{"gudang_db": dbConnector}, dbAuth("127.0.0.1", front, name, "ext_reader", wrong, ca.PEM))
	_, err = bad.Call(ctx, "o1", "gudang_db", "by_sku", map[string]any{"sku": "x"})
	switch {
	case err == nil:
		t.Log("the test server trusts every login (no scram line for ext_reader in pg_hba.conf): db_auth not checked")
	case !errors.As(err, &perm) || !strings.Contains(err.Error(), "db_auth") || strings.Contains(err.Error(), wrong):
		t.Fatalf("wrong password: %v", err)
	}
	if txt := auditText(t, bad) + auditText(t, rt); strings.Contains(txt, wrong) || strings.Contains(txt, "reader-pass-0094") {
		t.Fatal("a password reached the audit trail")
	}
	if txt := auditText(t, rt); !strings.Contains(txt, `"driver": "postgres"`) || strings.Contains(txt, "Kopi Gayo") && !strings.Contains(txt, "connector.event") {
		t.Logf("audit: %s", txt)
	}

	// egress: under the public policy a catalogue connector cannot reach 127.0.0.1
	rt.Egress = Egress{Public: true}
	if _, err := rt.Call(ctx, "o1", "gudang_db", "by_sku", map[string]any{"sku": "x"}); !errors.As(err, &perm) || !strings.Contains(err.Error(), "egress_refused") {
		t.Fatalf("egress: %v", err)
	}
}

// The MySQL driver against a MariaDB or MySQL server with TLS, when one is configured: RANGKA_TEST_MYSQL_ADDR
// (host:port), RANGKA_TEST_MYSQL_ROOT (root password), RANGKA_TEST_MYSQL_CA (PEM file of the server's CA; its
// certificate names 127.0.0.1).
func TestDBMySQL(t *testing.T) {
	addr, root, caFile := os.Getenv("RANGKA_TEST_MYSQL_ADDR"), os.Getenv("RANGKA_TEST_MYSQL_ROOT"), os.Getenv("RANGKA_TEST_MYSQL_CA")
	if addr == "" || caFile == "" {
		t.Skip("RANGKA_TEST_MYSQL_ADDR and RANGKA_TEST_MYSQL_CA not set")
	}
	caPEM, err := os.ReadFile(caFile)
	if err != nil {
		t.Fatal(err)
	}
	host, p, _ := net.SplitHostPort(addr)
	var port int
	fmt.Sscan(p, &port)
	b := make([]byte, 4)
	rand.Read(b)
	name := "rk_ext_" + hex.EncodeToString(b)
	setup := mysqlAdmin(t, addr, root, string(caPEM))
	for _, q := range []string{
		"CREATE DATABASE " + name,
		"CREATE TABLE " + name + ".items (id BIGINT PRIMARY KEY, sku VARCHAR(40), name VARCHAR(80), price DECIMAL(14,2), updated_at TIMESTAMP(3), made DATETIME, meta JSON, photo VARBINARY(10))",
		"INSERT INTO " + name + ".items VALUES (1, 'KOPI-1', 'Kopi Gayo', 12500.50, '2026-11-01 01:00:00', '2026-11-01 08:00:00', '{\"origin\": \"Gayo\"}', 0x0102ff), (2, 'TEH-1', 'Teh', 99999999999.99, '2026-11-02 01:00:00', NULL, NULL, NULL), (3, 'GULA-1', 'Gula', 1, '2026-11-03 01:00:00', NULL, NULL, NULL), (4, 'SUSU-1', 'Susu', 2, '2026-11-04 01:00:00', NULL, NULL, NULL)",
		"CREATE TABLE " + name + ".touches (n INT)",
		"CREATE USER IF NOT EXISTS 'ext_writer'@'%' IDENTIFIED BY 'writer-pass-0094'",
		"ALTER USER 'ext_writer'@'%' IDENTIFIED BY 'writer-pass-0094'",
		"GRANT SELECT ON " + name + ".items TO 'ext_writer'@'%'",
		"GRANT INSERT, SELECT ON " + name + ".touches TO 'ext_writer'@'%'",
		"CREATE FUNCTION " + name + ".touch() RETURNS INT MODIFIES SQL DATA SQL SECURITY INVOKER BEGIN INSERT INTO touches VALUES (1); RETURN 1; END",
		"GRANT EXECUTE ON FUNCTION " + name + ".touch TO 'ext_writer'@'%'",
	} {
		if err := setup(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	t.Cleanup(func() { setup("DROP DATABASE IF EXISTS " + name) }) //nolint:errcheck // cleanup
	conn := strings.NewReplacer("driver: postgres", "driver: mysql", `"name"`, "name", `, meta, photo, on_hand::float8 AS on_hand, "update"`, ", made, meta, photo",
		`'SELECT rk_ext_touch() AS touched'`, `'SELECT touch() AS touched'`, `OR "name" = :sku`, `OR name = :sku`).Replace(dbConnector)
	ctx := context.Background()
	rt := transportRT(t, map[string]string{"gudang_db": conn}, dbAuth(host, port, name, "ext_writer", "writer-pass-0094", string(caPEM)))
	out, err := rt.Call(ctx, "o1", "gudang_db", "changed_items", nil)
	if err != nil {
		t.Fatal(err)
	}
	rows := out["rows"].([]any)
	if len(rows) != 3 || out["truncated"] != true { // max_rows 3: the query is cancelled, not read to the end
		t.Fatalf("rows %v", out)
	}
	r0 := rows[0].(map[string]any)
	for k, want := range map[string]any{"id": int64(1), "sku": "KOPI-1", "price": "12500.50", "updated_at": "2026-11-01T01:00:00Z",
		"made": "2026-11-01T08:00:00", "photo": "AQL/"} {
		if r0[k] != want {
			t.Errorf("%s = %#v, want %#v", k, r0[k], want)
		}
	}
	// MySQL's JSON is parsed; MariaDB's JSON is LONGTEXT on the wire, so it stays text
	if m, ok := r0["meta"].(map[string]any); !ok || m["origin"] != "Gayo" {
		if s, _ := r0["meta"].(string); s != `{"origin": "Gayo"}` {
			t.Errorf("meta = %#v", r0["meta"])
		}
	}
	if p := rows[1].(map[string]any)["price"]; p != "99999999999.99" {
		t.Errorf("price = %#v", p)
	}
	if out, err = rt.Call(ctx, "o1", "gudang_db", "by_sku", map[string]any{"sku": "x' OR '1'='1"}); err != nil || len(out["rows"].([]any)) != 0 {
		t.Fatalf("injection: %v %v", out, err)
	}
	if out, err = rt.Call(ctx, "o1", "gudang_db", "by_sku", map[string]any{"sku": "TEH-1"}); err != nil || len(out["rows"].([]any)) != 1 {
		t.Fatalf("by sku: %v %v", out, err)
	}
	var perm *jobs.Permanent
	if _, err := rt.Call(ctx, "o1", "gudang_db", "sneaky_write", nil); !errors.As(err, &perm) || !strings.Contains(err.Error(), "db_read_only") {
		t.Fatalf("write through a function: %v", err)
	}
	// review M4: a 6 MB answer runs out of the read budget before the driver buffers it
	if _, err := rt.Call(ctx, "o1", "gudang_db", "huge", nil); !errors.As(err, &perm) || !strings.Contains(err.Error(), "db_too_large") {
		t.Fatalf("huge row: %v", err)
	}
	other := newTestCA(t, "127.0.0.1")
	wrongCA := transportRT(t, map[string]string{"gudang_db": conn}, dbAuth(host, port, name, "ext_writer", "writer-pass-0094", other.PEM))
	if _, err := wrongCA.Call(ctx, "o1", "gudang_db", "by_sku", map[string]any{"sku": "x"}); !errors.As(err, &perm) || !strings.Contains(err.Error(), "db_tls") {
		t.Fatalf("wrong CA: %v", err)
	}
	const wrong = "wrong-pass-0094-yyyy"
	bad := transportRT(t, map[string]string{"gudang_db": conn}, dbAuth(host, port, name, "ext_writer", wrong, string(caPEM)))
	if _, err := bad.Call(ctx, "o1", "gudang_db", "by_sku", map[string]any{"sku": "x"}); !errors.As(err, &perm) || !strings.Contains(err.Error(), "db_auth") || strings.Contains(err.Error(), wrong) {
		t.Fatalf("wrong password: %v", err)
	}
	if strings.Contains(auditText(t, bad)+auditText(t, rt), "pass-0094") {
		t.Fatal("a password reached the audit trail")
	}
}

// mysqlAdmin opens a root connection over TLS for the test's setup statements.
func mysqlAdmin(t *testing.T, addr, root, caPEM string) func(string) error {
	t.Helper()
	tlsCfg, err := transportTLS("verify-full", caPEM, "", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	cfg := mysql.NewConfig()
	cfg.User, cfg.Passwd, cfg.Net, cfg.Addr, cfg.TLS = "root", root, "tcp", addr, tlsCfg
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		t.Fatal(err)
	}
	db := sql.OpenDB(connector)
	t.Cleanup(func() { db.Close() })
	return func(q string) error { _, err := db.Exec(q); return err }
}
