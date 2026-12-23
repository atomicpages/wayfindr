package storetest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/atomicpages/wayfindr/internal/store"
)

// testDefinitionHashRoundTripsSyncToGetTool pins the definition identity the
// call log records (GLOSSARY: Call log): the hash of a definition at a sync
// equals the hash of the same definition read back with GetTool, and the
// bytes come back exactly as they went in. The definitions stress the bytes
// Postgres treats specially: odd spacing (a jsonb rewrite would differ), an
// escaped NUL (jsonb refuses it, so tool_definition returns NULL and only
// the generated columns lose), and a number in exponent notation. The sync
// stores the hash beside the definition, and GetTool returns it: it equals
// the hash of the bytes sent, which is the hash of the bytes read back.
func testDefinitionHashRoundTripsSyncToGetTool(t *testing.T, newDatabase NewDatabase) {
	ctx := context.Background()
	s, user := newStore(t, newDatabase)
	defs := []json.RawMessage{
		// Extra whitespace and a newline between JSON tokens; the
		// continuation lines are at column 0, so their bytes are exact.
		json.RawMessage(`{  "name" :  "spaced" ,
"description" : "odd whitespace",
"inputSchema" : { "type" : "object" } }`),
		// An escaped NUL inside a string value.
		json.RawMessage(`{"name":"nully","description":"nul \u0000 here","inputSchema":{"type":"object"}}`),
		// A number in exponent notation inside the schema.
		json.RawMessage(`{"name":"exponent","description":"powers of ten","inputSchema":{"type":"object","properties":{"limit":{"type":"number","maximum":1e5}}}}`),
	}

	// Independent SHA-256 fixtures in the same order as defs.
	want := []string{
		"bdc433ed7cd956b3776b70cc6cebe3b8ef65444e1de95aa3fe02fe42f6b18aa1",
		"102b62c15ad4f30ff0fab53cad593e98852ad6bb75af6e2f2c6d708f291349a3",
		"f23958e2ae2070c00a2578d9a2ec717b7bf9dd476fe56d1ba36ec3d727cd5417",
	}

	var tools []store.Tool

	for i, def := range defs {
		tl, err := store.NewTool("linear", def, []byte{byte(i + 1)})

		if err != nil {
			t.Fatalf("NewTool(%s): %v", def, err)
		}

		tl.Class = store.ToolDestructive
		tools = append(tools, tl)
	}

	apply(t, s, user, "linear", tools...)

	for i, tl := range tools {
		got, err := s.GetTool(ctx, user, "linear", tl.Name)

		if err != nil {
			t.Fatalf("GetTool(%s): %v", tl.Name, err)
		}

		sent := defs[i]

		if hash := fmt.Sprintf("%x", got.DefinitionHash); hash != want[i] {
			t.Errorf("%s: DefinitionHash %s, want %s", tl.Name, hash, want[i])
		}

		if !bytes.Equal(got.Definition, sent) {
			t.Errorf("%s: definition = %s, want %s", tl.Name, got.Definition, sent)
		}
	}
}
