// Package store defines the persistence seam: the Store interface, its row
// types, and the migration runner shared by every driver. The implementations
// live in internal/store/sqlite and internal/store/postgres; each one also
// implements hybrid search itself (ADR 0005).
package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// ErrNotFound is returned by the Get methods when no row matches.
var ErrNotFound = errors.New("not found")

// Store is the persistence backend. Every row is scoped by user ID; in local
// mode there is exactly one user, returned by EnsureUser.
//
// User IDs are UUIDs, as EnsureUser makes them. Given anything else, a
// driver may fail with its own error instead of ErrNotFound or an empty
// result: Postgres stores user IDs as uuid and rejects the value as invalid
// input (SQLSTATE 22P02), where SQLite finds no row. Either way no row is
// returned.
type Store interface {
	// EnsureUser returns the single local user, creating it on first use.
	EnsureUser(ctx context.Context) (userID string, err error)

	// ReplaceTools makes tools the connector's complete catalog in one
	// transaction: it upserts every tool, deletes rows not in tools, and
	// returns the sorted names whose content hash changed (new tools
	// included). A changed tool's embedding is cleared, so it becomes pending.
	ReplaceTools(ctx context.Context, userID, connector string, tools []Tool) (changed []string, err error)
	// DeleteTools drops the connector's catalog.
	DeleteTools(ctx context.Context, userID, connector string) error
	// ToolCounts returns how many catalog entries each of the user's
	// connectors has. A connector with none is absent from the map.
	ToolCounts(ctx context.Context, userID string) (map[string]int, error)
	// GetTool returns one catalog entry, or ErrNotFound.
	GetTool(ctx context.Context, userID, connector, name string) (Tool, error)
	// PendingEmbeddings returns up to limit entries whose embedding was not
	// produced by modelID, ordered by connector and name.
	PendingEmbeddings(ctx context.Context, userID, modelID string, limit int) ([]Tool, error)
	// SetEmbeddings stores vectors produced by modelID. A vector whose
	// content hash no longer matches the row (the tool changed or was removed
	// since it was read) is skipped, so a stale embedding is never stored.
	SetEmbeddings(ctx context.Context, userID, modelID string, vecs []ToolVector) error
	// Search runs hybrid search over the catalog (design §7.5): the lexical
	// candidates and, when q.Vector is set, the 50 nearest entries by cosine
	// (above 0, embedded under q.ModelID), each ranked over the user's whole
	// catalog, fused by reciprocal-rank fusion (k = 60, ties by qualified
	// name), then filtered by q.Connectors and paginated.
	Search(ctx context.Context, q SearchQuery) (SearchPage, error)

	// RecordSync records the outcome of a connector sync; syncErr is nil on
	// success.
	RecordSync(ctx context.Context, userID, connector string, at time.Time, syncErr error) error
	// LastSync returns the last recorded sync of a connector, or ErrNotFound.
	LastSync(ctx context.Context, userID, connector string) (SyncRecord, error)
	// DeleteSyncRecord removes a connector's last-sync record, as when the
	// connector is removed; deleting a missing one is not an error.
	DeleteSyncRecord(ctx context.Context, userID, connector string) error

	// Opaque-byte persistence. Sealing happens in callers via secrets.Sealer.

	// GetCredential returns a connector's credential, or ErrNotFound.
	GetCredential(ctx context.Context, userID, connector string) (Credential, error)
	// PutCredential inserts or replaces a credential.
	PutCredential(ctx context.Context, c Credential) error
	// DeleteCredential removes a credential; deleting a missing one is not an error.
	DeleteCredential(ctx context.Context, userID, connector string) error
	// ListCredentialConnectors returns the sorted connector names that have a credential.
	ListCredentialConnectors(ctx context.Context, userID string) ([]string, error)
	// GetSecret returns a sealed secret value, or ErrNotFound.
	GetSecret(ctx context.Context, userID, name string) ([]byte, error)
	// PutSecret inserts or replaces a sealed secret value.
	PutSecret(ctx context.Context, userID, name string, sealed []byte) error
	// HasSealedData reports whether any user has a credential or secret row,
	// that is, data a new master key could not open. `wayfindr init` asks
	// before it generates a key (design §7.1).
	HasSealedData(ctx context.Context) (bool, error)
	// GetMetadata returns a cached OAuth metadata document, or ErrNotFound.
	GetMetadata(ctx context.Context, url string) (Metadata, error)
	// PutMetadata inserts or replaces a cached OAuth metadata document.
	PutMetadata(ctx context.Context, m Metadata) error

	// Close releases the database.
	Close() error
}

// Tool is one catalog entry. Definition is the upstream mcp.Tool JSON exactly
// as received; Title, Description, and Params are parsed from it (see
// NewTool) and are not stored separately.
type Tool struct {
	Connector   string
	Name        string // upstream (unqualified) tool name
	Definition  json.RawMessage
	ContentHash []byte // sha256 of the embed text

	Title       string
	Description string
	Params      []Param // top-level inputSchema properties, sorted by name

	Embedding      []float32 // nil until embedded
	EmbeddingModel string    // model identity that produced Embedding
}

// Param is one top-level input parameter of a tool.
type Param struct {
	Name        string
	Description string
}

// ToolVector is an embedding for one catalog entry. ContentHash is the hash
// of the text that was embedded.
type ToolVector struct {
	Connector   string
	Name        string
	ContentHash []byte
	Vector      []float32
}

// SearchQuery is one search_tools request.
type SearchQuery struct {
	UserID     string
	Text       string
	Vector     []float32 // query embedding; nil → lexical only
	ModelID    string    // identity that produced Vector; only entry vectors with it are compared
	Connectors []string  // empty = all
	Page, Size int
}

// SearchPage is one page of ranked results.
type SearchPage struct {
	Tools   []Tool
	HasMore bool
}

// SyncRecord is the last recorded sync of a connector.
type SyncRecord struct {
	At    time.Time
	Error string // empty when the sync succeeded
}

// Credential is what the daemon holds for one connector. DCRClient and Token
// are sealed by the caller; the store treats them as opaque bytes.
type Credential struct {
	UserID          string
	Connector       string
	Resource        string // canonical MCP URL the tokens are bound to (RFC 8707)
	Issuer          string
	RedirectURI     string // URI the DCR client was registered with
	DCRClientID     string // set only when obtained via DCR
	DCRClient       []byte // sealed
	Token           []byte // sealed
	GrantedScopes   string
	RequestedScopes string // includes step-up additions
}

// MetadataKind says which OAuth metadata document a Metadata row holds.
type MetadataKind string

// Metadata kinds.
const (
	MetadataPRM MetadataKind = "prm" // protected-resource metadata
	MetadataAS  MetadataKind = "as"  // authorization-server metadata
)

// Metadata is a cached OAuth metadata document.
type Metadata struct {
	URL       string // document URL actually fetched
	Kind      MetadataKind
	Document  []byte
	FetchedAt time.Time
}
