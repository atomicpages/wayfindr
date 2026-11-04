package sqlite_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/atomicpages/wayfindr/internal/store"
	"github.com/atomicpages/wayfindr/internal/store/sqlite"
	"github.com/atomicpages/wayfindr/internal/store/storetest"
)

func TestStore(t *testing.T) {
	storetest.Run(t, func(t *testing.T) storetest.Database {
		path := filepath.Join(t.TempDir(), "wayfindr.db")
		return storetest.Database{
			Open: func(ctx context.Context) (store.Store, error) {
				s, err := sqlite.Open(ctx, path)
				if err != nil {
					return nil, err
				}
				return s, nil
			},
			SQL: func(t *testing.T) *sql.DB {
				t.Helper()
				db, err := sql.Open("sqlite", path)
				if err != nil {
					t.Fatalf("sql.Open: %v", err)
				}
				t.Cleanup(func() { _ = db.Close() })
				return db
			},
		}
	})
}

func openStore(t *testing.T, path string) *sqlite.Store {
	t.Helper()
	s, err := sqlite.Open(context.Background(), path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func replace(t *testing.T, s store.Store, userID, connector string, tools ...store.Tool) []string {
	t.Helper()
	changed, err := s.ReplaceTools(context.Background(), userID, connector, tools)
	if err != nil {
		t.Fatalf("ReplaceTools: %v", err)
	}
	return changed
}

// newStore opens a fresh store in a temp dir and returns it with the local user.
func newStore(t *testing.T) (*sqlite.Store, string) {
	t.Helper()
	s := openStore(t, filepath.Join(t.TempDir(), "wayfindr.db"))
	userID, err := s.EnsureUser(context.Background())
	if err != nil {
		t.Fatalf("EnsureUser: %v", err)
	}
	return s, userID
}
