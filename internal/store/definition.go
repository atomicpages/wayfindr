package store

import (
	"crypto/sha256"
	"encoding/json"
)

// DefinitionHash returns the SHA-256 of a tool definition's exact bytes: the
// SDK-normalised JSON the catalog stores (Tool.Definition). It is the
// identity of the definition a call ran under, and of a tool version. Both
// stores keep these bytes, so the hash of a definition at a sync equals the
// hash of the same definition read back with GetTool. Not the content hash
// (Tool.ContentHash), which covers only the embedded text and decides
// re-embedding.
func DefinitionHash(definition json.RawMessage) []byte {
	sum := sha256.Sum256(definition)

	return sum[:]
}
