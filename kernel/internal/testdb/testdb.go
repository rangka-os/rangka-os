// Package testdb gives tests a fresh database on the server named by RANGKA_TEST_DATABASE_URL
// (make test starts a throwaway Postgres and sets it). Tests skip when it is not set.
package testdb

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// New creates an empty database and returns its URL; it is dropped when the test ends.
func New(t testing.TB) string {
	t.Helper()
	return create(t, nil)
}

// NewLinguistic is New with a default collation that is not byte order (ICU en-US, else glibc en_US.UTF-8, the
// default of many hosted servers), where "a-1" < "a1" < "a_1" no longer holds. The test skips when the server offers
// neither.
func NewLinguistic(t testing.TB) string {
	t.Helper()
	return create(t, []string{
		"template template0 encoding 'UTF8' locale_provider icu icu_locale 'en-US' locale 'C.UTF-8'",
		"template template0 encoding 'UTF8' lc_collate 'en_US.UTF-8' lc_ctype 'en_US.UTF-8'",
	})
}

// create makes the database with the first of withs the server accepts (none: plain create database).
func create(t testing.TB, withs []string) string {
	t.Helper()
	base := os.Getenv("RANGKA_TEST_DATABASE_URL")
	if base == "" {
		t.Skip("RANGKA_TEST_DATABASE_URL not set (make test starts a temporary Postgres)")
	}
	isolationFromEnv()
	ctx := context.Background()
	admin, err := pg.NewPool(ctx, base, 2)
	if err != nil {
		t.Fatalf("connect %s: %v", base, err)
	}
	b := make([]byte, 4)
	rand.Read(b)
	name := "rk_test_" + hex.EncodeToString(b)
	if withs == nil {
		if _, err := admin.Exec(ctx, "create database "+name); err != nil {
			t.Fatal(err)
		}
	} else {
		var errs []string
		for _, with := range withs {
			_, err := admin.Exec(ctx, "create database "+name+" "+with)
			if err == nil {
				errs = nil
				break
			}
			errs = append(errs, err.Error())
		}
		if errs != nil {
			admin.Close()
			t.Skipf("the server offers no linguistic collation (ICU en-US or en_US.UTF-8): %s", strings.Join(errs, "; "))
		}
	}
	u, _ := url.Parse(base)
	u.Path = "/" + name
	t.Cleanup(func() {
		admin.Exec(context.Background(), "drop database if exists "+name+" with (force)")
		admin.Close()
	})
	return u.String()
}

// IsolationEnv picks the tenant isolation mode the tests run in (contract 0160 Decisions 8): shared, schema or
// database. testdb exports it as RANGKA_DB_ISOLATION, which the first migration of each new database records.
const IsolationEnv = "RANGKA_TEST_ISOLATION"

// isolationFromEnv exports RANGKA_TEST_ISOLATION as RANGKA_DB_ISOLATION for this test process, unless a test set
// RANGKA_DB_ISOLATION itself.
func isolationFromEnv() {
	if m := os.Getenv(IsolationEnv); m != "" && os.Getenv("RANGKA_DB_ISOLATION") == "" {
		os.Setenv("RANGKA_DB_ISOLATION", m)
	}
}

// Isolation is the mode the tests run in ("shared" unless RANGKA_TEST_ISOLATION says otherwise).
func Isolation() string {
	if m := os.Getenv(IsolationEnv); m != "" {
		return m
	}
	return "shared"
}
