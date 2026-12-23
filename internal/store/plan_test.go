package store_test

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/atomicpages/wayfindr/internal/store"
)

// planHash decodes a SHA-256 fixture computed independently of the planner.
func planHash(t *testing.T, digest string) []byte {
	t.Helper()
	b, err := hex.DecodeString(digest)

	if err != nil {
		t.Fatal(err)
	}

	return b
}

// planTool builds a valid catalog entry for connector "linear" with the
// class a sync gives a tool without annotations.
func planTool(t *testing.T, name string, hash byte) store.Tool {
	t.Helper()
	def := fmt.Sprintf(`{"name":%q,"inputSchema":{"type":"object"}}`, name)
	tl, err := store.NewTool("linear", json.RawMessage(def), []byte{hash})

	if err != nil {
		t.Fatalf("NewTool: %v", err)
	}

	tl.Class = store.ToolDestructive

	return tl
}

// definedTool is planTool with a literal definition and class.
func definedTool(t *testing.T, def, class string, hash byte) store.Tool {
	t.Helper()

	tl, err := store.NewTool("linear", json.RawMessage(def), []byte{hash})

	if err != nil {
		t.Fatalf("NewTool(%s): %v", def, err)
	}

	tl.Class = store.ToolClass(class)

	return tl
}

// storedLinear is a stored entry of the linear connector, as a driver hands
// it to PlanCatalog: its definition under content hash, with the hash of
// that definition as the row stores it.
func storedLinear(definition string, hash byte) store.StoredTool {
	return store.StoredTool{
		ContentHash:    []byte{hash},
		DefinitionHash: store.DefinitionHash(json.RawMessage(definition)),
		Definition:     json.RawMessage(definition),
	}
}

// toolNames is the listed tools' names, in order.
func toolNames(tools []store.Tool) []string {
	var names []string

	for _, t := range tools {
		names = append(names, t.Name)
	}

	return names
}

func TestPlanCatalogClassifiesEachToolByItsDefinition(t *testing.T) {
	const (
		same       = `{"name":"same","description":"Same.","inputSchema":{"type":"object"}}`
		editedOld  = `{"name":"edited","description":"Old text.","inputSchema":{"type":"object"}}`
		edited     = `{"name":"edited","description":"New text.","inputSchema":{"type":"object"}}`
		refinedOld = `{"name":"refined","description":"Same text.","inputSchema":{"type":"object","properties":{"q":{"type":"string"}}}}`
		// refined: the same text, so the same content hash, under another
		// definition: a change the content hash alone missed.
		refined = `{"name":"refined","description":"Same text.","inputSchema":{"type":"object","properties":{"q":{"type":"string","description":"Query"}}}}`
	)
	existing := map[string]store.StoredTool{
		"same":     storedLinear(same, 1),
		"edited":   storedLinear(editedOld, 2),
		"refined":  storedLinear(refinedOld, 3),
		"removed":  storedLinear(`{"name":"removed"}`, 4),
		"gathered": storedLinear(`{"name":"gathered"}`, 5),
	}

	got, err := store.PlanCatalog("linear", existing, []store.Tool{
		planTool(t, "zeta", 6), definedTool(t, same, "read", 1), planTool(t, "added", 7),
		definedTool(t, edited, "write", 9), definedTool(t, refined, "read", 3),
	})

	if err != nil {
		t.Fatalf("PlanCatalog: %v", err)
	}

	want := store.CatalogPlan{
		Insert: []store.Tool{planTool(t, "added", 7), planTool(t, "zeta", 6)},
		Update: []store.Tool{definedTool(t, edited, "write", 9)},
		// refined, changed by definition only, takes the same write as
		// same, which did not change: the embedding is kept either way.
		Touch:  []store.Tool{definedTool(t, refined, "read", 3), definedTool(t, same, "read", 1)},
		Delete: []string{"gathered", "removed"},
		Diff: store.CatalogDiff{
			Connector: "linear",
			Added: []store.ToolChange{
				{Name: "added", Class: store.ToolDestructive, DefinitionHash: planHash(t, "8705d48d760e1a29f9c58e341238c6ec40069f7bbc2e85ac9d4171b7e4a05a95")},
				{Name: "zeta", Class: store.ToolDestructive, DefinitionHash: planHash(t, "4a59d3ed25a0c1a429ac35fca47863b1508de0367d9619184d7dfe4660d45fba")},
			},
			Changed: []store.ToolChange{
				{
					Name: "edited", Class: store.ToolWrite, DefinitionHash: planHash(t, "ca99e6c17eb661608197a0c581db2730041243f4d4ec191fe29f4fa93d3ab195"),
					PreviousDefinitionHash: planHash(t, "31076a342eb1fb0832a61440fbc19bd4139db6ddcbf042e5540389b2670172be"), Changed: []string{store.ChangeDescription},
				},
				{
					Name: "refined", Class: store.ToolRead, DefinitionHash: planHash(t, "6378c3ffc8ff2bf49430dc65601b66154d2e1ba827f72a93aefb0a3096beecbe"),
					PreviousDefinitionHash: planHash(t, "784ef6567a3458e74c2832ae3c91c1c53351a32be850144622dce3a1c69bca5b"), Changed: []string{store.ChangeInputSchema},
				},
			},
			Removed: []store.ToolChange{
				{Name: "gathered", PreviousDefinitionHash: planHash(t, "8b001829e08b8fd4dd9a4b66830847ed06b2703ad8518a68db79a6f08ef023af")},
				{Name: "removed", PreviousDefinitionHash: planHash(t, "da7429de73ac93c037c59e97a481d648d388277dad89e28f08b03c1dc6a319fa")},
			},
		},
	}

	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("PlanCatalog (-want +got):\n%s", diff)
	}
}

