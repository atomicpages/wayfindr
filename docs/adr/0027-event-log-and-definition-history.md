# 0027 — Record every change around the calls as an event, and keep the history of every tool definition

Status: Accepted (2026-12-22). Builds on the call log of
[0014](./0014-call-log) and the capture of [0026](./0026-sealed-capture),
and amends neither: a call row already names its definition by hash, and
this record says what that hash resolves to. Amended:

- 2026-12-22 (wayfindr-mhak): the writer says what it turns away before its
  queue, an event the store would refuse and a detail over 4 KiB, because a
  batch is stored whole or not at all.
- 2026-12-23 (wayfindr-4wkd), corrected: a credential event's grant kind is
  the kind of grant, as the glossary defines one, not how the OAuth client
  was registered. A store always names it; a revoke names it only for an
  unattended grant's held token, since a stored credential keeps none.
- 2026-12-23 (wayfindr-mhak), corrected: a tool event's definition hashes
  are columns of their own, as the text above the table says; the table had
  listed them under `detail`.
- 2026-12-23 (wayfindr-zbpm), corrected: a version that is lost reads as
  missing, the state's name; the record had said unavailable.
- 2026-12-23 (wayfindr-acjn), corrected: a sync that rebuilds a tool's
  embedding and stores the same definition is no definition change. It
  retires no version and makes no event; the code had retired the current
  version.
- 2026-12-23 (wayfindr-mhak), corrected: the retirement delay guards the
  race only while it exceeds the length of a call. The key has no floor.

## Context

Since 2026-12-19, a call row names the definition its call ran under: the
class of the tool it resolved to and a hash of its definition, as the
catalog held them ([0014](./0014-call-log), amended 2026-12-19). Nothing
says what that definition was. The catalog keeps one definition per tool and
rewrites it in place, so once a sync replaced it, the hash on a row pointed
at bytes kept nowhere, and nothing said when that happened.

A sync could not say either. It called a tool changed when its content hash
differed, and that hash covers the embedded text only: the qualified name,
the title, the description, and the description of each top-level input
parameter. A new input schema, `required` list, `outputSchema`, or
annotations changed none of that text, so the definition was rewritten in
place and the tool counted as unchanged. `ApplySync` reported the names it
inserted and updated, never the ones it removed, and the daemon log got a
count (`catalog synced`). A tool could change what `call_tool` validated
against, or vanish from what `call_tool` could reach, and the owner could
read none of it back.

Around the calls it was the same. An approval was granted or denied, a client
token or an OAuth grant was created or revoked, a secret was set or deleted,
a credential was stored or revoked, and none of it left a record the owner
could read. The call log says what agents did. Nothing says what changed
around what they can do.

