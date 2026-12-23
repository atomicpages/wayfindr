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
// tools with the same name can differ in content. A sync must class every
// tool it lists, so it carries the class a tool without annotations has.
func tool(t *testing.T, connector, name, description string, hash byte) store.Tool {
	t.Helper()
	def := fmt.Sprintf(`{"name":%q,"description":%q,"inputSchema":{"type":"object","properties":{"q":{"type":"string","description":"query"}}}}`, name, description)
	tl, err := store.NewTool(connector, json.RawMessage(def), []byte{hash})

	if err != nil {
		t.Fatalf("NewTool: %v", err)
	}

	tl.Class = store.ToolDestructive

	return tl
}

// entry builds a catalog entry of the linear connector from a literal
// definition, with a one-byte content hash and the class a sync gives it.
func entry(t *testing.T, contentHash byte, class store.ToolClass, definition string) store.Tool {
	t.Helper()

	tl, err := store.NewTool("linear", json.RawMessage(definition), []byte{contentHash})

	if err != nil {
		t.Fatalf("NewTool(%s): %v", definition, err)
	}

	tl.Class = class

	return tl
}

// appliedAt is when every sync that apply stores happened, in Unix
// milliseconds.
const appliedAt = 1_762_000_000_000

// apply stores a successful sync that found tools as the connector's
// catalog, and returns what it changed.
func apply(t *testing.T, s store.Store, userID, connector string, tools ...store.Tool) store.CatalogDiff {
	t.Helper()

	return applyAt(t, s, userID, connector, time.UnixMilli(appliedAt), tools...)
}

// applyAt is apply with the sync's time.
func applyAt(t *testing.T, s store.Store, userID, connector string, at time.Time, tools ...store.Tool) store.CatalogDiff {
	t.Helper()

	got, err := s.ApplySync(context.Background(), userID,
		store.SyncOutcome{Connector: connector, At: at, Tools: tools})

	if err != nil {
		t.Fatalf("ApplySync: %v", err)
	}

	return got
}

// changeNames is the names of the tools a diff lists, in order.
func changeNames(changes []store.ToolChange) []string {
	var names []string

	for _, c := range changes {
		names = append(names, c.Name)
	}

	return names
}

// catalogNames returns the connector's catalog entry names, sorted.
func catalogNames(t *testing.T, s store.Store, userID, connector string) []string {
	t.Helper()
	// Nothing in these tests is embedded, so every entry is pending.
	pending, err := s.PendingEmbeddings(context.Background(), userID, "any-model", 1000)

	if err != nil {
		t.Fatalf("PendingEmbeddings: %v", err)
	}

	var names []string

	for _, tl := range pending {
		if tl.Connector == connector {
			names = append(names, tl.Name)
		}
	}

	return names
}

// testApplySyncIntoEmptyCatalogReportsEveryToolAdded: a first sync adds
// every tool it lists, and the diff says so with each one's class and
// definition hash; the entry carries the hash of the definition it stored.
func testApplySyncIntoEmptyCatalogReportsEveryToolAdded(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	s, user := newStore(t, newDatabase)

	got := apply(t, s, user, "linear",
		tool(t, "linear", "list_issues", "Lists issues.", 1),
		tool(t, "linear", "create_issue", "Creates an issue.", 2),
	)

	want := store.CatalogDiff{Connector: "linear", Added: []store.ToolChange{
		{Name: "create_issue", Class: store.ToolDestructive, DefinitionHash: store.DefinitionHash([]byte(`{"name":"create_issue","description":"Creates an issue.","inputSchema":{"type":"object","properties":{"q":{"type":"string","description":"query"}}}}`))},
		{Name: "list_issues", Class: store.ToolDestructive, DefinitionHash: store.DefinitionHash([]byte(`{"name":"list_issues","description":"Lists issues.","inputSchema":{"type":"object","properties":{"q":{"type":"string","description":"query"}}}}`))},
	}}

	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("diff (-want +got):\n%s", diff)
	}

	stored, err := s.GetTool(ctx, user, "linear", "create_issue")

	if err != nil {
		t.Fatalf("GetTool: %v", err)
	}

	// The entry carries the hash of the definition it stored.
	def := json.RawMessage(`{"name":"create_issue","description":"Creates an issue.","inputSchema":{"type":"object","properties":{"q":{"type":"string","description":"query"}}}}`)

	wantTool := store.Tool{
		Connector:      "linear",
		Name:           "create_issue",
		Definition:     def,
		DefinitionHash: store.DefinitionHash(def),
		ContentHash:    []byte{2},
		Description:    "Creates an issue.",
		Params:         []store.Param{{Name: "q", Description: "query"}},
	}

	if diff := cmp.Diff(wantTool, stored); diff != "" {
		t.Errorf("GetTool (-want +got):\n%s", diff)
	}
}

