package sqlite_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/google/uuid"

	"github.com/atomicpages/wayfindr/internal/store"
	"github.com/atomicpages/wayfindr/internal/store/sqlite"
)

func openStore(t *testing.T, path string) *sqlite.Store {
	t.Helper()
	s, err := sqlite.Open(context.Background(), path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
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

func TestEnsureUserCreatesOneUUIDv7UserAndReturnsItAfterReopen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "wayfindr.db")

	first, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	id, err := first.EnsureUser(ctx)
	if err != nil {
		t.Fatalf("EnsureUser: %v", err)
	}
	again, err := first.EnsureUser(ctx)
	if err != nil {
		t.Fatalf("EnsureUser again: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	parsed, err := uuid.Parse(id)
	if err != nil {
		t.Fatalf("user ID %q is not a UUID: %v", id, err)
	}
	if parsed.Version() != 7 {
		t.Errorf("user ID version = %d, want 7", parsed.Version())
	}
	if again != id {
		t.Errorf("second EnsureUser = %q, want %q", again, id)
	}

	// Reopening reruns migrations (a no-op) and keeps the same user.
	reopened := openStore(t, path)
	afterReopen, err := reopened.EnsureUser(ctx)
	if err != nil {
		t.Fatalf("EnsureUser after reopen: %v", err)
	}
	if afterReopen != id {
		t.Errorf("EnsureUser after reopen = %q, want %q", afterReopen, id)
	}
}

func TestOpenRefusesDatabaseFromNewerBinary(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "wayfindr.db")
	s, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// Arrange: simulate a newer binary having migrated this database.
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE schema_version SET version = 9999`); err != nil {
		t.Fatalf("bump schema_version: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close raw db: %v", err)
	}

	s, err = sqlite.Open(ctx, path)

	if !errors.Is(err, store.ErrSchemaTooNew) {
		if s != nil {
			_ = s.Close()
		}
		t.Fatalf("Open: err = %v, want ErrSchemaTooNew", err)
	}
}
