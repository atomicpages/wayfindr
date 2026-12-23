# §6 Store interface

Part of the [Wayfindr technical design](../design.md). Go code cites this file
as "design §6".

The interface and its row types are in `internal/store/store.go`; each method's
doc comment is its contract, and the shared suite (`internal/store/storetest`)
checks every driver against it. The methods fall into the catalog and its sync
bookkeeping (`ApplySync`, `DeleteCatalog`, `ToolCounts`, `GetTool`,
`PendingEmbeddings`, `CountPendingEmbeddings`, `SetEmbeddings`, `Search`,
`LastSync`), the definition history (`SeedToolVersions`, `GetToolVersion`,
`PruneToolVersions`), the event log (`RecordEvents`, `ListEvents`,
`PruneEvents`, under `CheckEvents`, the rule both drivers run first;
ADR 0027), opaque-byte
persistence that callers seal (`GetCredential`, `PutCredential`,
`DeleteCredential`, `ListCredentialConnectors`, `GetSecret`, `PutSecret`,
`DeleteSecret`, `HasSealedData`, `GetMetadata`, `PutMetadata`), the call log
(`RecordCall`, `ListCalls`, `GetCall`, `PruneCalls`, `PruneCallPayloads`),
scoped client tokens,
digests only (`CreateClientToken`, `ListClientTokens`, `DeleteClientToken`,
`TouchClientTokens`), and OAuth grants and their tokens, digests only
(`CreateOAuthGrant`, `GetOAuthGrant`, `ListOAuthGrants`, `DeleteOAuthGrant`,
`GetOAuthToken`, `ListOAuthAccessTokens`, `IssueOAuthTokens`,
`RotateOAuthTokens`, `TouchOAuthGrants`, `PruneOAuth`; their contracts are in
[§7.11](7.11-oauthserver.md)). Why they are shaped as they are:

- **`Tool`** holds `Connector`, `Name`, `Definition json.RawMessage`,
  `ContentHash`, `Embedding`, `EmbeddingModel`, and the parsed fields the index
  needs (`Title`, `Description`, `Params`). The parsed fields are not stored:
  `store.NewTool` derives them from the stored definition when a row is read, so
  they always agree with it. The title falls back to `annotations.title`.
  `store.DefinitionHash` is the SHA-256 of that definition's exact bytes. Both
  drivers keep the bytes as stored (SQLite `BLOB`, Postgres `bytea`), so a
  hash taken when a sync writes a definition equals one taken from the row
  `GetTool` returns, odd spacing, an escaped NUL, and a number in exponent
  notation included. The gateway keys its schema cache by it and the call log
  records it beside the entry's class; it is not `ContentHash`, which covers
  only the embedded text. Since ADR 0027 the row stores it too, as
  `Tool.DefinitionHash`: the store sets it on every read that returns a
  `Definition`, from the column a sync writes, and it is nil only on a row
  from before the column, until `SeedToolVersions` backfills it. It is also
  the key of a tool version (`ToolVersion`), and `PlanCatalog` compares it
  to tell a changed tool from an unchanged one. `Tool.Class` is an input
  only: the class of the tool as the sync's caller classes it, by the rule
  the gateway classes a call's tool (`config.ClassOf`), which the store
  may not import. `ApplySync` refuses a tool without one of the three and
  stores the class with the tool's version; the catalog keeps no class of
  its own, so a `Tool` read back has it empty.
