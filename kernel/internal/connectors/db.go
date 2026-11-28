package connectors

import (
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/rangka-os/rangka-os/kernel/internal/jobs"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/sqlcheck"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Database reads (contract 0094 §1): a connector with a top-level db: block names a Postgres or MySQL server, and its
// actions say db: {query} instead of request:. The statement is fixed in the connector and checked (internal/sqlcheck)
// before every call; inputs are bound as parameters, never joined into the text. It runs in a read-only transaction
// that is always rolled back, over TLS, on one connection opened through the egress policy and closed after the call.

// Database error codes (contract 0094 §1.6); none is retried.
var (
	ErrDBConfig      = errors.New("db_config")
	ErrDBTLS         = errors.New("db_tls")
	ErrDBTLSRequired = errors.New("db_tls_required")
	ErrDBQuery       = errors.New("db_query")
	ErrDBParam       = errors.New("db_param")
	ErrDBInput       = errors.New("db_input")
	ErrDBColumns     = errors.New("db_columns")
	ErrDBTooLarge    = errors.New("db_too_large")
	ErrDBAuth        = errors.New("db_auth")
	ErrDBReadOnly    = errors.New("db_read_only")
)

var dbCodes = []error{ErrDBConfig, ErrDBTLSRequired, ErrDBTLS, ErrDBQuery, ErrDBParam, ErrDBInput, ErrDBColumns, ErrDBTooLarge, ErrDBAuth, ErrDBReadOnly}

// Limits of contract 0094 §1.
const (
	dbDefaultRows    = 500
	dbMaxRows        = 5000
	dbDefaultTimeout = 10 * time.Second
	dbConnect        = 10 * time.Second
	dbMaxBytes       = 4 << 20
)

// dbOp is an action's db: block, nil for an action of another kind.
func dbOp(a map[string]any) map[string]any {
	m, _ := a["db"].(map[string]any)
	return m
}

// dbSetup is a connector's db: block rendered for one org, in memory only.
type dbSetup struct {
	driver, host, database, user, password string
	port                                   int
	tlsMode, ca, serverName                string
	private                                bool
	scrub                                  *Scrubber
}

func (r *Resolver) renderDB(ctx context.Context, org, connector string, c map[string]any) (*dbSetup, error) {
	b, err := r.renderBlock(ctx, org, connector, c, "db", ErrDBConfig)
	if err != nil {
		return nil, err
	}
	spec := meta.AsMap(c["db"])
	s := &dbSetup{driver: meta.Str(spec, "driver"), host: strings.ToLower(b.get("host")), database: b.get("database"),
		user: b.get("username"), password: b.password, tlsMode: meta.Str(spec, "tls"), ca: b.get("ca"),
		serverName: b.get("server_name"), private: meta.Str(spec, "network") == "private", scrub: b.scrub}
	switch s.driver {
	case "postgres":
		s.port = 5432
	case "mysql":
		s.port = 3306
	default:
		return nil, &jobs.Permanent{Err: fmt.Errorf("%w: driver %q (use postgres or mysql)", ErrDBConfig, s.driver)}
	}
	if p := b.get("port"); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n <= 0 || n > 65535 {
			return nil, &jobs.Permanent{Err: fmt.Errorf("%w: port %q is not a number", ErrDBConfig, p)}
		}
		s.port = n
	}
	if err := checkHost(c, connector, s.host); err != nil {
		return nil, err
	}
	return s, nil
}

