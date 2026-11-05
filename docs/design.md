# Wayfindr — Technical Design

This is the implementation companion to [prd.md](../prd.md), the
[ADRs](adr/), and the glossary in [GLOSSARY.md](../GLOSSARY.md). The ADRs record
*why* each decision was made. This document records *how* to build it. If the
two disagree, the ADR wins, and this document should be fixed.

## 1. Stack

| Concern           | Choice                                                  | Notes                                                         |
| ----------------- | ------------------------------------------------------- | ------------------------------------------------------------- |
| Language          | Go 1.26                                                 | `modernc.org/sqlite` requires Go 1.26.                        |
| Module            | `github.com/atomicpages/wayfindr`                       | Everything lives under `internal/`, so there is no public Go API. |
| MCP               | `github.com/modelcontextprotocol/go-sdk` v1.8.x         | Server and client. Supports 2024-11-05 through 2026-07-28.    |
| CLI               | `github.com/spf13/cobra`                                |                                                               |
| Config            | `github.com/BurntSushi/toml`                            | Strict: `MetaData.Undecoded()` makes unknown keys an error.   |
| Config watch      | `github.com/fsnotify/fsnotify`                          |                                                               |
| SQLite            | `modernc.org/sqlite`                                    | Pure Go. Pin `modernc.org/libc` to the version it requires.   |
| Postgres          | `github.com/jackc/pgx/v5` and `github.com/pgvector/pgvector-go/pgx` |                                                   |
| OAuth             | `golang.org/x/oauth2` plus go-sdk `oauthex` helpers     | The SDK's `AuthorizationCodeHandler` is not used (§7).        |
| JSON Schema       | `github.com/santhosh-tekuri/jsonschema/v6`              | Remote refs off; formats not asserted.                        |
| Keychain          | `github.com/zalando/go-keyring`                         | No cgo.                                                       |
| Logging           | `github.com/rs/zerolog`                                 |                                                               |
| Terminal input    | `golang.org/x/term`                                     | `wayfindr secret set` reads the value without echo on a TTY.  |
| IDs               | `github.com/google/uuid` (`NewV7`)                      |                                                               |
| Single-flight     | `golang.org/x/sync/singleflight`                        |                                                               |
| LRU               | `github.com/hashicorp/golang-lru/v2`                    | Query-embedding cache.                                        |
| Goroutine leaks   | `go.uber.org/goleak`                                    | Tests only: the daemon integration test (§7.8).               |

## 2. Package map

```
cmd/wayfindr/          main(): calls cli.Execute()
internal/cli/          cobra commands; parse flags, call daemon admin API or setup.Init; no logic
internal/setup/        wayfindr init: default config, master key, store + local user, client token
internal/clienttoken/  client token reader: WAYFINDR_CLIENT_TOKEN over <data>/client-token
internal/config/       types, strict decode, defaults, validation, ${…} templates, Diff
internal/secrets/      master-key sourcing, Sealer (AES-256-GCM)
internal/resolve/      config.Resolver: ${env:…} from the environment, ${secret:…} from sealed store rows
internal/store/        Store interface, row types, migration runner
internal/store/sqlite/ persistence + in-memory search index
internal/store/postgres/ persistence + SQL hybrid search
internal/store/storetest/ shared Store behavior suite that every driver's tests run
internal/store/drivers/ Open(ctx, driver, dsn): the one storage.driver switch, shared by setup and daemon
internal/embed/        OpenAI-compatible /v1/embeddings client
internal/catalog/      Syncer: tool list → entries, embed text, content hash, embedding pass
internal/auth/         Broker: discovery, registration, flows, token source, RoundTripper
internal/upstream/     Manager: connector lifecycle, state machine, transports, Call/ListTools
internal/gateway/      client-facing MCP server: search_tools, call_tool, schema validation
internal/httpd/        listener, routes, Host/Origin/bearer guards (handlers are injected)
internal/admin/        the /admin API: routes, handlers, request/response types, and the Client the CLI calls
internal/daemon/       wiring, config watcher and reload, poll scheduler, shutdown
internal/shim/         wayfindr stdio: stdio MCP server forwarding to /mcp; starts the daemon on demand
internal/service/      wayfindr service install/uninstall: launchd agent or systemd user unit
internal/paths/        XDG-style paths for config, data, token, key file
internal/redact/       URL query/fragment redaction for errors, logs, and stored text (§9)
internal/toolsonly/    MCP receiving middleware: -32601 for prompts/resources/completion (gateway and shim)
internal/newfile/      create-only file writes (O_EXCL, pinned mode, removed on failure)
internal/testutil/     fakeupstream (stdio helper, Streamable, SSE; per protocol version), fakeas, fakekeychain
```

The dependencies point one way: `cli → daemon → {httpd, gateway, upstream,
catalog, auth} → {store, secrets, embed, config}`, plus `daemon → resolve →
{config, store, secrets}`, which keeps those three siblings free of each
other. `init` takes a shorter
path: `cli → setup → {config, paths, secrets, store/drivers, clienttoken}`.
`wayfindr stdio` takes another: `cli → shim → {config, paths, clienttoken, toolsonly}`;
it reaches the daemon only over HTTP, never through an import.
`wayfindr service` takes `cli → service → paths`.
`store/drivers → {store/sqlite, store/postgres, config}` sits above the
drivers, so `store` never imports them; `daemon` opens its store through it
too.
`admin → {upstream, store, config}` sits beside `httpd`: `daemon` builds its
one handler (`admin.New`) from narrow interfaces over the manager and the
store plus a few values and functions, and `httpd` mounts it at `/admin/`.
`cli` imports `admin` for `admin.Client`, so each admin path and JSON body is
written once, in `admin`, for both ends. `admin` seals secrets through a
function `daemon` passes in, so it imports neither `secrets` nor `resolve`.
`redact` and `newfile` are stdlib-only leaves that any package may import.
`toolsonly` imports only the MCP SDK; `gateway` and `shim` both use it, so the
two servers refuse undeclared capabilities the same way without the shim
importing `gateway`.
`clienttoken` and `paths` sit at the bottom, so every reader of the client token
shares one env-over-file rule (§3): `setup` today; `daemon` (for the `httpd`
bearer, which `httpd` receives as a value), and `shim`. No package
imports one above it. Events travel upward through callbacks that `daemon`
wires up, never through imports.

## 3. Paths and identity

| Item         | Path (env override)                                                                 |
| ------------ | ----------------------------------------------------------------------------------- |
| Config       | `$XDG_CONFIG_HOME/wayfindr/wayfindr.toml`, else `~/.config/…` on every OS (`WAYFINDR_CONFIG`) |
| Data dir     | `$XDG_DATA_HOME/wayfindr/`, else `~/.local/share/wayfindr/` (`WAYFINDR_DATA_DIR`)   |
| SQLite DB    | `<data>/wayfindr.db` (default `storage.dsn`)                                        |
| Client token | `<data>/client-token`, mode 0600 (no path override; see below)                      |
| Key file     | `<data>/master.key`, mode 0600; used only when no keychain is available             |

- **User.** `wayfindr init` creates one `users` row with a UUIDv7 id. Local
  mode always uses that row. Team mode (deferred) maps OIDC `(issuer, subject)`
  to user ids in a separate `user_identities` table.
- **Client token.** 32 random bytes, base64url-encoded, prefixed `wf_`. The
  daemon reads it at startup and compares in constant time.
  `WAYFINDR_CLIENT_TOKEN`, when set, holds the token **value** (like
  `WAYFINDR_SECRET_KEY`) and takes precedence over `<data>/client-token`, for
  CI and containers. `init` still writes the file only when it is absent.

## 4. Configuration reference

All durations are Go duration strings (`"2s"`, `"1h"`). Unknown keys are
errors.

```toml
[server]
listen = "127.0.0.1:7777"          # loopback IP literal or "localhost"; anything else is rejected

[storage]
driver = "sqlite"                  # "sqlite" | "postgres"
dsn    = "<data>/wayfindr.db"      # path for sqlite, URL for postgres

[embedding]                        # optional; absent = fuzzy-only search
base_url   = "…/v1"                # required if the table is present
model      = "…"                   # required
dimensions = 1024                  # required
api_key    = "${env:…}"            # optional
timeout    = "2s"                  # query-embedding timeout

[index]
refresh_interval = "1h"            # HTTP connector re-poll period

[connectors.<name>]                # <name>: [a-z0-9][a-z0-9_-]{0,62}, no dots
url       = "https://…"            # exactly one of url | command
command   = "npx"
args      = ["…"]                  # stdio only
env       = { K = "v" }            # stdio only
headers   = { K = "v" }            # HTTP only
transport = "sse"                  # HTTP only; forces legacy SSE
timeout   = "120s"                 # call_tool timeout

[connectors.<name>.auth]           # HTTP only; absent = none
type                   = "oauth"
client_id              = "…"       # presence makes this a "manual" connector
client_secret          = "${secret:…}" # requires client_id
scopes                 = ["…"]
authorization_server   = "https://…"   # skip PRM
authorization_endpoint = "https://…"   # skip AS metadata (both endpoints required)
token_endpoint         = "https://…"
client_metadata_url    = "https://…"   # CIMD
redirect_uri           = "https://…"   # default http://127.0.0.1:7777/oauth/callback
pkce                   = true          # manual connectors only; false requires client_secret
validate_issuer        = true
resource_indicator     = true          # false allowed on manual connectors only
```

**Templates.** `${env:NAME}` and `${secret:name}` may appear in any string value
of `url`, `args`, `env`, `headers`, `api_key`, and `client_secret`. The config
stores the templates unresolved. `upstream` resolves them through a `Resolver`
each time it builds a transport, so `wayfindr secret set` takes effect on the
next connect without a reload. A missing env var or secret puts the connector
in `auth_error`, with the reference named in the reason.

Load checks template syntax but never resolves. Every `${` must open a valid
reference:

| Reference         | Name grammar                |
| ----------------- | --------------------------- |
| `${env:NAME}`     | `[A-Za-z_][A-Za-z0-9_]*`    |
| `${secret:name}`  | `[A-Za-z0-9][A-Za-z0-9_.-]*` |

A `$` not followed by `{` is literal. There is no escape for a literal `${`, so
a shell-style `${HOME}` in `args` is a load error.

**Home directory (`~`).** Load expands a leading `~` in the values that hold
local paths: `storage.dsn` when the driver is `sqlite` (a postgres DSN is a
URL and is never touched), and a stdio connector's `command` and each element
of its `args`. Only `~` alone and `~/…` expand; the rest of the value is kept
as written. `~user/…` is **not** expanded (there is no lookup of other users'
homes) and stays literal, as does a `~` anywhere but the start
(`--dir=~/x`). A value starting with `${` is a template and is left alone;
in `~/${env:SUB}` the `~` expands and the reference stays unresolved.
Expansion runs before validation, so validation sees absolute paths. The home
directory is injected by the caller (`config.Options.HomeDir`, from
`paths.Env`) and is looked up only when a value needs it; if it can't be
resolved, each such value is a validation error at its key.

**Validation** happens at load time. It checks that exactly one of `url` or
`command` is set, that each transport only gets its own fields, and that the
ADR 0007 rules hold (`pkce = false` requires `client_secret`;
`client_secret` requires `client_id`; `resource_indicator = false` requires
`client_id`; `authorization_endpoint` and `token_endpoint` are set together).

**Listen address.** `server.listen` accepts a loopback IP literal or the name
`localhost`; validation never resolves names. A hosts file can map `localhost`
anywhere, so `httpd.Listen` also checks the address it actually bound and
refuses to serve (`httpd.ErrNotLoopback`) unless it is in `127.0.0.0/8` or
`::1`.

`config.Diff(old, new)` produces per-connector `Added`, `Removed`,
`URLChanged`, `Changed`, and `Unchanged` sets, plus `EmbeddingChanged`. It also
lists `RestartRequired` fields (`server.*`, `storage.*`).

## 5. Data model