- **`ApplySync`** stores what one sync found, catalog, sync record, and the
  definition history of every listed tool, in one transaction, and returns
  what the committed sync changed, a `CatalogDiff` (ADR 0027). A successful
  sync makes `o.Tools` the connector's complete catalog. Both drivers execute
  the same plan, `store.PlanCatalog(connector, existing, tools)`, a pure
  function of the stored entries and the new list: it validates the list
  (every definition parses, each name matches its definition, each tool
  carries one of the three classes, no name twice; a list it rejects fails
  the call and writes nothing, not even the sync record) and sorts the
  tools by name into insert (not stored), update (content hash changed, so
  the embedded text did and the stale embedding is cleared: the tool becomes
  pending), touch (same content hash, whether or not the definition
  changed), and delete (stored and not listed). A tool both stored and
  listed is changed when either its content hash or its definition hash
  differs, so a new input schema, `required` list, `outputSchema`, or
  annotations is a change that keeps the embedding; where a stored entry
  has no definition hash yet, the plan hashes its stored bytes. Every
  tool written, inserted, updated, or touched alike, gets the definition
  hash of its definition, whatever the caller left on it. In the same
  transaction each listed tool's version is made, or seen again at `o.At`
  (`first_seen` kept, `last_seen` moved, `retired_at` cleared, since a
  definition that returns is current again), and the version each change
  and each removal replaced is retired at `o.At`, unless it retired
  already ([§5](5-data-model.md)). Before anything is overwritten, the
  plan records every added, changed, and removed tool as a `ToolChange`,
  with the hashes and classes it knows (on an addition only the current
  ones, on a removal only the previous ones) and, for a change, the
  fields that differed (`Changed`: zero or more of the `store.Change`
  constants, read as JSON rather than as bytes). The transaction fills
  each previous class from the definition history, and the diff is
  returned only once it has committed, so no later query is needed to
  describe a change. A failed sync (`o.Error` set) records only `At` and
  `Error`; the catalog and its versions stay as they were, and so the
  record keeps the last success's hidden tools. It returns an empty
  diff.
- **`DeleteCatalog`** drops the connector's tools and its sync record in one
  transaction; its credential stays. The connector's versions are retired,
  not deleted: each still current gets `retired_at` at `at`, so a call that
  ran under it still reads against its definition (ADR 0027).
- **`SeedToolVersions`** backfills, for a user, what ADR 0027 added: the
  definition hash of every stored tool that lacks one, and a version for
  every stored tool that has none, in one transaction, so it is safe to
  rerun: a later run seeds nothing and changes nothing, and a version
  keeps the first run's `first_seen` and `last_seen`, which are both the
  time passed in. `classOf`, which the daemon passes
  (`config.ClassOfDefinition`, the rule the gateway classes a call's tool
  by; the store may not import `config`), classes each seeded definition;
  one outside the three fails the call, and nothing is written, no hash
  and no version. It reports how many versions it seeded and emits no
  event. The daemon runs it in `New`, before anything can serve a call or
  start a sync, and a failure fails startup ([§7.8](7.8-daemon.md) step
  1).
- **`GetToolVersion`** returns the user's version of a connector with a
  definition hash, or `ErrNotFound`. Another user's version is
  `ErrNotFound` too, the same as a hash no version has, so a missing
  version is told from an empty one and no version's existence is
  revealed across users. `GET /admin/calls/{id}` resolves a call's
  `DefinitionHash` with it, by user, connector, and hash and never by the
  row's tool, which the call log clips for display: an available version
  carries the definition the call ran under, a hash no version holds is
  `missing` and is never swapped for today's definition, and a row with
  no hash is `none`.
- **`PruneToolVersions`** deletes the user's versions that were retired
  before a time and that nothing retained references, and returns how
  many. A version is referenced by a call of the user's with its
  connector and definition hash, or by an event of the user's with its
  connector and either of its two hashes, so a version outlives the
  calls that ran under it and the change that replaced it; another
  user's rows reference nothing. A version still current (`RetiredAt`
  nil) is never a candidate. Each reference is a plain equality on user,
  connector, and hash, which the three indexes the events migration adds
  serve ([§5](5-data-model.md)). The event log's writer runs it after
  `PruneEvents`, with the same cutoff, so an event deleted a moment
  before no longer keeps a version.
- **`CountPendingEmbeddings`** returns how many entries `PendingEmbeddings`
  would list for the same user and model with no limit: those whose embedding
  was not produced by that model. Each driver keeps the predicate in one
  constant that the list and the count share, so they cannot drift. It reads
  the live table, so it is a moment's count: an entry a sync adds or an
  embedding pass stores moves it. A user with no rows counts zero.