// dbStatement reads the action's statement, limits and parameters (bound from input, never joined into the text).
func dbStatement(a map[string]any, in map[string]any) (*sqlcheck.Statement, int, time.Duration, error) {
	spec := dbOp(a)
	st, err := sqlcheck.Check(meta.Str(spec, "query"))
	if err != nil {
		return nil, 0, 0, &jobs.Permanent{Err: fmt.Errorf("%w: %v", ErrDBQuery, err)}
	}
	inputs := map[string]bool{}
	for _, x := range meta.AsList(a["input"]) {
		inputs[meta.Str(meta.AsMap(x), "name")] = true
	}
	for _, p := range st.Names() {
		if !inputs[p] {
			return nil, 0, 0, &jobs.Permanent{Err: fmt.Errorf("%w: :%s is not an input of the action", ErrDBParam, p)}
		}
		switch in[p].(type) {
		case map[string]any, []any:
			return nil, 0, 0, &jobs.Permanent{Err: fmt.Errorf("%w: :%s is a map or a list", ErrDBInput, p)}
		}
	}
	rows := dbDefaultRows
	if n, ok := asInt(spec["max_rows"]); ok && n >= 1 && n <= dbMaxRows {
		rows = n
	}
	timeout := dbDefaultTimeout
	if t, ok := spec["timeout"].(string); ok {
		n, ok := meta.DBTimeout(t)
		if !ok {
			return nil, 0, 0, &jobs.Permanent{Err: fmt.Errorf("%w: timeout %q (1s to 60s)", ErrDBConfig, t)}
		}
		timeout = time.Duration(n) * time.Second
	}
	return st, rows, timeout, nil
}

