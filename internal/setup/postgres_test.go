package setup_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/atomicpages/wayfindr/internal/secrets"
	"github.com/atomicpages/wayfindr/internal/setup"
)

// pgDSNEnv names the variable that points the tests at a Postgres server
// with pgvector available, as a postgres:// URL whose role may create
// databases. `make test-postgres` sets it; without it these tests skip.
const pgDSNEnv = "WAYFINDR_TEST_PG_DSN"

// newPGDatabase creates an empty database for one test on the server named
// by WAYFINDR_TEST_PG_DSN, drops it when the test ends, and returns its DSN.
func newPGDatabase(t *testing.T) string {
	t.Helper()
	admin := os.Getenv(pgDSNEnv)
	if admin == "" {
		t.Skipf("%s is not set; run make test-postgres", pgDSNEnv)
	}
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatalf("parse %s: %v", pgDSNEnv, err)
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatalf("connect to %s: %v", pgDSNEnv, err)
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

// pgSnapshot records the database's schema version and the row count of
// every table in the public schema, as dbSnapshot does for SQLite.
func pgSnapshot(t *testing.T, dsn string) map[string]int {
	t.Helper()
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()

	got := map[string]int{}
	var version int
	if err := conn.QueryRow(ctx, "SELECT MAX(version) FROM schema_version").Scan(&version); err != nil {
		t.Fatalf("read schema version: %v", err)
	}
	got["schema version"] = version

	rows, err := conn.Query(ctx, "SELECT table_name FROM information_schema.tables WHERE table_schema = 'public' AND table_type = 'BASE TABLE'")
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}
	for _, table := range tables {
		var n int
		if err := conn.QueryRow(ctx, "SELECT COUNT(*) FROM "+pgx.Identifier{table}.Sanitize()).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		got["rows in "+table] = n
	}
	return got
}

func TestInitPreparesAPostgresStoreAndASecondRunChangesNothing(t *testing.T) {
	dsn := newPGDatabase(t)
	f := newFixture(t)
	f.writeConfig(t, fmt.Sprintf("[storage]\ndriver = \"postgres\"\ndsn = %q\n", dsn))
	ctx := context.Background()

	first, err := setup.Init(ctx, f.options())

	if err != nil {
		t.Fatalf("first Init: %v", err)
	}
	if id, err := uuid.Parse(first.UserID); err != nil || id.Version() != 7 {
		t.Errorf("UserID = %q, want a UUIDv7", first.UserID)
	}
	if first.KeySource != secrets.SourceKeychain || !first.TokenCreated {
		t.Errorf("KeySource, TokenCreated = %q, %v, want keychain, true", first.KeySource, first.TokenCreated)
	}
	if m := mode(t, f.paths.ClientTokenFile()); m != 0o600 {
		t.Errorf("client token mode = %v, want 0600", m)
	}
	if _, err := os.Stat(f.paths.DBFile()); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("sqlite database stat err = %v, want none created for postgres", err)
	}
	dbBefore := pgSnapshot(t, dsn)
	if dbBefore["rows in users"] != 1 || dbBefore["schema version"] < 1 {
		t.Fatalf("first run left %v, want schema version >= 1 and 1 user", dbBefore)
	}
	root := filepath.Dir(f.paths.DataDir)
	before := snapshot(t, root)
	keychainBefore := maps.Clone(f.keychain.Items)

	second, err := setup.Init(ctx, f.options())

	if err != nil {
		t.Fatalf("second Init: %v", err)
	}
	if diff := cmp.Diff(before, snapshot(t, root)); diff != "" {
		t.Errorf("files changed on the second run (-before +after):\n%s", diff)
	}
	if diff := cmp.Diff(dbBefore, pgSnapshot(t, dsn)); diff != "" {
		t.Errorf("database changed on the second run (-before +after):\n%s", diff)
	}
	if diff := cmp.Diff(keychainBefore, f.keychain.Items); diff != "" {
		t.Errorf("keychain changed on the second run (-before +after):\n%s", diff)
	}
	if second.TokenCreated || second.UserID != first.UserID || second.KeySource != first.KeySource {
		t.Errorf("second run TokenCreated, user, key source = %v, %q, %q, want false, %q, %q",
			second.TokenCreated, second.UserID, second.KeySource, first.UserID, first.KeySource)
	}
}