// A row from before tools.definition_hash has no hash until the backfill;
// the plan hashes its bytes, so the first sync after the upgrade compares
// it like any other: the same definition is unchanged, and another is a
// change.
func TestPlanCatalogHashesAStoredDefinitionThatHasNoHash(t *testing.T) {
	const (
		same     = `{"name":"same","description":"Same."}`
		otherOld = `{"name":"other","description":"Some text."}`
		other    = `{"name":"other","description":"Other text."}`
	)
	unhashed := func(def string) store.StoredTool {
		old := storedLinear(def, 1)
		old.DefinitionHash = nil

		return old
	}

	existing := map[string]store.StoredTool{"same": unhashed(same), "other": unhashed(otherOld)}

	got, err := store.PlanCatalog("linear", existing, []store.Tool{definedTool(t, same, "read", 1), definedTool(t, other, "read", 1)})

	if err != nil {
		t.Fatalf("PlanCatalog: %v", err)
	}

	want := store.CatalogDiff{
		Connector: "linear",
		Changed: []store.ToolChange{{
			Name: "other", Class: store.ToolRead,
			DefinitionHash:         planHash(t, "e5a9c084f1f2d92e8ed3895f5efb4d715e645655b1da745021072ea968c1a132"),
			PreviousDefinitionHash: planHash(t, "7239c1158a9556b48d0c63d15f10ad2902574e5f86c8892d46d65c2a2a852c0e"),
			Changed:                []string{store.ChangeDescription},
		}},
	}

	if diff := cmp.Diff(want, got.Diff); diff != "" {
		t.Errorf("Diff (-want +got):\n%s", diff)
	}

	// Neither write clears an embedding: the content hash is the same.
	if len(got.Update) != 0 {
		t.Errorf("Update = %v, want none", got.Update)
	}

	if diff := cmp.Diff([]string{"other", "same"}, toolNames(got.Touch)); diff != "" {
		t.Errorf("Touch (-want +got):\n%s", diff)
	}
}

func TestPlanCatalogOfAnEmptyListDeletesEveryStoredTool(t *testing.T) {
	got, err := store.PlanCatalog("linear", map[string]store.StoredTool{"b": storedLinear(`{"name":"b"}`, 1), "a": storedLinear(`{"name":"a"}`, 2)}, nil)

	if err != nil {
		t.Fatalf("PlanCatalog: %v", err)
	}

	want := store.CatalogPlan{
		Delete: []string{"a", "b"},
		Diff: store.CatalogDiff{Connector: "linear", Removed: []store.ToolChange{
			{Name: "a", PreviousDefinitionHash: planHash(t, "d9d719b27480b55cd4918020e7473e716ed3569c8adafe926cf9b10b4f8ef064")},
			{Name: "b", PreviousDefinitionHash: planHash(t, "4990ff99be213c83fdc8397bfca008af54807ffa699ce10bb132bada6347fbf3")},
		}},
	}

	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("PlanCatalog (-want +got):\n%s", diff)
	}
}

func TestPlanCatalogRejectsAListItCannotStore(t *testing.T) {
	tests := []struct {
		name  string
		tools []store.Tool
	}{
		{"duplicate name", []store.Tool{planTool(t, "new", 2), planTool(t, "new", 3)}},
		{"invalid definition", []store.Tool{
			planTool(t, "new", 2),
			{Connector: "linear", Name: "broken", Definition: json.RawMessage(`{`), ContentHash: []byte{4}, Class: store.ToolRead},
		}},
		{"definition without a name", []store.Tool{
			{Connector: "linear", Name: "", Definition: json.RawMessage(`{"description":"x"}`), ContentHash: []byte{4}, Class: store.ToolRead},
		}},
		{"name disagrees with definition", []store.Tool{
			func() store.Tool { tl := planTool(t, "new", 2); tl.Name = "other"; return tl }(),
		}},
		{"class outside the three", []store.Tool{
			planTool(t, "new", 2),
			func() store.Tool { tl := planTool(t, "owner", 3); tl.Class = "owner"; return tl }(),
		}},
		{"no class", []store.Tool{
			func() store.Tool { tl := planTool(t, "new", 2); tl.Class = ""; return tl }(),
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := store.PlanCatalog("linear", map[string]store.StoredTool{"keep": storedLinear(`{"name":"keep"}`, 1)}, tt.tools)

			if err == nil {
				t.Fatalf("PlanCatalog = %+v, want an error", got)
			}

			if diff := cmp.Diff(store.CatalogPlan{}, got); diff != "" {
				t.Errorf("plan with the error (-want +got):\n%s", diff)
			}
		})
	}
}
