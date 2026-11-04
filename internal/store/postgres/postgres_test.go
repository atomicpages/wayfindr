package postgres_test

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/jackc/pgx/v5"
	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" database/sql driver

	"github.com/atomicpages/wayfindr/internal/store"
	"github.com/atomicpages/wayfindr/internal/store/postgres"
	"github.com/atomicpages/wayfindr/internal/store/storetest"
)

// dsnEnv names the variable that points the tests at a Postgres server with
// pgvector available, as a postgres:// URL whose role may create databases.
// `make test-postgres` sets it; without it the Postgres tests skip.
const dsnEnv = "WAYFINDR_TEST_PG_DSN"

// newDatabase creates an empty database for one test on the server named by
// WAYFINDR_TEST_PG_DSN, drops it when the test ends, and returns its DSN.
func newDatabase(t *testing.T) string {
	t.Helper()
	admin := os.Getenv(dsnEnv)
	if admin == "" {
		t.Skipf("%s is not set; run make test-postgres", dsnEnv)
	}
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatalf("parse %s: %v", dsnEnv, err)
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatalf("connect to %s: %v", dsnEnv, err)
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

func openStore(t *testing.T, dsn string) *postgres.Store {
	t.Helper()
	s, err := postgres.Open(context.Background(), dsn)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestStore(t *testing.T) {
	storetest.Run(t, func(t *testing.T) storetest.Database {
		dsn := newDatabase(t)
		return storetest.Database{
			Open: func(ctx context.Context) (store.Store, error) {
				s, err := postgres.Open(ctx, dsn)
				if err != nil {
					return nil, err
				}
				return s, nil
			},
			SQL: func(t *testing.T) *sql.DB {
				t.Helper()
				db, err := sql.Open("pgx", dsn)
				if err != nil {
					t.Fatalf("sql.Open: %v", err)
				}
				t.Cleanup(func() { _ = db.Close() })
				return db
			},
		}
	})
}

func TestSearchIsUnsupportedUntilHybridSearchLands(t *testing.T) {
	s := openStore(t, newDatabase(t))
	user, err := s.EnsureUser(context.Background())
	if err != nil {
		t.Fatalf("EnsureUser: %v", err)
	}

	_, err = s.Search(context.Background(), store.SearchQuery{UserID: user, Text: "issue", Page: 1, Size: 10})

	if !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("Search: err = %v, want errors.ErrUnsupported", err)
	}
}

// TestMigrationGeneratesSearchColumns checks the schema that Postgres search
// (design §7.5) will read: the weighted search_text vector and the qualified
// name and title the trigram index covers, all generated from the stored row.
func TestMigrationGeneratesSearchColumns(t *testing.T) {
	ctx := context.Background()
	dsn := newDatabase(t)
	s := openStore(t, dsn)
	user, err := s.EnsureUser(ctx)
	if err != nil {
		t.Fatalf("EnsureUser: %v", err)
	}
	def := `{"name":"createIssue","annotations":{"title":"New ticket"},"description":"Opens one.",` +
		`"inputSchema":{"type":"object","properties":{"teamId":{"description":"Owning squad"}}}}`
	tl, err := store.NewTool("linear", []byte(def), []byte{1})
	if err != nil {
		t.Fatalf("NewTool: %v", err)
	}
	if _, err := s.ReplaceTools(ctx, user, "linear", []store.Tool{tl}); err != nil {
		t.Fatalf("ReplaceTools: %v", err)
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })

	var qualified, title, searchText string
	// Each lexeme with its weights; positions are left out.
	if err := conn.QueryRow(ctx, `SELECT qualified_name, title,
			(SELECT string_agg(lexeme || ':' || array_to_string(weights, ''), ' ' ORDER BY lexeme)
			 FROM unnest(search_text))
		FROM tools`).Scan(&qualified, &title, &searchText); err != nil {
		t.Fatalf("read generated columns: %v", err)
	}

	want := []string{"linear.createIssue", "New ticket",
		"create:A id:C issue:A linear:A new:B one:D opens:D owning:D squad:D team:C ticket:B"}
	got := []string{qualified, title, searchText}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("generated columns (-want +got):\n%s", diff)
	}
}