The [comment](https://www.reddit.com/r/mcp/comments/1yag0b9/i_made_a_local_mcp_gateway_with_builtin/19tihk3j084n4/)
on the r/mcp post about Wayfindr, whose first point
[0026](./0026-sealed-capture) answers, asks for this one:

> Keep each underlying tool's description canonical and hashed, so a changed or
> added tool is an event you can see, not a silent change in what call_tool can
> reach.

A definition is canonical and hashed already. What was missing is a record
of its changes. Three things exist to build on:

- **The definition hash.** `store.DefinitionHash` is the SHA-256 of a
  definition's exact stored bytes, and both stores keep the bytes as the SDK
  normalised them, so a hash taken at a sync equals one taken from the row a
  call reads. The gateway computes it on every call, for its schema cache,
  and the call log records it.
- **The call log's writer.** The gateway hands each call to a queue and
  returns, and one writer stores the calls off the request path, pruning at
  start and hourly ([0014](./0014-call-log)). The event log gets a writer
  modelled on it.
- **The callbacks the daemon wires.** No package imports a sibling it is
  meant to stay apart from; what happened in one reaches the daemon through a
  callback it wires up (design §2). The sync's `OnSync`, the reload's
  `config.Changes`, the broker's `OnCredentialChanged`, and the gateway's
  `Approve` and `Deny` already cross those seams.

## Threat model

- **Protected against:** someone who obtains a copy of the store. Events and
  versions are not sealed, and need not be: they hold names, ids, hashes,
  classes, tool definitions, and timestamps, and no credential, token value,
  secret, or argument. A tool definition is text the upstream published for
  agents, the text of its `tools/list` that `search_tools` returns: its name,
  title, description, input schema, output schema, and annotations. The
  argument fingerprint an approval event carries is keyed with a key derived
  from the master key, as a call row's is ([0014](./0014-call-log)), so it
  reveals nothing, and the copy can't confirm a guess at the arguments.
- **Not protected against:** a local process running as the user. It can
  change anything the daemon can: it holds the default client token, so it
  reaches the admin API, and the store is as open to it as to the daemon.
- **Not protected against:** an upstream that relabels a tool. A version's
  class and a tool event's come from the upstream's annotations, so an
  upstream that calls a destructive tool read-only changes its class in the
  history, as it changes what capture and the approval gate cover by class
  ([0026](./0026-sealed-capture),
  [0024](./0024-approval-gates-on-remote-clients)).

The trail is still not tamper-evident. Anyone who can edit the store can edit
or remove an event or a version, and nothing shows it.

## Decision

**A change is detected by the definition, every definition is kept as a
version, and every change is one event.**

- **Change is detected by the definition.** A sync compares the stored and
  the listed definition hash of each tool by name. A listed tool with no
  stored row is added. A tool both stored and listed is changed when either
  hash differs, the definition's or the content's. A stored tool the list
  no longer has is removed. Where a stored row has no definition hash, it
  is computed from the stored bytes. The content hash still decides
  re-embedding: only its change clears a stale embedding. A definition-only
  change still rewrites the definition and its hash, and is now reported.
- **Definition history.** A `tool_versions` table keeps every definition a
  connector has served, keyed by user, connector, and definition hash. A
  version holds the definition's bytes, with the tool's exact name, its
  class, when it was first and last seen (`first_seen`, `last_seen`), and
  when it stopped being current (`retired_at`). Its class is the one the
  gateway gives a call's tool, passed into the store, which doesn't import
  `config`. The same `ApplySync` transaction that writes the catalog and the
  sync record upserts each listed version: it keeps `first_seen`, advances
  `last_seen`, and clears `retired_at`, since a definition that returns is
  current again. So the catalog and its history never disagree, and a failed
  listing leaves the versions alone. Before anything is overwritten or
  deleted, the transaction takes the previous and the new hashes, the
  classes, and the fields that changed, and returns that diff only on
  commit, through `catalog.SyncStats` to `Options.OnSync`; no later query is
  needed to describe a change. A call row's definition hash then resolves to
  the exact definition that ran. A hash with no version is reported as
  missing, the state's name (corrected 2026-12-23, wayfindr-zbpm), and is
  never swapped for today's definition.
- **Upgrade.** `tools` gains a nullable `definition_hash`. After the
  migrations and before any call or sync, the daemon backfills the missing
  hashes and seeds the missing versions from the current catalog, in one
  transaction. That is safe to rerun and emits no events. A failure fails
  startup, as a store error at startup does, so no call or sync runs without
  it. Versions replaced before this decision are lost, and are reported as
  missing (corrected 2026-12-23, wayfindr-zbpm). After the upgrade, the
  first sync reports only real
  differences from the seeded catalog, a tool removed while the daemon was
  down among them.
- **The event log.** One row per change in an `events` table: when it
  happened (`at`), its kind, the connector, a subject (the tool, connector,
  token or grant, secret, or approval id), for a tool event the definition
  hash and the previous one, as columns of their own, and a bounded
  `detail`, a JSON object. The kinds are a closed set, and these are all of
  them:

| Kind                                                        | Subject             | `detail`                                                                                                                                                                                                                                             |
| ----------------------------------------------------------- | ------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `tool_added`, `tool_changed`, `tool_removed`                | tool name           | the class, and for a change the previous class and what changed: title, description, input schema, `required`, annotations, output schema, other; the definition hashes are columns of their own, not `detail` (corrected 2026-12-23, wayfindr-mhak) |
| `connector_added`, `connector_removed`, `connector_changed` | connector           | for a change, whether the url changed                                                                                                                                                                                                                |
| `token_created`, `token_revoked`                            | token or grant name | the kind (scoped, remote, OAuth grant), the connectors, the creation time                                                                                                                                                                            |
| `secret_set`, `secret_deleted`                              | secret name         | nothing                                                                                                                                                                                                                                              |
| `credential_stored`, `credential_revoked`                   | connector           | the grant kind: always on a store; on a revoke only for an unattended grant's held token, since a stored credential keeps none (corrected 2026-12-23, wayfindr-4wkd)                                                                                 |
| `approval_granted`, `approval_denied`                       | approval id         | the creation time, the tool, the client token instance, the argument fingerprint                                                                                                                                                                     |

- **No secret value, ever.** An event carries names, ids, hashes, classes,
  and counts, and nothing else: no secret value, no token value, no
  credential, and no argument. An approval event carries the argument
  fingerprint, which is keyed, so it reveals nothing, and joins to its calls
  by user, approval id, and creation instant. It never carries the
  arguments, so the gate's line on them stands
  ([0024](./0024-approval-gates-on-remote-clients)).
- **One event per change.** Removing a connector is one `connector_removed`,
  not one event per tool. Tool events are built from the committed diff, and
  a removal carries the old hash and the old class. A tool its tools list
  hides is a removal, since the list takes it out of the catalog, and shown
  again it is an addition. Tool events come only from the entries whose
  definition changed: a sync that rebuilds a tool's embedding and stores the
  same definition is no change to what an agent is shown, so it retires no
  version and makes no event (corrected 2026-12-23, wayfindr-acjn).
- **Where events come from.** Each source tells the daemon through a callback
  it wires, never through an import (design §2), and only the daemon writes
  events:
  - **Tools:** `OnSync`, with the committed diff.
  - **Connectors:** `Daemon.Reload`, from `config.Changes`. The startup apply
    is a diff from no config, where every connector is added, so it emits
    nothing. The startup drop of a removed connector's catalog is one
    `connector_removed`.
  - **Tokens and grants:** `clientTokens.Create`, `Revoke`, `CreateGrant`,
    and `RevokeGrant`, the one write path for both the admin API and the
    authorization server.
  - **Secrets:** `PutSecret` and `DeleteSecret`, wherever the daemon writes
    one, the console's add-connector path included.
  - **Credentials:** `auth.BrokerOptions.OnCredentialChanged`, which already
    leaves routine refreshes out and today passes only a connector. `auth`
    supplies the operation, stored or revoked, and the grant kind; the
    connector is still reconnected, and the callback never carries a token
    value.
  - **Approvals:** `Gateway.Approve` and `Deny`, which return a metadata-only
    change when an entry transitions and nothing when it doesn't. While the
    entry is still available they copy the client token instance, its id and
    creation instant at full precision, the connector, the tool, and the
    keyed fingerprint, and never the arguments, which never reach the
    daemon's `adminApprovals` adapter.
- **The writer.** A second writer in the daemon, modelled on the call log's,
  takes each event from a queue and never blocks the code that made it. A
  full queue drops the event rather than slow a sync, and the daemon log
  says how many were dropped. The writer prunes at start and then hourly,
  under `[events] retention`. It differs from the call log's in two ways.
  Its queue is 1024 deep, where the call log's is 256, because one sync of a
  large connector is a burst. Rows are written in batches, through
  `RecordEvents`. A batch is stored whole or not at all, so the writer
  turns away, before its queue, an event the store would refuse and one
  whose detail is over 4 KiB, a detail the store bounds by nothing: each is
  dropped alone, and the log counts it beside a full queue's (amended
  2026-12-22, wayfindr-mhak). Should the two writers come to differ only in
  the row they write, they are one.
