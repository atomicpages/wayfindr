// Package store defines the persistence seam: the Store interface, its row
// types, and the migration runner shared by every driver. The implementations
// live in internal/store/sqlite and internal/store/postgres; each one also
// implements hybrid search itself (ADR 0005).
package store

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrNotFound is returned by the Get methods when no row matches.
var ErrNotFound = errors.New("not found")

// ErrExists is returned by the Create methods when a row with the same key
// already exists.
var ErrExists = errors.New("already exists")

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

	// ApplySync stores what one sync of o.Connector found, catalog, sync
	// record, and the definition history of every tool it lists (GLOSSARY:
	// Tool version), together in one transaction, so none of them is ever
	// written without the others, and returns what the committed sync
	// changed (CatalogDiff).
	//
	// A successful sync (o.Error empty) makes o.Tools the connector's
	// complete catalog, as PlanCatalog plans it: a tool is added, changed
	// when either its content hash or its definition hash differs, or
	// removed. Only a change of content hash clears a tool's embedding, so
	// it becomes pending; a change of definition alone keeps it. The record
	// gets o.At and o.Hidden. Each listed tool's version is made, or seen
	// again at o.At: first_seen kept, last_seen moved, and retired_at
	// cleared, since a definition that returns is current again. The
	// version a change of definition or a removal replaced is retired at
	// o.At, unless it retired already; a change of content hash alone
	// replaces none, its definition being the catalog's still. Every tool
	// must carry one of the three classes (Tool.Class), which the caller
	// classes it with: a tool without one fails the call and writes
	// nothing, not even the sync record, as does a list PlanCatalog
	// rejects. Every tool written gets the definition hash of its
	// definition (DefinitionHash), new, updated, or touched alike,
	// whatever DefinitionHash the caller left on it.
	//
	// A failed sync records o.At and o.Error, which the caller has already
	// redacted, and ignores o.Tools and o.Hidden: the catalog and its
	// versions stay as they were, and so the record keeps the hidden tools
	// of the last successful sync. It returns an empty diff.
	ApplySync(ctx context.Context, userID string, o SyncOutcome) (CatalogDiff, error)
	// DeleteCatalog drops the connector's catalog and its last-sync record
	// in one transaction, as when the connector is removed; its credential
	// stays. The connector's versions are retired, not deleted: each one
	// still current gets retired_at at, so a call that ran under it still
	// reads against its definition. Deleting a missing one is not an error.
	DeleteCatalog(ctx context.Context, userID, connector string, at time.Time) error
	// ToolCounts returns how many catalog entries each of the user's
	// connectors has. A connector with none is absent from the map.
	ToolCounts(ctx context.Context, userID string) (map[string]int, error)
	// GetTool returns one catalog entry, or ErrNotFound.
	GetTool(ctx context.Context, userID, connector, name string) (Tool, error)
	// PendingEmbeddings returns up to limit entries whose embedding was not
	// produced by modelID, ordered by connector and name.
	PendingEmbeddings(ctx context.Context, userID, modelID string, limit int) ([]Tool, error)
	// CountPendingEmbeddings returns how many entries PendingEmbeddings would
	// list for the same user and model with no limit: those whose embedding
	// was not produced by modelID.
	CountPendingEmbeddings(ctx context.Context, userID, modelID string) (int64, error)
	// SetEmbeddings stores vectors produced by modelID. A vector whose
	// content hash no longer matches the row (the tool changed or was removed
	// since it was read) is skipped, so a stale embedding is never stored.
	SetEmbeddings(ctx context.Context, userID, modelID string, vecs []ToolVector) error
	// Search runs hybrid search over the catalog (design §7.5): the lexical
	// candidates and, when q.Vector is set, the 50 nearest entries by cosine
	// (above 0, embedded under q.ModelID), each ranked over the user's whole
	// catalog, fused by reciprocal-rank fusion (k = 5, ties by qualified
	// name), then filtered by q.Connectors and paginated. A tool that
	// q.Text names exactly (its words, unfolded, equal those of the tool's
	// name or qualified name) ranks ahead of the rest, several such tools in
	// fused order. With q.Explain, the page also holds each result's Score,
	// parallel to its tools.
	Search(ctx context.Context, q SearchQuery) (SearchPage, error)

	// LastSync returns the last recorded sync of a connector, or ErrNotFound.
	LastSync(ctx context.Context, userID, connector string) (SyncRecord, error)

	// The definition history (GLOSSARY: Tool version): every definition a
	// connector's tool has had, each under its definition hash.

	// SeedToolVersions backfills, for userID, what the definition history
	// added: the definition hash of every stored tool that lacks one, and a
	// version for every stored tool that has none. One transaction, so it
	// is safe to rerun: a second run seeds nothing and changes nothing, so
	// a version keeps the first run's first_seen and last_seen, which are
	// both now. Each version's class is what classOf gives the tool's
	// stored definition. It reports how many versions it seeded. A class
	// outside the three fails the call, and nothing is written: no hash
	// and no version.
	SeedToolVersions(ctx context.Context, userID string, classOf func(definition json.RawMessage) ToolClass, now time.Time) (int64, error)
	// GetToolVersion returns the user's version of connector with the
	// definition hash definitionHash, or ErrNotFound. Another user's
	// version is ErrNotFound too, the same as a hash no version has, so a
	// missing version is told from an empty one, and no version's
	// existence is revealed across users.
	GetToolVersion(ctx context.Context, userID, connector string, definitionHash []byte) (ToolVersion, error)
	// PruneToolVersions deletes the user's versions that were retired
	// before retiredBefore and that nothing retained references, and
	// returns how many it deleted. A version is referenced by a call of
	// the user's with its connector and definition hash, or by an event of
	// the user's with its connector and either of its two hashes, so a
	// version outlives the calls that ran under it and the change that
	// replaced it. A version that is still current (RetiredAt nil) is never
	// deleted, whatever references it. Another user's rows reference
	// nothing.
	PruneToolVersions(ctx context.Context, userID string, retiredBefore time.Time) (int64, error)

	// The event log (GLOSSARY: Event log): what changed around the calls.

	// RecordEvents stores events in one transaction, each under an ID it
	// mints, a UUIDv7; the caller sets everything else, UserID included.
	// An event whose Kind is not in the set, or whose Detail is set but is
	// not a JSON object, fails the call, and nothing is written. An empty
	// batch is a no-op. An empty DefinitionHash or PreviousDefinitionHash
	// is stored as NULL, like none; one of another length is refused on
	// both drivers, leaving nothing written. At is kept to the
	// millisecond.
	RecordEvents(ctx context.Context, events []Event) error
	// ListEvents returns the user's events that match f, newest first
	// (ties by ID, newest first), at most f.Limit of them, which must be
	// positive. Every filter of f that is set applies, together with the
	// others: Connectors, by Connector; Kinds, by Kind; and Since, which
	// keeps the events at or after it.
	ListEvents(ctx context.Context, f EventFilter) ([]Event, error)
	// PruneEvents deletes the user's events that happened before before,
	// and returns how many it deleted.
	PruneEvents(ctx context.Context, userID string, before time.Time) (int64, error)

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
	// DeleteSecret removes a secret, or returns ErrNotFound when there is none.
	DeleteSecret(ctx context.Context, userID, name string) error
	// ListSecrets returns the sorted names of the user's secrets, never
	// their values.
	ListSecrets(ctx context.Context, userID string) ([]string, error)
	// HasSealedData reports whether any user has a credential or secret row,
	// that is, data a new master key could not open. `wayfindr init` asks
	// before it generates a key (design §7.1).
	HasSealedData(ctx context.Context) (bool, error)
	// GetMetadata returns a cached OAuth metadata document, or ErrNotFound.
	GetMetadata(ctx context.Context, url string) (Metadata, error)
	// PutMetadata inserts or replaces a cached OAuth metadata document.
	PutMetadata(ctx context.Context, m Metadata) error

	// The call log (GLOSSARY: Call log).

	// RecordCall stores one call_tool call. A Call with an ID keeps it, in
	// the canonical spelling of its UUID, so the gateway can seal a payload
	// bound to the row before it queues the call; one with none is stored
	// under a new UUIDv7 ID. An ID that is not a UUID is refused on both
	// drivers and leaves no row. StartedAt is kept to the millisecond. A
	// DefinitionHash that is not 32 bytes, or an ArgsFP or ResultFP that is
	// not 16, is refused on both drivers and leaves no row; an empty one is
	// stored as NULL, like none. ArgsSealed and ResultSealed are stored as
	// given, opaque, and an empty one as NULL, like none: a sealed value is
	// never empty.
	RecordCall(ctx context.Context, c Call) error
	// ListCalls returns the user's calls that match f, newest first (ties by
	// ID, newest first), at most f.Limit of them. f.Limit must be positive.
	// Every filter of f that is set applies, together with the others.
	//
	// Each returned call's Repeats is its count of matching requests
	// (GLOSSARY: Matching requests): of the distinct chains that share its
	// token instance, connector, tool, and argument fingerprint, how many
	// belong to the user's calls that match f and were dispatched (Duration
	// set) with every one of those keys and a chain; the call's own chain
	// counts. The count is taken over every matching call, before f.Limit:
	// a listed page carries the counts of the whole listing. A call that
	// was not dispatched, lacks one of the keys, or has no chain reads 0 and
	// adds to no count. With f.Repeats, only calls that read two or more
	// are returned.
	//
	// A listed call never carries a payload: ArgsSealed and ResultSealed are
	// nil whatever the row holds. ArgsCut, ResultCut, and Captured come back
	// as stored, being small. GetCall is the one read that returns a
	// payload.
	ListCalls(ctx context.Context, f CallFilter) ([]Call, error)
	// GetCall returns the user's call with id, or ErrNotFound. Another
	// user's call is ErrNotFound too, the same error as an id that matches
	// no call, so the two can't be told apart; so is an id no call can
	// have. A call is found under any spelling of its ID. The Call carries
	// every column of the row, ArgsSealed and ResultSealed included, which
	// no other read returns, and nothing more, except that Repeats is 0: a
	// count belongs to the listing that made it.
	GetCall(ctx context.Context, userID, id string) (Call, error)
	// PruneCalls deletes the user's calls that started before before, and
	// returns how many it deleted.
	PruneCalls(ctx context.Context, userID string, before time.Time) (int64, error)
	// PruneCallPayloads clears the sealed payloads of userID's calls that
	// started before before, and reports how many rows it changed. Captured
	// and the cut flags stay, so a row still says it was captured. Only the
	// user's rows are touched, and only those holding a payload: a second
	// prune over the same rows reports 0.
	PruneCallPayloads(ctx context.Context, userID string, before time.Time) (int64, error)

	// Scoped client tokens (docs/internal/plans/scoped-client-tokens.md).
	// Only a token's digest is stored, never its value.

	// CreateClientToken stores a scoped client token. It fails with an
	// error wrapping ErrExists when the user already has a token of that
	// name (or an OAuth grant has it) or any user has one with that digest,
	// and refuses an empty t.Connectors or a zero t.CreatedAt. CreatedAt is
	// kept to the millisecond; t.LastUsedAt is ignored. t.Remote is stored
	// as given and is not changed afterwards.
	CreateClientToken(ctx context.Context, t ClientToken) error
	// ListClientTokens returns the user's scoped client tokens, digests and
	// Remote included, ordered by name.
	ListClientTokens(ctx context.Context, userID string) ([]ClientToken, error)
	// DeleteClientToken removes a scoped client token, or returns
	// ErrNotFound.
	DeleteClientToken(ctx context.Context, userID, name string) error
	// TouchClientTokens records when each token, keyed by its digest, was
	// last used, in one transaction, kept to the millisecond. A token's
	// LastUsedAt never moves backwards, and a digest with no token (one
	// revoked since it was used) is ignored, even if a new token has taken
	// the old one's name.
	TouchClientTokens(ctx context.Context, userID string, used map[[sha256.Size]byte]time.Time) error

	// OAuth grants and their tokens (ADR 0022, design §7.11). A grant's
	// name is in the name space scoped client token names are in. Only a
	// token's digest is stored, never its value. Every time is kept to the
	// millisecond.

	// CreateOAuthGrant stores g. It fails with an error wrapping ErrExists
	// when the user has an OAuth grant or a scoped client token of that
	// name, and refuses an empty Connectors, ClientID, or Resource, or a
	// zero CreatedAt. LastUsedAt is ignored.
	CreateOAuthGrant(ctx context.Context, g OAuthGrant) error
	// GetOAuthGrant returns the grant called name, or ErrNotFound.
	GetOAuthGrant(ctx context.Context, userID, name string) (OAuthGrant, error)
	// ListOAuthGrants returns the user's grants, ordered by name.
	ListOAuthGrants(ctx context.Context, userID string) ([]OAuthGrant, error)
	// DeleteOAuthGrant removes the grant and, by cascade, its tokens, or
	// returns ErrNotFound.
	DeleteOAuthGrant(ctx context.Context, userID, name string) error
	// GetOAuthToken returns the user's token with digest d, or ErrNotFound.
	GetOAuthToken(ctx context.Context, userID string, d [sha256.Size]byte) (OAuthToken, error)
	// ListOAuthAccessTokens returns the user's access tokens that expire
	// after now, ordered by grant name.
	ListOAuthAccessTokens(ctx context.Context, userID string, now time.Time) ([]OAuthToken, error)
	// IssueOAuthTokens stores a grant's first access and refresh tokens in
	// one transaction (a code exchange). Both must name the same grant,
	// which must exist (else ErrNotFound) and have no token yet (else
	// ErrExists); access must be OAuthAccess with ExpiresAt, refresh
	// OAuthRefresh without, and neither UsedAt.
	IssueOAuthTokens(ctx context.Context, userID string, access, refresh OAuthToken) error
	// RotateOAuthTokens spends the refresh token spent and stores its
	// successors, in one transaction: it sets spent's UsedAt to at only if
	// it is unset (one conditional UPDATE, so two racing rotations can't
	// both win), deletes the grant's access tokens, and inserts access and
	// refresh, which must name spent's grant; a zero at is refused. Spent
	// refresh tokens stay
	// (PruneOAuth drops them after OAuthSpentRetention). A refresh token
	// already spent is ErrSpent and changes nothing; no refresh token with
	// that digest is ErrNotFound. A failed rotation leaves spent unspent.
	RotateOAuthTokens(ctx context.Context, userID string, spent [sha256.Size]byte, at time.Time, access, refresh OAuthToken) error
	// TouchOAuthGrants records, for each digest that is one of the user's
	// access tokens, that its grant was last used at that time, in one
	// transaction. LastUsedAt never moves backwards; other digests (client
	// tokens, revoked grants) are ignored.
	TouchOAuthGrants(ctx context.Context, userID string, used map[[sha256.Size]byte]time.Time) error
	// PruneOAuth deletes the user's access tokens that expired at or
	// before now, the refresh tokens spent at or before now minus
	// OAuthSpentRetention, and the grants that have no token and were
	// created at or before now minus OAuthUnexchangedTTL (approved, never
	// exchanged), and returns how many rows it deleted.
	PruneOAuth(ctx context.Context, userID string, now time.Time) (int64, error)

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

	// DefinitionHash is the SHA-256 of Definition's exact stored bytes
	// (DefinitionHash): the identity of the definition a call ran under,
	// and of a tool version. The store sets it on every read that returns
	// a Definition, from the column a sync writes; a Tool given to
	// ApplySync has its own value ignored. It is nil only for a row stored
	// before the column existed, until SeedToolVersions backfills it. Not
	// ContentHash, which covers only the embedded text and decides
	// re-embedding: a change to only the schema moves this one and leaves
	// that one alone.
	DefinitionHash []byte

	// Class is the tool's class (GLOSSARY: Tool class) as the sync's
	// caller gives it, with the rule the gateway classes a call's tool by.
	// The rule is config's, which the store may not import, so ApplySync
	// refuses a tool without one of the three and stores the class with the
	// tool's version. It is an input only: the catalog keeps no class of
	// its own, so a Tool read back has it empty.
	Class ToolClass

	Title       string
	Description string
	Params      []Param  // top-level inputSchema properties, sorted by name
	Required    []string // top-level inputSchema required names, as listed

	Embedding      []float32 // nil until embedded
	EmbeddingModel string    // model identity that produced Embedding
}

