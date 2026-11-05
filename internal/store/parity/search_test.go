package parity_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/atomicpages/wayfindr/internal/store"
)

func TestSearchRanksNameMatchesAboveDescriptionMatches(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s store.Store, user string) {
		replace(t, s, user, "linear",
			def(t, "linear", `{"name":"create_issue","title":"Create issue","description":"Create a new issue in a team."}`),
			def(t, "linear", `{"name":"list_teams","description":"List teams. Use before you create an issue to find the team ID."}`),
			def(t, "linear", `{"name":"list_projects","description":"List projects in the workspace."}`),
		)

		page := search(t, s, store.SearchQuery{UserID: user, Text: "create issue", Page: 1, Size: 5})

		want := []string{"linear.create_issue", "linear.list_teams"}
		if diff := cmp.Diff(want, qualified(page)); diff != "" {
			t.Errorf("results (-want +got):\n%s", diff)
		}
		if page.HasMore {
			t.Error("HasMore = true, want false")
		}
	})
}

func TestSearchReturnsFullCatalogEntries(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s store.Store, user string) {
		entry := def(t, "linear", `{"name":"create_issue","title":"Create issue","description":"Create an issue.","inputSchema":{"type":"object","properties":{"team":{"type":"string","description":"Team ID"}}}}`)
		replace(t, s, user, "linear", entry)
		embedAs(t, s, user, "m1", []store.Tool{entry}, []float32{1, 2})
		entry.Embedding, entry.EmbeddingModel = []float32{1, 2}, "m1"

		page := search(t, s, store.SearchQuery{UserID: user, Text: "create_issue", Page: 1, Size: 5})

		if diff := cmp.Diff([]store.Tool{entry}, page.Tools); diff != "" {
			t.Errorf("tools (-want +got):\n%s", diff)
		}
	})
}

func TestSearchIsScopedToTheUser(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s store.Store, user string) {
		replace(t, s, user, "linear", def(t, "linear", `{"name":"create_issue","description":"Create an issue."}`))

		// A well-formed user ID that no store created.
		page := search(t, s, store.SearchQuery{UserID: "0190a5b4-0000-7000-8000-000000000000", Text: "create issue", Page: 1, Size: 5})

		if len(page.Tools) != 0 || page.HasMore {
			t.Errorf("results for another user = %v (has_more %v), want none", qualified(page), page.HasMore)
		}
	})
}

func TestSearchWithNoMatchingTokensReturnsAnEmptyPage(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s store.Store, user string) {
		replace(t, s, user, "linear", def(t, "linear", `{"name":"create_issue","description":"Create an issue."}`))

		for _, text := range []string{"", "  ", "a", "zebra", "_-."} {
			page := search(t, s, store.SearchQuery{UserID: user, Text: text, Page: 1, Size: 5})
			if len(page.Tools) != 0 || page.HasMore {
				t.Errorf("Search(%q) = %v (has_more %v), want empty", text, qualified(page), page.HasMore)
			}
		}
	})
}

func TestSearchPagesPartitionTheRankingAndAreStable(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s store.Store, user string) {
		// Seven tools with identical text tie on score, so the order is the
		// qualified-name tie-break. Several query words make each score a
		// sum of several terms, which must add up the same for every tool.
		var tools []store.Tool
		for _, name := range []string{"g", "c", "a", "f", "e", "b", "d"} {
			tools = append(tools, def(t, "notes", `{"name":"`+name+`","description":"Search the notes, the lists, and the notebooks."}`))
		}
		replace(t, s, user, "notes", tools...)

		tests := []struct {
			page        int
			wantTools   []string
			wantHasMore bool
		}{
			{1, []string{"notes.a", "notes.b", "notes.c"}, true},
			{2, []string{"notes.d", "notes.e", "notes.f"}, true},
			{3, []string{"notes.g"}, false},
			{4, []string{}, false},
			{1 << 62, []string{}, false}, // an offset past any catalog
		}
		for _, tt := range tests {
			for range 3 { // the same page again: pages are stable across calls
				page := search(t, s, store.SearchQuery{UserID: user, Text: "search notes lists notebook", Page: tt.page, Size: 3})
				if diff := cmp.Diff(tt.wantTools, qualified(page)); diff != "" {
					t.Errorf("page %d (-want +got):\n%s", tt.page, diff)
				}
				if page.HasMore != tt.wantHasMore {
					t.Errorf("page %d HasMore = %v, want %v", tt.page, page.HasMore, tt.wantHasMore)
				}
			}
		}
	})
}

func TestSearchHasMoreIsFalseWhenTheLastPageIsExactlyFull(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s store.Store, user string) {
		replace(t, s, user, "notes",
			def(t, "notes", `{"name":"a","description":"Search the notes."}`),
			def(t, "notes", `{"name":"b","description":"Search the notes."}`),
		)

		page := search(t, s, store.SearchQuery{UserID: user, Text: "notes", Page: 1, Size: 2})

		if len(page.Tools) != 2 || page.HasMore {
			t.Errorf("got %v has_more %v, want 2 tools and has_more false", qualified(page), page.HasMore)
		}
	})
}

func TestSearchRejectsNonPositivePageOrSize(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s store.Store, user string) {
		for _, q := range []store.SearchQuery{
			{UserID: user, Text: "x", Page: 0, Size: 5},
			{UserID: user, Text: "x", Page: 1, Size: 0},
		} {
			if _, err := s.Search(context.Background(), q); err == nil {
				t.Errorf("Search(page %d, size %d): err = nil, want error", q.Page, q.Size)
			}
		}
	})
}