- **Retention.** `[events] retention` follows `[calls] retention`
  ([0014](./0014-call-log)): a duration that must not be negative, `"2160h"`
  (90 days) by default, applied at the next prune. `"0s"` turns the event
  log off: nothing is recorded and nothing is pruned. `[events]` has the
  one key.
- **Versions are pruned by a retirement timestamp.** `retired_at` is NULL
  while a version is the catalog's, and a current version is never deleted.
  The sync that replaces or removes a version sets `retired_at`, in the same
  transaction, and removing a connector retires its versions instead of
  deleting them. The event log's prune deletes a version once it has been
  retired for `[events] retention` and no retained call or event references
  it by user, connector, and definition hash; a change event's previous hash
  counts as a reference. The delay is the whole race guard, and it needs no
  tracking of what is in flight: a call can reference only the catalog's
  current version, and a change event is queued moments after the sync that
  retired the old one, so once a version qualifies, nothing that could
  reference it is still in flight. That holds while the retention exceeds the
  length of any call, because a call's row is written when the call ends;
  the key has no floor, so a shorter retention is not a guard (corrected
  2026-12-23, wayfindr-mhak). The maintainer chose this on 2026-12-19,
  over a two-phase protocol that marked candidates first and waited for
  in-flight calls and queued records. A reference is never by tool name: the
  call log clips the name an agent wrote, and a version's definition carries
  the exact one. A referenced version is kept even when call pruning is off,
  so with `[calls] retention = "0s"` the versions its calls name stay as
  long as the rows. With `[events] retention = "0s"` nothing is pruned.

