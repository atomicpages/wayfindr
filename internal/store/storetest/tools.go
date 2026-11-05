package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/atomicpages/wayfindr/internal/store"
)

// tool builds a catalog entry whose definition carries a description, so two
// tools with the same name can differ in content.
func tool(t *testing.T, connector, name, description string, hash byte) store.Tool {
	t.Helper()
	def := fmt.Sprintf(`{"name":%q,"description":%q,"inputSchema":{"type":"object","properties":{"q":{"type":"string","description":"query"}}}}`, name, description)
	tl, err := store.NewTool(connector, json.RawMessage(def), []byte{hash})
	if err != nil {
		t.Fatalf("NewTool: %v", err)
	}
	return tl
}

func replace(t *testing.T, s store.Store, userID, connector string, tools ...store.Tool) []string {
	t.Helper()
	changed, err := s.ReplaceTools(context.Background(), userID, connector, tools)
	if err != nil {
		t.Fatalf("ReplaceTools: %v", err)
	}
	return changed
}

func testReplaceToolsIntoEmptyCatalogReportsEveryToolChanged(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	s, user := newStore(t, newDatabase)

	changed := replace(t, s, user, "linear",
		tool(t, "linear", "list_issues", "Lists issues.", 1),
		tool(t, "linear", "create_issue", "Creates an issue.", 2),
	)

	if diff := cmp.Diff([]string{"create_issue", "list_issues"}, changed); diff != "" {
		t.Errorf("changed (-want +got):\n%s", diff)
	}
	got, err := s.GetTool(ctx, user, "linear", "create_issue")
	if err != nil {
		t.Fatalf("GetTool: %v", err)
	}
	want := store.Tool{
		Connector:   "linear",
		Name:        "create_issue",
		Definition:  json.RawMessage(`{"name":"create_issue","description":"Creates an issue.","inputSchema":{"type":"object","properties":{"q":{"type":"string","description":"query"}}}}`),
		ContentHash: []byte{2},
		Description: "Creates an issue.",
		Params:      []store.Param{{Name: "q", Description: "query"}},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("GetTool (-want +got):\n%s", diff)
	}
}

func testReplaceToolsReturnsOnlyChangedHashesAndDeletesMissingRows(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	s, user := newStore(t, newDatabase)
	replace(t, s, user, "linear",
		tool(t, "linear", "same", "Unchanged.", 1),
		tool(t, "linear", "edited", "Old text.", 2),
		tool(t, "linear", "removed", "Goes away.", 3),
	)

	changed := replace(t, s, user, "linear",
		tool(t, "linear", "same", "Unchanged.", 1),
		tool(t, "linear", "edited", "New text.", 9),
		tool(t, "linear", "added", "Brand new.", 4),
	)

	if diff := cmp.Diff([]string{"added", "edited"}, changed); diff != "" {
		t.Errorf("changed (-want +got):\n%s", diff)
	}
	if _, err := s.GetTool(ctx, user, "linear", "removed"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("GetTool(removed): err = %v, want ErrNotFound", err)
	}
	edited, err := s.GetTool(ctx, user, "linear", "edited")
	if err != nil {
		t.Fatalf("GetTool(edited): %v", err)
	}
	if edited.Description != "New text." || !cmp.Equal(edited.ContentHash, []byte{9}) {
		t.Errorf("edited = %q hash %v, want %q hash [9]", edited.Description, edited.ContentHash, "New text.")
	}
}

func testReplaceToolsStoresNewDefinitionWhenHashIsUnchanged(t *testing.T, newDatabase NewDatabase) {
	// Parts of a definition that are not embedded (outputSchema, annotations)
	// can change without changing the content hash; the new definition must
	// still be stored because call_tool validates against it.
	ctx := context.Background()
	s, user := newStore(t, newDatabase)
	replace(t, s, user, "linear", tool(t, "linear", "x", "Before.", 1))

	changed := replace(t, s, user, "linear", tool(t, "linear", "x", "After.", 1))

	if len(changed) != 0 {
		t.Errorf("changed = %v, want none", changed)
	}
	got, err := s.GetTool(ctx, user, "linear", "x")
	if err != nil {
		t.Fatalf("GetTool: %v", err)
	}
	if got.Description != "After." {
		t.Errorf("Description = %q, want %q", got.Description, "After.")
	}
}

