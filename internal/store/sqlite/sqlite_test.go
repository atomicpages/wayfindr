package sqlite_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/atomicpages/wayfindr/internal/store"
	"github.com/atomicpages/wayfindr/internal/store/sqlite"
	"github.com/atomicpages/wayfindr/internal/store/storetest"
)

// TestStore runs the shared Store suite, search included. The tests in this
// package cover what only SQLite has: the in-memory search index, its
// tokenizer, and the connection pragmas.
func TestStore(t *testing.T) {
	storetest.RunDriver(t, storetest.SQLite)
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

func search(t *testing.T, s store.Store, q store.SearchQuery) store.SearchPage {
	t.Helper()
	page, err := s.Search(context.Background(), q)
	if err != nil {
		t.Fatalf("Search(%q): %v", q.Text, err)
	}
	return page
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
