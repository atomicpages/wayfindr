package parity_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/atomicpages/wayfindr/internal/catalog"
	"github.com/atomicpages/wayfindr/internal/store"
)

// Expected orders below are worked by hand from design §7.5: lexical and
// vector ranks fused as Σ 1/(60 + rank), ties by qualified name.
func TestHybridSearchFusesLexicalAndVectorRanks(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s store.Store, user string) {
		createIssue := def(t, "linear", `{"name":"create_issue","description":"Create a new issue."}`)
		listIssues := def(t, "linear", `{"name":"list_issues","description":"List issues in a team."}`)
		listTeams := def(t, "linear", `{"name":"list_teams","description":"List teams."}`)
		getUser := def(t, "linear", `{"name":"get_user","description":"Get a user."}`)
		listCycles := def(t, "linear", `{"name":"list_cycles","description":"List cycles."}`)
		tools := []store.Tool{createIssue, listIssues, listTeams, getUser, listCycles}
		replace(t, s, user, "linear", tools...)
		// Against the query vector (1, 0): list_teams has cosine 1 (vector rank
		// 1), list_issues 0.71 (rank 2), create_issue 0.32 (rank 3). get_user
		// (cosine -1) and list_cycles (cosine 0) are not vector candidates.
		embedAs(t, s, user, "m1", tools,
			[]float32{1, 3}, []float32{1, 1}, []float32{2, 0}, []float32{-1, 0}, []float32{0, 1})

		// Lexical ranks: create_issue 1 (both words), list_issues 2.
		// Fused: create_issue 1/61 + 1/63 = 0.03227, list_issues 2/62 = 0.03226,
		// list_teams 1/61 = 0.01639.
		page := search(t, s, store.SearchQuery{UserID: user, Text: "create issue", Vector: []float32{1, 0}, ModelID: "m1", Page: 1, Size: 10})

		want := []string{"linear.create_issue", "linear.list_issues", "linear.list_teams"}
		if diff := cmp.Diff(want, qualified(page)); diff != "" {
			t.Errorf("results (-want +got):\n%s", diff)
		}
	})
}

// Two docs whose ranks mirror each other fuse to the same score; the lower
// qualified name wins, not either list's order.
func TestHybridSearchBreaksFusedTiesByQualifiedName(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s store.Store, user string) {
		zeta := def(t, "linear", `{"name":"zeta_issue","description":"Issue."}`)
		alpha := def(t, "linear", `{"name":"alpha","description":"Mentions an issue among many other words in a long description."}`)
		replace(t, s, user, "linear", zeta, alpha)
		// Lexical: zeta 1, alpha 2. Vector: alpha 1, zeta 2.
		embedAs(t, s, user, "m1", []store.Tool{zeta, alpha}, []float32{1, 1}, []float32{1, 0})

		for range 3 {
			page := search(t, s, store.SearchQuery{UserID: user, Text: "issue", Vector: []float32{1, 0}, ModelID: "m1", Page: 1, Size: 10})
			if diff := cmp.Diff([]string{"linear.alpha", "linear.zeta_issue"}, qualified(page)); diff != "" {
				t.Errorf("results (-want +got):\n%s", diff)
			}
		}
	})
}

// A query with no lexical match returns the vector candidates alone, and only
// vectors embedded under the query's model identity are compared.
func TestHybridSearchComparesOnlyVectorsOfTheQueryModel(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s store.Store, user string) {
		a := def(t, "notes", `{"name":"a","description":"First."}`)
		b := def(t, "notes", `{"name":"b","description":"Second."}`)
		replace(t, s, user, "notes", a, b)
		embedAs(t, s, user, "m-old", []store.Tool{a}, []float32{1, 0})
		embedAs(t, s, user, "m-new", []store.Tool{b}, []float32{1, 0})

		tests := []struct {
			model string
			want  []string
		}{
			{"m-new", []string{"notes.b"}},
			{"m-old", []string{"notes.a"}},
			{"m-other", []string{}},
		}
		for _, tt := range tests {
			// "zzzz" matches nothing lexically, so only vector candidates remain.
			page := search(t, s, store.SearchQuery{UserID: user, Text: "zzzz", Vector: []float32{1, 0}, ModelID: tt.model, Page: 1, Size: 10})
			if diff := cmp.Diff(tt.want, qualified(page)); diff != "" {
				t.Errorf("model %s (-want +got):\n%s", tt.model, diff)
			}
		}
	})
}

func TestHybridSearchKeepsTheTop50VectorCandidatesAboveZero(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s store.Store, user string) {
		// Tool tNN has the vector (60-NN, NN): its cosine with (1, 0) falls as
		// NN grows, so t00 is the nearest and t59 the 60th.
		var tools []store.Tool
		var vecs [][]float32
		for i := range 60 {
			tools = append(tools, def(t, "notes", fmt.Sprintf(`{"name":"t%02d","description":"Note."}`, i)))
			vecs = append(vecs, []float32{float32(60 - i), float32(i)})
		}
		// A vector orthogonal or opposite to the query, or a zero vector, is
		// never a candidate.
		tools = append(tools,
			def(t, "notes", `{"name":"orthogonal","description":"Note."}`),
			def(t, "notes", `{"name":"opposite","description":"Note."}`),
			def(t, "notes", `{"name":"zero","description":"Note."}`))
		vecs = append(vecs, []float32{0, 1}, []float32{-1, 0}, []float32{0, 0})
		replace(t, s, user, "notes", tools...)
		embedAs(t, s, user, "m1", tools, vecs...)

		var got []string
		for p := 1; ; p++ {
			page := search(t, s, store.SearchQuery{UserID: user, Text: "zzzz", Vector: []float32{1, 0}, ModelID: "m1", Page: p, Size: 10})
			got = append(got, qualified(page)...)
			if !page.HasMore {
				break
			}
		}
		var want []string
		for i := range 50 {
			want = append(want, fmt.Sprintf("notes.t%02d", i))
		}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("results (-want +got):\n%s", diff)
		}
	})
}

