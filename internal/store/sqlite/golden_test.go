package sqlite_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/atomicpages/wayfindr/internal/store"
)

// goldenQuery is one entry of testdata/golden/queries.json or
// hybrid_queries.json. first, when set, must be the top result; every name
// in top5 must be among the top five.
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

// goldenDir holds the search golden fixture; README.md there has its
// provenance.
func goldenDir() string { return filepath.Join("testdata", "golden") }

// loadGoldenTools reads the fixture's tool definitions, one connector per
// file, in file-name order.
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

// newGoldenStore opens a store holding the fixture's tools.
func newGoldenStore(t *testing.T) (store.Store, string, map[string][]store.Tool) {
	t.Helper()
	s, user := newStore(t)
	tools := loadGoldenTools(t)
	for connector, ts := range tools {
		replace(t, s, user, connector, ts...)
	}
	return s, user, tools
}

// TestSearchGolden checks lexical search quality (design §10) against a
// fixture of real-style tool definitions.
func TestSearchGolden(t *testing.T) {
	s, user, tools := newGoldenStore(t)
	queries := loadGoldenQueries(t, "queries.json")
	total := 0
	for _, ts := range tools {
		total += len(ts)
	}
	t.Logf("golden fixture: %d tools, %d queries", total, len(queries))

	for _, q := range queries {
		t.Run(q.Kind+"/"+q.Query, func(t *testing.T) {
			page := search(t, s, store.SearchQuery{UserID: user, Text: q.Query, Connectors: q.Connectors, Page: 1, Size: 5})
			for _, f := range q.failures(qualified(page)) {
				t.Error(f)
			}
		})
	}
}