// testApplySyncReportsAddedChangedAndRemovedTools: a sync's diff lists each
// tool it added, with its class and definition hash; each it changed, with
// the previous hash and what differed; and each it removed, with the hash
// and class it had. A tool that did not change is in none of the lists.
func testApplySyncReportsAddedChangedAndRemovedTools(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	s, user := newStore(t, newDatabase)
	same, removed := tool(t, "linear", "same", "Unchanged.", 1), tool(t, "linear", "removed", "Goes away.", 3)
	editedOld, edited := tool(t, "linear", "edited", "Old text.", 2), tool(t, "linear", "edited", "New text.", 9)
	added := tool(t, "linear", "added", "Brand new.", 4)
	apply(t, s, user, "linear", same, editedOld, removed)

	got := apply(t, s, user, "linear", same, edited, added)

	want := store.CatalogDiff{
		Connector: "linear",
		Added:     []store.ToolChange{{Name: "added", Class: store.ToolDestructive, DefinitionHash: store.DefinitionHash(added.Definition)}},
		Changed: []store.ToolChange{{
			Name: "edited", Class: store.ToolDestructive, DefinitionHash: store.DefinitionHash(edited.Definition),
			PreviousClass: store.ToolDestructive, PreviousDefinitionHash: store.DefinitionHash(editedOld.Definition),
			Changed: []string{store.ChangeDescription},
		}},
		Removed: []store.ToolChange{{
			Name: "removed", PreviousClass: store.ToolDestructive, PreviousDefinitionHash: store.DefinitionHash(removed.Definition),
		}},
	}

	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("diff (-want +got):\n%s", diff)
	}

	if _, err := s.GetTool(ctx, user, "linear", "removed"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("GetTool(removed): err = %v, want ErrNotFound", err)
	}

	stored, err := s.GetTool(ctx, user, "linear", "edited")

	if err != nil {
		t.Fatalf("GetTool(edited): %v", err)
	}

	if stored.Description != "New text." || !cmp.Equal(stored.ContentHash, []byte{9}) {
		t.Errorf("edited = %q hash %v, want %q hash [9]", stored.Description, stored.ContentHash, "New text.")
	}
}

// testApplySyncReportsAChangeTheContentHashMisses: a definition whose
// change leaves the embedded text alone (here only its bytes differ, under
// one content hash) is a change all the same (ADR 0027): the diff names it
// with both hashes, and the new definition is stored, as call_tool
// validates against it.
func testApplySyncReportsAChangeTheContentHashMisses(t *testing.T, newDatabase NewDatabase) {
	s, user := newStore(t, newDatabase)
	before := entry(t, 1, store.ToolDestructive, `{"name":"x","description":"Same text.","inputSchema":{"type":"object"}}`)
	after := entry(t, 1, store.ToolDestructive, `{"name":"x","description":"Same text.","inputSchema":{"type":"object","properties":{"q":{"type":"string","description":"a query"}}}}`)
	apply(t, s, user, "linear", before)

	got := apply(t, s, user, "linear", after)

	want := store.CatalogDiff{Connector: "linear", Changed: []store.ToolChange{{
		Name: "x", Class: store.ToolDestructive, DefinitionHash: store.DefinitionHash(after.Definition),
		PreviousClass: store.ToolDestructive, PreviousDefinitionHash: store.DefinitionHash(before.Definition),
		Changed: []string{store.ChangeInputSchema},
	}}}

	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("diff (-want +got):\n%s", diff)
	}

	hashedTools(t, s, user, "linear", map[string]string{"x": string(after.Definition)}, "after the change")
}