// ToolClass is a tool's class as the store keeps it with a version
// (GLOSSARY: Tool class). The rule is config's, which the store may not
// import; the store only stores its verdict, as the caller gives it.
type ToolClass string

// Tool classes, with the values config gives them.
const (
	// ToolRead is a tool whose readOnlyHint is true.
	ToolRead ToolClass = "read"
	// ToolWrite is a tool that is not read-only but whose destructiveHint
	// is explicitly false.
	ToolWrite ToolClass = "write"
	// ToolDestructive is every other tool, one without annotations
	// included.
	ToolDestructive ToolClass = "destructive"
)

// Valid reports whether c is one of the three classes. PlanCatalog and
// SeedToolVersions fail on one that is not.
func (c ToolClass) Valid() bool {
	switch c {
	case ToolRead, ToolWrite, ToolDestructive:
		return true
	default:
		return false
	}
}

// ToolVersion is one row of the definition history: a tool's definition as
// it was stored under its user, connector and definition hash, kept so that
// a call or an event naming the hash is read against the definition that
// was current then, not the catalog's now. A version replaced before the
// history existed was never stored: a hash from such a call has no
// version, which GetToolVersion reports as ErrNotFound.
type ToolVersion struct {
	UserID    string
	Connector string
	// Name is the upstream tool name, kept for display. It is no part of
	// the key: a tool renamed upstream is a removal and an addition, so
	// its earlier versions keep the earlier name.
	Name string
	// DefinitionHash is the version's key with UserID and Connector: the
	// SHA-256 of Definition.
	DefinitionHash []byte
	// Class is the class config gave the definition when the version was
	// stored, as of that definition: the same tool may be read under one
	// version and destructive under another.
	Class ToolClass
	// Definition is the definition's exact stored bytes, as GetTool would
	// return them.
	Definition json.RawMessage
	// FirstSeen is when the version was first stored, and LastSeen when it
	// was last seen in the catalog, by a sync or by SeedToolVersions.
	FirstSeen time.Time
	LastSeen  time.Time
	// RetiredAt is when the version stopped being the catalog's current
	// definition; nil while it is the current one.
	RetiredAt *time.Time
}