func testReplaceToolsLeavesOtherConnectorsAlone(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	s, user := newStore(t, newDatabase)
	replace(t, s, user, "github", tool(t, "github", "create_pr", "Opens a PR.", 1))

	replace(t, s, user, "linear", tool(t, "linear", "create_issue", "Creates an issue.", 2))
	replace(t, s, user, "linear")

	if _, err := s.GetTool(ctx, user, "github", "create_pr"); err != nil {
		t.Errorf("GetTool(github.create_pr): %v", err)
	}
	if _, err := s.GetTool(ctx, user, "linear", "create_issue"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("GetTool(linear.create_issue): err = %v, want ErrNotFound", err)
	}
}

func testReplaceToolsIsAllOrNothing(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	s, user := newStore(t, newDatabase)
	replace(t, s, user, "linear", tool(t, "linear", "keep", "Kept.", 1))

	tests := []struct {
		name  string
		tools []store.Tool
	}{
		{"duplicate name", []store.Tool{
			tool(t, "linear", "new", "A.", 2),
			tool(t, "linear", "new", "B.", 3),
		}},
		{"invalid definition", []store.Tool{
			tool(t, "linear", "new", "A.", 2),
			{Connector: "linear", Name: "broken", Definition: json.RawMessage(`{`), ContentHash: []byte{4}},
		}},
		{"name disagrees with definition", []store.Tool{
			func() store.Tool { tl := tool(t, "linear", "new", "A.", 2); tl.Name = "other"; return tl }(),
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := s.ReplaceTools(ctx, user, "linear", tt.tools); err == nil {
				t.Fatal("ReplaceTools: err = nil, want error")
			}
			if _, err := s.GetTool(ctx, user, "linear", "keep"); err != nil {
				t.Errorf("GetTool(keep) after failed replace: %v", err)
			}
			if _, err := s.GetTool(ctx, user, "linear", "new"); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("GetTool(new) after failed replace: err = %v, want ErrNotFound", err)
			}
		})
	}
}

func testReplaceToolsRequiresAKnownUser(t *testing.T, newDatabase NewDatabase) {
	s, _ := newStore(t, newDatabase)

	_, err := s.ReplaceTools(context.Background(), unknownUser(t), "linear",
		[]store.Tool{tool(t, "linear", "x", "X.", 1)})

	if err == nil {
		t.Fatal("ReplaceTools for unknown user: err = nil, want foreign-key error")
	}
}

// testNonUUIDUserIDFindsNothing pins the Store doc's promise for a user ID
// that is not a UUID: no row comes back, though the error may be the
// driver's own (Postgres: invalid input, 22P02) rather than ErrNotFound.
func testNonUUIDUserIDFindsNothing(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	s, user := newStore(t, newDatabase)
	replace(t, s, user, "linear", tool(t, "linear", "create_issue", "Creates.", 1))
	if err := s.RecordSync(ctx, user, "linear", time.UnixMilli(1_762_000_000_000), nil); err != nil {
		t.Fatalf("RecordSync: %v", err)
	}
	if err := s.PutSecret(ctx, user, "linear_key", []byte("sealed")); err != nil {
		t.Fatalf("PutSecret: %v", err)
	}
	const bad = "not-a-uuid"

	if got, err := s.GetTool(ctx, bad, "linear", "create_issue"); err == nil {
		t.Errorf("GetTool(non-UUID user) = %+v, want an error", got)
	}
	if got, err := s.LastSync(ctx, bad, "linear"); err == nil {
		t.Errorf("LastSync(non-UUID user) = %+v, want an error", got)
	}
	if got, err := s.GetSecret(ctx, bad, "linear_key"); err == nil {
		t.Errorf("GetSecret(non-UUID user) = %x, want an error", got)
	}
	if got, err := s.ToolCounts(ctx, bad); len(got) != 0 {
		t.Errorf("ToolCounts(non-UUID user) = %v, %v; want none", got, err)
	}
}

