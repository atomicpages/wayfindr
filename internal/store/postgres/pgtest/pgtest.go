// Package pgtest gives tests a throwaway Postgres database. The Postgres
// driver's tests and the cross-driver parity tests share it, since neither can
// import the other's test files.
package pgtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
)

// DSNEnv names the variable that points the tests at a Postgres server with
// pgvector available, as a postgres:// URL whose role may create databases.
// `make test-postgres` sets it; without it the Postgres tests skip.
const DSNEnv = "WAYFINDR_TEST_PG_DSN"

// NewDatabase creates an empty database for one test on the server named by
// WAYFINDR_TEST_PG_DSN, drops it when the test ends, and returns its DSN. It
// skips t when the variable is unset.
func NewDatabase(t *testing.T) string {
	t.Helper()
	admin := os.Getenv(DSNEnv)
	if admin == "" {
		t.Skipf("%s is not set; run make test-postgres", DSNEnv)
	}
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatalf("parse %s: %v", DSNEnv, err)
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatalf("connect to %s: %v", DSNEnv, err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })

	suffix := make([]byte, 8)
	_, _ = rand.Read(suffix)
	name := "wayfindr_test_" + hex.EncodeToString(suffix)
	ident := pgx.Identifier{name}.Sanitize()
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+ident); err != nil {
		t.Fatalf("create database: %v", err)
	}
	t.Cleanup(func() {
		if _, err := conn.Exec(context.Background(), "DROP DATABASE "+ident+" WITH (FORCE)"); err != nil {
			t.Errorf("drop database %s: %v", name, err)
		}
	})
	u.Path = "/" + name
	return u.String()
}