// Fusion ranks over the whole catalog, so filtering by connector only drops
// results: the filtered order is the unfiltered order restricted.
func TestHybridSearchConnectorFilterRestrictsTheFusedRanking(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s store.Store, user string) {
		gh := def(t, "github", `{"name":"create_issue","description":"Create an issue."}`)
		ln := def(t, "linear", `{"name":"create_issue","description":"Create an issue."}`)
		teams := def(t, "linear", `{"name":"list_teams","description":"List teams."}`)
		replace(t, s, user, "github", gh)
		replace(t, s, user, "linear", ln, teams)
		embedAs(t, s, user, "m1", []store.Tool{teams}, []float32{1, 0})

		q := store.SearchQuery{UserID: user, Text: "create issue", Vector: []float32{1, 0}, ModelID: "m1", Page: 1, Size: 10}
		// Lexical: github.create_issue 1, linear.create_issue 2 (equal scores,
		// by name). Vector: list_teams 1. Fused: github.create_issue and
		// list_teams 1/61 each, linear.create_issue 1/62.
		want := []string{"github.create_issue", "linear.list_teams", "linear.create_issue"}
		if diff := cmp.Diff(want, qualified(search(t, s, q))); diff != "" {
			t.Fatalf("unfiltered (-want +got):\n%s", diff)
		}
		// Ranking only linear's tools would move linear.create_issue to
		// lexical rank 1 and tie it with list_teams, which it beats by name.
		q.Connectors = []string{"linear"}
		if diff := cmp.Diff([]string{"linear.list_teams", "linear.create_issue"}, qualified(search(t, s, q))); diff != "" {
			t.Errorf("filtered (-want +got):\n%s", diff)
		}
	})
}

func TestHybridSearchIgnoresVectorsOfAnotherLength(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s store.Store, user string) {
		a := def(t, "notes", `{"name":"a","description":"First."}`)
		b := def(t, "notes", `{"name":"b","description":"Second."}`)
		replace(t, s, user, "notes", a, b)
		embedAs(t, s, user, "m1", []store.Tool{a, b}, []float32{1, 0, 0}, []float32{1, 0})

		page := search(t, s, store.SearchQuery{UserID: user, Text: "zzzz", Vector: []float32{1, 0}, ModelID: "m1", Page: 1, Size: 10})

		if diff := cmp.Diff([]string{"notes.b"}, qualified(page)); diff != "" {
			t.Errorf("results (-want +got):\n%s", diff)
		}
	})
}

// goldenVectors is a testdata/golden/vectors-<model id>.json file (see
// TestGenerateHybridGolden in internal/store/sqlite).
type goldenVectors struct {
	ModelID string `json:"model_id"`
	Tools   map[string]struct {
		TextSHA256 string    `json:"text_sha256"`
		Vector     []float32 `json:"vector"`
	} `json:"tools"` // by qualified name
	Queries map[string][]float32 `json:"queries"` // by query text
}

// TestHybridParityOnGolden compares the drivers' hybrid top five on the
// golden fixture with real embeddings, at the lexical parity floors, and
// requires every name a lexical or hybrid query expects in Postgres's top
// five. It runs once per vectors file and skips when there is none
// (wayfindr-mvg.4).
func TestHybridParityOnGolden(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(goldenDir(), "vectors-*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Skip("no golden vectors-*.json: generate one with a live provider (wayfindr-mvg.4; see internal/store/sqlite/testdata/golden/README.md)")
	}
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) { runHybridParity(t, f) })
	}
}

func runHybridParity(t *testing.T, path string) {
	raw, err := os.ReadFile(path) //nolint:gosec // path comes from globbing testdata.
	if err != nil {
		t.Fatal(err)
	}
	var gv goldenVectors
	if err := json.Unmarshal(raw, &gv); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	g := newGoldenStores(t)
	for connector, ts := range g.tools {
		var vecs [][]float32
		for _, tl := range ts {
			name := connector + "." + tl.Name
			sum := sha256.Sum256([]byte(catalog.EmbedText(tl)))
			gt, ok := gv.Tools[name]
			if !ok || gt.TextSHA256 != hex.EncodeToString(sum[:]) {
				t.Fatalf("%s has no vector for the current text of %s: regenerate it", path, name)
			}
			vecs = append(vecs, gt.Vector)
		}
		embedAs(t, g.sqlite, g.sqliteUser, gv.ModelID, ts, vecs...)
		embedAs(t, g.postgres, g.pgUser, gv.ModelID, ts, vecs...)
	}

	queries := slices.Concat(loadGoldenQueries(t, "queries.json"), loadGoldenQueries(t, "hybrid_queries.json"))
	var sum float64
	for _, q := range queries {
		vec, ok := gv.Queries[q.Query]
		if !ok {
			t.Fatalf("%s has no vector for query %q: regenerate it", path, q.Query)
		}
		lq, pq := q.search(g.sqliteUser), q.search(g.pgUser)
		lq.Vector, lq.ModelID = vec, gv.ModelID
		pq.Vector, pq.ModelID = vec, gv.ModelID
		lite, pg := qualified(search(t, g.sqlite, lq)), qualified(search(t, g.postgres, pq))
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
	}
	mean := sum / float64(len(queries))
	t.Logf("mean hybrid top-5 overlap %.3f over %d queries", mean, len(queries))
	if mean < minMeanOverlap {
		t.Errorf("mean hybrid top-5 overlap %.3f < %.1f", mean, minMeanOverlap)
	}
}
