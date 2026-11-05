// Package parity_test checks that the two store drivers agree on search
// (design §7.5, ADR 0005). Behaviour with one right answer, worked by hand
// (pagination, fusion, the connector filter, model identity), must come out
// identical from both drivers. Lexical ranking may differ, so on the golden
// fixture Postgres is held to a top-5 overlap with SQLite instead.
package parity_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/atomicpages/wayfindr/internal/store"
	"github.com/atomicpages/wayfindr/internal/store/postgres"
	"github.com/atomicpages/wayfindr/internal/store/postgres/pgtest"
	"github.com/atomicpages/wayfindr/internal/store/sqlite"
)

// driver opens a fresh, empty store of one kind for a test.
type driver struct {
	name string
	open func(t *testing.T) store.Store
}

func drivers() []driver {
	return []driver{
		{"sqlite", func(t *testing.T) store.Store {
			t.Helper()
			s, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "wayfindr.db"))
			if err != nil {
				t.Fatalf("sqlite.Open: %v", err)
			}
			t.Cleanup(func() { _ = s.Close() })
			return s
		}},
		{"postgres", func(t *testing.T) store.Store {
			t.Helper()
			return openPostgres(t, pgtest.NewDatabase(t))
		}},
		// Search must not depend on the database's locale (design §7.5): a
		// C ctype classifies and lowercases only ASCII letters itself.
		{"postgres-c-ctype", func(t *testing.T) store.Store {
			t.Helper()
			return openPostgres(t, pgtest.NewDatabaseWithLocale(t, pgtest.Locale{Encoding: "UTF8", Locale: "C"}))
		}},
	}
}

func openPostgres(t *testing.T, dsn string) store.Store {
	t.Helper()
	s, err := postgres.Open(context.Background(), dsn)
	if err != nil {
		t.Fatalf("postgres.Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// forEachDriver runs test once per driver, each on a fresh store with its
// local user. The Postgres run skips without a test database.
func forEachDriver(t *testing.T, test func(t *testing.T, s store.Store, user string)) {
	t.Helper()
	for _, d := range drivers() {
		t.Run(d.name, func(t *testing.T) {
			s := d.open(t)
			user, err := s.EnsureUser(context.Background())
			if err != nil {
				t.Fatalf("EnsureUser: %v", err)
			}
			test(t, s, user)
		})
	}
}

// def builds a catalog entry from a literal tool definition.
func def(t *testing.T, connector, definition string) store.Tool {
	t.Helper()
	tl, err := store.NewTool(connector, json.RawMessage(definition), []byte(definition))
	if err != nil {
		t.Fatalf("NewTool: %v", err)
	}
	return tl
}

func replace(t *testing.T, s store.Store, userID, connector string, tools ...store.Tool) {
	t.Helper()
	if _, err := s.ReplaceTools(context.Background(), userID, connector, tools); err != nil {
		t.Fatalf("ReplaceTools: %v", err)
	}
}

// embedAs stores vecs[i] as tools[i]'s embedding under modelID.
func embedAs(t *testing.T, s store.Store, userID, modelID string, tools []store.Tool, vecs ...[]float32) {
	t.Helper()
	if len(tools) != len(vecs) {
		t.Fatalf("%d tools, %d vectors", len(tools), len(vecs))
	}
	tvs := make([]store.ToolVector, len(tools))
	for i, tl := range tools {
		tvs[i] = store.ToolVector{Connector: tl.Connector, Name: tl.Name, ContentHash: tl.ContentHash, Vector: vecs[i]}
	}
	if err := s.SetEmbeddings(context.Background(), userID, modelID, tvs); err != nil {
		t.Fatalf("SetEmbeddings: %v", err)
	}
}

func search(t *testing.T, s store.Store, q store.SearchQuery) store.SearchPage {
	t.Helper()
	page, err := s.Search(context.Background(), q)
	if err != nil {
		t.Fatalf("Search(%q): %v", q.Text, err)
	}
	return page
}

// qualified returns the page's qualified tool names in rank order.
func qualified(page store.SearchPage) []string {
	names := []string{}
	for _, tl := range page.Tools {
		names = append(names, tl.Connector+"."+tl.Name)
	}
	return names
}