// EventKind is what an event records. A closed set: switch on it
// exhaustively where events are rendered.
type EventKind string

// Event kinds. Each subject is what the event's Subject names.
const (
	// EventToolAdded records that a sync first listed a tool (GLOSSARY:
	// Catalog entry): a new tool, or a hidden tool shown again. Subject:
	// the upstream tool name.
	EventToolAdded EventKind = "tool_added"
	// EventToolChanged records that a sync stored another definition of a
	// tool, by its definition hash (GLOSSARY: Definition hash). Subject:
	// the upstream tool name.
	EventToolChanged EventKind = "tool_changed"
	// EventToolRemoved records that a tool left the catalog, removed
	// upstream or hidden by the tools list (GLOSSARY: Hidden tool).
	// Subject: the upstream tool name.
	EventToolRemoved EventKind = "tool_removed"
	// EventConnectorAdded records that the config gained a connector
	// (GLOSSARY: Connector), imported or added by hand. Subject: the
	// connector's name.
	EventConnectorAdded EventKind = "connector_added"
	// EventConnectorRemoved records that the config lost a connector:
	// renamed, since renaming is a remove plus an add, or removed.
	// Subject: the connector's name.
	EventConnectorRemoved EventKind = "connector_removed"
	// EventConnectorChanged records that a configured connector's settings
	// changed, such as its url. Subject: the connector's name.
	EventConnectorChanged EventKind = "connector_changed"
	// EventTokenCreated records that a client token was created
	// (GLOSSARY: Client token): a scoped one, a remote one, or an OAuth
	// grant, whose access token is presented as one. Subject: the token's
	// or grant's name.
	EventTokenCreated EventKind = "token_created"
	// EventTokenRevoked records that a client token was revoked, a scoped
	// or remote one deleted or an OAuth grant deleted with its tokens, by
	// its name (GLOSSARY: Client token, OAuth grant). Subject: the token's
	// or grant's name.
	EventTokenRevoked EventKind = "token_revoked"
	// EventSecretSet records that a secret (GLOSSARY: Secret) was stored,
	// never its value. Subject: the secret's name.
	EventSecretSet EventKind = "secret_set"
	// EventSecretDeleted records that a secret was deleted. Subject: the
	// secret's name.
	EventSecretDeleted EventKind = "secret_deleted"
	// EventCredentialStored records that a connector's credential
	// (GLOSSARY: Credential) was stored, by an auth flow; a routine
	// refresh is no event. Subject: the connector's name.
	EventCredentialStored EventKind = "credential_stored" //nolint:gosec // G101: an EventKind's name, not a credential
	// EventCredentialRevoked records that a connector's credential was
	// revoked, as `wayfindr auth logout` does. Subject: the connector's
	// name.
	EventCredentialRevoked EventKind = "credential_revoked" //nolint:gosec // G101: an EventKind's name, not a credential
	// EventApprovalGranted records that the owner approved a pending
	// approval (GLOSSARY: Pending approval), which the one call it held
	// then spent (GLOSSARY: Spent). Subject: the approval's id.
	EventApprovalGranted EventKind = "approval_granted"
	// EventApprovalDenied records that the owner denied a pending
	// approval, so matching calls are refused until the entry expires.
	// Subject: the approval's id.
	EventApprovalDenied EventKind = "approval_denied"
)

