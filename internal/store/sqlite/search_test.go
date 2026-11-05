package sqlite_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/atomicpages/wayfindr/internal/store"
)

// def builds a catalog entry from a literal tool definition.
func def(t *testing.T, connector, definition string) store.Tool {
	t.Helper()
	tl, err := store.NewTool(connector, json.RawMessage(definition), []byte(definition))
	if err != nil {
		t.Fatalf("NewTool: %v", err)
	}
	return tl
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

func TestSearchRanksNameMatchesAboveDescriptionMatches(t *testing.T) {
	s, user := newStore(t)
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
}

func TestSearchReturnsFullCatalogEntries(t *testing.T) {
	s, user := newStore(t)
	entry := def(t, "linear", `{"name":"create_issue","title":"Create issue","description":"Create an issue.","inputSchema":{"type":"object","properties":{"team":{"type":"string","description":"Team ID"}}}}`)
	replace(t, s, user, "linear", entry)

	page := search(t, s, store.SearchQuery{UserID: user, Text: "create_issue", Page: 1, Size: 5})

	if diff := cmp.Diff([]store.Tool{entry}, page.Tools); diff != "" {
		t.Errorf("tools (-want +got):\n%s", diff)
	}
}

func TestSearchIsScopedToTheUser(t *testing.T) {
	s, user := newStore(t)
	replace(t, s, user, "linear", def(t, "linear", `{"name":"create_issue","description":"Create an issue."}`))

	page := search(t, s, store.SearchQuery{UserID: "someone-else", Text: "create issue", Page: 1, Size: 5})

	if len(page.Tools) != 0 {
		t.Errorf("results for another user = %v, want none", qualified(page))
	}
}

func TestSearchWithNoMatchingTokensReturnsAnEmptyPage(t *testing.T) {
	s, user := newStore(t)
	replace(t, s, user, "linear", def(t, "linear", `{"name":"create_issue","description":"Create an issue."}`))

	for _, text := range []string{"", "  ", "a", "zebra"} {
		page := search(t, s, store.SearchQuery{UserID: user, Text: text, Page: 1, Size: 5})
		if len(page.Tools) != 0 || page.HasMore {
			t.Errorf("Search(%q) = %v (has_more %v), want empty", text, qualified(page), page.HasMore)
		}
	}
}

func TestSearchPagesPartitionTheRankingAndAreStable(t *testing.T) {
	s, user := newStore(t)
	// Seven tools with identical text tie on score, so the order is the
	// qualified-name tie-break.
	var tools []store.Tool
	for _, name := range []string{"g", "c", "a", "f", "e", "b", "d"} {
		tools = append(tools, def(t, "notes", `{"name":"`+name+`","description":"Search the notes."}`))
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
	}
	for _, tt := range tests {
		for range 3 { // the same page again: pages are stable across calls
			page := search(t, s, store.SearchQuery{UserID: user, Text: "search notes", Page: tt.page, Size: 3})
			if diff := cmp.Diff(tt.wantTools, qualified(page)); diff != "" {
				t.Errorf("page %d (-want +got):\n%s", tt.page, diff)
			}
			if page.HasMore != tt.wantHasMore {
				t.Errorf("page %d HasMore = %v, want %v", tt.page, page.HasMore, tt.wantHasMore)
			}
		}
	}
}

func TestSearchHasMoreIsFalseWhenTheLastPageIsExactlyFull(t *testing.T) {
	s, user := newStore(t)
	replace(t, s, user, "notes",
		def(t, "notes", `{"name":"a","description":"Search the notes."}`),
		def(t, "notes", `{"name":"b","description":"Search the notes."}`),
	)

	page := search(t, s, store.SearchQuery{UserID: user, Text: "notes", Page: 1, Size: 2})

	if len(page.Tools) != 2 || page.HasMore {
		t.Errorf("got %v has_more %v, want 2 tools and has_more false", qualified(page), page.HasMore)
	}
}

func TestSearchRejectsNonPositivePageOrSize(t *testing.T) {
	s, user := newStore(t)
	for _, q := range []store.SearchQuery{
		{UserID: user, Text: "x", Page: 0, Size: 5},
		{UserID: user, Text: "x", Page: 1, Size: 0},
	} {
		if _, err := s.Search(context.Background(), q); err == nil {
			t.Errorf("Search(page %d, size %d): err = nil, want error", q.Page, q.Size)
		}
	}
}

func TestSearchConnectorFilterKeepsOnlyListedConnectors(t *testing.T) {
	s, user := newStore(t)
	replace(t, s, user, "github", def(t, "github", `{"name":"create_issue","description":"Create a new issue in a GitHub repository."}`))
	replace(t, s, user, "linear", def(t, "linear", `{"name":"create_issue","description":"Create a new issue in Linear."}`))
	replace(t, s, user, "sentry", def(t, "sentry", `{"name":"update_issue","description":"Update an issue's status."}`))

	tests := []struct {
		connectors []string
		want       []string
	}{
		{nil, []string{"github.create_issue", "linear.create_issue", "sentry.update_issue"}},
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
}

func TestSearchToleratesTyposInLongTokens(t *testing.T) {
	s, user := newStore(t)
	replace(t, s, user, "linear",
		def(t, "linear", `{"name":"create_issue","description":"Create a new issue."}`),
		def(t, "linear", `{"name":"list_projects","description":"List projects."}`),
		def(t, "linear", `{"name":"list_series","description":"List time series."}`),
	)

	tests := []struct {
		text string
		want []string
	}{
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
}

// A plural query word is one word: it must not outweigh a singular one just
// because folding gives it a second token (design §7.5).
func TestSearchCountsAPluralQueryWordOnce(t *testing.T) {
	s, user := newStore(t)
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
}