Every table has a `user_id`. The schema below is the SQLite version. Postgres
uses `uuid`, `bytea`, `timestamptz`, and `vector`. Timestamps are Unix
milliseconds in SQLite. Columns marked *sealed* hold `secrets.Sealer`
ciphertext.

```sql
CREATE TABLE schema_version (version INTEGER NOT NULL);  -- created by the migration runner (§6)

CREATE TABLE users (
  id         TEXT PRIMARY KEY,          -- UUIDv7
  created_at INTEGER NOT NULL
);

CREATE TABLE tools (
  user_id         TEXT NOT NULL REFERENCES users(id),
  connector       TEXT NOT NULL,
  name            TEXT NOT NULL,        -- upstream (unqualified) tool name
  definition      BLOB NOT NULL,        -- mcp.Tool JSON, SDK-normalised (see below)
  content_hash    BLOB NOT NULL,        -- sha256(embed text)
  embedding       BLOB,                 -- little-endian float32[], NULL until embedded
  embedding_model TEXT,                 -- model identity that produced `embedding`
  updated_at      INTEGER NOT NULL,
  PRIMARY KEY (user_id, connector, name)
);

CREATE TABLE connector_sync (
  user_id      TEXT NOT NULL,
  connector    TEXT NOT NULL,
  last_sync_at INTEGER,
  last_error   TEXT,
  PRIMARY KEY (user_id, connector)
);

CREATE TABLE credentials (
  user_id          TEXT NOT NULL,
  connector        TEXT NOT NULL,
  resource         TEXT NOT NULL,       -- canonical MCP URL the tokens are bound to (RFC 8707)
  issuer           TEXT,                -- authorization server issuer
  redirect_uri     TEXT,                -- URI the DCR client was registered with
  dcr_client_id    TEXT,                -- set only when obtained via DCR
  dcr_client       BLOB,                -- sealed: DCR client_secret + registration response
  token            BLOB,                -- sealed: {access, refresh, type, expiry}
  granted_scopes   TEXT,
  requested_scopes TEXT,                -- includes step-up additions
  updated_at       INTEGER NOT NULL,
  PRIMARY KEY (user_id, connector)
);

CREATE TABLE secrets (
  user_id    TEXT NOT NULL,
  name       TEXT NOT NULL,
  value      BLOB NOT NULL,             -- sealed
  updated_at INTEGER NOT NULL,
  PRIMARY KEY (user_id, name)
);

CREATE TABLE oauth_metadata (
  url        TEXT PRIMARY KEY,          -- document URL actually fetched
  kind       TEXT NOT NULL,             -- 'prm' | 'as'
  document   BLOB NOT NULL,
  fetched_at INTEGER NOT NULL
);
```

- **Tool definitions** are stored SDK-normalised: the `*mcp.Tool` the SDK
  decoded, marshalled again, not the upstream's bytes. Fields the SDK doesn't
  model are dropped. `content_hash` is `sha256(embed text)` (§7.4), so it
  doesn't depend on that encoding.
- **Config-provided client secrets** are never copied into `credentials`. They
  are resolved from `${secret:}` each time they're needed.
- **Credentials are kept when a connector is removed** (ADR 0006), by a
  reload and by the startup that drops a removed connector's catalog.
  `wayfindr status` lists credential rows that have no matching connector as
  orphans, until `wayfindr auth revoke <connector>` deletes them.
- **URL changes.** On load and on reload, if the canonical `url` differs from
  `credentials.resource`, the connector goes to `needs_auth`. The stale token is
  never sent to the new URL.
- **Redirect URI changes.** If the effective `redirect_uri` differs from
  `credentials.redirect_uri`, the DCR client is re-registered.
- **Model identity** is `sha256(base_url ‖ model ‖ dimensions)`, hex-encoded.
  Rows whose `embedding_model` differs from the current identity are *pending*.
- **Migrations** are embedded `NNNN_name.sql` files, one directory per driver.
  Each runs in its own transaction, in order, and they are forward-only. If the
  database's `schema_version` is newer than the binary knows, the daemon refuses
  to start, which protects against downgrades.
- **SQLite settings.** WAL, `busy_timeout=5000`, `foreign_keys=ON`. The daemon
  is the only writer (§9).
- **Postgres schema.** `vector` columns carry no dimension, since it varies by
  model. `tools` also has generated `qualified_name`, `title`, and
  `search_text` columns for search (§7.5), computed by SQL functions in the
  migration; a definition `jsonb` cannot parse (a `\u0000` escape) only loses
  its search text. Name ordering uses the `"C"` collation, matching SQLite.
  Search reads four index tables derived from `search_text` (migration
  0004, §7.5): `search_docs`, `search_postings`, `search_vocab`, and
  `search_vocab_grams`. Triggers on `tools` maintain them in the writing
  transaction; the first two cascade from `tools` on delete.
  `tools` has no index beyond its primary key. Migration 0001 created two
  GIN indexes, `tools_search_text` on `search_text` and `tools_name_trgm` on
  `qualified_name` and `title` (`gin_trgm_ops`), for `@@` and `pg_trgm`
  matching, which search never used; they only cost maintenance on every
  catalog write, and migration 0005 drops them. The `pg_trgm` extension that
  0001 creates stays, since other objects in the database may use it.

## 6. Store interface

```go
package store

type Store interface {
    EnsureUser(ctx context.Context) (userID string, err error) // the single local user

    // Catalog
    ReplaceTools(ctx context.Context, userID, connector string, tools []Tool) (changed []string, err error)
    DeleteTools(ctx context.Context, userID, connector string) error
    ToolCounts(ctx context.Context, userID string) (map[string]int, error) // connectors with no tools absent
    GetTool(ctx context.Context, userID, connector, name string) (Tool, error) // ErrNotFound
    PendingEmbeddings(ctx context.Context, userID, modelID string, limit int) ([]Tool, error)
    SetEmbeddings(ctx context.Context, userID, modelID string, vecs []ToolVector) error
    Search(ctx context.Context, q SearchQuery) (SearchPage, error)

    // Sync bookkeeping
    RecordSync(ctx context.Context, userID, connector string, at time.Time, syncErr error) error
    LastSync(ctx context.Context, userID, connector string) (SyncRecord, error) // ErrNotFound
    DeleteSyncRecord(ctx context.Context, userID, connector string) error // missing is not an error

    // Opaque-byte persistence. Sealing happens in callers via secrets.Sealer.
    GetCredential(ctx context.Context, userID, connector string) (Credential, error)
    PutCredential(ctx context.Context, c Credential) error
    DeleteCredential(ctx context.Context, userID, connector string) error
    ListCredentialConnectors(ctx context.Context, userID string) ([]string, error)
    GetSecret(ctx context.Context, userID, name string) ([]byte, error)
    PutSecret(ctx context.Context, userID, name string, sealed []byte) error
    HasSealedData(ctx context.Context) (bool, error) // any user's credential or secret row
    GetMetadata(ctx context.Context, url string) (Metadata, error)
    PutMetadata(ctx context.Context, m Metadata) error

    Close() error
}

type SearchQuery struct {
    UserID     string
    Text       string
    Vector     []float32 // nil → lexical only
    ModelID    string    // only vectors with this identity are compared
    Connectors []string  // empty = all
    Page, Size int
}

type SearchPage struct {
    Tools   []Tool
    HasMore bool
}

type ToolVector struct {
    Connector, Name string
    ContentHash     []byte // hash of the text that was embedded
    Vector          []float32
}

type SyncRecord struct {
    At    time.Time
    Error string // empty when the sync succeeded
}
```

- **`Tool`** holds `Connector`, `Name`, `Definition json.RawMessage`,
  `ContentHash`, `Embedding`, `EmbeddingModel`, and the parsed fields the index
  needs (`Title`, `Description`, `Params`). The parsed fields are not stored:
  `store.NewTool` derives them from the stored definition when a row is read, so
  they always agree with it. The title falls back to `annotations.title`.
- **`ReplaceTools`** makes `tools` the connector's complete catalog in one
  transaction: it upserts every tool, deletes rows not in `tools`, and returns
  the sorted names whose content hash changed. New tools count as changed. A
  changed tool's embedding is cleared, so it becomes pending.
- **`SetEmbeddings`** skips any vector whose `ContentHash` no longer matches the
  row (the tool changed or was removed since `PendingEmbeddings` read it), so a
  stale embedding is never stored.
- **`HasSealedData`** reports whether any credential or secret row exists, that
  is, ciphertext a new master key could not open. `init` checks it before it
  generates a key (§7.1).
- **Migrations.** `store.Migrate(ctx, db, fsys)` is the one runner every driver
  shares; drivers supply only their `NNNN_name.sql` files. The runner owns
  `schema_version`: it creates the table, applies each newer migration in its
  own transaction together with the version update, and returns
  `ErrSchemaTooNew` when the database is past the newest migration.

## 7. Module internals

### 7.1 `secrets`

- **Key sources, in order.** `WAYFINDR_SECRET_KEY` (base64, 32 bytes); then the
  OS keychain (service `wayfindr`, account `master-key`); then `<data>/master.key`
  (mode 0600, with a warning logged when it is used). If none is available, the
  daemon refuses to start with an error naming all three options. `init`
  creates the key in the first writable source among keychain and file. It never
  generates a key when ciphertext already exists, because a new key would make
  that ciphertext unreadable.
- **`Sealer.Seal(plaintext, aad)`** returns
  `0x01 ‖ nonce(12) ‖ AES-256-GCM(ciphertext ‖ tag)`. `Open` rejects any other
  version byte. Callers pass `aad = "wayfindr/v1|<table>|<user_id>|<key…>"`, so
  a ciphertext copied into another row fails to open. A user secret uses
  `resolve.SecretAAD(user_id, name)` = `wayfindr/v1|secrets|<user_id>|<name>`,
  shared by `wayfindr secret set` (seal) and the resolver (open).

### 7.2 `upstream`

```go
type Manager struct{ /* connectors map, per-connector mutex, reaper */ }

func New(opts Options) *Manager
func (m *Manager) Apply(ctx context.Context, set config.Connectors, changes config.Changes) // carry out a Diff
func (m *Manager) ListTools(ctx context.Context, connector string) ([]*mcp.Tool, error) // follows cursors; records ToolsTTL
func (m *Manager) Call(ctx context.Context, connector, tool string, args json.RawMessage) (*mcp.CallToolResult, error)
func (m *Manager) Retry(ctx context.Context, connector string) error // reconnect after a fix; nil = ready
func (m *Manager) SecretChanged(ctx context.Context, name string) []ConnectorStatus // retry the connectors waiting on secret name
func (m *Manager) CredentialChanged(ctx context.Context, connector string) ConnectorStatus // reconnect after a token was stored or deleted
func (m *Manager) Status() []ConnectorStatus // sorted by connector name

type ConnectorStatus struct {
	Connector    string
	State        State
	Reason       string    // technical, for logs: never a secret, header value, or URL query; never shown to a user
	Since        time.Time // when State was entered
	Kind         Kind      // of the *Error that put the connector in State; empty in starting and ready
	Case         Case
	Ref          string    // e.g. "secret:linear" for missing_value
	ProviderCode string
	Link         string    // the error's auth link, else (needs_auth) Options.AuthURL's
	ToolsTTL     time.Duration // the last ListTools' cache hint (ttlMs); 0 = none (§7.8 step 3)
}
func (s ConnectorStatus) Advice() Advice // the one reading of a connector's state

// Options, set by daemon in New:
OnToolsChanged func(connector string) // list_changed notification, every new session
OnStateChanged func(connector string, s State)
AuthTransport  func(c config.Connector, next http.RoundTripper) http.RoundTripper // c: the dialed config
ConnectTimeout time.Duration // zero means 60s
AuthURL        func(connector string) string // the daemon's /auth/<connector>
```

