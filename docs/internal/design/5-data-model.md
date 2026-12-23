# §5 Data model

Part of the [Wayfindr technical design](../design.md). Go code cites this file
as "design §5".

Every table has a `user_id`. The schema below is the SQLite version. Postgres
uses `uuid`, `bytea`, `timestamptz`, and `vector`. Timestamps are Unix
milliseconds in SQLite. Columns marked _sealed_ hold `secrets.Sealer`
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
  definition_hash BLOB CHECK (length(definition_hash) = 32),  -- 32 bytes: sha256(definition); NULL only on a row from before 0014, until SeedToolVersions backfills it (added by 0014, ADR 0027)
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
  hidden_tools TEXT,     -- JSON [{name, class}] the tool policy hid; kept on a failed sync
  PRIMARY KEY (user_id, connector)
);

CREATE TABLE credentials (
  user_id          TEXT NOT NULL,
  connector        TEXT NOT NULL,
  resource         TEXT NOT NULL,       -- "sha256:<hex>" of the MCP URL the tokens are bound to (RFC 8707); never the URL, which may hold a secret (wayfindr-wt2v)
  issuer           TEXT,                -- authorization server issuer
  redirect_uri     TEXT,                -- URI the DCR client was registered with
  dcr_client_id    TEXT,                -- set only when obtained via DCR
  dcr_client       BLOB,                -- sealed: DCR client_secret + registration response
  token            BLOB,                -- sealed: {access, refresh, type, expiry}
  granted_scopes   TEXT,
  requested_scopes TEXT,                -- includes step-up additions
  updated_at       INTEGER NOT NULL,
  client_id        TEXT,                -- the client the grant was obtained with, manual or DCR; NULL: unknown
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

CREATE TABLE client_tokens (            -- scoped client tokens (ADR 0012)
  user_id      TEXT NOT NULL REFERENCES users(id),
  name         TEXT NOT NULL,             -- connector-name rule; never 'default'
  digest       BLOB NOT NULL UNIQUE,      -- SHA-256 of the token, 32 bytes
  connectors   TEXT NOT NULL,             -- JSON array of connector names, at least one
  created_at   INTEGER NOT NULL,
  last_used_at INTEGER,                   -- NULL until first use
  remote       INTEGER NOT NULL DEFAULT 0, -- 1: may reach /mcp through a tunnel (ADR 0021); fixed at creation
  approval     TEXT,                      -- JSON array of approval entries (ADR 0024); NULL = none; fixed at creation
  PRIMARY KEY (user_id, name)
);

CREATE TABLE oauth_grants (             -- OAuth grants (ADR 0022); names shared with client_tokens
  user_id      TEXT NOT NULL REFERENCES users(id),
  name         TEXT NOT NULL,             -- connector-name rule; never 'default'; no client_tokens row has it
  client_id    TEXT NOT NULL,             -- the allowed client's CIMD URL
  resource     TEXT NOT NULL,             -- <public_url>/mcp when approved (RFC 8707)
  connectors   TEXT NOT NULL,             -- JSON array of connector names, at least one
  created_at   INTEGER NOT NULL,
  last_used_at INTEGER,                   -- NULL until its access token is first used
  approval     TEXT,                      -- JSON array of approval entries (ADR 0024); NULL = none; fixed at creation
  PRIMARY KEY (user_id, name)
);

CREATE TABLE oauth_tokens (             -- a grant's access and refresh tokens
  digest       BLOB PRIMARY KEY,          -- SHA-256 of the token, 32 bytes
  user_id      TEXT NOT NULL,
  grant_name   TEXT NOT NULL,             -- `grant` is an SQL keyword
  kind         TEXT NOT NULL CHECK (kind IN ('access', 'refresh')),
  created_at   INTEGER NOT NULL,
  expires_at   INTEGER,                   -- access: set; refresh: NULL (no expiry)
  used_at      INTEGER,                   -- refresh: when it was spent; NULL until then
  FOREIGN KEY (user_id, grant_name) REFERENCES oauth_grants (user_id, name) ON DELETE CASCADE
);

CREATE INDEX oauth_tokens_grant ON oauth_tokens (user_id, grant_name);

CREATE TABLE calls (                    -- the call log: one row per call_tool call
  id          TEXT PRIMARY KEY,           -- a UUIDv7: minted by the gateway when it records (it seals a payload under this id), or by RecordCall; kept in canonical form
  user_id     TEXT NOT NULL,
  client      TEXT,                       -- the calling client's clientInfo name; NULL when unknown
  connector   TEXT NOT NULL DEFAULT '',   -- as the agent wrote it
  tool        TEXT NOT NULL DEFAULT '',   -- as the agent wrote it
  started_at  INTEGER NOT NULL,
  duration_ms INTEGER,                    -- NULL when the upstream was not called
  result      TEXT NOT NULL,              -- 'ok' | 'tool_error' | 'input_required' | 'rejected' | 'failed'
  error_kind  TEXT,
  error_case  TEXT,
  token_name  TEXT,                       -- 'default' or a scoped token's name (added by 0004)
  error_text  TEXT,                       -- the error the agent got back; NULL when ok (added by 0006)
  result_bytes INTEGER,                   -- size of the result the agent got back; NULL when none (added by 0009)
  class       TEXT,                      -- 'read' | 'write' | 'destructive': the class of the catalog entry the call resolved to; NULL when none (added by 0011)
  definition_hash BLOB CHECK (length(definition_hash) = 32),  -- 32 bytes: SHA-256 of that entry's definition; NULL when none (added by 0011)
  profile     TEXT,                      -- the profile the request named; NULL for none (added by 0011)
  token_instance TEXT,                   -- the client token's instance, such as 'nightly@1763000000000'; NULL when unknown (added by 0011)
  door        TEXT,                      -- 'mcp' | 'admin': which entry took the call (added by 0011)
  args_bytes  INTEGER,                   -- size of the arguments as sent; 0 for none (added by 0011)
  args_fp     BLOB CHECK (length(args_fp) = 16),              -- 16 bytes: the argument fingerprint (added by 0011)
  result_fp   BLOB CHECK (length(result_fp) = 16),            -- 16 bytes: the result fingerprint; NULL when no result came back (added by 0011)
  chain       TEXT,                      -- the id shared by every round of one logical call (added by 0011)
  round       INTEGER,                   -- 1 for a plain call, then 2, 3, ... for each answer (added by 0011)
  approval    TEXT,                      -- the approval id of a pending, denied, or expired refusal, or of the approval the call spent; NULL when none (added by 0011)
  approval_created TEXT,                 -- when that entry was created, RFC 3339 with nanoseconds in UTC; NULL when approval is (added by 0011)
  args_sealed BLOB,                      -- sealed: the arguments as sent; NULL when not captured, or once the payload prune cleared them (added by 0013, ADR 0026)
  result_sealed BLOB,                    -- sealed: the result the agent got back; NULL when no result was captured, or once the payload prune cleared them (added by 0013)
  args_cut INTEGER NOT NULL DEFAULT 0 CHECK (args_cut IN (0, 1)),     -- 1: the arguments were cut at capture_max_bytes (added by 0013)
  result_cut INTEGER NOT NULL DEFAULT 0 CHECK (result_cut IN (0, 1)), -- 1: the result was cut at capture_max_bytes (added by 0013)
  captured INTEGER NOT NULL DEFAULT 0 CHECK (captured IN (0, 1))      -- 1: the row's payloads were sealed; kept after the payload prune clears them (added by 0013)
);

CREATE INDEX calls_user_chain ON calls (user_id, chain);      -- one chain's rounds for the chain filter and `calls show` (added by 0012)
CREATE INDEX calls_user_started ON calls (user_id, started_at DESC, id DESC);

CREATE TABLE tool_versions (           -- the definition history: every definition a tool has served (ADR 0027, added by 0014)
  user_id         TEXT NOT NULL REFERENCES users(id),
  connector       TEXT NOT NULL,
  name            TEXT NOT NULL,                                        -- the upstream tool name, kept for display; no part of the key
  definition_hash BLOB NOT NULL CHECK (length(definition_hash) = 32),  -- the key, with the user and the connector: sha256(definition)
  class           TEXT NOT NULL,                                        -- 'read' | 'write' | 'destructive': config's verdict when the version was stored
  definition      BLOB NOT NULL,                                        -- the definition's exact stored bytes
  first_seen      INTEGER NOT NULL,                                     -- when the version was first stored
  last_seen       INTEGER NOT NULL,                                     -- when it was last seen in the catalog
  retired_at      INTEGER,                                              -- when it stopped being the catalog's current definition; NULL while it is
  PRIMARY KEY (user_id, connector, definition_hash)
);

CREATE TABLE events (                   -- the event log: one row per change around the calls (ADR 0027, added by 0015)
  id                       TEXT PRIMARY KEY,                                     -- UUIDv7, minted by RecordEvents
  user_id                  TEXT NOT NULL,
  at                       INTEGER NOT NULL,                                     -- when the change happened
  kind                     TEXT NOT NULL,                                        -- one of the fourteen kinds (store.EventKind)
  connector                TEXT NOT NULL,                                        -- the connector the change is about; '' when it is no connector's
  subject                  TEXT NOT NULL,                                        -- the tool, connector, token or grant, secret, or approval id
  definition_hash          BLOB CHECK (length(definition_hash) = 32),           -- 32 bytes: the definition a tool event is about (a removal's is the one it lost); NULL when none
  previous_definition_hash BLOB CHECK (length(previous_definition_hash) = 32), -- 32 bytes: the definition a change replaced; NULL otherwise
  detail                   TEXT                                                  -- a JSON object of what the kind has to say; NULL for none
);

CREATE INDEX events_user_at ON events (user_id, at DESC, id DESC);                            -- the newest-first listing and the retention prune (added by 0015)
CREATE INDEX events_user_definition ON events (user_id, connector, definition_hash);          -- PruneToolVersions: a version an event names (added by 0015)
CREATE INDEX events_user_previous_definition ON events (user_id, connector, previous_definition_hash);  -- the one a change replaced (added by 0015)
CREATE INDEX calls_user_definition ON calls (user_id, connector, definition_hash);           -- PruneToolVersions: a version a call names (added by 0015)
```

- **Tool definitions** are stored SDK-normalised: the `*mcp.Tool` the SDK
  decoded, marshalled again, not the upstream's bytes. Fields the SDK doesn't
  model are dropped. `content_hash` is `sha256(embed text)`
  ([§7.4](7.4-catalog.md)), so it doesn't depend on that encoding.
- **A sync is one write.** `tools` and `connector_sync` are written in one
  transaction (`ApplySync`, [§6](6-store.md)), so a connector's catalog, its
  last-sync record, and its definition history never disagree, and removing a
  connector deletes the first two and retires the third in one transaction
  (`DeleteCatalog`).
- **Config-provided client secrets** are never copied into `credentials`. They
  are resolved from `${secret:}` each time they're needed.
- **Credentials are kept when a connector is removed** (ADR 0006), by a reload
  and by the startup that drops a removed connector's catalog. `wayfindr status`
  lists credential rows that have no matching connector as orphans, until
  `wayfindr auth logout <connector>` deletes them. The connector's tool
  versions are kept too, retired, and each drop of its catalog is one
  `connector_removed` event (ADR 0027).
- **URL changes.** On load and on reload, if the canonical `url` differs from
  `credentials.resource`, the connector goes to `needs_auth`. The stale token is
  never sent to the new URL.
- **Redirect URI changes.** If the effective `redirect_uri` differs from
  `credentials.redirect_uri`, the DCR client is re-registered.
- **Scoped client tokens** (ADR 0012) are stored as a SHA-256 digest only, never
  the value. The primary key `(user_id, name)` makes names unique per user; the
  digest is unique across users, so a future team mode still maps one value to
  one user. Postgres stores `connectors` as `text[]` and checks
  `octet_length(digest) = 32` and `cardinality(connectors) > 0`. The migrations
  are SQLite `0004_client_tokens.sql` and Postgres `0008_client_tokens.sql`.
  `remote` (ADR 0021; `boolean` in Postgres) is set at creation and never
  updated; SQLite `0007_client_token_remote.sql` and Postgres
  `0011_client_token_remote.sql` add it, false for earlier tokens.
  `CreateClientToken` refuses a duplicate name or digest with `ErrExists`;
  `TouchClientTokens` is keyed by digest, never moves `last_used_at` backwards,
  and ignores digests revoked since they were used, so a token created again
  under a revoked name never inherits the old one's last use.
  `approval` (ADR 0024) holds the token's approval entries as given: a JSON
  array in SQLite `TEXT`, `text[]` in Postgres, NULL for none (an empty list is
  stored as NULL, and every row made before the migration has none). It is set
  at creation and never updated, like `connectors` and `remote`; SQLite
  `0010_approval.sql` and Postgres `0014_approval.sql` add it to both
  `client_tokens` and `oauth_grants`. The store doesn't parse the entries: the
  admin API checks them with `config.ParseApproval` before a row is made, and
  the gateway parses them again on each call, failing closed on entries that no
  longer parse. The approval queue itself is never stored (§7.6): a pending
  entry is not written anywhere. (Amended 2026-12-21, wayfindr-zt9j: with
  capture on for the tool's class, the held call's row keeps its arguments
  sealed, like any other captured call's, as a record of the call; see the
  payload columns below.)
- **OAuth grants** (ADR 0022, [§7.11](7.11-oauthserver.md)) are SQLite
  `0008_oauth.sql` and Postgres `0012_oauth.sql`, additive only. Postgres uses
  `uuid` for `user_id`, `text[]` for `connectors` (`cardinality > 0`),
  `bytea` for `digest` (`octet_length(digest) = 32`), and `timestamptz`, with
  the same `CHECK` on `kind` and the same cascade. A grant's name and a scoped
  client token's share one name space: `CreateOAuthGrant` and
  `CreateClientToken` each check the other table in their transaction. Tokens
  are stored as digests only. A grant has at most one access token and one
  live refresh token; the refresh tokens it spent stay, so a reuse can be
  seen, until `PruneOAuth` drops them. How rotation and pruning work is in
  [§7.11](7.11-oauthserver.md). Deleting a grant deletes its tokens by
  cascade (SQLite's `foreign_keys` pragma is on). `last_used_at` is written by
  `TouchOAuthGrants` from the access tokens' digests, as `TouchClientTokens`
  does.
- **`calls.token_name`** names the client token a call authenticated with:
  `default`, a scoped token's name, or an OAuth grant's, which httpd verified,
  never a token value.
  `calls.client` stays the `clientInfo` name the client asserts. Rows logged
  before the migration have `token_name` NULL.
- **`calls.error_text`** (ADR 0014, amended) is the error text of a call that
  did not end `ok`, as the gateway cleaned it ([§7.6](7.6-gateway.md)): one
  line, printable, URL query strings masked, at most 500 bytes. NULL for `ok`
  and `input_required` calls and for rows logged before the migration (SQLite
  `0006_call_error_text.sql`, Postgres `0010_call_error_text.sql`). The
  retention prune deletes it with its row.
- **`calls.result_bytes`** (wayfindr-690r) is the size of the result the agent
  got back: the length of its JSON encoding, `structuredContent` included, as
  the gateway measured it ([§7.6](7.6-gateway.md)). It is metadata, never the
  result, so ADR 0014's rule that results are not stored holds (amended
  2026-12-21, wayfindr-zt9j: with capture on, the row also holds a sealed
  copy of the result; see the payload columns below). `bigint` in
  Postgres. NULL when no upstream result came back (a `rejected` or `failed`
  call), for `input_required` calls, and for rows logged before the migration;
  there is no backfill. A `tool_error` result is measured. SQLite
  `0009_call_result_bytes.sql`, Postgres `0013_call_result_bytes.sql`. The
  retention prune deletes it with its row.
- **The call log's audit columns** (ADR 0014, amended 2026-12-19,
  wayfindr-shxf): twelve nullable columns that say what each call resolved
  to, added by SQLite `0011_call_audit.sql` and Postgres `0015_call_audit.sql`.
  `class` (`read`, `write`, or `destructive`) and `definition_hash` (32
  bytes, `store.DefinitionHash` of the entry's stored definition) are set
  once `GetTool` succeeded, so a refusal after that, by class, by the schema,
  or by the approval gate, still carries both; NULL when no entry was
  resolved. `profile` is the profile the request named. `token_instance` is
  `clienttoken.Client.Instance()`, such as `nightly@1763000000000`, so a
  token created again under a revoked name is not read as the old one.
  `door` is `mcp` or `admin`, which entry took the call, set by the server.
  `args_bytes` is the size of the arguments as sent, 0 for none. `args_fp`
  and `result_fp` (16 bytes each) are keyed fingerprints
  ([§7.6](7.6-gateway.md) Call recording); `result_fp` is NULL when no
  result came back, as `result_bytes` is. `chain` is the id every round of
  one logical call shares and `round` the call's place in it, from 1.
  `approval` and `approval_created` name the approval entry involved (ADR
  0024): an id is short and can be given to a later entry, so only the pair
  identifies one. The instant is text in both drivers, RFC 3339 with
  nanoseconds in UTC, the form `wayfindr approvals` sends back, because a
  `timestamptz` keeps only microseconds. Both drivers check the length of
  the hash and of each fingerprint, so either refuses a wrong-length one:
  `CHECK (length(…) = 32)` on the hash and `= 16` on each fingerprint in
  SQLite (`length()` counts a BLOB's bytes), the same with `octet_length()`
  in Postgres, where the three are `bytea` and `args_bytes` is `bigint`.
  `RecordCall` leaves no row for a wrong-length one, and stores an empty
  one as NULL, like none ([§6](6-store.md)). Rows from before the
  migrations keep NULL and nothing is backfilled. `Repeats`, the count of
  matching requests, is not a column: `ListCalls` computes it per listing
  ([§6](6-store.md)). None of the columns holds an argument or a result: the
  payload columns below hold both, sealed. The
  retention prune deletes them with their row. A second index,
  `calls_user_chain` on `(user_id, chain)`, added by SQLite
  `0012_calls_chain_index.sql` and Postgres `0016_calls_chain_index.sql`,
  serves the chain filter of `ListCalls` and so of `wayfindr calls --chain`
  and `wayfindr calls show` ([§6](6-store.md)).
- **The call log's payload columns** (ADR 0026; SQLite
  `0013_call_payload.sql`, Postgres `0017_call_payload.sql`, additive only).
  `args_sealed` and `result_sealed` (`BLOB`, `bytea`) are the arguments as
  sent and the result the agent got back, each sealed with the master key by
  the gateway and bound to its row and to its field,
  `secrets.AAD("calls", user_id, id, "args")` and the same with `"result"`
  ([§7.6](7.6-gateway.md) Call recording), so a blob copied into another
  row, under another user, or into the other field of its own row fails to
  open. The store holds them as opaque bytes and never opens them: only
  `GetCall` returns them, for the admin API. A sealed value's length varies
  with its plaintext, so there is no `CHECK` on either. Sealing always adds
  a version byte, a nonce, and a tag, so a sealed value is never empty: a
  captured call that sent no arguments stores a sealed empty value, which is
  told from NULL. NULL is a payload that was never captured (the call's
  class was not listed, or no result came back) and one that the payload
  prune cleared. `args_cut` and `result_cut` (0 or 1 in SQLite, `boolean` in
  Postgres) say that payload was cut at `calls.capture_max_bytes`.
  `captured` is set when the row's payloads were sealed and outlives them:
  `PruneCallPayloads` clears both blobs of a row older than
  `calls.capture_retention` and leaves the flag and the cut flags, so a row
  still says it was captured, since deleted, which `GET /admin/calls/{id}`
  reports as `expired`. That prune runs before `PruneCalls`, whatever the
  settings, and a row's deletion takes its payloads with it. Rows from
  before the migrations keep NULL and 0.
- **The call log** stores no argument or result in the clear: beside the
  metadata, a row holds only the error text above, the sizes of the
  arguments and of the result, their keyed fingerprints, and, for a call
  capture selected, the two sealed payloads.
  `connector` and `tool` are the qualified name as the agent wrote it, split at
  the first dot, clipped to 256 bytes and made printable (`redact.Printable`),
  since they come from the agent and `wayfindr calls` prints them. `result` is
  free text, not a `CHECK`, so `input_required` needed no migration. The index
  `calls_user_started` serves the newest-first listing and the retention
  prune ([§7.8](7.8-daemon.md) step 7).
- **The definition history** (ADR 0027; SQLite
  `0014_tool_definition_hash.sql`, Postgres `0018_tool_definition_hash.sql`,
  additive only). `tools.definition_hash` is the SHA-256 of the entry's
  stored definition (`store.DefinitionHash`), which `ApplySync` writes with
  the definition on every write; it is NULL only on a row from before the
  migration, until `SeedToolVersions` backfills it ([§6](6-store.md)). Its
  length is checked (`length(…) = 32`, `octet_length(…)` in Postgres, where
  it is `bytea`). `tool_versions` keeps every definition a connector's tool
  has served, under the user, the connector, and the definition hash: the
  exact stored bytes, so that a call or an event naming the hash is read
  against the definition that was current then. `name` is the upstream
  tool name, kept for display and no part of the key, since a tool renamed
  upstream is a removal and an addition. `class` is `config`'s verdict on
  the definition, as the sync's caller gives it (`config.ClassOf`): the
  store never decides it, and it is free text, not a `CHECK`, so a rule
  change needs no migration. `retired_at` is NULL while the version is the
  catalog's. The same `ApplySync` transaction that writes the catalog
  upserts each listed version, `first_seen` kept, `last_seen` moved to the
  sync's time, `retired_at` cleared, since a definition that returns is
  current again, and retires the version each change and each removal
  replaced; `DeleteCatalog` retires the connector's current versions
  instead of deleting them. `SeedToolVersions`, which the daemon runs at
  startup before any call or sync ([§7.8](7.8-daemon.md) step 1),
  backfills the missing hashes and seeds a version for each stored tool
  that has none, in one transaction, `first_seen` and `last_seen` both
  now, and emits no event. A definition replaced before the migration was
  never stored. `PruneToolVersions` deletes a version only once
  `retired_at` is older than its cutoff and nothing retained names its
  connector and hash: neither a call of the user's by its definition
  hash, nor an event of the user's by either of its two. The indexes
  `calls_user_definition`, `events_user_definition`, and
  `events_user_previous_definition` serve that check, and are the three
  the migrations add. In Postgres the user is a `uuid`, the hash and the
  definition `bytea`, and the times `timestamptz`.
- **The event log** (ADR 0027; SQLite `0015_events.sql`, Postgres
  `0019_events.sql`, additive only). One row per change around the calls,
  and none of them a call. `id` is a UUIDv7 minted by `RecordEvents`, so
  it orders with `at`. `kind` is one of a closed set (`store.EventKind`),
  free text and not a `CHECK`, as `calls.result` is: `CheckEvents` refuses
  any other before the database, so a new kind needs no migration.
  `connector` is `''` for a change that is no connector's. The two hashes
  are columns of their own, as the indexes need them to be: a tool
  event's `definition_hash` is the definition it is about (a removal's is
  the one it lost), and `previous_definition_hash` the one a change
  replaced. Both are checked for length on both drivers, and NULL passes
  a `CHECK`. `detail` is a JSON object of what the kind has to say
  beyond its columns, built by the daemon from names, ids, hashes,
  classes, and short lists: metadata only, never a secret value, an
  argument, or a result ([§9](9-security.md)). It is `jsonb` in Postgres,
  which keeps an object's keys in its own order, so a reader compares the
  decoded value; a `\u0000` escape, which `jsonb` refuses, is refused by
  `CheckEvents` on both drivers too. `events_user_at` serves the
  newest-first listing and the retention prune ([§7.8](7.8-daemon.md)
  step 7).
- **`credentials.client_id`** records the OAuth client a grant was obtained
  with: the configured `client_id`, or the DCR client's. It binds the token to
  that client ([§7.3](7.3-auth.md), client binding). Rows from before the column
  have it NULL, which means unknown and is accepted.
- **Model identity** is `sha256(base_url ‖ model ‖ dimensions)`, hex-encoded.
  Rows whose `embedding_model` differs from the current identity are _pending_.
- **Migrations** are embedded `NNNN_name.sql` files, one directory per driver
  (`internal/store/{sqlite,postgres}/migrations`). Each runs in its own
  transaction, in order, and they are forward-only. If the database's
  `schema_version` is newer than the binary knows, the daemon refuses to start,
  which protects against downgrades. Only the version is recorded, never a
  file's content, so a migration's comments may be edited; its SQL never is,
  since a database may already have applied it. One that is still unreleased,
  which no database outside tests has run, may change before it ships:
  `0011_call_audit.sql` gained its length `CHECK`s that way (wayfindr-p4v0).

  | SQLite                                | Postgres                                      |
  | ------------------------------------- | --------------------------------------------- |
  | `0001_init`                           | `0001_init`                                   |
  |                                       | `0002_fold_plural` ([§7.5](7.5-search.md))    |
  |                                       | `0003_unicode_search` ([§7.5](7.5-search.md)) |
  |                                       | `0004_search_index` ([§7.5](7.5-search.md))   |
  |                                       | `0005_drop_unused_search_indexes`             |
  | `0002_calls`                          | `0006_calls`                                  |
  | `0003_hidden_tools`                   | `0007_hidden_tools`                           |
  | `0004_client_tokens` (+ `token_name`) | `0008_client_tokens` (+ `token_name`)         |
  | `0005_credential_client_id`           | `0009_credential_client_id`                   |
  | `0006_call_error_text`                | `0010_call_error_text`                        |
  | `0007_client_token_remote`            | `0011_client_token_remote`                    |
  | `0008_oauth`                          | `0012_oauth`                                  |
  | `0009_call_result_bytes`              | `0013_call_result_bytes`                      |
  | `0010_approval`                       | `0014_approval`                               |
  | `0011_call_audit`                     | `0015_call_audit`                             |
  | `0012_calls_chain_index`              | `0016_calls_chain_index`                      |
  | `0013_call_payload`                   | `0017_call_payload`                           |
  | `0014_tool_definition_hash`           | `0018_tool_definition_hash`                   |
  | `0015_events`                         | `0019_events`                                 |

- **SQLite settings.** WAL, `busy_timeout=5000`, `foreign_keys=ON`. The daemon
  is the only writer ([§9](9-security.md)).
- **Postgres schema.** `vector` columns carry no dimension, since it varies by
  model. `tools` also has generated `qualified_name`, `title`, and `search_text`
  columns for search ([§7.5](7.5-search.md)), computed by SQL functions in the
  migration; a definition `jsonb` cannot parse (a `\u0000` escape) only loses
  its search text. Name ordering uses the `"C"` collation, matching SQLite.
  Search reads four index tables derived from `search_text` (migration 0004,
  [§7.5](7.5-search.md)): `search_docs`, `search_postings`, `search_vocab`, and
  `search_vocab_grams`. Triggers on `tools` maintain them in the writing
  transaction; the first two cascade from `tools` on delete. `tools` has no
  index beyond its primary key. Migration 0001 created two GIN indexes,
  `tools_search_text` on `search_text` and `tools_name_trgm` on `qualified_name`
  and `title` (`gin_trgm_ops`), for `@@` and `pg_trgm` matching, which search
  never used; they only cost maintenance on every catalog write, and migration
  0005 drops them. The `pg_trgm` extension that 0001 creates stays, since other
  objects in the database may use it.