// dbParam is a bound value as text (the server parses it into the parameter's type) or nil for SQL null.
func dbParam(v any) any {
	switch x := v.(type) {
	case nil:
		return nil
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		if x == math.Trunc(x) && math.Abs(x) < 1e15 {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	}
	return fmt.Sprint(v)
}

// dbResult collects rows under the row and byte limits.
type dbResult struct {
	rows      []any
	truncated bool
	bytes     int
	max       int
}

func (r *dbResult) add(row map[string]any, size int) error {
	r.bytes += size
	if r.bytes > dbMaxBytes {
		return &jobs.Permanent{Err: fmt.Errorf("%w: the rows are over %d MiB: lower max_rows", ErrDBTooLarge, dbMaxBytes>>20)}
	}
	r.rows = append(r.rows, row)
	return nil
}

// callDB runs a db action after Call's gate (contract 0094 §1).
func (rt *Runtime) callDB(ctx context.Context, org, connector, action string, c, a map[string]any, input map[string]any) (map[string]any, error) {
	s, err := rt.renderDB(ctx, org, connector, c)
	if err != nil {
		return nil, rt.failCoded(ctx, org, connector, action, nil, err, dbCodes, true)
	}
	in, err := actionInput(c, a, input, ErrDBInput)
	if err != nil {
		return nil, rt.failCoded(ctx, org, connector, action, s.scrub, err, dbCodes, false)
	}
	st, maxRows, timeout, err := dbStatement(a, in)
	if err != nil {
		return nil, rt.failCoded(ctx, org, connector, action, s.scrub, err, dbCodes, false)
	}
	tlsCfg, err := transportTLS(s.tlsMode, s.ca, s.serverName, s.host)
	if err != nil {
		return nil, rt.failCoded(ctx, org, connector, action, s.scrub, fmt.Errorf("%w: %v", ErrDBTLS, err), dbCodes, false)
	}
	rec := &dialRecord{}
	dial := rt.transportDial(connector, s.private, rec, dbConnect)
	ctx2, cancel := context.WithTimeout(ctx, dbConnect+timeout+5*time.Second)
	defer cancel()
	res := &dbResult{max: maxRows}
	start := rt.now()
	switch s.driver {
	case "postgres":
		err = dbPostgres(ctx2, s, tlsCfg, dial, st, in, timeout, res)
	case "mysql":
		err = dbMySQL(ctx2, s, tlsCfg, dial, st, in, timeout, res)
	}
	if err != nil {
		return nil, rt.failCoded(ctx, org, connector, action, s.scrub, err, dbCodes, true)
	}
	rows := res.rows
	if rows == nil {
		rows = []any{}
	}
	answer := map[string]any{"rows": rows, "count": len(rows), "truncated": res.truncated}
	out := s.scrub.Value(mapOutput(a, answer, nil)).(map[string]any)
	data := map[string]any{"action": action, "driver": s.driver, "rows": len(rows), "truncated": res.truncated,
		"ms": rt.now().Sub(start).Milliseconds()}
	if p := rec.get(); p != "" {
		data["network"], data["address"] = "private", p
	}
	if err := store.Audit(ctx, rt.DB, org, "connector:"+connector, "connector.call", "connector/"+connector,
		fmt.Sprintf("%s → %d rows", action, len(rows)), data); err != nil {
		rt.logf("connectors: audit: %v", err)
	}
	return out, nil
}

// dbPostgres reads over pgx: every setting from the rendered block (never the platform's PG* variables, ~/.pgpass or
// client certificates), TLS required, BEGIN READ ONLY with the timeout set locally, the extended protocol (one
// statement per Parse) and text results, then ROLLBACK.
func dbPostgres(ctx context.Context, s *dbSetup, tlsCfg *tls.Config, dial pgconn.DialFunc, st *sqlcheck.Statement, in map[string]any, timeout time.Duration, res *dbResult) error {
	cfg, err := pgx.ParseConfig("")
	if err != nil {
		return &jobs.Permanent{Err: fmt.Errorf("%w: %v", ErrDBConfig, err)}
	}
	pc := &cfg.Config
	pc.Host, pc.Port, pc.Database, pc.User, pc.Password = s.host, uint16(s.port), s.database, s.user, s.password
	pc.TLSConfig = tlsCfg
	pc.Fallbacks = nil // no plain-text fallback
	pc.SSLNegotiation = "postgres"
	pc.SSLCertMode = "disable"
	pc.ConnectTimeout = dbConnect
	pc.DialFunc = dial
	// a row larger than the budget is refused by the protocol reader before it is buffered (review M4)
	pc.MaxProtocolMessageBodyLen = dbMaxBytes + 64<<10
	pc.RuntimeParams = map[string]string{"application_name": "rangka-connector"}
	pc.KerberosSrvName, pc.KerberosSpn = "", ""
	pc.ValidateConnect, pc.AfterConnect, pc.AfterNetConnect = nil, nil, nil
	pc.OnNotice, pc.OnNotification, pc.OAuthTokenProvider = nil, nil, nil
	pc.RequireAuth, pc.ChannelBinding = "", "prefer"
	pc.MinProtocolVersion, pc.MaxProtocolVersion = "", ""
	pc.LookupFunc = func(ctx context.Context, host string) ([]string, error) { return []string{host}, nil }
	cfg.StatementCacheCapacity, cfg.DescriptionCacheCapacity = 0, 0
	cfg.DefaultQueryExecMode = pgx.QueryExecModeDescribeExec
	cfg.Tracer = nil
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return pgError(err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return pgError(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck // always rolled back: nothing to keep
	ms := strconv.FormatInt(timeout.Milliseconds(), 10)
	for _, q := range []string{"SET LOCAL statement_timeout = " + ms, "SET LOCAL idle_in_transaction_session_timeout = " + ms,
		"SET LOCAL TimeZone = 'UTC'", "SET LOCAL DateStyle = 'ISO'", "SET LOCAL IntervalStyle = 'iso_8601'"} {
		if _, err := tx.Exec(ctx, q, pgx.QueryExecModeSimpleProtocol); err != nil {
			return pgError(err)
		}
	}
	text, names := st.Postgres()
	args := []any{pgx.QueryExecModeDescribeExec, pgx.QueryResultFormats{pgx.TextFormatCode}}
	for _, n := range names {
		args = append(args, dbParam(in[n]))
	}
	// a cut result cancels the query instead of reading the rest of a large table to the end
	qctx, qcancel := context.WithCancel(ctx)
	defer qcancel()
	rows, err := tx.Query(qctx, text, args...)
	if err != nil {
		return pgError(err)
	}
	defer rows.Close()
	fields := rows.FieldDescriptions()
	seen := map[string]bool{}
	for _, f := range fields {
		if seen[f.Name] {
			return &jobs.Permanent{Err: fmt.Errorf("%w: two columns are named %s: alias one", ErrDBColumns, f.Name)}
		}
		seen[f.Name] = true
	}
	for rows.Next() {
		if len(res.rows) >= res.max {
			res.truncated = true
			qcancel()
			break
		}
		raw := rows.RawValues()
		row := make(map[string]any, len(fields))
		size := 0
		for i, f := range fields {
			size += len(raw[i]) + len(f.Name)
			row[f.Name] = pgValue(f.DataTypeOID, raw[i])
		}
		if err := res.add(row, size); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil && !res.truncated {
		return pgError(err)
	}
	return nil
}

// pgValue turns a column in text format into a value of contract 0094 §1.5.
func pgValue(oid uint32, raw []byte) any {
	if raw == nil {
		return nil
	}
	t := string(raw)
	switch oid {
	case 20, 21, 23, 26: // int8, int2, int4, oid
		if n, err := strconv.ParseInt(t, 10, 64); err == nil {
			return n
		}
	case 700, 701: // float4, float8
		if f, err := strconv.ParseFloat(t, 64); err == nil && !math.IsInf(f, 0) && !math.IsNaN(f) {
			return f
		}
	case 16: // bool
		return t == "t"
	case 114, 3802: // json, jsonb
		var v any
		if json.Unmarshal(raw, &v) == nil {
			return v
		}
	case 17: // bytea: \x<hex>
		if b, err := hex.DecodeString(strings.TrimPrefix(t, `\x`)); err == nil {
			return base64.StdEncoding.EncodeToString(b)
		}
	case 1184: // timestamptz, in UTC (SET LOCAL TimeZone)
		if ts, err := time.Parse("2006-01-02 15:04:05.999999999Z07", t); err == nil {
			return ts.UTC().Format(time.RFC3339Nano)
		}
	case 1114: // timestamp without time zone: as written, no zone
		if ts, err := time.Parse("2006-01-02 15:04:05.999999999", t); err == nil {
			return ts.Format("2006-01-02T15:04:05.999999999")
		}
	}
	return t // numeric (every digit kept), text, uuid, date, interval, arrays...
}

// pgError maps a Postgres failure to a code of contract 0094 §1.6; anything else is retried.
func pgError(err error) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		switch {
		case pe.Code == "28P01" || pe.Code == "28000":
			return &jobs.Permanent{Err: fmt.Errorf("%w: %s", ErrDBAuth, pe.Message)}
		case pe.Code == "25006":
			return &jobs.Permanent{Err: fmt.Errorf("%w: the server refused a write: %s", ErrDBReadOnly, pe.Message)}
		case strings.HasPrefix(pe.Code, "42"), strings.HasPrefix(pe.Code, "22"):
			return &jobs.Permanent{Err: fmt.Errorf("%w: %s (%s)", ErrDBQuery, pe.Message, pe.Code)}
		}
		return fmt.Errorf("postgres: %s (%s)", pe.Message, pe.Code)
	}
	var big *pgproto3.ExceededMaxBodyLenErr
	if errors.As(err, &big) {
		return &jobs.Permanent{Err: fmt.Errorf("%w: a row is over %d MiB: select fewer or smaller columns", ErrDBTooLarge, dbMaxBytes>>20)}
	}
	msg := err.Error()
	switch {
	case errors.Is(err, ErrEgressRefused):
		return err
	case strings.Contains(msg, "server refused TLS connection"):
		return &jobs.Permanent{Err: fmt.Errorf("%w: the server does not offer TLS", ErrDBTLSRequired)}
	case strings.Contains(msg, "x509:") || strings.Contains(msg, "tls:"):
		return &jobs.Permanent{Err: fmt.Errorf("%w: %v", ErrDBTLS, err)}
	}
	return err
}

// nopLogger keeps the MySQL driver quiet: its messages would bypass the scrubber.
type nopLogger struct{}

func (nopLogger) Print(...any) {}

// dbMySQL reads over go-sql-driver/mysql: TLS required, no LOAD DATA LOCAL, no multi statements, a server-side
// prepared statement in START TRANSACTION READ ONLY after SET SESSION TRANSACTION READ ONLY and the time limit,
// then ROLLBACK.
func dbMySQL(ctx context.Context, s *dbSetup, tlsCfg *tls.Config, dial func(ctx context.Context, network, addr string) (net.Conn, error), st *sqlcheck.Statement, in map[string]any, timeout time.Duration, res *dbResult) error {
	cfg := mysql.NewConfig()
	cfg.User, cfg.Passwd, cfg.DBName = s.user, s.password, s.database
	cfg.Net, cfg.Addr = "tcp", net.JoinHostPort(s.host, strconv.Itoa(s.port))
	cfg.TLS = tlsCfg
	budget := &byteBudget{left: dbMaxBytes + 1<<20}
	cfg.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return &budgetConn{Conn: c, b: budget}, nil
	}
	cfg.Timeout, cfg.ReadTimeout, cfg.WriteTimeout = dbConnect, timeout+5*time.Second, dbConnect
	cfg.AllowAllFiles, cfg.MultiStatements, cfg.InterpolateParams = false, false, false
	cfg.AllowCleartextPasswords, cfg.AllowOldPasswords, cfg.AllowNativePasswords = false, false, true
	cfg.ParseTime, cfg.RejectReadOnly = false, false
	cfg.Logger = nopLogger{}
	cfg.Params = nil
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		return &jobs.Permanent{Err: fmt.Errorf("%w: %v", ErrDBConfig, err)}
	}
	db := sql.OpenDB(connector)
	defer db.Close()
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(ctx)
	if err != nil {
		return myError(err)
	}
	defer conn.Close()
	err = dbMySQLRead(ctx, conn, st, in, timeout, res)
	if err != nil && budget.over.Load() {
		return &jobs.Permanent{Err: fmt.Errorf("%w: the answer is over %d MiB: select fewer or smaller columns", ErrDBTooLarge, dbMaxBytes>>20)}
	}
	return err
}