func TestSearchConnectorFilterKeepsOnlyListedConnectors(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s store.Store, user string) {
		replace(t, s, user, "github", def(t, "github", `{"name":"create_issue","description":"Create a new issue in a GitHub repository."}`))
		replace(t, s, user, "linear", def(t, "linear", `{"name":"create_issue","description":"Create a new issue in Linear."}`))
		replace(t, s, user, "sentry", def(t, "sentry", `{"name":"update_issue","description":"Update an issue's status."}`))

		tests := []struct {
			connectors []string
			want       []string
		}{
			{nil, []string{"github.create_issue", "linear.create_issue", "sentry.update_issue"}},
			{[]string{}, []string{"github.create_issue", "linear.create_issue", "sentry.update_issue"}},
			{[]string{"linear"}, []string{"linear.create_issue"}},
			{[]string{"sentry", "github"}, []string{"github.create_issue", "sentry.update_issue"}},
			{[]string{"slack"}, []string{}},
		}
		for _, tt := range tests {
			page := search(t, s, store.SearchQuery{UserID: user, Text: "create issue", Connectors: tt.connectors, Page: 1, Size: 10})
			if diff := cmp.Diff(tt.want, qualified(page), cmpopts.SortSlices(strings.Compare)); diff != "" {
				t.Errorf("connectors %v (-want +got):\n%s", tt.connectors, diff)
			}
		}
	})
}

func TestSearchFoldsPluralsAndToleratesTyposInLongTokens(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s store.Store, user string) {
		replace(t, s, user, "linear",
			def(t, "linear", `{"name":"create_issue","description":"Create a new issue."}`),
			def(t, "linear", `{"name":"list_projects","description":"List projects."}`),
			def(t, "linear", `{"name":"list_series","description":"List time series."}`),
			def(t, "linear", `{"name":"list_queries","description":"List saved queries."}`),
		)

		tests := []struct {
			text string
			want []string
		}{
			{"project", []string{"linear.list_projects"}},
			{"query", []string{"linear.list_queries"}},
			{"issues", []string{"linear.create_issue"}},
			{"creat_isue", []string{"linear.create_issue"}},
			{"projcts", []string{"linear.list_projects"}},
			// series folds to sery; the typo still reaches it through the
			// surface form.
			{"serie", []string{"linear.list_series"}},
			// Tokens under four characters are never expanded.
			{"lst", []string{}},
		}
		for _, tt := range tests {
			page := search(t, s, store.SearchQuery{UserID: user, Text: tt.text, Page: 1, Size: 5})
			if diff := cmp.Diff(tt.want, qualified(page)); diff != "" {
				t.Errorf("Search(%q) (-want +got):\n%s", tt.text, diff)
			}
		}
	})
}

// A plural query word is one word: it must not outweigh a singular one just
// because folding gives it a second token (design §7.5).
func TestSearchCountsAPluralQueryWordOnce(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s store.Store, user string) {
		replace(t, s, user, "git",
			def(t, "git", `{"name":"tool_a","description":"Lists commits in the repository"}`),
			def(t, "git", `{"name":"tool_b","description":"Shows history"}`),
		)

		// Each tool matches one query word, and both words have the same idf.
		// tool_b's match is in a much shorter description, so it ranks first.
		page := search(t, s, store.SearchQuery{UserID: user, Text: "commits history", Page: 1, Size: 5})

		want := []string{"git.tool_b", "git.tool_a"}
		if diff := cmp.Diff(want, qualified(page)); diff != "" {
			t.Errorf("results (-want +got):\n%s", diff)
		}
	})
}

// Search splits, lowercases, and typo-matches non-ASCII letters by Unicode
// rules (design §7.5), the same on every driver and whatever the database's
// locale: a C ctype database must not strip or fail to lowercase é, ü, ñ, or
// CJK.
func TestSearchMatchesNonASCIILetters(t *testing.T) {
	forEachDriver(t, func(t *testing.T, s store.Store, user string) {
		replace(t, s, user, "docs",
			def(t, "docs", `{"name":"créer_tâche","title":"Créer une tâche","description":"Crée une tâche dans le projet."}`),
			def(t, "docs", `{"name":"zeigeÄnderung","description":"Zeigt die Grüße eines Teams."}`),
			def(t, "docs", `{"name":"añadir_comentario","description":"Añade un comentario al artículo."}`),
			def(t, "docs", `{"name":"wiki_検索","description":"全文検索 for the wiki."}`),
			def(t, "docs", `{"name":"list_projects","description":"List the projects."}`),
		)

		tests := []struct {
			text string
			want []string
		}{
			{"tâche", []string{"docs.créer_tâche"}},
			// The accented letter is part of the word: tèche shares only 3
			// of 9 trigrams with tâche (0.33), so it matches nothing.
			{"tèche", []string{}},
			// Uppercase non-ASCII letters lowercase like ASCII ones.
			{"TÂCHE", []string{"docs.créer_tâche"}},
			{"AÑADIR", []string{"docs.añadir_comentario"}},
			// A capital non-ASCII letter is a camelCase boundary.
			{"änderung", []string{"docs.zeigeÄnderung"}},
			{"Grüße", []string{"docs.zeigeÄnderung"}},
			{"artículo", []string{"docs.añadir_comentario"}},
			{"検索", []string{"docs.wiki_検索"}},
			// Typo expansion: 全文検査 shares 3 of 7 trigrams with 全文検索
			// (0.43), and articulo 6 of 12 with artículo (0.5).
			{"全文検査", []string{"docs.wiki_検索"}},
			{"articulo", []string{"docs.añadir_comentario"}},
		}
		for _, tt := range tests {
			page := search(t, s, store.SearchQuery{UserID: user, Text: tt.text, Page: 1, Size: 5})
			if diff := cmp.Diff(tt.want, qualified(page)); diff != "" {
				t.Errorf("Search(%q) (-want +got):\n%s", tt.text, diff)
			}
		}
	})
}