## Considered options

- **Pruning versions by a two-phase protocol that waits for in-flight
  calls.** Mark the candidates first, then delete once no call is in flight
  and no record is queued. It needs a count of in-flight calls that nothing
  else keeps, and a way to know the writer's queue holds no row that could
  name the version. A retired version waits out the retention anyway, and
  the maintainer chose the timestamp on 2026-12-19. Rejected.
- **Deleting a connector's versions when the connector is removed.**
  Retained calls still name those definitions, and a row whose hash resolves
  to nothing is what a version exists to prevent. A connector that comes
  back, by its old name, finds its definitions current again. Rejected: the
  versions are retired, and leave by the rule every version leaves by.
- **Detecting change by the content hash only.** That is today's rule, and
  it is the silent change the feedback named. A schema, a `required` list,
  an `outputSchema`, or annotations change what `call_tool` validates and
  what class a tool has, and none of them changes the embedded text. The
  content hash keeps the one job it is right for, deciding when to re-embed.
- **An event log with no off switch.** The call log has one, and
  `[events] retention` follows `[calls] retention`. The store is the owner's,
  and an owner who keeps no local record of what agents did should be able
  to keep none of what changed. Without the switch, events would always be
  written, and the owner could only shorten how long they stay. Rejected.
- **Recording events in the daemon log only.** That is what happens today,
  and it is the problem. A sync's line, `catalog synced`, is a count at the
  debug level, which the default level leaves unwritten, and it names no
  tool. A log line is the daemon's own message: written to a file only by a
  daemon in the background, read with `wayfindr logs`, kept under no
  retention the owner sets, listed by no connector or kind, and joined to
  nothing, since an approval's id can be given to a later entry again.

## Consequences

- The owner can read back what changed around the calls: every tool a sync
  added, changed, or removed, with what changed in it; every connector;
  every client token and OAuth grant; every secret and credential; and every
  approval answered, joined to the calls it held. And a call reads against
  the exact definition it ran under, for as long as both are kept.
- A change that was silent is an event: a new schema, `required` list,
  `outputSchema`, or annotations is reported and keeps the tool's embedding,
  and a changed description is reported and clears it, as before.
- A tools list that hides a tool is a removal in the log. The definition
  leaves the catalog at once and stays in the history as a retired version,
  as a removed tool's does. A profile or a project scope hides per request
  and changes no catalog, so it makes no event; its refusals are in the call
  log ([0010](./0010-project-scopes), [0011](./0011-named-profiles)).
- The history costs storage, bounded by the retention and by the references.
  A version costs its definition's bytes. One is kept for every definition a
  connector serves now, for `[events] retention` after it stops being
  current, and then for as long as a retained call or event names it. With
  the defaults a replaced version lives at least 90 days past its
  retirement, and longer beside a kept call; with call pruning off, a
  version a call names stays as long as the row, with no bound. An event is
  one row with a bounded detail, kept for `[events] retention`.
- History begins at this decision. No change before it has an event, and the
  first versions are the catalog's as it was at the upgrade, seeded with no
  events. A definition replaced before then is gone, so a row that names it
  reads as missing (corrected 2026-12-23, wayfindr-zbpm), and a row logged
  before 2026-12-19 has no hash to resolve.
- The queue's bound is 1024. One sync of a large connector is one burst, and
  a larger one, or a store that is slow, drops events rather than slow a
  sync. Under a burst the log may miss events, and the daemon log says how
  many.
- Nothing an agent sees changes. The two meta-tools and `/mcp` answer as
  before, and a sync's diff goes to the event log alone.
- The trail is still not tamper-evident, and an event or a version can be
  edited or removed by anyone who can edit the store, with nothing to show
  it. An event names things, connectors, tools, tokens, and secrets, and
  that is all it holds.
- Follow-ups, not part of this record: an export sink, so that the trail can
  leave the machine, which is where a hash chain over the rows would mean
  something.