// dbMySQLRead runs the statement on an open connection: read-only session and transaction, a prepared statement.
func dbMySQLRead(ctx context.Context, conn *sql.Conn, st *sqlcheck.Statement, in map[string]any, timeout time.Duration, res *dbResult) error {
	for _, q := range []string{"SET SESSION TRANSACTION READ ONLY", "SET SESSION time_zone = '+00:00'"} {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			return myError(err)
		}
	}
	// MySQL limits SELECT time in milliseconds, MariaDB in seconds
	if _, err := conn.ExecContext(ctx, "SET SESSION max_execution_time = "+strconv.FormatInt(timeout.Milliseconds(), 10)); err != nil {
		var me *mysql.MySQLError
		if !errors.As(err, &me) || me.Number != 1193 {
			return myError(err)
		}
		if _, err := conn.ExecContext(ctx, "SET SESSION max_statement_time = "+strconv.FormatInt(int64(timeout.Seconds()), 10)); err != nil {
			return myError(err)
		}
	}
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return myError(err)
	}
	defer tx.Rollback() //nolint:errcheck // always rolled back: nothing to keep
	text, names := st.MySQL()
	stmt, err := tx.PrepareContext(ctx, text)
	if err != nil {
		return myError(err)
	}
	defer stmt.Close()
	args := make([]any, 0, len(names))
	for _, n := range names {
		args = append(args, dbParam(in[n]))
	}
	qctx, qcancel := context.WithCancel(ctx)
	defer qcancel()
	rows, err := stmt.QueryContext(qctx, args...)
	if err != nil {
		return myError(err)
	}
	defer rows.Close()
	cols, err := rows.ColumnTypes()
	if err != nil {
		return myError(err)
	}
	seen := map[string]bool{}
	for _, c := range cols {
		if seen[c.Name()] {
			return &jobs.Permanent{Err: fmt.Errorf("%w: two columns are named %s: alias one", ErrDBColumns, c.Name())}
		}
		seen[c.Name()] = true
	}
	vals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	for rows.Next() {
		if len(res.rows) >= res.max {
			res.truncated = true
			qcancel() // the driver drops the connection instead of reading the rest
			break
		}
		if err := rows.Scan(ptrs...); err != nil {
			return myError(err)
		}
		row := make(map[string]any, len(cols))
		size := 0
		for i, c := range cols {
			v, n := myValue(c.DatabaseTypeName(), vals[i])
			size += n + len(c.Name())
			row[c.Name()] = v
		}
		if err := res.add(row, size); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil && !res.truncated {
		return myError(err)
	}
	return nil
}

