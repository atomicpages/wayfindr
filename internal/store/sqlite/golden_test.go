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

// goldenQuery is one entry of testdata/golden/queries.json. first, when set,
// must be the top result; every name in top5 must be among the top five.
type goldenQuery struct {
	Kind       string   `json:"kind"`
	Query      string   `json:"query"`
	Connectors []string `json:"connectors"`
	First      string   `json:"first"`
	Top5       []string `json:"top5"`
}

// TestSearchGolden checks lexical search quality (design §10) against a fixture
// of real-style tool definitions; testdata/golden/README.md has its provenance.
func TestSearchGolden(t *testing.T) {
	s, user := newStore(t)
	files, err := filepath.Glob(filepath.Join("testdata", "golden", "tools", "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("glob golden tools: %v (%d files)", err, len(files))
	}
	total := 0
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
		var tools []store.Tool
		for _, d := range defs {
			tools = append(tools, def(t, connector, string(d)))
		}
		replace(t, s, user, connector, tools...)
		total += len(tools)
	}

	raw, err := os.ReadFile(filepath.Join("testdata", "golden", "queries.json"))
	if err != nil {
		t.Fatalf("read queries: %v", err)
	}
	var queries []goldenQuery
	if err := json.Unmarshal(raw, &queries); err != nil {
		t.Fatalf("parse queries: %v", err)
	}
	t.Logf("golden fixture: %d tools, %d queries", total, len(queries))

	for _, q := range queries {
		t.Run(q.Kind+"/"+q.Query, func(t *testing.T) {
			page := search(t, s, store.SearchQuery{UserID: user, Text: q.Query, Connectors: q.Connectors, Page: 1, Size: 5})
			got := qualified(page)
			if q.First != "" && (len(got) == 0 || got[0] != q.First) {
				t.Errorf("first = %v, want %s", got, q.First)
			}
			for _, want := range q.Top5 {
				if !slices.Contains(got, want) {
					t.Errorf("top 5 = %v, missing %s", got, want)
				}
			}
		})
	}
}