func testApplySyncLeavesOtherConnectorsAlone(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	s, user := newStore(t, newDatabase)
	apply(t, s, user, "github", tool(t, "github", "create_pr", "Opens a PR.", 1))

	issue := tool(t, "linear", "create_issue", "Creates an issue.", 2)
	apply(t, s, user, "linear", issue)
	got := apply(t, s, user, "linear")

	// Emptying the connector is a removal of its one tool, and no more.
	want := store.CatalogDiff{Connector: "linear", Removed: []store.ToolChange{{
		Name: "create_issue", PreviousClass: store.ToolDestructive, PreviousDefinitionHash: store.DefinitionHash(issue.Definition),
	}}}

	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("diff (-want +got):\n%s", diff)
	}

	if _, err := s.GetTool(ctx, user, "github", "create_pr"); err != nil {
		t.Errorf("GetTool(github.create_pr): %v", err)
	}

	if _, err := s.GetTool(ctx, user, "linear", "create_issue"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("GetTool(linear.create_issue): err = %v, want ErrNotFound", err)
	}
}

// testApplySyncIsAllOrNothing: a list the store cannot keep fails the
// sync whole. Nothing is written: not the tools it could have kept, not
// their versions, and not the sync record. A tool whose class is not one
// of the three is such a list, since its version has no class to keep.
func testApplySyncIsAllOrNothing(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	s, user := newStore(t, newDatabase)
	keep := tool(t, "linear", "keep", "Kept.", 1)
	apply(t, s, user, "linear", keep)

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
			{Connector: "linear", Name: "broken", Definition: json.RawMessage(`{`), ContentHash: []byte{4}, Class: store.ToolRead},
		}},
		{"name disagrees with definition", []store.Tool{
			func() store.Tool { tl := tool(t, "linear", "new", "A.", 2); tl.Name = "other"; return tl }(),
		}},
		{"class outside the three", []store.Tool{
			tool(t, "linear", "new", "A.", 2),
			func() store.Tool { tl := tool(t, "linear", "newer", "B.", 3); tl.Class = "owner"; return tl }(),
		}},
		{"no class", []store.Tool{
			func() store.Tool { tl := tool(t, "linear", "new", "A.", 2); tl.Class = ""; return tl }(),
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := store.SyncOutcome{Connector: "linear", At: time.UnixMilli(appliedAt + 60_000), Tools: tt.tools,
				Hidden: []store.HiddenTool{{Name: "delete_issue", Class: "destructive"}}}

			reported, err := s.ApplySync(ctx, user, o)

			if err == nil {
				t.Fatal("ApplySync: err = nil, want error")
			}

			if !cmp.Equal(store.CatalogDiff{}, reported) {
				t.Errorf("diff with the error = %+v, want none", reported)
			}

			if _, err := s.GetTool(ctx, user, "linear", "keep"); err != nil {
				t.Errorf("GetTool(keep) after failed apply: %v", err)
			}

			for _, tl := range tt.tools {
				if _, err := s.GetTool(ctx, user, "linear", tl.Name); !errors.Is(err, store.ErrNotFound) {
					t.Errorf("GetTool(%s) after failed apply: err = %v, want ErrNotFound", tl.Name, err)
				}

				if !versionMissing(t, s, user, "linear", store.DefinitionHash(tl.Definition)) {
					t.Errorf("%s has a version after the failed apply", tl.Name)
				}
			}

			// The sync record is written with the catalog or not at all.
			got, err := s.LastSync(ctx, user, "linear")

			if err != nil {
				t.Fatalf("LastSync: %v", err)
			}

			if diff := cmp.Diff(store.SyncRecord{At: time.UnixMilli(appliedAt)}, got); diff != "" {
				t.Errorf("LastSync after failed apply (-want +got):\n%s", diff)
			}
		})
	}
}

func testApplySyncRequiresAKnownUser(t *testing.T, newDatabase NewDatabase) {
	s, _ := newStore(t, newDatabase)

	_, err := s.ApplySync(context.Background(), unknownUser(t), store.SyncOutcome{
		Connector: "linear", At: time.UnixMilli(appliedAt), Tools: []store.Tool{tool(t, "linear", "x", "X.", 1)},
	})

	if err == nil {
		t.Fatal("ApplySync for unknown user: err = nil, want foreign-key error")
	}
}