`Apply` carries out the `config.Changes` that `config.Diff` computed between
the previous config and the one whose connectors are `set` (§7.8). It does
not diff on its own: the daemon's reload owns the one current config. The
manager keeps each connector's config only to dial it. `Removed` connectors
are closed; `Added`, `Changed`, and `URLChanged` ones are rebuilt from `set`
(the connection is closed and dialed again), except that a `URLChanged`
connector that `UsesOAuth()` goes to `needs_auth` without connecting, since
its tokens are bound to the old url; `Unchanged` ones are left alone.

**`ConnectorStatus.Advice()`** is the only reading of a connector's state;
`wayfindr status`, `wayfindr secret set`, and `search_tools`' `unavailable`
all render it unchanged, so a user and an agent are told the same thing. A
`ready` connector has none. A connector an error put in its state gets
`Advise` of that error (Kind, Case, Ref, ProviderCode, Link). A state entered
without one reads as the Kind it stands for (`needs_auth` → `needs_auth`,
`auth_error` → `auth_config`, `unreachable` → `unreachable`), and
`starting` has its own wording ("still connecting; try again in a moment").
It never shows `Reason`, which stays in logs. The link comes from the error
that caused the state; the manager fills a `needs_auth` error that has none
from `Options.AuthURL`, which also supplies a `needs_auth` status's link, so
the error `Call` returns and the status carry the same one. `Kind`, `Case`,
and `Ref` also let `SecretChanged` find the connectors waiting on a secret
(see Recovery); they stay daemon-side and are not in the admin JSON.

- **SDK client per connector.** Each connector gets one `mcp.Client` created
  with `ClientOptions{Capabilities: &mcp.ClientCapabilities{}}`, which
  advertises nothing (the default would advertise roots). It registers no
  sampling or elicitation handlers, and sets `MultiRoundTrip.Disabled = true`.
  The SDK negotiates the protocol version.
- **Interactive input.** Wayfindr can't put an upstream's questions to the
  user, so `Call` turns each of these into an `interactive_input` error:
  - *2026-07-28*: a result with `NeedsInput()` (`input_required`).
  - *Earlier versions*: a receiving middleware answers any elicitation or
    sampling request with JSON-RPC code `-32010` (in the range MCP leaves to
    implementations). The decline is detected per call, from that call's own
    error code, or from an `isError` result quoting the decline's message.
    A Go SDK server checks the client's capabilities first and fails the
    call with its own uncoded text ("client does not support elicitation"),
    which `Call` matches; a test pins that text at 2025-06-18 and 2025-11-25.
- **Transports.**
  - *stdio*: our own `stdioTransport` (`exec.Cmd` + `mcp.IOTransport`) with
    resolved `args` and `env`, and `WAYFINDR_*` stripped from the inherited
    environment. The child runs in its own process group (a job object on
    Windows), so close and reap stop launcher grandchildren too: close stdin,
    then terminate the group, then kill it, 5s apart. The child's stderr goes
    to the log at debug level, tagged with the connector name.
  - *Streamable HTTP*: `mcp.StreamableClientTransport{HTTPClient: c}`.
  - *SSE*: `mcp.SSEClientTransport{HTTPClient: c}`.

  `c` wraps `http.DefaultTransport` with, in order: a header injector
  (resolved `headers`), then `Options.AuthTransport`, which the OAuth broker
  plugs into (§7.3). `AuthTransport` gets the config the connector is dialed
  with, `Name` set; since a config change closes the connection and dials
  again, that config is never stale. Templates are resolved on every
  connect, so a changed secret takes effect without a reload.
- **SSE fallback.** Connect with Streamable HTTP first. If the connect fails
  and the first POST got a 4xx other than 401/403, retry with SSE. 401 and 403
  are auth failures, which SSE would meet too. A connector that fell back stays
  on SSE, in memory, until its config changes. `transport = "sse"` skips the
  Streamable attempt.
- **Lifecycle.** `Apply` connects every added or changed connector in
  parallel (spawning stdio children) and returns once each has settled. A
  session that ends, or whose use fails below the protocol, is closed and
  recreated by the next use. A reaper running once a minute closes any stdio
  session idle longer than 10 minutes; the connector stays `ready`, and the
  next use spawns a new child.
- **Sync-on-session.** Every new session, on any transport, fires
  `OnToolsChanged`: `Apply`'s connect, a stdio spawn, a reconnect after the
  session ended or a connect failed, and `Retry`. So does an upstream's
  `list_changed`. A new session may serve different tools than the last,
  and recovery always opens one, so this one hook also re-syncs a connector
  when it recovers. The daemon wires it to `Syncer.Request` (§7.4).
