package apptest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Throwaway Postgres for `rangka test` (contract 0137 §3): a cluster of its own when no server is given, and the
// databases the runner creates and drops on a server.

// pgBinCandidates are the directories FindPGBin tries after $PGBIN, in the order scripts/pgtemp.sh tries them (plus
// Linuxbrew): Debian/Ubuntu, PATH, pg_config, Homebrew, DBngin, Postgres.app. Within a glob the newest version first.
func pgBinCandidates(glob func(string) []string, lookPath func(string) (string, error), pgConfig func() string) []string {
	newest := func(pattern string) []string {
		m := glob(pattern)
		sort.Slice(m, func(i, j int) bool { return versionLess(m[j], m[i]) })
		return m
	}
	var out []string
	out = append(out, newest("/usr/lib/postgresql/*/bin")...)
	if p, err := lookPath("postgres"); err == nil {
		out = append(out, filepath.Dir(p))
	}
	if d := pgConfig(); d != "" {
		out = append(out, d)
	}
	for _, g := range []string{"/opt/homebrew/opt/postgresql@*/bin", "/usr/local/opt/postgresql@*/bin", "/home/linuxbrew/.linuxbrew/opt/postgresql@*/bin",
		"/Users/Shared/DBngin/postgresql/*/bin", "/Applications/Postgres.app/Contents/Versions/*/bin"} {
		out = append(out, newest(g)...)
	}
	return out
}

// versionLess orders paths by the numbers in them (postgresql/9 before postgresql/16), as sort -V does.
func versionLess(a, b string) bool {
	na, nb := numbers(a), numbers(b)
	for i := 0; i < len(na) && i < len(nb); i++ {
		if na[i] != nb[i] {
			return na[i] < nb[i]
		}
	}
	if len(na) != len(nb) {
		return len(na) < len(nb)
	}
	return a < b
}

func numbers(s string) []int {
	var out []int
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r < '0' || r > '9' }) {
		n, _ := strconv.Atoi(f)
		out = append(out, n)
	}
	return out
}

// FindPGBin is $PGBIN, else the first candidate directory with both initdb and postgres ("" when none).
func FindPGBin() string {
	if d := os.Getenv("PGBIN"); d != "" {
		return d
	}
	pgConfig := func() string {
		out, err := exec.Command("pg_config", "--bindir").Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
	glob := func(p string) []string { m, _ := filepath.Glob(p); return m }
	for _, d := range pgBinCandidates(glob, exec.LookPath, pgConfig) {
		if isExec(filepath.Join(d, "initdb")) && isExec(filepath.Join(d, "postgres")) {
			return d
		}
	}
	return ""
}

func isExec(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir() && st.Mode()&0o111 != 0
}

// Cluster is a throwaway Postgres cluster in a temporary directory.
type Cluster struct {
	Dir, Bin string
	URL      string // the maintenance database, as the trusted superuser rangka
}

// StartCluster runs initdb and starts the server on a free loopback port, with fsync off (nothing here is kept).
func StartCluster(ctx context.Context) (*Cluster, error) {
	bin := FindPGBin()
	if bin == "" {
		return nil, fmt.Errorf("no PostgreSQL server binaries found: install PostgreSQL 16+, set PGBIN to the directory with initdb and postgres, or pass --db")
	}
	if os.Geteuid() == 0 {
		return nil, fmt.Errorf("initdb does not run as root: run rangka test as another user, or pass --db with a Postgres server")
	}
	dir, err := os.MkdirTemp("", "rangka-test-pg-")
	if err != nil {
		return nil, err
	}
	c := &Cluster{Dir: dir, Bin: bin}
	data := filepath.Join(dir, "data")
	run := func(name string, args ...string) error {
		cmd := exec.CommandContext(ctx, filepath.Join(bin, name), args...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("%s: %v\n%s", name, err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	if err := run("initdb", "-D", data, "-U", "rangka", "--auth=trust", "-E", "UTF8", "--locale=C.UTF-8"); err != nil {
		os.RemoveAll(data)
		if err2 := run("initdb", "-D", data, "-U", "rangka", "--auth=trust", "-E", "UTF8", "--locale=C"); err2 != nil {
			os.RemoveAll(dir)
			return nil, err
		}
	}
	port, err := freePort()
	if err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	opts := fmt.Sprintf("-p %d -k %s -c listen_addresses=127.0.0.1 -c fsync=off -c full_page_writes=off", port, dir)
	if err := run("pg_ctl", "-D", data, "-l", filepath.Join(dir, "pg.log"), "-o", opts, "-w", "start"); err != nil {
		log, _ := os.ReadFile(filepath.Join(dir, "pg.log"))
		os.RemoveAll(dir)
		return nil, fmt.Errorf("%v\n%s", err, log)
	}
	c.URL = fmt.Sprintf("postgres://rangka@127.0.0.1:%d/postgres?sslmode=disable", port)
	return c, nil
}

// Stop stops the server and removes its directory.
func (c *Cluster) Stop() {
	if c == nil {
		return
	}
	cmd := exec.Command(filepath.Join(c.Bin, "pg_ctl"), "-D", filepath.Join(c.Dir, "data"), "-m", "immediate", "-w", "stop")
	_ = cmd.Run()
	os.RemoveAll(c.Dir)
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// DBPrefix starts the name of every database the runner creates; it drops no other.
const DBPrefix = "rangka_test_"

// newDBName is DBPrefix, a random part and a suffix.
func newDBName(suffix string) string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return DBPrefix + hex.EncodeToString(b) + "_" + suffix
}

// dbURL is server with its database replaced by name.
func dbURL(server, name string) (string, error) {
	u, err := url.Parse(server)
	if err != nil {
		return "", fmt.Errorf("--db: %w", err)
	}
	if u.Scheme != "postgres" && u.Scheme != "postgresql" {
		return "", fmt.Errorf("--db: want a postgres:// URL")
	}
	u.Path = "/" + name
	return u.String(), nil
}

// admin runs CREATE and DROP DATABASE on the server's own database.
type admin struct {
	server string
	pool   *pg.Pool
}

func newAdmin(ctx context.Context, server string) (*admin, error) {
	p, err := pg.NewPool(ctx, server, 2)
	if err != nil {
		return nil, fmt.Errorf("test database server: %w", err)
	}
	return &admin{server: server, pool: p}, nil
}

func quoteIdent(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

// create makes database name, from template when given; it returns its URL.
func (a *admin) create(ctx context.Context, name, template string) (string, error) {
	if !strings.HasPrefix(name, DBPrefix) {
		return "", fmt.Errorf("refusing to create %q: not a %s database", name, DBPrefix)
	}
	sql := "create database " + quoteIdent(name)
	if template != "" {
		sql += " template " + quoteIdent(template)
	}
	var err error
	for i := 0; i < 50; i++ { // a template still held by a closing connection answers 55006 for a moment
		if _, err = a.pool.Exec(ctx, sql); err == nil || !pg.IsCode(err, "55006") {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		return "", fmt.Errorf("create database %s: %w (the --db role needs CREATEDB)", name, err)
	}
	return dbURL(a.server, name)
}

// drop removes database name, closing what still holds it; only DBPrefix databases.
func (a *admin) drop(ctx context.Context, name string) error {
	if !strings.HasPrefix(name, DBPrefix) {
		return fmt.Errorf("refusing to drop %q: not a %s database", name, DBPrefix)
	}
	_, err := a.pool.Exec(ctx, "drop database if exists "+quoteIdent(name)+" with (force)")
	return err
}

func (a *admin) close() { a.pool.Close() }
