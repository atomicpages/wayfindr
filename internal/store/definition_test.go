package store_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/atomicpages/wayfindr/internal/store"
)

// definitionHashFixture is the definition the pinned hash below was computed
// from, once, with `shasum -a 256` (CODING_STANDARDS: expected values are
// literals, never recomputed the way the code does it).
const definitionHashFixture = `{"name":"list_issues","description":"Lists issues.","inputSchema":{"type":"object"}}`

const definitionHashFixtureHex = "06e3c5c1d35dad29c78808ebb3788fe669e4d50f1653ed720b3faf90b98bc402"

func TestDefinitionHash(t *testing.T) {
	got := store.DefinitionHash(json.RawMessage(definitionHashFixture))

	if len(got) != sha256.Size {
		t.Fatalf("len = %d, want %d", len(got), sha256.Size)
	}

	if hex := fmt.Sprintf("%x", got); hex != definitionHashFixtureHex {
		t.Errorf("hash = %s, want %s", hex, definitionHashFixtureHex)
	}

	// One byte changed (same length): a different identity.
	other := store.DefinitionHash(json.RawMessage(`{"name":"list_issues","description":"Lists issues.","inputSchema":{"type":"objEct"}}`))

	if bytes.Equal(got, other) {
		t.Error("hash unchanged after one byte of the definition changed")
	}

	// nil and empty are both the hash of zero bytes.
	nilHash := store.DefinitionHash(nil)
	emptyHash := store.DefinitionHash(json.RawMessage{})

	if !bytes.Equal(nilHash, emptyHash) {
		t.Errorf("nil = %x, empty = %x, want equal", nilHash, emptyHash)
	}
}