- **Callbacks.** `OnToolsChanged` and `OnStateChanged` run with no manager
  or connector lock held. Events are queued per connector under its lock
  and delivered once the goroutine that caused them (`Apply`, `Retry`,
  `Call`, `ListTools`, or the session's notification handler) has released
  its locks; `Apply` delivers after releasing its own. So a callback may
  call `Status`, `Call`, `ListTools`, `Retry`, and `Apply`, on its own
  connector too. It must not call `Close`: a callback may run on a
  session's goroutine, which closing the session waits for. One
  connector's callbacks run one at a time, in event order; events a
  callback's own calls cause are delivered after it returns. Callbacks
  should return quickly, since `Apply` returns only once its connectors'
  callbacks have.
- **Close.** `Close` stops the reaper and every upstream. `Apply` after
  `Close` does nothing and logs a warning, since no reaper would stop the
  children it spawned.
- **Concurrency.** One mutex per connector guards session creation only.
  `Call` runs concurrently over an established session.
- **Timeouts.** The connector's `timeout` (default 120s) is a context
  deadline over the whole `Call` or `ListTools`, connecting included. Each
  connect (spawn or dial, plus `initialize`) also has a 60s connect timeout
  and runs on a context detached from the caller's, since the SDK ties
  long-lived streams (the SSE GET) to it; the caller's context, or the
  connect timeout, cancels it only while the connect is in progress. A
  connect given up before the upstream answered (timeout or caller gone)
  marks the connector `unreachable`, never leaving it in `starting`. The
  connector timeout is applied with `context.WithTimeoutCause` and a private
  cause, which is how it is told apart from the caller's own deadline.
- **Errors.** Every failure of `Call` and `ListTools` is an
  `*Error{Connector, Kind, Case, Link, Ref, ProviderCode, Err}` (the
  seam-error convention, CODING_STANDARDS: Seam errors), narrowed with
  `AsError`. `Error()` reads `connector <c>: <kind>[ (<case>)][: <cause>]`
  with URLs redacted; user-facing wording comes only from the co-located
  `Advise(*Error) Advice{Summary, Action, Link}`, which covers every Kind
  and Case. Kinds and their Cases:
  - `unknown_connector`: no such connector, or removed mid-use.
  - `needs_auth` (state `needs_auth`; `Link` is the daemon's
    `/auth/<connector>`): `no_credential`, `url_changed`,
    `credential_unreadable`, `refresh_failed`, `token_revoked`,
    `provider_error`, `token_rejected`, `step_up`, `registration_expired`.
  - `auth_config` (state `auth_error`): `client_rejected`,
    `issuer_mismatch`, `no_registration`, `registration_rejected`,
    `unresolved_value`, `invalid_url`, `no_authorization_server`,
    `no_metadata`, `invalid_template` (a malformed `${…}`), and
    `secret_unreadable` (a `${secret:…}` whose stored value can't be
    decrypted, likely after a master key change; `Ref` names it, and
    `Advise` says to store it again with `wayfindr secret set <name>`).
  - `missing_value` (state `auth_error`; `Ref` is e.g. `secret:linear`):
    `secret`, `env`.
  - `interactive_input`, `timeout`, `canceled`, `rejected` (the upstream
    answered with a JSON-RPC error, such as an unknown tool): no Cases.
  - `unreachable` (state `unreachable`): `connect_refused`,
    `connect_timeout`, `connect_canceled`, `spawn_failed`, `auth_server`,
    `provider_unavailable`, `auth_internal`.

  Auth errors are matched by behaviour (`NeedsAuth()`, `AuthConfig()`,
  `AuthCase()`, found through net/http's `*url.Error`), and each of auth's
  `AuthCase()` values is translated into the Case above of the same name,
  except auth's `transport`, `malformed_response`, and `unexpected_status`
  (→ `auth_server`) and `store` and `not_replayable` (→ `auth_internal`).
  An unknown value gives no Case.

  A resolver failure arrives as a `*config.ResolveError`, which names the
  reference. Wrapping `config.ErrNotFound` it is `missing_value`; wrapping
  `secrets.ErrOpen` or `secrets.ErrUnknownVersion` (the sealed secret
  exists but won't open) it is `auth_config`/`secret_unreadable`, matched
  on those sentinels directly, since `upstream` sits above `secrets` (§2).
  Any other resolver failure (store I/O) is `unreachable`, and retried.

  **One verdict.** Every connect and every use ends in one pure
  `judge(outcome) verdict`. The outcome is the phase (connect or use), the
  error, whether this call's input request was declined, and how the
  context ended; the verdict is the state event (or none), the redacted
  reason, whether to close the session, and the `*Error`. The first rule
  that matches decides:
  1. success → synced;
  2. `needs_auth`;
  3. `auth_config`;
  4. `missing_value`;
  5. `interactive_input` → synced (the upstream answered);
  6. `timeout`, or else `canceled`, in the use phase only → state untouched;
  7. `rejected`, in the use phase only → synced;
  8. `unreachable` → transport error. A connect given up on (connector
     timeout, connect timeout, or caller gone) lands here, so it never
     leaves the connector in `starting`, and so does a JSON-RPC error
     during `initialize`.

  Rules 2–4 and 8 close the session, since the failure is below the
  protocol; 5–7 leave it open. The Manager only applies the verdict: under
  the connector's lock it checks for removal (→ `unknown_connector`, state
  untouched), closes the session if it is still the one the use ran over,
  and applies the event. A failed connect is always recorded, even when the
  caller gave up. The gateway renders the errors through `Advise` (§7.6).
- **Recovery.** Each connector keeps an *epoch*, which goes up each time it
  enters `needs_auth` or `auth_error` (from itself included), and each
  session records the epoch it was opened in. A success (a synced verdict)
  over a session opened in the current epoch, so after the connector
  entered that state, means the user fixed the problem and the upstream
  accepted it: the Manager applies `authorized` and then `synced`, so the
  connector goes through `starting` to `ready`. A success over an older
  session (one still finishing a call it sent before the revoke) is stale,
  and the state machine refuses it. The comparison is made where the
  verdict is applied, from the session's lease; `judge` stays pure. Since
  `needs_auth` and `auth_error` close the session, the next use connects a
  new one, so the first call after the user authorizes recovers the
  connector on its own. `Retry(ctx, connector)` does it at once: from
  `needs_auth`, `auth_error`, or `unreachable` it drops the session, fires
  `authorized` (→ `starting`), connects, waits for the connect to settle (at
  most the connect timeout), and returns the connect's `*Error`, or nil
  once `ready`. It returns nil for a `ready` connector without touching it,
  waits out a connect in progress in `starting`, and returns
  `unknown_connector` for a name it doesn't know. The session it opens
  fires `OnToolsChanged`, as every new session does, so the catalog
  re-syncs on recovery.
  The manager, which owns `Kind` and `Case`, also decides who a change
  affects, so callers name the change, not the connectors:
  - `SecretChanged(ctx, name)` retries, in parallel, every connector whose
    last error is `missing_value` or `secret_unreadable` on `Ref`
    `secret:<name>`, and returns their statuses, sorted, once each connect
    has settled (none when nothing waited). `${env:…}` references are not
    covered: the daemon's environment is fixed. `PUT /admin/secrets/{name}`
    calls it (§7.7).
  - `CredentialChanged(ctx, connector)` follows a change of the connector's
    OAuth credential, in either direction, by one rule: in any state it drops
    the session and connects at once (through `starting` from `needs_auth`,
    `auth_error`, or `unreachable`, as `Retry`), so the broker's transport
    reads the credential as it now is. A new token makes the connector
    `ready`; a deleted credential puts it in `needs_auth` (`no_credential`)
    now, not on its next use. Nothing in `upstream` is revoke-specific. It
    returns the settled status; a connector the manager doesn't know (a
    credential whose connector left the config) gets a status with no
    `State` and `Kind` `unknown_connector`. The daemon calls it from the
    broker's `OnCredentialChanged` (§7.3, §7.8).
- **Redaction.** Error text, state reasons, close and protocol errors, and
  each stdio stderr line pass through `internal/redact`, which masks the
  userinfo, query, and fragment of every URL (§9).

**State machine** (states from [GLOSSARY.md](../GLOSSARY.md)):

```
          Apply(add/changed)
                │
                ▼
           ┌─────────┐ sync ok  ┌───────┐
           │starting ├─────────►│ ready │◄──────────────┐
           └──┬───┬──┘          └─┬───┬─┘               │
   auth needed│   │transport err  │   │ transport err   │ sync/call ok
              │   ▼               │   ▼                 │
              │ ┌───────────┐     │ ┌───────────┐       │
              │ │unreachable│◄────┼─┤unreachable├───────┘
              │ └───────────┘     │ └───────────┘
              ▼                   │ refresh failed / 403 step-up / url changed
        ┌──────────┐◄─────────────┘
        │needs_auth├──── authorized (Retry, or a success on a new session) → starting
        └──────────┘
        ┌──────────┐
        │auth_error│◄── config can't work (no PKCE, no client_id/DCR, issuer, missing ${…})
        └──────────┘──── config changed, or authorized (Retry, or a success on a new session) → starting
```

`unreachable` also leaves on `authorized` (Retry) → `starting`. In
`needs_auth` and `auth_error`, a success over a session opened before the
connector entered the state is stale and ignored (see Recovery above).

Idle shutdown of a stdio process doesn't change the connector's state; it stays
`ready`. Removing a connector deletes it from the manager entirely.

### 7.3 `auth`

```go
type Broker struct{ /* store, sealer, http client, flows map, singleflight.Group */ }

func (b *Broker) Transport(c config.Connector, base http.RoundTripper) http.RoundTripper
func (b *Broker) StartFlow(ctx context.Context, c config.Connector) (Flow, error) // Flow{ID, Connector, AuthorizeURL, ExpiresAt}
func (b *Broker) WaitFlow(ctx context.Context, id string) (FlowResult, bool)     // until done/failed/expired/ctx; false: unknown id
func (b *Broker) HandleCallback(w http.ResponseWriter, r *http.Request)
func NewPages(b *Broker, lookup func(string) (config.Connector, bool)) *Pages   // Confirm (GET /auth/{c}), Start (POST)
func (b *Broker) Revoke(ctx context.Context, connector string) (bool, error) // cancel flows, delete the row; false: none
func (b *Broker) CancelFlows(connector string)                                // daemon: url changed, or removed
func (b *Broker) TokenExpiry(ctx context.Context, connector string) (time.Time, error) // status; zero: none or unknown

OnCredentialChanged func(connector string) // BrokerOptions; daemon → Manager.CredentialChanged → sync
```

- **`OnCredentialChanged`** is called after a connector's credential
  changed, other than by a refresh (which renews the same grant): a token
  from a new grant was stored, or the credential was deleted. Every token
  from a new grant is stored through the broker's `storeGrant`, which calls
  it; the flow's completion (`HandleCallback`, wayfindr-421) stores the
  exchanged code's token there, and `Revoke` (wayfindr-141) calls it once
  the credential row is deleted. It runs on the goroutine that changed the
  credential (the browser's callback request, for the flow), so the daemon
  hands it to `Manager.CredentialChanged` in the background (§7.8).
- **Row lock.** Every write of a credentials row is a read-modify-write
  under one lock (`credentialRows` in `auth`): a refresh's token, a
  step-up's `requested_scopes`, a forgotten DCR client, the Registrar's new
  DCR client (the broker shares the lock with the Registrars it runs, so a
  registration never writes back a row it read before a refresh;
  wayfindr-zgp.10), and a revoke's delete. Cancelling flows takes it too.
- **`Revoke`** cancels the connector's pending flows and deletes its whole
  credentials row, both under the row lock, then calls
  `OnCredentialChanged`, so a configured connector settles in `needs_auth`
  (`no_credential`) through the one recovery path. The DCR client goes
  with the token: the user asked Wayfindr to forget the connector's
  authorization, a row left with only a client would still be listed as
  orphaned, and the next flow registers a new client. Nothing is sent to
  the authorization server (no RFC 7009 revocation in v1). It reports
  false, and fires nothing, when there was no row. The connector need not
  be configured, so an orphaned credential is revoked the same way.
- **Cancelled flows.** `Revoke`, and the daemon's `CancelFlows` on a
  reload that removes a connector or changes its `url`, end the
  connector's pending flows as failed (`flow_cancelled`). The callback
  stores its token only if its flow is still pending, checked under the
  row lock, so a late callback stores nothing: a token is either stored
  before the revoke (which deletes it) or never. Its page shows the
  cancellation's advice.
- **`TokenExpiry`** opens only the token column and returns only its
  `expiry` (zero when there is no token, no `expires_in` was sent, or the
  token can't be opened). The status calls it; no token leaves the broker.

- **Config.** The broker keeps no copy of the connector config and has no
  lookup into one. `Transport` is the manager's `AuthTransport` and gets the
  config the connector is dialed with (§7.2); a config change redials, so a
  new or edited OAuth connector's first connect is already authorized, with
  nothing to update in the broker first. `Transport` returns `base` itself
  for a connector that doesn't `UsesOAuth()` (no auth table, or an API key
  in `headers`).
- **Discovery** is ADR 0007 step for step, with config overrides taken first.
  `oauthex.ParseWWWAuthenticate` and `oauthex.GetProtectedResourceMetadata` are
  reused. Authorization-server metadata is fetched by our own code, so that the
  `validate_issuer` opt-out can be applied. Documents are cached in
  `oauth_metadata`. A cached document is used until an auth failure, then
  fetched again once.
- **Registration order** is: config `client_id`, then CIMD (only with
  `client_metadata_url` and the AS advertising support), then the stored DCR
  client if its `redirect_uri` still matches, then a new DCR registration via
  `oauthex.RegisterClient`, then `auth_error`.
- **Flows.** `StartFlow` takes the connector's current config from its
  caller (the daemon looks it up in the running config; the broker still
  keeps no copy). It sends one unauthenticated GET to the connector's URL
  and keeps a 401's `WWW-Authenticate` as the challenge, then runs
  discovery with every document fetched again (a flow is the user's
  answer to an auth failure). PKCE follows ADR 0007: a connector without
  `client_id` needs `code_challenge_methods_supported` to list `S256`, or
  `StartFlow` fails with `pkce_unsupported` (checked before registering,
  so no DCR client is made for a flow that cannot run); a manual connector
  uses S256 unless `pkce = false`, and even then if its `client_secret`
  resolved empty. The client comes from the Registrar, single-flight per
  connector (concurrent flows share one DCR registration). The effective
  redirect URI (`redirect_uri`, else `http://<listen>/oauth/callback`) is
  the one DCR registers and the authorize and token requests send. Scopes
  are the challenge's `scope`, else PRM `scopes_supported`, else config,
  plus the `requested_scopes` a step-up added. It adds `resource` unless
  that is disabled. `state` is 32 random bytes, and the flow is held in
  memory, indexed by the state's SHA-256, for a 10-minute TTL on the
  broker's clock; an ended or expired flow stays readable by `WaitFlow`
  for another TTL, and is dropped on the next `StartFlow` after that.
- **`HandleCallback`** looks up `state` and consumes it so it can only be used
  once (a replay gets a 400 page); a flow past its TTL ends as expired
  (`flow_expired`). It checks `iss` against the metadata's issuer (RFC
  9207), and requires it when the metadata advertises
  `authorization_response_iss_parameter_supported`, unless `validate_issuer
  = false`, which logs the skip; a failure is `issuer_mismatch` and the
  code is not exchanged. An `error` parameter ends the flow as
  `authorization_denied` with the provider code. It then exchanges the
  code through `postToken` (grant `authorization_code`, with `code`,
  `redirect_uri`, `code_verifier`, and `resource`), so the client
  authentication, the bounded read, and the Inspector chain are the
  refresh's; a stored or new DCR client the token endpoint rejects is
  forgotten as on refresh (`registration_expired`). It seals and stores
  the token through `storeGrant` (which fires `OnCredentialChanged`), bound
  to the resource, with the granted scope (the requested one when the
  response has none), completes the flow, and renders a "You can close
  this tab" page. Every page is `html/template`, with `frame-ancestors
  'none'`, `X-Frame-Options: DENY`, `Referrer-Policy: no-referrer` (the
  callback URL holds the code), and `Cache-Control: no-store`.
- **`Pages`** serve `/auth/{connector}` (§7.7). `Confirm` renders the
  "Continue" form with a single-use nonce (32 random bytes, bound to the
  connector, expiring with the flow TTL, at most 1024 unspent). `Start`
  spends the nonce, calls `StartFlow`, and answers 302 to the authorize
  URL, or a page with the error's advice. An unknown or non-OAuth
  connector is a 404 page.
- **`Transport` RoundTripper:**
  1. Read the token (cached in memory, falling back to the store). If it is
     missing, return a needs-auth error (`no_credential`) without sending
     the request.
  2. If `expiry - 60s < now`, refresh through `singleflight` keyed by
     `user_id|connector`. Waiters share the winner's result. The new token is
     sealed and stored before anyone is released.
  3. Send the request with `Authorization: Bearer`.
  4. On a **401**: force one refresh (single-flight), replay the request once
     using `req.GetBody`, and if the second response is also 401, return a
     needs-auth error (`token_rejected`).
  5. On a **403 with `error="insufficient_scope"`**: merge the scopes from
     `WWW-Authenticate` into `requested_scopes` and return a needs-auth
     error (`step_up`).
  6. Every token response goes through the per-provider inspectors
     (GLOSSARY: Inspector) first. A rejected grant (`invalid_grant` and its
     aliases) or an unknown provider code needs auth; a rejected client
     (`invalid_client` and its aliases) is a config error when it is the
     config `client_id`, but when it is a stored DCR client the client is
     cleared from the credentials row and the connector needs auth
     (`registration_expired`), so the next auth flow registers anew; a known
     transient code (`temporarily_unavailable`, `server_error`,
     `service_unavailable`, `rate_limited`, `ratelimited`) is
     `unreachable` and retried, not re-authorized. The upstream's
     own network errors are returned unchanged, which the manager treats as
     `unreachable`.
- **Errors** follow the seam-error convention (CODING_STANDARDS: Errors).
  Every error `auth` returns is an `*Error{Kind, Case, Connector, Link,
  ProviderCode, Detail, Err}`, narrowed with `AsError`; `Advise` turns one
  into `Advice{Summary, Action, Link}`. Each `Case` belongs to one `Kind`:
  - `needs_auth`: `no_credential`, `url_changed`, `credential_unreadable`,
    `refresh_failed`, `token_revoked`, `provider_error`, `token_rejected`,
    `step_up`, `registration_expired`, `authorization_denied`,
    `flow_expired`, `flow_cancelled` (the last three end an auth flow
    only). `Link` is
    `http://<listen>/auth/<connector>`, the page that starts the auth flow.
  - `config` (auth_error): `client_rejected`, `issuer_mismatch`, `pkce_unsupported`,
    `no_registration`, `registration_rejected`, `unresolved_value`,
    `invalid_url`, `no_authorization_server`, `no_metadata`.
  - `unreachable`: `transport` (the authorization server could not be
    reached), `provider_unavailable` (it answered a known transient code).
  - `malformed`: `malformed_response`, `unexpected_status`.
  - `internal`: `store`, `not_replayable`.

  `ProviderCode` is the sanitised code the authorization server sent. The
  caller's own cancellation and the upstream's transport errors are not
  auth errors and pass through unchanged. Because `upstream` may not import
  `auth` (§2), it matches by behaviour, through `errors.As`, which also sees
  through net/http's `*url.Error`: every auth error has `AuthCase() string`
  (the Case) and `AuthConfig() bool` (true for `config`), and only
  `needs_auth` errors have `NeedsAuth() (link string, stepUp bool)`.
- **Logging** records the connector, issuer, grant type, and outcome. Tokens,
  codes, verifiers, and secrets are never logged.

### 7.4 `catalog`

```go
type Syncer struct{ /* manager, store, embedder (nil-able) */ }
func (s *Syncer) Sync(ctx context.Context, connector string) error
func (s *Syncer) Request(ctx context.Context, connector string) // Sync in the background
func (s *Syncer) Remove(ctx context.Context, connector string) error
func (s *Syncer) EmbedPending(ctx context.Context) error
func (s *Syncer) Close(ctx context.Context) error
```

The Syncer owns the catalog's lifecycle. For syncing, the daemon wires two
things to it: `OnToolsChanged → Syncer.Request` (§7.2), which syncs a
connector on every new session and every `list_changed` (add, reconnect,
`Retry`, and recovery alike, on any transport), and, on a reload that
removes a connector, `Syncer.Remove` after `Manager.Apply` has dropped it.
The daemon's poll (§7.8 step 3) calls `Sync` for each HTTP connector it
polls. Shutdown order is `Syncer.Close(ctx)`, `Manager.Close`, then the
store: the SDK's `ClientSession.Close` is graceful and waits for the
requests in flight on the session, so a sync still listing tools would
hold the manager's close until the connector timeout; `Syncer.Close`
cancels it first, and a `Request` after it does nothing.

- **`Sync`** calls `ListTools`, builds `store.Tool` values, and calls
  `ReplaceTools` and then `RecordSync`. It then starts an embedding pass in the
  background, so a slow or failing provider never slows or fails a sync. At
  most one sync runs per connector at a time: a call that arrives
  while one is running is coalesced into a single rerun. A sync that fails
  with upstream's `unknown_connector` (the connector was removed) records
  nothing. `catalog` may not import `upstream`, so it matches by behaviour:
  upstream's `*Error` has `UpstreamKind() string`, which `catalog` finds
  with `errors.As` through a one-method local interface.
- **`Remove`** is a fence. It bumps the connector's generation, then, holding
  the Syncer's write slot, deletes its tools (`DeleteTools`) and its last
  sync (`DeleteSyncRecord`); its credential stays. Each sync run
  carries the generation current when it was last requested, and checks it
  in the same write slot before `ReplaceTools` and `RecordSync`; a run from
  an older generation discards its result and its `Sync` callers get
  `ErrRemoved`. So a sync in flight or queued when `Remove` is called
  writes neither tools nor a sync record after it: no ghost tools. `Remove`
  abandons such a run rather than waiting for its fetch, and waits only for
  a write already in progress. The embedding pass needs no fence:
  `SetEmbeddings` skips a vector whose row no longer has the content hash it
  read, and a deleted row matches nothing. Re-adding the connector later
  syncs it on its first new session, in the new generation. The daemon
  calls `Remove` after `Manager.Apply`, so no new session can request a
  sync between the two; a sync that runs anyway fails `unknown_connector`.
- **Embed text** is built deterministically:
  `"<connector>.<name>\n<title>\n<description>\n"`, then one
  `"<param>: <param description>"` line per top-level `inputSchema.properties`
  key, in sorted order. `content_hash` is the sha256 of that text.
- **`EmbedPending`** embeds rows whose `embedding_model` differs from the
  current model identity, in batches of 64. If a batch fails, it logs the
  failure and stops. The rows stay pending and remain lexically searchable, and
  the next sync retries them. One pass runs at a time; extra requests coalesce
  into one rerun, and `Close` cancels a running pass. The daemon calls
  `RequestEmbed` at startup and `SetEmbedder` on `EmbeddingChanged`, so
  changing the model re-embeds everything without blocking search. With no
  embedder configured, passes are no-ops.

### 7.5 Search algorithm

- **Tokenizer.** Lowercase the text. Split on non-alphanumerics, then on
  camelCase and digit boundaries. Drop tokens shorter than 2 characters.
  `createIssue`, `create_issue`, and `create-issue` all become
  `[create, issue]`.
- **Plural folding.** Each token of at least 4 characters is folded to a
  singular by the first matching suffix rule below. When folding changes an
  indexed token, the index keeps the token and adds the folded form after it,
  so `list_issues` becomes `[list, issues, issue]`. A singular query then
  matches a tool that only uses the plural.

  | Ending | Rule | Example |
  | --- | --- | --- |
  | `ies` (5+ characters) | replace with `y` | `queries` → `query` |
  | `ies` (4 characters) | unchanged | `ties`, `lies` |
  | `sses` | drop `es` | `classes` → `class` |
  | `xes`, `ches`, `shes` | drop `es` | `indexes` → `index`, `branches` → `branch` |
  | `ss`, `us`, `is` | unchanged | `class`, `status`, `analysis` |
  | `s` | drop `s` | `invoices` → `invoice` |

  The rules are not a stemmer. They also fold third-person verbs (`shows` →
  `show`), and they miss some plurals (`statuses` → `statuse`,
  `caches` → `cach`).
- **Query words.** Queries are split and folded by the same rules, but each
  query word carries a total weight of 1. A word that folding changes splits
  that weight 0.5 / 0.5 between its surface and folded forms when the
  vocabulary has both, and gives all of it to whichever form is present
  otherwise. So a plural query word counts once, not twice, yet an exact
  plural (`workflow runs`, `thread replies`) still outranks a tool that only
  has the singular. Dropping the surface form from queries entirely was
  tried and lost three golden expectations that rely on it.
- **Lexical score (SQLite, in memory).** A BM25F variant (k1 = 1.2, b = 0.75)
  with field weights: qualified name 3.0, title 2.0, parameter names 1.5,
  description 1.0, parameter descriptions 0.5. Typo tolerance: a query word
  (at least 4 characters) with no exact match for its surface or folded form
  is expanded, from both forms, to vocabulary tokens whose trigram Jaccard
  similarity is at least 0.4. Those matches are weighted by their similarity.
  Trigrams cover every vocabulary token, surface plurals included, so `serie`
  still finds `series` even though `series` folds to `sery`. A match on a
  surface plural is scored as its folded form: a tool that has a plural also
  has its folded form, so scoring both would count the tool twice. A tool is a
  lexical candidate when its score is greater than 0.
- **Connector filter.** Collection statistics (document frequency, idf, and
  average field lengths) always come from the user's whole catalog. The
  `connectors` filter only skips results, so a filtered ranking equals the
  unfiltered ranking restricted to those connectors. With a query vector, the
  filter applies after fusion: both lists, and so both sets of ranks, come
  from the whole catalog.
- **Vector score.** Cosine similarity between the query vector and every tool
  vector with the query's model identity (`SearchQuery.ModelID`, the identity
  that embedded the query). The top 50 with a cosine above 0 are vector
  candidates, ordered by cosine, ties by qualified name. A tool vector of
  another length is skipped. Without a query vector there are no vector
  candidates.