// EventKinds returns the event kinds in ADR 0027 order for filters.
func EventKinds() []EventKind {
	return []EventKind{
		EventToolAdded, EventToolChanged, EventToolRemoved,
		EventConnectorAdded, EventConnectorRemoved, EventConnectorChanged,
		EventTokenCreated, EventTokenRevoked,
		EventSecretSet, EventSecretDeleted,
		EventCredentialStored, EventCredentialRevoked,
		EventApprovalGranted, EventApprovalDenied,
	}
}

// Valid reports whether k is one of the kinds. RecordEvents refuses a batch
// holding one that is not.
func (k EventKind) Valid() bool {
	switch k {
	case EventToolAdded, EventToolChanged, EventToolRemoved,
		EventConnectorAdded, EventConnectorRemoved, EventConnectorChanged,
		EventTokenCreated, EventTokenRevoked,
		EventSecretSet, EventSecretDeleted,
		EventCredentialStored, EventCredentialRevoked,
		EventApprovalGranted, EventApprovalDenied:
		return true
	default:
		return false
	}
}

// Event is one row of the event log.
type Event struct {
	// ID is a UUIDv7, set by RecordEvents; the caller leaves it empty.
	ID     string
	UserID string
	At     time.Time
	Kind   EventKind
	// Connector is the connector the change is about, empty for a change
	// that is no connector's.
	Connector string
	// Subject is the tool, connector, token or grant, secret, or approval
	// id, as the kind says.
	Subject string
	// DefinitionHash is the definition a tool event is about, and
	// PreviousDefinitionHash the one a change replaced; nil when the kind
	// has neither to name.
	DefinitionHash         []byte
	PreviousDefinitionHash []byte
	// Detail is a JSON object of what the kind has to say beyond its
	// columns, bounded and metadata only (GLOSSARY: Audit trail): never a
	// secret value, an argument, or a result. Empty for none.
	Detail string
}