- **`SetEmbeddings`** skips any vector whose `ContentHash` no longer matches the
  row (the tool changed or was removed since `PendingEmbeddings` read it), so a
  stale embedding is never stored.
- **`HasSealedData`** reports whether any credential or secret row exists, that
  is, ciphertext a new master key could not open. `init` checks it before it
  generates a key ([§7.1](7.1-secrets.md)).
- **`DeleteSecret`** removes one user secret, or returns `ErrNotFound`
  (`wayfindr secret remove`, through `DELETE /admin/secrets/{name}`). It
  reconnects nothing: a connector that resolved the value keeps it until its
  next connect, which then fails `missing_value`.
- **`ListSecrets`** returns the sorted names of one user's secrets, never their
  values (`wayfindr secret list`, through `GET /admin/secrets`).
- **`Search`** takes a `SearchQuery` (text, an optional vector with the model
  identity that made it, a connector filter, page and size, and `Explain`) and
  returns a page with `HasMore` and, when asked, each hit's `Score`
  ([§7.5](7.5-search.md)).
- **`Call`** is one row of the call log: the columns of [§5](5-data-model.md),
  and `Repeats`, which is never stored. `ListCalls` sets it per listing, and
  no other method does. `RecordCall` inserts a row with every column. A
  `Call` with an `ID` keeps it, in the canonical spelling of its UUID, so
  the gateway can seal a payload bound to the row before it queues the call
  (ADR 0026); one with none is stored under a new UUIDv7 (`recordID`). An
  `ID` that is not a UUID is refused on both drivers and leaves no row:
  Postgres, where the column is a `uuid`, would refuse it as invalid input,
  so SQLite refuses it too rather than store a row `GetCall` could never
  find. `RecordCall` also refuses a `DefinitionHash` that is not 32 bytes,
  or an `ArgsFP` or `ResultFP` that is not 16, on both drivers (each driver's
  `call_audit` migration checks the length), leaving no row, and stores an
  empty one as NULL, like none. `ArgsSealed` and `ResultSealed` are stored
  as given, opaque, an empty one as NULL like none (a sealed value is never
  empty, so none is lost that way). `PruneCalls` deletes the user's calls
  that started before a time and returns how many; a deleted row's payloads
  go with it. `PruneCallPayloads` clears `args_sealed` and `result_sealed`
  of the user's calls that started before a time and reports how many rows
  it changed: `Captured` and the cut flags stay, so a row still says it was
  captured. Only rows holding a payload match, so a second prune over them
  reports 0.
- **`ListCalls`** returns the user's calls that match a `CallFilter`, newest
  first (ties by id, newest first), at most `Limit`, which must be positive.
  Every filter that is set applies with the others: `Connectors`; `Tokens`,
  by `TokenName`; `Tools`, by qualified name as the agent wrote it, so a
  name without a dot matches nothing; `Classes`, which keeps no call that
  resolved no catalog entry, since such a call has no class; `Chain`; `Since`;
  `ErrorsOnly`; and `Repeats`. Each returned call's `Repeats` is its count of
  matching requests (GLOSSARY: Matching requests): of the distinct chains
  that share its token instance, connector, tool, and argument fingerprint,
  how many were dispatched (`Duration` set, zero included) with every one of
  those keys and a chain, among the user's calls that match the filter. The
  call's own chain counts, so a call dispatched and never repeated reads 1.
  The count is taken before `Limit`, over the whole listing, so a row's count
  is the reading of the filters it was listed under. A call that was not
  dispatched, lacks a key, or has no chain reads 0 and adds to no count, so a
  refusal and a row logged before the columns never get a marker; with
  `Repeats`, only calls that read two or more are returned. Both drivers
  count in the one query: a CTE of the filtered rows is grouped by the four
  keys, and a left join gives each dispatched row its group's count, so a
  NULL key joins nothing and rows from before the columns can't lump
  together. The chain filter is written as a plain equality, and only when
  `Chain` is set, so that the planner seeks the index `calls_user_chain` on
  `(user_id, chain)` (SQLite `0012_calls_chain_index`, Postgres
  `0016_calls_chain_index`): written for every listing, as
  `(? IS NULL OR chain = ?)`, it read the user's whole log to find one
  chain's rounds, index or no index, which `wayfindr calls --chain <id>` and
  `wayfindr calls show <id>` do. A listed call never carries a payload
  (ADR 0026): `ArgsSealed` and `ResultSealed` are nil whatever the row
  holds, since `callColumns`, which every listing selects, leaves the two
  out; `ArgsCut`, `ResultCut`, and `Captured` come back as stored, being a
  few bytes each. On SQLite the listing that names a chain
  also materializes its filtered CTE (`AS MATERIALIZED`), which `counts` and
  `listed` both read: without statistics, which the daemon never gathers,
  the planner otherwise rated the second read cheaper in `started_at` order
  through `calls_user_started`, with the chain as a filter, so the index
  served one read of two, at 77 ms for one chain over 100,000 calls against
  0.4 ms materialized. No other listing materializes: `listed` reads those
  in `started_at` order and stops at the limit, which a materialized copy of
  the whole listing, 2.5 times slower to list, could not.