- **Fusion.** Reciprocal-rank fusion (RRF):
  `score = Σ 1 / (60 + rank)` over the two lists, ranks counting from 1; a
  tool in only one list gets only that term. Ties are broken by qualified
  name, ascending. A lexical-only search fuses one list, which keeps its
  order. A query with no lexical candidates returns the vector candidates
  alone. Pagination is an offset into the fused list, and
  `has_more = total > page × size`.
- **Postgres.** Search is one CTE query. Lexical scoring is the same BM25F
  as SQLite's, computed in SQL over the lexemes of the generated
  `search_text tsvector` (weight A qualified name, B title, C parameter
  names, D description and parameter descriptions). Each lexeme also counts
  as its folded form (`fold_plural`, migration 0002), the query words are
  split by the same `search_words` and weighted by the same rules, and typo
  expansion computes the same trigram Jaccard similarity against the
  catalog's vocabulary, in SQL over `token_trigrams` (migration 0003).
  The statistics come from a search index (migration 0004) that triggers on
  `tools` keep in the writing transaction: `search_postings` (each tool's
  tokens, folded forms included, with their per-field counts),
  `search_docs` (each tool's field lengths), `search_vocab` (each token's
  document frequency and trigram count), and `search_vocab_grams` (each
  vocabulary token's trigrams). A query reads the postings of its terms,
  the vocabulary rows of its words, the trigram rows of a misspelt word's
  trigrams, and one aggregate over `search_docs` for the document count and
  average lengths. Counts are stored as integers and cast to `float8`
  before any arithmetic, so the scores are exactly those of the earlier
  query, which derived everything from every tool's `search_text` per
  search. Writes to one user's catalog (`ReplaceTools`, `DeleteTools`) take
  a per-user advisory lock before any row lock: they share vocabulary rows,
  which concurrent writers would otherwise lock in different orders and
  deadlock on. Catalog writes are a sync per connector, so the
  serialisation costs little; other users' writes do not wait.
  `ts_rank` was tried first and rejected: it has no idf and no length
  normalization, and on the golden fixture it reached a mean top-5 overlap
  with SQLite of 0.65 and lost five expected results. Vector candidates are
  `embedding <=> $v` over rows with the query's model identity and vector
  length, distance below 1 (cosine above 0), ordered with `LIMIT 50`. Both
  lists are ranked with `row_number()` (ties by qualified name in the `"C"`
  collation) and fused in SQL; the connector filter, `OFFSET`, and a
  `LIMIT` of one row past the page (for `has_more`) come last. Scores are
  summed in a fixed order, so tools with identical text tie exactly and
  pages are stable. There is no HNSW index: column dimensions vary by
  model, and an exact scan is fine at this scale. The two
  drivers can still differ in the lower places: the tsvector has one field
  (D) for the description and the parameter descriptions, scored at the
  description's weight 1.0 with one length; and `search_words` does not
  split letter/digit or acronym boundaries. Parity is tested as top-5
  overlap, not identical order (§10); on the golden fixture every query
  overlaps by at least 4 of 5 except three named near-ties at 3 of 5, and
  Postgres meets every golden expectation, first places included.
- **Postgres search latency.** The budget is a p95 under 50 ms for a
  lexical search of a 5,000-tool catalog: search is one step of an agent
  turn whose model call takes hundreds of milliseconds, and 50 ms keeps it
  well under the ~100 ms at which a pause becomes noticeable. A query
  embedding round trip, when hybrid, comes on top and is cached (below).
  `BenchmarkSearchAt5k` (`make bench-postgres`) measures it: 25 copies of
  the golden fixture under distinct connector names, each description
  padded with pseudo-words (about 5,000 tools and 7,000 vocabulary tokens),
  cycling through the golden queries on the `pgvector/pgvector:0.8.1-pg17`
  container. On an Apple M5 Pro, the earlier query, which unnested every
  tool's `search_text` per search, took p50 285 ms and p95 371 ms; the
  search index (migration 0004) brings that to p50 6–8 ms and p95 22–27 ms.
  The slowest queries are natural-language ones whose stop words (`a`,
  `the`, `to`) are in almost every tool, so they score almost every
  posting; their cost, and so p95, grows about linearly with the catalog
  (p95 12 ms at 2,400 tools), which puts the budget's limit near 10,000
  tools. Past that, dropping terms with a very high document frequency
  (their idf is near 0) before scoring is the next step, at the cost of
  exact parity with SQLite.
- **Postgres edge cases.** Two differences only a hand-made definition or a
  pathological one reaches. JSON keys are case-sensitive in Postgres's
  generated columns (`->>'title'`, `->>'description'`), while `store.NewTool`
  uses Go's `encoding/json`, which matches keys case-insensitively: a
  definition with `"Description"` is indexed by SQLite but has no description
  in Postgres. The Syncer stores `mcp.Tool` re-encoded by Go, with lowercase
  keys, so synced catalogs never hit this. And a tsvector keeps at most 256
  positions per lexeme and clamps positions above 16,383, merging
  duplicates, so in a very long definition a word's count can fall short of
  SQLite's; BM25 saturation (k1 = 1.2) makes that negligible for ranking.
- **Unicode and the database locale.** Both drivers classify and lowercase
  letters by Unicode rules, so é, ü, ñ, and CJK are word characters on
  either. SQLite's tokenizer is Go (`unicode.IsLetter`, `IsDigit`,
  `IsUpper`). In Postgres, regex classes, `lower()`, and `pg_trgm` follow the
  database's `LC_CTYPE`, and a `C` ctype treats every non-ASCII letter as
  punctuation and never lowercases it. So `search_words` pins the ICU root
  collation (`COLLATE "und-x-icu"`) for its regexes and lowercasing, and typo
  expansion counts trigrams with `token_trigrams` instead of `pg_trgm`
  (migration 0003, which also recomputes stored `search_text`). The default
  tsvector parser already treats non-ASCII characters as letters under a `C`
  ctype, and it only sees lowercase alphanumeric words separated by spaces.
  Search therefore works on any `LC_CTYPE`, `C` included. The database must
  be `UTF8` (tool definitions are UTF-8 JSON) and the server must be built
  with ICU, as the pgvector images and most distributions are; otherwise
  `postgres.Open` refuses it with `ErrUnsupportedDatabase` and says which
  requirement failed. The shared store suite (`internal/store/storetest`)
  runs every case on a default-locale database and on a `UTF8` database with
  `LOCALE 'C'`.