// testNonUUIDUserIDFindsNothing pins the Store doc's promise for a user ID
// that is not a UUID: no row comes back, though the error may be the
// driver's own (Postgres: invalid input, 22P02) rather than ErrNotFound.
func testNonUUIDUserIDFindsNothing(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	s, user := newStore(t, newDatabase)
	apply(t, s, user, "linear", tool(t, "linear", "create_issue", "Creates.", 1))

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

func testApplySyncStoresAnyValidJSONDefinitionExactly(t *testing.T, newDatabase NewDatabase) {
	// Valid JSON that a stricter JSON type would refuse or rewrite: a NUL
	// escape and odd spacing. The definition is stored as received.
	ctx := context.Background()
	s, user := newStore(t, newDatabase)
	def := json.RawMessage(`{ "name":"odd", "description":"nul \u0000 here", "inputSchema":{"type":"object"}}`)
	odd, err := store.NewTool("linear", def, []byte{1})

	if err != nil {
		t.Fatalf("NewTool: %v", err)
	}

	odd.Class = store.ToolDestructive

	apply(t, s, user, "linear", odd)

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

// testDeleteCatalogDropsOnlyThatConnectorsToolsAndRecord pins what Remove
// needs: a removed connector's catalog and last sync are gone, other
// connectors keep theirs, its credential stays, and deleting again is not
// an error, so a failed Remove can be retried.
func testDeleteCatalogDropsOnlyThatConnectorsToolsAndRecord(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	s, user := newStore(t, newDatabase)
	apply(t, s, user, "linear", tool(t, "linear", "create_issue", "Creates.", 1))
	apply(t, s, user, "github", tool(t, "github", "create_pr", "Opens.", 2))
	cred := store.Credential{UserID: user, Connector: "linear", Resource: "https://mcp.linear.app/mcp"}

	if err := s.PutCredential(ctx, cred); err != nil {
		t.Fatalf("PutCredential: %v", err)
	}

	if err := s.DeleteCatalog(ctx, user, "linear", time.UnixMilli(appliedAt+60_000)); err != nil {
		t.Fatalf("DeleteCatalog: %v", err)
	}

	if err := s.DeleteCatalog(ctx, user, "linear", time.UnixMilli(appliedAt+60_000)); err != nil {
		t.Errorf("DeleteCatalog again: %v, want nil", err)
	}

	if _, err := s.GetTool(ctx, user, "linear", "create_issue"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("GetTool(linear.create_issue): err = %v, want ErrNotFound", err)
	}

	if _, err := s.LastSync(ctx, user, "linear"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("LastSync(linear): err = %v, want ErrNotFound", err)
	}

	if _, err := s.GetTool(ctx, user, "github", "create_pr"); err != nil {
		t.Errorf("GetTool(github.create_pr): %v", err)
	}

	gotSync, err := s.LastSync(ctx, user, "github")

	if err != nil {
		t.Fatalf("LastSync(github): %v", err)
	}

	if diff := cmp.Diff(store.SyncRecord{At: time.UnixMilli(appliedAt)}, gotSync); diff != "" {
		t.Errorf("LastSync(github) (-want +got):\n%s", diff)
	}

	gotCred, err := s.GetCredential(ctx, user, "linear")

	if err != nil {
		t.Fatalf("GetCredential(linear): %v", err)
	}

	if diff := cmp.Diff(cred, gotCred); diff != "" {
		t.Errorf("credential after DeleteCatalog (-want +got):\n%s", diff)
	}

	// Re-adding after a delete reports the tool as added again.
	got := apply(t, s, user, "linear", tool(t, "linear", "create_issue", "Creates.", 1))

	if diff := cmp.Diff(changeNames(got.Added), []string{"create_issue"}); diff != "" {
		t.Errorf("added after delete (-want +got):\n%s", diff)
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

	apply(t, s, user, "linear",
		tool(t, "linear", "create_issue", "Creates.", 1),
		tool(t, "linear", "list_issues", "Lists.", 2))
	apply(t, s, user, "github", tool(t, "github", "create_pr", "Opens.", 3))
	apply(t, s, user, "empty")

	if err := s.DeleteCatalog(ctx, user, "github", time.UnixMilli(appliedAt+60_000)); err != nil {
		t.Fatalf("DeleteCatalog: %v", err)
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