func testReplaceToolsStoresAnyValidJSONDefinitionExactly(t *testing.T, newDatabase NewDatabase) {
	// Valid JSON that a stricter JSON type would refuse or rewrite: a NUL
	// escape and odd spacing. The definition is stored as received.
	ctx := context.Background()
	s, user := newStore(t, newDatabase)
	def := json.RawMessage(`{ "name":"odd", "description":"nul \u0000 here", "inputSchema":{"type":"object"}}`)
	odd, err := store.NewTool("linear", def, []byte{1})
	if err != nil {
		t.Fatalf("NewTool: %v", err)
	}

	replace(t, s, user, "linear", odd)

	got, err := s.GetTool(ctx, user, "linear", "odd")
	if err != nil {
		t.Fatalf("GetTool: %v", err)
	}
	if diff := cmp.Diff(string(def), string(got.Definition)); diff != "" {
		t.Errorf("Definition (-want +got):\n%s", diff)
	}
}

func testGetToolMissingIsNotFound(t *testing.T, newDatabase NewDatabase) {
	s, user := newStore(t, newDatabase)
	if _, err := s.GetTool(context.Background(), user, "linear", "nope"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("GetTool: err = %v, want ErrNotFound", err)
	}
}

func testDeleteToolsDropsOnlyThatConnectorsCatalog(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	s, user := newStore(t, newDatabase)
	replace(t, s, user, "linear", tool(t, "linear", "create_issue", "Creates.", 1))
	replace(t, s, user, "github", tool(t, "github", "create_pr", "Opens.", 2))

	if err := s.DeleteTools(ctx, user, "linear"); err != nil {
		t.Fatalf("DeleteTools: %v", err)
	}

	if _, err := s.GetTool(ctx, user, "linear", "create_issue"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("GetTool(linear.create_issue): err = %v, want ErrNotFound", err)
	}
	if _, err := s.GetTool(ctx, user, "github", "create_pr"); err != nil {
		t.Errorf("GetTool(github.create_pr): %v", err)
	}
	// Re-adding after a delete reports every tool as changed again.
	changed := replace(t, s, user, "linear", tool(t, "linear", "create_issue", "Creates.", 1))
	if diff := cmp.Diff([]string{"create_issue"}, changed); diff != "" {
		t.Errorf("changed after delete (-want +got):\n%s", diff)
	}
}

func testToolCountsCountsEachConnectorsCatalog(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	s, user := newStore(t, newDatabase)

	got, err := s.ToolCounts(ctx, user)
	if err != nil {
		t.Fatalf("ToolCounts on an empty catalog: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("ToolCounts on an empty catalog = %v, want none", got)
	}

	replace(t, s, user, "linear",
		tool(t, "linear", "create_issue", "Creates.", 1),
		tool(t, "linear", "list_issues", "Lists.", 2))
	replace(t, s, user, "github", tool(t, "github", "create_pr", "Opens.", 3))
	replace(t, s, user, "empty")
	if err := s.DeleteTools(ctx, user, "github"); err != nil {
		t.Fatalf("DeleteTools: %v", err)
	}

	got, err = s.ToolCounts(ctx, user)
	if err != nil {
		t.Fatalf("ToolCounts: %v", err)
	}
	// A connector with no catalog entries is absent rather than zero.
	if diff := cmp.Diff(map[string]int{"linear": 2}, got); diff != "" {
		t.Errorf("ToolCounts (-want +got):\n%s", diff)
	}
	if got, err := s.ToolCounts(ctx, unknownUser(t)); err != nil || len(got) != 0 {
		t.Errorf("ToolCounts(unknown user) = %v, %v; want none", got, err)
	}
}