- **Query embeddings** go through an LRU cache of 256 entries keyed by
  `(model identity, query)`, with the `embedding.timeout` deadline. On timeout
  or error, that query runs lexical-only, and a debug log records why.
  Failures are not cached, so the next search of the query tries again. The
  gateway owns the cache (§7.6); the store only receives the vector and its
  model identity.

### 7.6 `gateway`

- **Server.** One `mcp.Server` with exactly two tools, served by one
  `mcp.NewStreamableHTTPHandler(..., &StreamableHTTPOptions{Stateless: true})`.
  That handler serves 2025-06-18, 2025-11-25, and 2026-07-28 clients (ADR 0003,
  R1).
- **Request body limit.** `MaxRequestBodyBytes` is set explicitly to 4 MiB
  (`maxRequestBody`); a larger body is 413 "request body exceeds 4194304
  bytes" at every protocol version. The largest legitimate body is a
  `call_tool` whose arguments carry a document or a file for the upstream,
  so the cap is generous; it still bounds what one request makes the daemon
  buffer. 4 MiB is the SDK's default today; setting it keeps an SDK upgrade
  from changing it unnoticed.
- **Capabilities.** The server declares only `tools`, without `listChanged`,
  and no `logging` (§7.7). Receiving middleware (`toolsonly.Middleware`,
  shared with the shim) answers every request of a
  capability it doesn't declare (`prompts/*`, `resources/*`, `completion/*`)
  with JSON-RPC -32601 "method not found", as a server that never
  implemented them would; the SDK would otherwise serve empty prompt and
  resource lists. `initialize`, `ping`, `server/discover`,
  `subscriptions/listen`, and `tools/*` are served as usual.
  `logging/setLevel` is left to the SDK: a no-op before 2026-07-28, a
  removed method (-32601) from 2026-07-28.
- **`search_tools`** validates `size` (1 to 10, default 5), `page` (at least 1),
  and that every name in `connectors` is configured. If an embedder is
  configured (`Options.Embedder`, with `Options.EmbedTimeout` from
  `embedding.timeout`), it embeds the query through the cache of §7.5 and
  passes the vector and the embedder's model identity in the `SearchQuery`;
  otherwise, or when embedding fails, the search is lexical-only. Then it calls
  `Store.Search`. The daemon calls `Gateway.SetEmbedder` on
  `EmbeddingChanged`, as it does `Syncer.SetEmbedder`. The response is the PRD shape: each tool's `Definition` with
  `name` rewritten to the qualified name, plus `unavailable` taken from
  `Manager.Status()` (every state except `ready`, limited to `connectors` when
  given). Each `unavailable` entry adds `summary`, `action`, and `link` (when
  there is one) to the PRD's `{connector, status}`: the status's
  `ConnectorStatus.Advice()` (§7.2), the same advice `wayfindr status`
  shows. The gateway has no wording of its own for a state.
- **`call_tool`:**
  1. Split `name` at the first `.`. Connector names may not contain dots, so
     this is unambiguous.
  2. `GetTool`; if it's missing, return an "unknown tool" error that suggests
     `search_tools`.
  3. Compile the schema once per definition and cache it, keyed by the SHA-256
     of the full definition bytes (the content hash covers only names and
     descriptions, so it misses schema-only changes). Validation runs
     with `santhosh-tekuri/jsonschema/v6`: every `$ref` outside the schema
     (remote, relative, or `file:`) fails to load and `format` is an
     annotation only. If the schema fails to compile, log a warning once per
     definition and forward without validating.
  4. Call `Manager.Call` and return the upstream result unchanged.
- **Error rendering.** Every gateway-side failure is
  `CallToolResult{IsError: true, Content: [text]}`, never a JSON-RPC error.
  The gateway's own failures are `gateway.*Error{Kind, Case}` with
  `gateway.Advise`; `Manager.Call` failures render `upstream.Advise` of the
  `*upstream.Error`. The text is the advice: summary, `To fix: <action>`, and
  `Link: <url>` (the `needs_auth` link the error carries: its cause's, or
  the manager's `Options.AuthURL`).
  A failure that is neither is logged and rendered as a generic internal
  error.

### 7.7 `httpd`

| Route                          | Guard                                   | Purpose                                     |
| ------------------------------ | --------------------------------------- | ------------------------------------------- |
| `GET /healthz`                 | loopback Host                           | Liveness, used by the shim. Returns the version. |
| `POST/GET/DELETE /mcp`         | loopback Host, Origin, bearer           | Gateway handler.                            |
| `GET /auth/{connector}`        | loopback Host                           | Confirmation page with a "Continue" form.   |
| `POST /auth/{connector}`       | loopback Host, same-origin `Origin`, form nonce | Starts the flow; 302 to the authorize URL. |
| `GET /oauth/callback`          | any Host                                | `Broker.HandleCallback`.                    |
| `POST /admin/auth/{connector}` | loopback Host, bearer                   | `StartFlow` → `{flow_id, authorize_url}`.   |
| `GET /admin/auth/flows/{id}`   | loopback Host, bearer                   | Long-poll (`?wait=30s`) until the flow finishes. |
| `DELETE /admin/credentials/{connector}` | loopback Host, bearer          | Revoke.                                     |
| `PUT /admin/secrets/{name}`    | loopback Host, bearer                   | Seal and store a secret.                    |
| `GET /admin/status`            | loopback Host, bearer                   | Connector states, orphaned credentials, config error. |

- **Loopback Host** means a `Host` of `127.0.0.1`, `localhost`, or `[::1]` with
  the configured port. Any other `Host` is accepted only on `/oauth/callback`
  and gets 404 everywhere else (ADR 0007).
- **Origin.** Requests with an `Origin` header that isn't loopback get 403.
  Requests without `Origin` (CLI tools) are allowed.
- **Timeouts.** Set only `ReadHeaderTimeout` (10s) on the `http.Server`. No
  `WriteTimeout` or `IdleTimeout`: 2026-07-28 clients such as Claude Code hold a
  long-lived `subscriptions/listen` POST stream open on `/mcp`, and those
  timeouts would cut it (spike `wayfindr-91t`). Upstream call deadlines come
  from the connector `timeout` through the request context.
- **Gateway capabilities.** Declare them explicitly: `tools` without
  `listChanged`, and no `logging`. By default the SDK advertises both, and a
  stateless handler can't deliver either.
- **Why `/auth/{connector}` asks for confirmation.** A plain GET that started a
  flow would let any web page push the user into an unexpected consent screen.
  The confirmation page and its same-origin POST prevent that.
- **The admin API** lives in `internal/admin`, not here. `admin.New(Options)`
  returns one `http.Handler` that routes every `/admin/*` path on its own
  stdlib `http.ServeMux` (method and path patterns, `r.PathValue`; an unknown
  path is 404 and a wrong method 405), and `httpd` mounts it once at
  `/admin/` behind loopback Host, Origin, and bearer (`httpd.Handlers.Admin`).
  `admin.Options` holds the dependencies, built once by `daemon`: the
  manager (`Status`, `SecretChanged`), the store, a seal function, the config view
  (configured names and the last reload error), the user ID, and the
  logger. Request bodies are read with a size cap and a
  strict decode (unknown fields and trailing data are 400). The `/admin/*`
  rows above are `admin`'s routes; the browser auth routes (`/auth/{c}`,
  `/oauth/callback`) are not admin routes and stay separate `httpd.Handlers`
  fields with their own guards (form nonce, state).
- **`admin.Client`** (`admin.NewClient(baseURL, token, httpClient)`) has one
  method per endpoint (`Status`, `PutSecret`, `StartAuth`, `WaitAuth`,
  `Revoke`). An endpoint is one route in
  `admin.New`, its handler, and its Client method, tested by a round trip of
  the real Client against the real handler; a new dependency also touches
  `daemon`'s wiring. A non-2xx response becomes an error with the method,
  path, status, and the daemon's message; a transport error is wrapped, so
  the caller can tell a failed dial.
