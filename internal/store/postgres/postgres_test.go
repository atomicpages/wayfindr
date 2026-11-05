package postgres_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/jackc/pgx/v5"
	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" database/sql driver

	"github.com/atomicpages/wayfindr/internal/store"
	"github.com/atomicpages/wayfindr/internal/store/postgres"
	"github.com/atomicpages/wayfindr/internal/store/postgres/pgtest"
	"github.com/atomicpages/wayfindr/internal/store/storetest"
)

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
		dsn := pgtest.NewDatabase(t)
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

// TestMigrationGeneratesSearchColumns checks the schema that Postgres search
// (design §7.5) reads: the weighted search_text vector and the qualified
// name and title the trigram index covers, all generated from the stored row.
func TestMigrationGeneratesSearchColumns(t *testing.T) {
	ctx := context.Background()
	dsn := pgtest.NewDatabase(t)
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

// TestOpenRefusesNonUTF8Database: tool definitions are UTF-8 JSON and search
// tokenises them with the ICU root collation (design §7.5), so Open refuses a
// database in another encoding instead of failing inside a migration.
func TestOpenRefusesNonUTF8Database(t *testing.T) {
	dsn := pgtest.NewDatabaseWithLocale(t, pgtest.Locale{Encoding: "SQL_ASCII", Locale: "C"})

	s, err := postgres.Open(context.Background(), dsn)
	if err == nil {
		_ = s.Close()
		t.Fatal("Open succeeded, want ErrUnsupportedDatabase")
	}
	if !errors.Is(err, postgres.ErrUnsupportedDatabase) {
		t.Errorf("Open error = %v, want ErrUnsupportedDatabase", err)
	}
}