// EventFilter selects events for ListEvents. Every filter that is set
// applies, together with the others.
type EventFilter struct {
	UserID string
	// Connectors keeps only events about these connectors; nil keeps all.
	Connectors []string
	// Kinds keeps only events of these kinds; nil keeps all.
	Kinds []EventKind
	// Since keeps only events at or after this time; zero is no lower
	// bound.
	Since time.Time
	Limit int
}

// CheckEvents reports why RecordEvents must refuse a batch before it
// touches the database, or nil. It is the store's whole rule for what an
// event may hold, so that neither driver refuses a batch it passed for what
// its events hold: an event whose Kind is not in the set; one whose Detail
// is set but is not a JSON object or holds a NUL escape, which Postgres's
// jsonb column refuses, so SQLite refuses it too; and one with a definition
// hash, or a previous one, that is set and is not the 32 bytes of a
// SHA-256, which each table's CHECK refuses. An empty hash is stored as
// NULL, and passes. Both drivers call it, so they refuse the same batches,
// and the daemon's event writer calls it to turn one bad event away before
// it can take its batch with it.
func CheckEvents(events []Event) error {
	for i, e := range events {
		if !e.Kind.Valid() {
			return fmt.Errorf("event %d: kind %q is not an event kind", i, e.Kind)
		}

		if err := checkDetail(e.Detail); err != nil {
			return fmt.Errorf("event %d: %w", i, err)
		}

		if err := checkHash(e.DefinitionHash); err != nil {
			return fmt.Errorf("event %d: definition hash: %w", i, err)
		}

		if err := checkHash(e.PreviousDefinitionHash); err != nil {
			return fmt.Errorf("event %d: previous definition hash: %w", i, err)
		}
	}

	return nil
}