- **`GetCall`** returns the user's call with an id, or `ErrNotFound`. Another
  user's id is `ErrNotFound` too, the same as an id that matches no call, so
  the two can't be told apart and existence is not revealed; so is an id no
  call can have (each driver parses it as a UUID first, since Postgres would
  otherwise refuse it as invalid input). A call is found under any spelling
  of its id. The `Call` carries every column of the row, `ArgsSealed` and
  `ResultSealed` included, which no other read returns (`getCallSQL` is the
  one statement that selects them), and nothing more, with `Repeats` 0.
  `GET /admin/calls/{id}` reads the call with it and the rounds of its
  chain with `ListCalls` ([§7.7](7.7-httpd.md)), so only the requested row
  can carry a payload: the admin API opens the two blobs through the
  function the daemon passes (`Options.OpenPayloads`), since `admin`
  imports no sealing package ([§2](2-package-map.md)).
- **`CheckEvents`** is the store's whole rule for what an event may hold, run
  before the database is touched: an event whose `Kind` is not in the
  closed set (`store.EventKind`, fourteen kinds); one whose `Detail` is
  set but is not a JSON object, or holds a `\u0000` escape, which
  Postgres's `jsonb` refuses; and one with a definition hash, or a
  previous one, that is set and is not the 32 bytes of a SHA-256, which
  each table's `CHECK` refuses. An empty hash is NULL, and passes. Both
  drivers call it at the top of `RecordEvents`, so they refuse the same
  batches, and the daemon's event writer calls it per event before the
  queue ([§7.8](7.8-daemon.md) step 7): a batch is stored whole or not
  at all, so one bad event would otherwise lose every event queued with
  it.
- **`RecordEvents`** stores a batch in one transaction, minting each `ID`,
  a UUIDv7 so that it orders with `At`, which is kept to the millisecond;
  the caller sets everything else, `UserID` included. An empty batch is a
  no-op.
- **`ListEvents`** returns the user's events that match an `EventFilter`,
  newest first (ties by ID, newest first), at most `Limit`, which must be
  positive. Every filter that is set applies with the others:
  `Connectors`, by connector; `Kinds`, by kind; and `Since`, which keeps
  the events at or after it. A `Detail` is passed through as stored.
- **`PruneEvents`** deletes the user's events that happened before a time
  and returns how many. The event log's writer follows it with
  `PruneToolVersions`, under the same cutoff, and calls neither while
  `[events] retention` is `"0s"`.
- **Migrations.** `store.Migrate(ctx, db, fsys)` is the one runner every driver
  shares; drivers supply only their `NNNN_name.sql` files. The runner owns
  `schema_version`: it creates the table, applies each newer migration in its
  own transaction together with the version update, and returns
  `ErrSchemaTooNew` when the database is past the newest migration.
