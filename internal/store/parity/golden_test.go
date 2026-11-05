package parity_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/atomicpages/wayfindr/internal/store"
)

// goldenDir is the SQLite store's search golden fixture; its README.md has
// the provenance and the meaning of each query's expectations.
func goldenDir() string { return filepath.Join("..", "sqlite", "testdata", "golden") }

// goldenQuery is one entry of queries.json or hybrid_queries.json. first,
// when set, must be the top result; every name in top5 must be among the top
// five.
type goldenQuery struct {
	Kind       string   `json:"kind"`
	Query      string   `json:"query"`
	Connectors []string `json:"connectors"`
	First      string   `json:"first"`
	Top5       []string `json:"top5"`
}

// failures lists how the first page got misses q's expectations; nil means
// it meets them.
func (q goldenQuery) failures(got []string) []string {
	var out []string
	if q.First != "" && (len(got) == 0 || got[0] != q.First) {
		out = append(out, "first = "+strings.Join(got, ", ")+"; want "+q.First)
	}
	for _, want := range q.Top5 {
		if !slices.Contains(got, want) {
			out = append(out, "top 5 = "+strings.Join(got, ", ")+"; missing "+want)
		}
	}
	return out
}

// expected is every name q expects in the top five, first included.
func (q goldenQuery) expected() []string {
	out := slices.Clone(q.Top5)
	if q.First != "" && !slices.Contains(out, q.First) {
		out = append(out, q.First)
	}
	return out
}

func (q goldenQuery) search(userID string) store.SearchQuery {
	return store.SearchQuery{UserID: userID, Text: q.Query, Connectors: q.Connectors, Page: 1, Size: 5}
}

// loadGoldenTools reads the fixture's tool definitions, one connector per
// file.
func loadGoldenTools(t *testing.T) map[string][]store.Tool {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(goldenDir(), "tools", "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("glob golden tools: %v (%d files)", err, len(files))
	}
	out := map[string][]store.Tool{}
	for _, f := range files {
		connector := strings.TrimSuffix(filepath.Base(f), ".json")
		raw, err := os.ReadFile(f) //nolint:gosec // f comes from globbing testdata.
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		var defs []json.RawMessage
		if err := json.Unmarshal(raw, &defs); err != nil {
			t.Fatalf("parse %s: %v", f, err)
		}
		for _, d := range defs {
			out[connector] = append(out[connector], def(t, connector, string(d)))
		}
	}
	return out
}

// loadGoldenQueries reads one query file of the fixture.
func loadGoldenQueries(t *testing.T, name string) []goldenQuery {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(goldenDir(), name)) //nolint:gosec // name is a fixture file name.
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	var queries []goldenQuery
	if err := json.Unmarshal(raw, &queries); err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	return queries
}

// goldenStores holds the fixture loaded into one store of each driver.
type goldenStores struct {
	sqlite, postgres   store.Store
	sqliteUser, pgUser string
	tools              map[string][]store.Tool
}

// newGoldenStores loads the fixture into both drivers. It skips t without a
// Postgres test database.
func newGoldenStores(t *testing.T) goldenStores {
	t.Helper()
	tools := loadGoldenTools(t)
	var g goldenStores
	g.tools = tools
	for _, d := range drivers() {
		if d.name != "sqlite" && d.name != "postgres" {
			continue // the fixture is ASCII, so another locale adds nothing
		}
		s := d.open(t)
		user, err := s.EnsureUser(t.Context())
		if err != nil {
			t.Fatalf("%s EnsureUser: %v", d.name, err)
		}
		for connector, ts := range tools {
			replace(t, s, user, connector, ts...)
		}
		switch d.name {
		case "sqlite":
			g.sqlite, g.sqliteUser = s, user
		case "postgres":
			g.postgres, g.pgUser = s, user
		}
	}
	return g
}

// overlap is the share of a's names that b also has; two empty lists agree.
func overlap(a, b []string) float64 {
	if len(a) == 0 && len(b) == 0 {
		return 1
	}
	n := 0
	for _, name := range a {
		if slices.Contains(b, name) {
			n++
		}
	}
	return float64(n) / float64(max(len(a), len(b)))
}

// Parity floors for TestLexicalParityOnGolden. Postgres computes SQLite's
// BM25F over its tsvector, but the tsvector merges the description and the
// parameter descriptions into one field and its tokenizer does not split
// letter/digit or acronym boundaries, so the lower places of a top five can
// differ. When these were set, the mean
// overlap was 0.92 and the lowest 0.6 (3 of 5), on three queries whose last
// places are near-ties. The floors leave room for that and still catch a
// broken idf, plural folding, or typo expansion, each of which sinks whole
// queries.
const (
	minMeanOverlap  = 0.8
	minQueryOverlap = 0.6
)

// TestLexicalParityOnGolden compares Postgres's lexical top five with
// SQLite's for every golden query (design §7.5: parity is top-5 overlap, not
// identical order). Every name a query expects, its first included, must
// also be in Postgres's top five; the strict golden pass rate (first must be
// first) is logged.
func TestLexicalParityOnGolden(t *testing.T) {
	g := newGoldenStores(t)
	queries := loadGoldenQueries(t, "queries.json")

	var sum float64
	strict := 0
	for _, q := range queries {
		lite := qualified(search(t, g.sqlite, q.search(g.sqliteUser)))
		pg := qualified(search(t, g.postgres, q.search(g.pgUser)))
		ov := overlap(lite, pg)
		sum += ov
		if ov < minQueryOverlap {
			t.Errorf("%s %q: top-5 overlap %.1f < %.1f\n sqlite   %v\n postgres %v", q.Kind, q.Query, ov, minQueryOverlap, lite, pg)
		}
		for _, want := range q.expected() {
			if !slices.Contains(pg, want) {
				t.Errorf("%s %q: postgres top 5 %v is missing %s", q.Kind, q.Query, pg, want)
			}
		}
		if len(q.failures(pg)) == 0 {
			strict++
		}
	}
	mean := sum / float64(len(queries))
	t.Logf("mean top-5 overlap %.3f; postgres meets %d of %d golden expectations strictly", mean, strict, len(queries))
	if mean < minMeanOverlap {
		t.Errorf("mean top-5 overlap %.3f < %.1f", mean, minMeanOverlap)
	}
}