// checkDetail reports why detail, which is a JSON object or empty, cannot
// be stored. Its text is never quoted back: it is a caller's data.
func checkDetail(detail string) error {
	if detail == "" {
		return nil
	}

	// jsonb stores no NUL in a string and refuses the whole value for one,
	// where encoding/json reads it. In JSON text those six characters can
	// only be that escape: a raw control character in a string is not JSON,
	// and a raw backslash is escaped.
	if strings.Contains(detail, `\u0000`) {
		return errors.New("detail holds a NUL escape")
	}

	var object map[string]json.RawMessage

	if err := json.Unmarshal([]byte(detail), &object); err != nil || object == nil {
		return errors.New("detail is not a JSON object")
	}

	return nil
}

// checkHash reports why hash, a definition hash or the previous one,
// cannot be stored: nil and empty are NULL, and anything else is the 32
// bytes of a SHA-256, as DefinitionHash makes it and each events table's
// CHECK demands. Only its length is ever quoted, never its bytes.
func checkHash(hash []byte) error {
	if len(hash) > 0 && len(hash) != sha256.Size {
		return fmt.Errorf("%d bytes, want %d", len(hash), sha256.Size)
	}

	return nil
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
	Explain    bool // fill SearchPage.Scores
}

// SearchPage is one page of ranked results.
type SearchPage struct {
	Tools []Tool
	// Scores[i] says why Tools[i] ranked where it did. Set only when the
	// query's Explain is true.
	Scores  []Score
	HasMore bool
}

// Score is one result's place in each ranking hybrid search fuses (design
// §7.5). A rank counts from 1 over the user's whole catalog, before the
// connector filter; 0 means the result is not in that ranking, and its
// score is then 0.
type Score struct {
	LexicalRank int
	Lexical     float64 // BM25F
	VectorRank  int
	Cosine      float64
	Fused       float64 // Σ 1/(5 + rank) over both rankings
	// ExactName is set when the query names the tool exactly (design
	// §7.5); such a result ranks ahead of every other, whatever its Fused.
	ExactName bool
}

// SyncOutcome is what one sync of a connector found (GLOSSARY: Sync).
type SyncOutcome struct {
	Connector string
	At        time.Time
	// Error is the sync's failure, already redacted (design §9); empty when
	// the sync succeeded.
	Error string
	// Tools is the connector's complete catalog; ignored when Error is set.
	Tools []Tool
	// Hidden is the tools the connector's tool policy kept out of the
	// catalog; ignored when Error is set.
	Hidden []HiddenTool
}

// SyncRecord is the last recorded sync of a connector.
type SyncRecord struct {
	At    time.Time
	Error string // empty when the sync succeeded
	// Hidden is the tools the last successful sync kept out of the catalog,
	// in the order recorded; nil when there are none.
	Hidden []HiddenTool
}