- **`GET /admin/status`** returns `admin.Status`, the JSON contract
  `wayfindr status --json` prints unchanged:

  ```json
  {"connectors": [{"name": "linear", "state": "needs_auth", "since": "…Z",
                   "advice": {"summary": "…", "action": "…", "link": "http://127.0.0.1:7777/auth/linear"},
                   "tools": 0, "last_sync": {"at": "…Z", "error": "…"},
                   "token_expires_at": "…Z"}],
   "orphaned_credentials": ["old"],
   "config_error": "…"}
  ```

  Each connector is an `admin.Connector`, the one row type every admin
  response that reports a connector uses (`retried` below, and M4's auth
  and revoke results). Connectors come from `Manager.Status`, sorted by
  name; `advice` is `ConnectorStatus.Advice()` (§7.2), absent once the
  connector is `ready`. Upstream's vocabulary (`kind`, `case`, `ref`) and
  the technical `reason` are not in the JSON: a user reads `advice`, and
  the daemon log has the rest. `tools` is `Store.ToolCounts`, `last_sync` is
  `Store.LastSync` (absent before the first). `token_expires_at` is the
  stored token's expiry, from `admin.Options.Credentials.TokenExpiry`
  (the broker's `TokenExpiry`); absent when there is no token or no
  expiry. It is the only thing the status reads of a token. `orphaned_credentials` are the credential rows whose
  connector the running config no longer names. `config_error` is the last
  failed reload's error, cleared by the next good one. Times are UTC. Empty
  and unknown fields are omitted; the two lists are always arrays.
- **`PUT /admin/secrets/{name}`** takes `admin.SecretValue`,
  `{"value": "…"}`, and answers `admin.SecretSet`:

  ```json
  {"name": "linear-token",
   "retried": [{"name": "linear", "state": "ready", "since": "…Z", "tools": 12},
               {"name": "jira", "state": "needs_auth", "since": "…Z", "tools": 0,
                "advice": {"summary": "…", "action": "…", "link": "…"}}]}
  ```

  `name` must match the `${secret:name}` grammar (§4) and the value must not
  be empty (400); the body is capped at 64 KiB (413). The handler seals the
  value with `resolve.SecretAAD(user_id, name)` and `Store.PutSecret`s it,
  then calls `Manager.SecretChanged(name)` (§7.2), which retries the
  connectors waiting on the secret (`missing_value` or `secret_unreadable`
  on `secret:<name>`) and returns once each connect has settled; admin
  doesn't read `Kind` or `Ref` itself. `retried` holds those connectors'
  `admin.Connector` rows in their new state, sorted, exactly as
  `/admin/status` shows them (`advice` absent once ready); it is always an
  array. Once `PutSecret` succeeded the set has succeeded: the answer is
  200 with the name even when a row's store reads (`tools`, `last_sync`)
  fail, which are logged and left out of the row. A connector that already
  resolved an older value keeps its session and picks the new value up on
  its next connect (§4). Neither the value nor the body is ever logged
  (§9).

- **`POST /admin/auth/{connector}`** answers `admin.AuthFlow`,
  `{"flow_id", "connector", "authorize_url", "expires_at"}`. admin reaches
  the broker through `admin.Options.Flows`, a narrow interface the daemon
  adapts the broker to (admin may not import auth): it looks the connector
  up in the running config. A flow that cannot start is an
  `*admin.FlowError` answered with its status and its advice as text: 404
  for an unknown connector, 400 for one without OAuth, 409 for an auth
  `needs_auth` or `config` error, 502 when the authorization server is
  unreachable or malformed, 500 for an internal one.
- **`GET /admin/auth/flows/{id}?wait=30s`** long-polls (no wait by
  default, at most 60s) and answers `admin.AuthFlowStatus`,
  `{"flow_id", "connector", "state", "advice", "result"}`. `state` is
  `pending`, `done`, `failed`, or `expired`; `advice` explains a failed or
  expired flow; `result` is the connector's `admin.Connector` row once
  done. A flow reads `done` only once the reconnect its token started has
  settled (§7.8), so `result` is the connector after it, with its tools;
  until then it reads `pending`. An unknown id is 404.
- **`DELETE /admin/credentials/{connector}`** revokes through
  `admin.Options.Credentials`, which the daemon adapts the broker to
  (`Broker.Revoke`). It answers `admin.Revoked`, `{"connector", "result"}`,
  once the recovery the revoke started has settled: `result` is the
  connector's row, in `needs_auth`, and absent for an orphaned credential,
  whose connector the config no longer names. A connector with no
  credential is 404 with a message that says so.

### 7.8 `daemon`

1. **Startup.** `daemon.New` loads the config and binds the listener; if the
   port is taken, it exits with "daemon already running?". Binding comes
   before the store, so a second daemon never runs migrations against the
   store a running one writes (§9). It then opens the store and runs
   migrations, calls `EnsureUser`, loads the master key (`secrets.Load`, which
   never creates one), and reads the client token. It builds the broker,
   manager, syncer (with no embedder yet), and gateway, the auth links naming
   the bound address. `Daemon.Serve` first drops the catalog of every
   connector that has tools in the store (`ToolCounts`) but is not in the
   config, with `syncer.Remove`: one removed while the daemon was stopped,
   which a diff from no config never reports as `Removed`. This runs before
   serving, so no request finds its tools; its credentials stay, and the
   status lists them as orphaned. `Serve` then starts the HTTP server and
   applies the config as a reload from no config (`config.Diff(nil, cfg)`),
   which adds
   every connector (they connect in parallel; each new session requests a
   sync) and, when `[embedding]` is present, sets the embedder, which starts
   the embedding pass. The config watcher is set up just before that apply,
   so an edit made while it connects is queued and reloaded right after it;
   the poll (step 3) starts after it.
2. **Reload.** fsnotify watches the config *directory*, not the file:
   editors save by writing a temp file and renaming it over the config, which
   replaces the inode, and a directory watch survives that. Events on other
   files and mode-only changes are ignored; any other event on the config's
   name restarts a 250ms debounce timer, so a save's burst of events makes one
   reload. The reload `config.Load`s the file with `Daemon.LoadOptions()`. An
   invalid config (or a deleted file) is logged and recorded as the status
   `config_error`, and the last good config keeps running; the next valid
   save applies and clears it. The watcher stops, waiting for a reload it is
   running, before shutdown begins. The daemon's reload owns the one current
   `*config.Config` and calls `config.Diff` once per valid config; every
   consumer acts on that one `Changes` (the manager and the broker keep no
   copy to diff against). Roughly: `ch := config.Diff(d.cfg, next)`;
   `manager.Apply` with just `ch.Removed`; `syncer.Remove` each removed
   connector; `manager.Apply` with the rest of `ch`; `syncer.SetEmbedder` if
   `ch.EmbeddingChanged`; the poll's schedule (step 3); `d.cfg = next`.
   Removals go first so a removed
   connector's tools leave search before `Apply` waits for the other
   connectors to connect, and `syncer.Remove` ignores shutdown's cancel, so
   the catalog of a removed connector never outlives it.
   This is `Daemon.Reload(ctx, next)`; the watcher loads with
   `Daemon.LoadOptions()`, the same options as startup.
   - `Removed`: `Manager.Apply` stops the connector, then `Syncer.Remove`
     drops its catalog and fences off any sync of it in flight (§7.4).
     Credentials are kept.
   - `URLChanged`: `needs_auth` if the connector `UsesOAuth()`; otherwise
     reconnect and sync.
   - `Changed`: reconnect and sync.
   - `EmbeddingChanged`: swap the embedder and run `EmbedPending`.
   - `RestartRequired`: log a warning.
3. **Polling.** Every HTTP connector (Streamable or SSE) in `ready` or
   `unreachable` is synced (`Syncer.Sync`) each `refresh_interval`, with ±10%
   jitter. Stdio connectors are skipped: a new child is a new session, which
   syncs. So are connectors in `starting`, `needs_auth`, and `auth_error`:
   recovery opens a new session, which syncs, and a poll would only repeat
   the failed connect. The state is read when the poll is due, from
   `Manager.Status`, not when it was scheduled. Polling an `unreachable`
   connector is its retry: `ListTools` reconnects first.
   - **Owner.** The poll lives in `daemon` (`poll.go`), as §2 says: it needs
     the config (which connectors are HTTP, the interval), the manager's
     states, and the syncer, and only `daemon` sees all three; `catalog` may
     not import `upstream` or own the config. It reaches them through
     functions `daemon` passes in (`Manager.Status`, `Syncer.Sync`).
   - **Schedule.** Each connector has its own due time. A reload that adds,
     changes, or turns a connector into an HTTP one makes it due one
     interval later, since its connect has just synced it; a changed
     `refresh_interval` re-times every connector from the reload; removed
     connectors, and ones turned stdio, leave the schedule; the rest keep
     theirs. After a poll, the next is due one interval after it finished.
     Due connectors are synced in parallel, and the next timer is armed
     once they all return.
   - **Clock and jitter.** `daemon.Options.Clock` (`Now`, `NewTimer`) and
     `Options.Jitter` (a draw in [0, 1), default `math/rand/v2.Float64`) are
     injected, so tests step through polls deterministically. Unhinted, the
     interval is `refresh_interval` × (0.9 + 0.2·draw).
   - **Cache hints (go-sdk v1.8.0).** The client-side `mcp.ListToolsResult`
     embeds `mcp.Cacheable`, whose exported `TTLMs` and `CacheScope` carry
     a page's `ttlMs` and `cacheScope`; the SDK decodes them at every
     protocol version (a v1.8 server sends them on 2025 responses too,
     `ttlMs: 0` by default). The `ClientSession.Tools` iterator yields only
     the tools and drops them, so `Manager.ListTools` pages with
     `ClientSession.ListTools` itself and records the smallest page's
     `ttlMs` as `ConnectorStatus.ToolsTTL` (0, absent, or negative: no
     hint; cleared when the connector is reconfigured). `cacheScope` is
     ignored: Wayfindr is the only client of each upstream session. At
     2026-07-28 the SDK also keeps a per-session TTL cache, so a
     `ListTools` within the hint is answered from it without a request.
     A hint, when there is one, replaces `refresh_interval` for that
     connector, bounded to [1 minute, 24 hours]. The floor keeps a tiny or
     mistaken hint from turning the poll into a busy loop against the
     upstream and the store; the ceiling checks a connector that claims a
     long freshness at least daily, so a wrong hint can't leave its catalog
     stale for long. The jitter then only lengthens it, by up to 20%
     (hint × (1 + 0.2·draw)): a poll before the hint runs out would be
     served from the SDK's cache. A hint takes effect from the poll that
     read it: the schedule a reload sets uses `refresh_interval`, since the
     connect's sync runs after it.
4. **Shutdown.** On SIGINT or SIGTERM (`daemon.Run`; `Serve` on its context
   ending), stop accepting connections and drain in-flight requests for up to
   10s; requests still running then, such as a long-lived stream, have their
   contexts cancelled. The reconnects that credential changes started
   (the broker's `OnCredentialChanged`, which the daemon runs in the
   background so the callback request never waits on a connect) are
   cancelled then too, and waited for. The poll stops before all of this,
   with the config watcher: its context is cancelled and it waits for the
   `Sync` calls it made, which return at once (the syncs carry on in the
   syncer). Then `Syncer.Close` (up to 10s for running syncs; it cancels
   them), then close every upstream (`Manager.Close`, which kills stdio
   children; it must come after, since the SDK's session close waits for
   requests in flight, such as a sync's `tools/list`), then the store. No
   goroutine the daemon started outlives `Serve`.

5. **Credential changes.** The broker's `OnCredentialChanged` starts a
   recovery in the background: `Manager.CredentialChanged`, then, when the
   connector is ready, `Syncer.Sync`, so its tools are in the catalog. The
   daemon records each connector's latest recovery; the auth flow's
   long-poll (§7.7) waits for the one its token started and reports the
   connector's status from it. That is the only path from a new credential
   to the connector's state. A revoke (§7.7) is a credential change too: its
   answer waits for the recovery it started, as the flow's long-poll does.
6. **Flows of changed connectors.** A reload calls `Broker.CancelFlows`
   for every removed connector and every connector whose `url` changed,
   before `Apply`, so a late callback stores no token for a connector that
   is gone, or bound to its old url (§7.3).

### 7.9 CLI

| Command                            | Talks to           | Notes                                                        |
| ---------------------------------- | ------------------ | ------------------------------------------------------------ |
| `wayfindr init`                    | local files        | Idempotent and never overwrites. Prints the harness config snippets. |
| `wayfindr serve`                   | —                  | Runs the daemon. `--log-file` appends the JSON log to a file (0600) instead of stderr; the service units use it. |
| `wayfindr stdio`                   | daemon             | Shim (below).                                                |
| `wayfindr auth <c>`                | admin API          | Prints and opens the URL (`open`, `xdg-open`, or `rundll32`; http(s) only; the opener is `Host.OpenURL` in tests), then long-polls (`?wait=30s`) until the flow ends or 90s past its expiry. Prints "Authorized `<c>`." and "`<c>` is ready (N tools)." or the connector's advice; a failed or expired flow prints its advice and exits non-zero. |
| `wayfindr auth revoke <c>`         | admin API          | `DELETE /admin/credentials/<c>`. Prints "Revoked the credential of `<c>`." and the connector as `renderConnector` writes it (needs auth), or "…, which is no longer configured." for an orphan. No credential exits non-zero with the daemon's message. |
| `wayfindr secret set <name>`       | admin API          | Reads the value from stdin: on a TTY, prompts on stderr without echo; piped, drops one trailing newline. Refuses an empty value, a bad name, or a value whose request body (`admin.SecretBodySize`: the `{"value":"…"}` wrapper and JSON escaping included) would be over `admin.MaxSecretBody` before calling the daemon. Prints, per connector that was waiting on it, "is ready." or its advice. |
| `wayfindr status`                  | admin API          | Table output, or `admin.Status` as JSON with `--json` (§7.7). |
| `wayfindr service install/uninstall` | launchd / systemd | User-level units only (below).                               |
| `wayfindr version`                 | —                  |                                                              |

**Shim.** `wayfindr stdio` checks `/healthz`. If the daemon isn't running, it
spawns a detached `wayfindr serve` (`Setsid` on Unix, `DETACHED_PROCESS` on
Windows) and polls for 5s. It then runs an SDK `mcp.Server` over
`StdioTransport` that forwards `tools/list` and `tools/call` to an SDK
`mcp.Client` connected to `/mcp` with the bearer token. Each hop negotiates its
own protocol version, so the shim never parses raw JSON-RPC.

- **Startup.** The shim reads the client token (`clienttoken.Read`) and the
  config (for `server.listen`) before anything else, so a missing `init` fails
  at once. It connects before it serves: a daemon that won't start fails the
  shim on stderr, not on the first call.
- **Spawn.** `os.Executable() serve`, inheriting the environment (so
  `WAYFINDR_*` overrides reach the daemon), stdin from the null device, and
  stdout and stderr appended to `<data>/wayfindr.log` (0600); the shim's own
  stdout carries only MCP, and its logs go to stderr. Unix: `Setsid`. Windows:
  `DETACHED_PROCESS | CREATE_NEW_PROCESS_GROUP`. The shim reaps the child if it
  exits while the shim runs.
- **Races.** Two shims that both find no daemon both spawn one. The daemon
  binds before it opens the store (§7.8), so one wins the port and the other
  exits with "daemon already running?" without touching the store. The shim
  ignores its child's exit and only polls `/healthz`; both shims then reach
  the winner.
- **Forwarding.** Results, `isError` ones included, pass through unchanged, and
  a JSON-RPC error the daemon answers with is passed on as one. A request that
  never reaches the daemon (the SDK marks it `ErrRejected`) or a broken session
  becomes an `isError` result suggesting `wayfindr status` (for `tools/list`,
  which has no `isError`, a JSON-RPC error with that advice). The session is then
  dropped, and the next request reconnects, starting the daemon again if it
  is gone.
- **Capabilities.** The shim declares only `tools`, as the gateway does, and
  runs the same `toolsonly.Middleware` (§7.6): every `prompts/*`,
  `resources/*`, and `completion/*` request is -32601 at every protocol
  version, answered locally without a round trip to the daemon.

**Service.** `internal/service` writes a user-level unit that runs
`<binary> serve --log-file <data>/wayfindr.log`, where `<binary>` is
`os.Executable()` with symlinks resolved. The launchctl or systemctl runner
is injected, so tests assert the commands and never run them.

- **macOS.** A launchd agent with label `dev.wayfindr.daemon`, at
  `~/Library/LaunchAgents/dev.wayfindr.daemon.plist` (0644): `RunAtLoad`,
  `KeepAlive` `{SuccessfulExit: false}` (restart on failure only), and
  `StandardOutPath`/`StandardErrorPath` on the log file, which catches a
  daemon that fails before it opens `--log-file`. Install runs `launchctl
  print gui/<uid>/dev.wayfindr.daemon` and, if that succeeds (the agent is
  loaded), `launchctl bootout gui/<uid>/dev.wayfindr.daemon`; then `launchctl
  enable gui/<uid>/dev.wayfindr.daemon` (clears an earlier `launchctl
  disable`) and `launchctl bootstrap gui/<uid> <plist>`. Uninstall runs the
  same `print` and `bootout`, then deletes the plist.
- **Linux.** `$XDG_CONFIG_HOME/systemd/user/wayfindr.service`, else
  `~/.config/systemd/user/…`, with `Restart=on-failure`, `RestartSec=5`, and
  `WantedBy=default.target`; stdout and stderr stay with the journal.
  Install runs `systemctl --user daemon-reload`, `enable wayfindr.service`,
  and `restart wayfindr.service` (`enable --now` would leave a running
  daemon on the old unit). Uninstall runs `systemctl --user disable --now
  wayfindr.service`, deletes the unit, and runs `daemon-reload`.
- **Other OSes** fail with "not supported on <GOOS>".
- **Idempotent.** Install always rewrites the unit and reloads it. Uninstall
  with no unit file runs nothing and says so.
- **Environment.** launchd and systemd start the daemon with their own
  environment, so the unit sets `PATH` (for stdio connectors' commands),
  `WAYFINDR_CONFIG`, `WAYFINDR_DATA_DIR`, `XDG_CONFIG_HOME`, and
  `XDG_DATA_HOME` from the installer's shell when they are set, so the
  daemon resolves the same paths (§3). `WAYFINDR_SECRET_KEY` and
  `WAYFINDR_CLIENT_TOKEN` hold secrets and are never written to a unit (§9);
  if they are set, install warns that the service won't see them, and the
  daemon uses the keychain or `master.key` and `client-token`. Variables the
  config reads through `${env:…}` don't reach the service either.
- **Log file.** Install creates the data directory (0700) and the log file
  (0600) if missing, so launchd appends to a 0600 file instead of creating a
  0644 one. An existing log is kept.

**Admin client.** Every command that talks to the admin API calls an
`admin.Client` method (§7.7) and never builds a path or a body.
`internal/cli/adminclient.go` only locates the daemon: `findDaemon(ctx, host)`
reads `server.listen` with `config.ListenAddress` and the bearer with
`clienttoken.Read`, and builds the `admin.Client`. A failed dial means the
daemon isn't running: `explain` turns it into an error wrapping
`errDaemonNotRunning` that suggests `wayfindr serve` or `wayfindr service
install`, and the command exits non-zero. A non-2xx response is the Client's
error, with the status and the daemon's message.

**Status table.** One row per connector (name, state, tool count, last sync
in UTC, and the token expiry once some connector has one), then, for each
connector neither starting nor ready or whose last sync failed, the
connector as `renderConnector` writes it, then the failed sync; then the
orphaned credentials and the config error.

**`renderConnector`** is the one way the CLI writes a connector's state: the
advice's summary after the name, then its action and link indented, or
"`<name>` is ready." with no advice. `status`, `secret set`, `auth`, and
`auth revoke` use it, all over the same `admin.Connector` row.

## 8. Key sequences

**`call_tool` with an expiring OAuth token**

```
Client ─call_tool(linear.create_issue)─► gateway ─GetTool/validate─► Manager.Call
  Manager ─session.CallTool─► SDK transport ─RoundTrip─► Broker.Transport
    expiry-60s < now → singleflight refresh → seal+PutCredential → set Bearer
  ─► upstream ─200─► CallToolResult unchanged ─► Client
  (401 → forced refresh + one replay; 403 insufficient_scope → needs_auth step-up)
```

**First-time OAuth**

```
wayfindr auth slack ─POST /admin/auth/slack─► Broker.StartFlow
  probe 401 challenge → discover (PRM → AS metadata → legacy) → register (client_id | CIMD | DCR) → state+PKCE
◄─ {flow_id, authorize_url}; CLI opens browser, long-polls /admin/auth/flows/{id}
Browser → AS consent → 302 http://127.0.0.1:7777/oauth/callback?code&state[&iss]
  HandleCallback: consume state, check iss, exchange code (+verifier, resource), seal+store
  OnCredentialChanged → (daemon, in the background) Manager.CredentialChanged → Syncer.Sync → state ready
◄─ long-poll returns done with slack's row; CLI prints "Authorized slack." "slack is ready (42 tools)."
```

## 9. Security checklist

- Credentials never cross the client boundary. Search results and errors carry
  definitions and links only.
- Constant-time comparison of the bearer token. Loopback-only bind, enforced at
  validation. Host and Origin guards as in §7.7.
- OAuth: `state` is single-use with a TTL. PKCE S256. Issuer checks (RFC 8414 /
  RFC 9207), opt-out only per connector and logged on every use. Resource
  indicators. No token is ever sent to a URL other than the `resource` it was
  bound to.
- Sealed storage with row-bound AAD. Key-file fallback is mode 0600 and warned.
  The daemon refuses to generate a key over existing ciphertext.
- Upstream schemas cannot trigger fetches (no remote `$ref`).
- Log redaction: header values, tokens, codes, secret values, and URL query
  strings are never logged.
- Single writer: only the daemon writes the store. `init` runs before any daemon
  exists. `init` refuses to run while a daemon is listening.

## 10. Testing

- **Unit:** config (every PRD example, every validation rule), secrets (tamper,
  AAD swap, wrong version byte), tokenizer and scoring, `config.Diff`, the state
  machine transitions.
- **Fakes** (`internal/testutil`):
  - `fakeupstream`: an SDK server that can speak 2025-06-18, 2025-11-25, or
    2026-07-28, over a stdio helper binary (`go test` re-execs itself), an
    `httptest` Streamable server, and an `httptest` legacy SSE server. The
    transport × version matrix is stdio and Streamable at all three versions,
    and SSE at 2025-06-18 and 2025-11-25 only: 2026-07-28 defines no HTTP+SSE
    transport. Switches:
    send `list_changed`, request elicitation, return `input_required`, slow
    responses, 4xx on Streamable.
  - `fakeas`: PRM and AS metadata at configurable well-known paths, DCR,
    authorize and token endpoints. Quirk switches: no metadata, no PKCE
    advertised, issuer mismatch, rotating refresh tokens, early revocation
    (`invalid_grant`), `insufficient_scope`.
- **Integration:** a full daemon on a random port per test, using SQLite in a
  temp dir.
- **Race:** `go test -race ./...`. A dedicated test sends 50 concurrent calls
  against a token 30s from expiry, with rotating refresh tokens. It asserts
  exactly one refresh and zero failed calls.
- **Search quality:** a golden fixture of about 200 real tool definitions plus
  queries with expected top-5 results, including typo, synonym, and
  natural-language cases. The fixture, its loader, and the generator of its
  real-embedding vectors files live in `internal/store/golden`, which belongs
  to no driver. SQLite must meet every expectation.
- **Store suite** (`internal/store/storetest`): every driver runs one
  behaviour suite at the `Store` seam, search included wherever it has one
  worked answer (pagination, `has_more`, fusion, ties, the connector filter
  after fusion, model identity, vector length, plural folding, typos,
  non-ASCII letters). Postgres runs it on a default-locale and on a
  `C`-ctype database. `storetest.Drivers` lists the driver configurations.
  A driver's own tests keep only what is internal to it, such as SQLite's
  index consistency, tokenizer table, and pragmas.
- **Search parity** (`internal/store/parity`): only cross-driver
  comparison. On the golden fixture, Postgres's lexical top five must overlap
  SQLite's by at least 0.8 on average and 0.6 on every query, and must
  contain every name a query expects. With a golden vectors file, the same
  floors apply to hybrid search.
- **Conformance:** `npx @modelcontextprotocol/conformance@0.2.0-alpha.12` in
  server mode against `/mcp`, for each supported version (`make conformance`).
  Client-mode conformance is deferred.
- **Harness compatibility:** a manual checklist for Claude Code, Codex, and
  Cursor, over HTTP and over the shim. It runs before each release.
- **Make targets:** `make build test race lint conformance check`, where
  `check` runs everything except `conformance`. `make test-postgres` runs the
  store suite (`internal/store/storetest`), the search parity suite, and the
  `init` tests against a throwaway
  `pgvector/pgvector` container; without `WAYFINDR_TEST_PG_DSN` the Postgres
  tests skip, so `check` needs no Docker. CI runs `check` plus
  `conformance` once a remote exists.

## 11. Milestones

These are tracked as beads epics (`bd list --type epic`). Each one ends in a
working, tested state.

| #  | Epic                        | Exit criteria                                                          |
| -- | --------------------------- | ---------------------------------------------------------------------- |
| M0 | Foundations                 | `wayfindr init` works; config, secrets, and SQLite store are tested.   |
| M1 | Upstreams without OAuth     | Manager connects to stdio and Streamable fakes at all three versions, and SSE fakes at both 2025 versions; `Call` works. |
| M2 | Catalog and lexical search  | Sync fills the store; golden lexical search passes.                    |
| M3 | Gateway (first usable)      | A harness uses API-key and no-auth connectors through the daemon or shim. |
| M4 | OAuth                       | All `fakeas` quirk scenarios pass; real Linear (DCR) and Slack (manual) work. |
| M5 | Embeddings                  | Hybrid golden search beats lexical-only; model change re-embeds.       |
| M6 | Ops                         | Hot reload, polling, service units, GoReleaser and Homebrew release.  |
| M7 | Postgres                    | Store parity suite passes on Postgres with pgvector.                   |

Deferred, filed at P4: an SSH-key master-key source (age), and client-mode
conformance tests.
