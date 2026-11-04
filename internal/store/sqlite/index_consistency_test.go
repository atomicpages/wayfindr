package sqlite_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/atomicpages/wayfindr/internal/store"
)

// consistencyWords build random descriptions; every description also
// contains "catalog", so a "catalog" query matches every entry.
func consistencyWords() []string {
	return []string{"issue", "project", "channel", "message", "file", "query", "release", "branch", "comment", "label"}
}

// randomTool builds an entry whose content hash follows its description,
// as the catalog's content hash does.
func randomTool(t *testing.T, r *rand.Rand, connector, name string) store.Tool {
	t.Helper()
	words := consistencyWords()
	desc := "catalog"
	for range 1 + r.IntN(3) {
		desc += " " + words[r.IntN(len(words))]
	}
	hash := sha256.Sum256([]byte(desc))
	definition := fmt.Sprintf(`{"name":%q,"description":%q,"inputSchema":{"type":"object","properties":{"%s":{"type":"string","description":"%s id"}}}}`,
		name, desc, words[r.IntN(len(words))], words[r.IntN(len(words))])
	tl, err := store.NewTool(connector, json.RawMessage(definition), hash[:])
	if err != nil {
		t.Fatalf("NewTool: %v", err)
	}
	return tl
}

// searchAll returns every page of a query, concatenated.
func searchAll(t *testing.T, s store.Store, user, text string) []store.Tool {
	t.Helper()
	var all []store.Tool
	for p := 1; ; p++ {
		page := search(t, s, store.SearchQuery{UserID: user, Text: text, Page: p, Size: 3})
		all = append(all, page.Tools...)
		if !page.HasMore {
			return all
		}
	}
}

// TestSearchIndexStaysConsistentWithStoredRows applies seeded random
// sequences of catalog writes. After each write, search results must equal
// those of a store reopened from disk (whose index is built from the rows),
// and a query matching everything must return exactly the stored entries.
func TestSearchIndexStaysConsistentWithStoredRows(t *testing.T) {
	ctx := context.Background()
	connectors := []string{"github", "linear", "slack"}
	names := []string{"create", "list", "get", "update", "delete"}
	queries := append([]string{"catalog", "create issue", "projct", "id"}, consistencyWords()...)

	for seed := range uint64(4) {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			r := rand.New(rand.NewPCG(seed, 0)) //nolint:gosec // seeded so failures reproduce.
			path := filepath.Join(t.TempDir(), "wayfindr.db")
			s := openStore(t, path)
			user, err := s.EnsureUser(ctx)
			if err != nil {
				t.Fatalf("EnsureUser: %v", err)
			}
			model := map[string]map[string]bool{} // connector → tool names in the catalog

			for step := range 25 {
				connector := connectors[r.IntN(len(connectors))]
				var op string
				switch r.IntN(4) {
				case 0, 1:
					op = "replace " + connector
					var tools []store.Tool
					model[connector] = map[string]bool{}
					for _, name := range names {
						if r.IntN(2) == 0 {
							tools = append(tools, randomTool(t, r, connector, name))
							model[connector][name] = true
						}
					}
					replace(t, s, user, connector, tools...)
				case 2:
					op = "delete " + connector
					if err := s.DeleteTools(ctx, user, connector); err != nil {
						t.Fatalf("DeleteTools: %v", err)
					}
					delete(model, connector)
				case 3:
					op = "embed"
					pending, err := s.PendingEmbeddings(ctx, user, "m1", 1+r.IntN(4))
					if err != nil {
						t.Fatalf("PendingEmbeddings: %v", err)
					}
					var vecs []store.ToolVector
					for _, p := range pending {
						vecs = append(vecs, store.ToolVector{Connector: p.Connector, Name: p.Name, ContentHash: p.ContentHash,
							Vector: []float32{r.Float32(), r.Float32(), r.Float32()}})
					}
					if err := s.SetEmbeddings(ctx, user, "m1", vecs); err != nil {
						t.Fatalf("SetEmbeddings: %v", err)
					}
				}

				reopened := openStore(t, path)
				for _, q := range queries {
					got, want := searchAll(t, s, user, q), searchAll(t, reopened, user, q)
					if diff := cmp.Diff(want, got); diff != "" {
						t.Fatalf("step %d (%s): Search(%q) live vs reopened (-reopened +live):\n%s", step, op, q, diff)
					}
				}
				if err := reopened.Close(); err != nil {
					t.Fatalf("Close reopened: %v", err)
				}

				var wantNames []string
				for c, tools := range model {
					for name := range tools {
						wantNames = append(wantNames, c+"."+name)
					}
				}
				slices.Sort(wantNames)
				var gotNames []string
				for _, tl := range searchAll(t, s, user, "catalog") {
					gotNames = append(gotNames, tl.Connector+"."+tl.Name)
					stored, err := s.GetTool(ctx, user, tl.Connector, tl.Name)
					if err != nil {
						t.Fatalf("step %d (%s): GetTool %s.%s: %v", step, op, tl.Connector, tl.Name, err)
					}
					if diff := cmp.Diff(stored, tl); diff != "" {
						t.Fatalf("step %d (%s): search result vs GetTool (-stored +search):\n%s", step, op, diff)
					}
				}
				slices.Sort(gotNames)
				if diff := cmp.Diff(wantNames, gotNames); diff != "" {
					t.Fatalf("step %d (%s): catalog query (-want +got):\n%s", step, op, diff)
				}
			}
		})
	}
}

// TestSearchRunsConcurrentlyWithCatalogWrites exists for the race detector.
func TestSearchRunsConcurrentlyWithCatalogWrites(t *testing.T) {
	ctx := context.Background()
	s, user := newStore(t)
	r := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // seeded so failures reproduce.
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 20 {
				if _, err := s.Search(ctx, store.SearchQuery{UserID: user, Text: "catalog issue", Page: 1, Size: 5}); err != nil {
					t.Errorf("Search: %v", err)
					return
				}
			}
		})
	}
	for i := range 10 {
		connector := []string{"github", "linear"}[i%2]
		replace(t, s, user, connector, randomTool(t, r, connector, "create"), randomTool(t, r, connector, "list"))
		if i%3 == 0 {
			if err := s.DeleteTools(ctx, user, connector); err != nil {
				t.Fatalf("DeleteTools: %v", err)
			}
		}
	}
	wg.Wait()
	if t.Failed() {
		return
	}
	// The last write per connector: github was replaced at i=8, linear
	// deleted at i=9.
	var got []string
	for _, tl := range searchAll(t, s, user, "catalog") {
		got = append(got, tl.Connector+"."+tl.Name)
	}
	if diff := cmp.Diff([]string{"github.create", "github.list"}, got, cmpopts.SortSlices(strings.Compare)); diff != "" {
		t.Errorf("after writes, catalog query (-want +got):\n%s", diff)
	}
}