// HiddenTool is an upstream tool the connector's tool policy hides
// (GLOSSARY: Hidden tool). Class is its tool class (config.ToolClass).
type HiddenTool struct {
	Name  string `json:"name"`
	Class string `json:"class"`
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
	ClientID        string // the client the grant was obtained with, manual or DCR; empty means unknown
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

// CallResult is how a call_tool call ended.
type CallResult string

// Call results.
const (
	// CallOK: the upstream returned a result without isError.
	CallOK CallResult = "ok"
	// CallToolError: the upstream returned a result with isError.
	CallToolError CallResult = "tool_error"
	// CallRejected: the gateway refused the call before calling the
	// upstream (bad name, unknown tool, arguments not matching the schema).
	CallRejected CallResult = "rejected"
	// CallFailed: Wayfindr or the upstream call failed (catalog unreadable,
	// auth, unreachable, timeout, input the client can't be asked for).
	CallFailed CallResult = "failed"
	// CallInputRequired: the upstream asked the user something, and the
	// call returned the question to the client, which answers with another
	// call (GLOSSARY: Elicitation).
	CallInputRequired CallResult = "input_required"
)

// Call is one row of the call log: one call_tool call. It never holds the
// call's arguments or result in the clear, only the error text of one that
// did not end ok (ADR 0014). For a call that capture selected, it holds them
// sealed with the master key (ArgsSealed and ResultSealed), which the
// gateway seals and only the admin API opens. A row also says what the call
// resolved to (ADR 0014, amended): who asked and through which door, which
// definition and class it ran under, which round of which call it was, which
// approval was involved, and keyed fingerprints of the arguments and the
// result, which can't be read back into them. Calls logged before those
// columns have each of them empty or nil.
type Call struct {
	ID     string // a UUID in canonical form: kept from the caller when set, else a UUIDv7 minted by RecordCall
	UserID string
	// Client is the clientInfo name the calling client asserts; empty when
	// unknown.
	Client string
	// TokenName names the client token the call authenticated with:
	// "default" or a scoped token's name, never a token value. Unlike
	// Client, the server checked it. Empty when unknown, as for calls
	// logged before tokens were recorded.
	TokenName string
	// Connector and Tool are as the agent wrote them, even when no such
	// connector or tool exists; empty when the name had no such part.
	Connector string
	Tool      string
	StartedAt time.Time
	// Duration is how long Wayfindr spent on the upstream call, connecting
	// included; nil when the call was never handed to the upstream. A
	// connector that fails at once, as one in needs_auth does, takes ~0.
	Duration *time.Duration
	Result   CallResult
	// ErrorKind and ErrorCase are the gateway's or upstream's Kind and Case
	// of a call that did not end ok; empty otherwise or when unknown.
	ErrorKind string
	ErrorCase string
	// ErrorText is the error text the agent got back from a call that did
	// not end ok: the upstream's text for a tool_error, the gateway's
	// message otherwise. The gateway cleans and clips it (design §7.6);
	// empty for ok and input_required calls, or when unknown.
	ErrorText string
	// ResultBytes is the size of the result the agent got back: the length
	// of its JSON encoding, content and structuredContent included. It is
	// metadata, never the result. Nil when no upstream result came back (a
	// refusal, a failure), for an input_required call, and for calls logged
	// before the column.
	ResultBytes *int64

	// Class is the class of the catalog entry the call resolved to (GLOSSARY:
	// Tool class): "read", "write", or "destructive", as the entry was when
	// the call arrived. Empty when no entry was resolved, and for calls
	// logged before the column.
	Class string
	// DefinitionHash identifies the entry the call was validated against:
	// the 32 bytes DefinitionHash takes of its stored definition, so a row
	// is read against the definition that was current then, not the
	// catalog's now. Nil when no entry was resolved, and for calls logged
	// before the column.
	DefinitionHash []byte
	// Profile is the profile the request named (GLOSSARY: Profile); empty
	// when it named none, and for calls logged before the column.
	Profile string
	// TokenInstance is the instance of the client token the call came with
	// (clienttoken.Client.Instance), such as "nightly@1763000000000": the
	// token's name and, for a scoped token or an OAuth grant, when it was
	// created, so a token created again under a revoked one's name is not
	// read as the old one, which TokenName alone can't tell. Empty when
	// unknown, as when TokenName is, and for calls logged before the column.
	TokenInstance string
	// Door is which entry took the call: "mcp" for a client connection or
	// "admin" for the admin API. The daemon sets it, unlike Client, which
	// any client can assert. Empty for calls logged before the column.
	Door string
	// ArgsBytes is the size of the call's arguments as sent, 0 when it had
	// none: metadata, never the arguments. Nil for calls logged before the
	// column.
	ArgsBytes *int64
	// ArgsFP is the argument fingerprint: 16 bytes of a keyed digest of the
	// canonical arguments, bound to the user, the connector, and the tool.
	// Two rows with the same one sent the same arguments, and the
	// fingerprint can't be read back into them. Nil for calls logged before
	// the column.
	ArgsFP []byte
	// ResultFP is the result fingerprint, over the result's JSON encoding
	// with the same binding. Nil when no result came back (a refusal, a
	// failure), for an input_required call, as ResultBytes is, and for
	// calls logged before the column.
	ResultFP []byte
	// Chain is the id shared by every round of one logical call: the call
	// that asked the client for input (GLOSSARY: Elicitation) and each call
	// that answered it. Empty for calls logged before the column.
	Chain string
	// Round is the call's place in its chain: 1 for a plain call, then 2,
	// 3, and so on for each answer. Nil for calls logged before the column.
	Round *int
	// Approval and ApprovalCreated identify the approval entry involved
	// (ADR 0024): the id of a pending, denied, or expired refusal, or of
	// the approval the call spent (GLOSSARY: Spent), and when that entry
	// was created, RFC 3339 with nanoseconds in UTC, the form `wayfindr
	// approvals` sends back. An id is short and can be given to a later
	// entry, so only the pair identifies one. Both empty when no approval
	// was involved, and for calls logged before the columns.
	Approval        string
	ApprovalCreated string

	// ArgsSealed is the call's arguments as sent, sealed with the master
	// key: the gateway seals them, bound to this row's ID and to "args", and
	// the store holds them as opaque bytes, as it does a credential's token.
	// Only capture sets it, for the classes it selects. A captured call that
	// sent no arguments has a sealed empty value, which is never zero bytes
	// long, so it is told from none. Nil when the call was not captured, and
	// after PruneCallPayloads cleared it. ListCalls never returns it.
	ArgsSealed []byte
	// ResultSealed is the result the agent got back, sealed the same way and
	// bound to this row's ID and to "result". Nil, with Captured set, when
	// the call produced no result to keep (a refusal, an input_required
	// call); nil, with Captured clear, when the call was not captured; and
	// nil after PruneCallPayloads cleared it. ListCalls never returns it.
	ResultSealed []byte
	// ArgsCut says the arguments were cut at capture_max_bytes, so
	// ArgsSealed holds a prefix of them rather than the whole.
	ArgsCut bool
	// ResultCut says the result was cut at capture_max_bytes, so
	// ResultSealed holds a prefix of it.
	ResultCut bool
	// Captured says this row's payloads were sealed. It outlives them: it
	// stays set after PruneCallPayloads clears both, so a row still says it
	// was captured, since deleted. Clear for calls logged before capture and
	// for calls capture did not select.
	Captured bool

	// Repeats is the call's count of matching requests (GLOSSARY: Matching
	// requests): how many dispatched chains, its own among them, share its
	// token instance, connector, tool, and argument fingerprint, over the
	// calls a listing selected. So a call that was dispatched and never
	// repeated reads 1, and one that was not dispatched or lacks one of the
	// keys reads 0, which carries no marker. ListCalls computes it per
	// listing; it is never stored, and no other method sets it.
	Repeats int
}

// ClientToken is a scoped client token (GLOSSARY: Client token): a name
// and the connectors it may use. The token value is never stored, only its
// SHA-256 (clienttoken.Digest).
type ClientToken struct {
	UserID string
	Name   string
	Digest [sha256.Size]byte
	// Connectors are the connectors the token may use; at least one.
	Connectors []string
	// Approval is the approval entries (ADR 0024): calls matching them wait
	// for the owner's approval; nil for none. Set at creation and never
	// changes. The store keeps them as given; the gateway parses them.
	Approval []string
	// Remote is whether the token may reach /mcp through a tunnel (ADR
	// 0021). It is set at creation and never changes.
	Remote    bool
	CreatedAt time.Time
	// LastUsedAt is when the token was last used, as TouchClientTokens
	// recorded it; nil until first use.
	LastUsedAt *time.Time
}

// ErrSpent is returned by RotateOAuthTokens when the refresh token was
// already spent: a reuse, which revokes the grant (ADR 0022).
var ErrSpent = errors.New("already spent")

const (
	// OAuthSpentRetention is how long a spent refresh token is kept, so
	// that presenting it again is seen as a reuse.
	OAuthSpentRetention = 30 * 24 * time.Hour
	// OAuthUnexchangedTTL is how long a grant with no token (approved, its
	// code never exchanged) is kept.
	OAuthUnexchangedTTL = 10 * time.Minute
)

// OAuthGrant is an OAuth grant (GLOSSARY): an allowed client's access,
// approved in the console, to its connectors. Its name is in the name
// space ClientToken names are in.
type OAuthGrant struct {
	UserID string
	Name   string
	// ClientID is the allowed client's CIMD URL.
	ClientID string
	// Resource is <public_url>/mcp when the grant was approved (RFC 8707).
	Resource string
	// Connectors are the connectors the grant may use; at least one.
	Connectors []string
	// Approval is the approval entries (ADR 0024): calls matching them wait
	// for the owner's approval; nil for none. Set at creation and never
	// changes. The store keeps them as given; the gateway parses them.
	Approval  []string
	CreatedAt time.Time
	// LastUsedAt is when its access token was last used, as
	// TouchOAuthGrants recorded it; nil until first use.
	LastUsedAt *time.Time
}

// OAuthTokenKind is what an OAuthToken is.
type OAuthTokenKind string

const (
	// OAuthAccess is a short-lived token that authenticates /mcp requests.
	OAuthAccess OAuthTokenKind = "access"
	// OAuthRefresh is a token that is spent by being exchanged for a new
	// pair.
	OAuthRefresh OAuthTokenKind = "refresh"
)

// OAuthToken is one access or refresh token of a grant. Only its SHA-256
// is stored (clienttoken.Digest).
type OAuthToken struct {
	UserID string
	Digest [sha256.Size]byte
	// Grant is the grant's name.
	Grant     string
	Kind      OAuthTokenKind
	CreatedAt time.Time
	// ExpiresAt is set for an access token, nil for a refresh token.
	ExpiresAt *time.Time
	// UsedAt is when a refresh token was spent; nil until then, and always
	// nil for an access token.
	UsedAt *time.Time
}

// CallFilter selects calls for ListCalls. Every filter that is set applies,
// together with the others.
type CallFilter struct {
	UserID     string
	Connectors []string  // empty = all
	Since      time.Time // zero = no lower bound; otherwise StartedAt >= Since
	ErrorsOnly bool      // only calls whose Result is not CallOK
	// Tokens keeps only calls that authenticated with a client token of one
	// of these names (TokenName); nil keeps all.
	Tokens []string
	// Tools keeps only calls to these tools by qualified name,
	// <connector>.<tool> as the agent wrote it; nil keeps all. A name
	// without a dot matches nothing, since every call's has one.
	Tools []string
	// Classes keeps only calls that resolved to one of these classes
	// (Class: read, write, or destructive); nil keeps all. A call that
	// resolved no catalog entry has no class, so no class keeps it.
	Classes []string
	// Chain keeps only the rounds of the call whose chain is this id
	// (Chain); empty keeps all.
	Chain string
	// Repeats keeps only calls with matching requests: those whose Repeats
	// is two or more.
	Repeats bool
	Limit   int
}