// myValue turns a MySQL value into a value of contract 0094 §1.5 and gives its size in bytes.
func myValue(typ string, v any) (any, int) {
	switch x := v.(type) {
	case nil:
		return nil, 0
	case int64:
		return x, 8
	case uint64:
		if x > math.MaxInt64 {
			return strconv.FormatUint(x, 10), 8
		}
		return int64(x), 8
	case float32:
		return float64(x), 4
	case float64:
		return x, 8
	case time.Time:
		return x.UTC().Format(time.RFC3339Nano), 8
	case []byte:
		t := string(x)
		switch typ {
		case "TINYINT", "SMALLINT", "MEDIUMINT", "INT", "BIGINT", "YEAR":
			if n, err := strconv.ParseInt(t, 10, 64); err == nil {
				return n, len(x)
			}
		case "UNSIGNED TINYINT", "UNSIGNED SMALLINT", "UNSIGNED MEDIUMINT", "UNSIGNED INT", "UNSIGNED BIGINT":
			if n, err := strconv.ParseInt(t, 10, 64); err == nil {
				return n, len(x)
			}
		case "FLOAT", "DOUBLE":
			if f, err := strconv.ParseFloat(t, 64); err == nil {
				return f, len(x)
			}
		case "JSON":
			var j any
			if json.Unmarshal(x, &j) == nil {
				return j, len(x)
			}
		case "TIMESTAMP": // in UTC (SET SESSION time_zone)
			if ts, err := time.Parse("2006-01-02 15:04:05.999999999", t); err == nil {
				return ts.UTC().Format(time.RFC3339Nano), len(x)
			}
		case "DATETIME": // as written, no zone
			if ts, err := time.Parse("2006-01-02 15:04:05.999999999", t); err == nil {
				return ts.Format("2006-01-02T15:04:05.999999999"), len(x)
			}
		case "BINARY", "VARBINARY", "BLOB", "TINYBLOB", "MEDIUMBLOB", "LONGBLOB", "BIT", "GEOMETRY":
			return base64.StdEncoding.EncodeToString(x), len(x)
		}
		if !utf8.Valid(x) {
			return base64.StdEncoding.EncodeToString(x), len(x)
		}
		return t, len(x) // DECIMAL (every digit kept), text, DATE, TIME, ENUM...
	}
	return fmt.Sprint(v), 8
}

// myError maps a MySQL failure to a code of contract 0094 §1.6; anything else is retried.
func myError(err error) error {
	var me *mysql.MySQLError
	if errors.As(err, &me) {
		switch me.Number {
		case 1044, 1045, 1698:
			return &jobs.Permanent{Err: fmt.Errorf("%w: %s", ErrDBAuth, me.Message)}
		case 1792, 1290:
			return &jobs.Permanent{Err: fmt.Errorf("%w: the server refused a write: %s", ErrDBReadOnly, me.Message)}
		case 1054, 1064, 1146, 1149, 1305, 1370, 1142, 1143:
			return &jobs.Permanent{Err: fmt.Errorf("%w: %s (%d)", ErrDBQuery, me.Message, me.Number)}
		}
		return fmt.Errorf("mysql: %s (%d)", me.Message, me.Number)
	}
	msg := err.Error()
	switch {
	case errors.Is(err, ErrEgressRefused):
		return err
	case errors.Is(err, mysql.ErrNoTLS):
		return &jobs.Permanent{Err: fmt.Errorf("%w: the server does not offer TLS", ErrDBTLSRequired)}
	case strings.Contains(msg, "x509:") || strings.Contains(msg, "tls:"):
		return &jobs.Permanent{Err: fmt.Errorf("%w: %v", ErrDBTLS, err)}
	}
	return err
}

// byteBudget bounds what one database call reads from the network, so a huge row is refused before the driver
// buffers it whole (review M4).
type byteBudget struct {
	mu   sync.Mutex
	left int
	over atomic.Bool
}

type budgetConn struct {
	net.Conn
	b *byteBudget
}

func (c *budgetConn) Read(p []byte) (int, error) {
	c.b.mu.Lock()
	left := c.b.left
	c.b.mu.Unlock()
	if left <= 0 {
		c.b.over.Store(true)
		c.Conn.Close()
		return 0, fmt.Errorf("%w: read budget spent", ErrDBTooLarge)
	}
	if len(p) > left {
		p = p[:left]
	}
	n, err := c.Conn.Read(p)
	c.b.mu.Lock()
	c.b.left -= n
	c.b.mu.Unlock()
	return n, err
}
