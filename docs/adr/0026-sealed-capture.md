# 0026 — Keep a call's arguments and result, sealed with the master key, when the owner turns capture on for a tool's class

Status: Accepted (2026-12-21). Amends the call-log decision of
[0014](./0014-call-log) and the "arguments stay in memory" line of
[0024](./0024-approval-gates-on-remote-clients). Amended:

- 2026-12-22 (wayfindr-zt9j), corrected: where the record was silent or loose
  about its own decision, it now says what the code does: the arguments are
  kept as the raw bytes sent, not encoded as JSON; a non-text content block's
  size is the length of its own JSON encoding, and `result_bytes` measures
  the result before any block was replaced; what a row keeps when its id
  can't be minted or its result fails to encode; a cap that isn't positive
  falls back to the default as a guard; the cut flags are present only when
  true; the labels `wayfindr calls show` and the console put on a cut
  payload, and the console's `kept`; and that a captured call pays for its
  capture on the request path.
- 2026-12-22 (wayfindr-pa79): while the call log is off, the gateway seals
  nothing. It sealed a captured call's payloads for a row the call log then
  dropped.
- 2026-12-22 (wayfindr-ycba, wayfindr-8h1g): when a payload fails to open,
  the daemon log carries a reason from a closed set, `tampered`,
  `unknown_format`, or `open_failed`, beside the call's id, where it carried
  the id alone.

## Context

The call log ([0014](./0014-call-log)) records every `call_tool` call: who
made it, which tool it resolved to, how it ended, and, since 2026-12-19,
whether the same call was made again. It keeps no arguments and no results. A
[comment](https://www.reddit.com/r/mcp/comments/1yag0b9/i_made_a_local_mcp_gateway_with_builtin/19tihk3j084n4/)
on the r/mcp post about Wayfindr says why that falls short:

> Arguments and results are the whole point of an audit; storing only the call
> name tells you that something happened, not what it did or whether it did it
> twice. At minimum store the resolved target, the idempotency key, and the
> read-back, not the raw arguments. You can record the effect without storing
> secrets.

[0014](./0014-call-log), as amended on 2026-12-19, answers the first of the
three and cannot answer the other two. A row names the resolved target, by
class and definition hash, and its fingerprints show when a call was made
again. But `tools/call` carries no idempotency key, so there is none to
record, and Wayfindr doesn't know what a tool's result means, so it can't pick
a read-back out of one. The one general way to say what a call did is to keep
what was sent and what came back.

[0014](./0014-call-log) kept them out because they hold the user's data, and
because storing them would make the store a copy of everything an agent
touched. That still rules out plaintext. Redaction by field name doesn't
rescue it. A rule names the fields it believes are secret, and Wayfindr
doesn't know the tools it calls: one field is a secret under a tool and plain
text under another, and a secret can sit in a document body, a prompt, or a
URL, under any name at all. Every rule list is a guess, and a miss leaves a
secret in the store in clear. So a payload is kept sealed or not at all.

Three things exist to build on:

- **The master key and `secrets.Sealer`.** The daemon already seals secrets,
  OAuth tokens, and a call's request state with AES-256-GCM under the master
  key ([0006](./0006-toml-config)), and `secrets.AAD` binds a sealed value to
  its row, so one copied into another row fails to open. The key is never in
  the store.
- **The admin API, which only the owner reaches.** It answers loopback
  requests only, with the default client token or a console session. A scoped
  client token is refused, and a remote client can't reach it
  ([0016](./0016-local-web-console), [0021](./0021-remote-client-tokens)).
- **The call log's writer.** The gateway hands each call to a queue and
  returns, and one writer stores the calls off the request path
  ([0014](./0014-call-log)), so storing a row never slows a call. Capture
  keeps the queue for ciphertext only, so it seals before the row is queued,
  on the request path; what that costs is stated under Sealing (corrected
  2026-12-22, wayfindr-zt9j).

## Threat model

- **Protected against:** someone who obtains a copy of the store without the
  master key. Payloads are sealed, and each is bound to its row and to its
  field, so the copy holds none that can be read, and a blob copied into
  another row, or into the other field, fails to open. The copy can't confirm
  a guess at a payload either: opening one takes the key, and the
  fingerprints are keyed with a key derived from it
  ([0014](./0014-call-log)).
- **Not protected against:** a local process running as the user. It holds the
  default client token, so it can open any payload through the admin API, as
  it can read a pending approval's arguments
  ([0024](./0024-approval-gates-on-remote-clients)). It could call the same
  tool itself. A scoped client token is refused by the admin API, and a remote
  client can't reach it.
- **Not protected against:** an upstream that labels a destructive tool
  read-only. Capture is by class, and classes come from the upstream's
  annotations, so that tool is not captured under `@write`, as it is not gated
  under `@write`.

The trail is still not tamper-evident. The owner controls the store and the
key, and nothing in the trail shows that a row, its payloads, or its cut flags
were changed or removed.

## Decision

**Capture is opt-in, and what it keeps is sealed with the master key.**

- **Off by default, like the usage report and the operator metrics.**
  `[calls] capture` lists the tool classes to capture: `@read`, `@write`, and
  `@destructive`, in the spelling tools lists and approval entries use. Each
  class covers only itself, as an approval entry does and unlike a tools list
  ([0009](./0009-tool-policy-in-the-gateway)), where `@write` includes
  `@read`. The default is empty. Nothing is captured until the owner lists a
  class, as the usage report ([0020](./0020-opt-in-usage-telemetry)) and the
  operator metrics ([0025](./0025-operator-metrics-otel)) send nothing until
  the owner turns them on. An entry that isn't a class is a config error.
  Capture needs the call log: while `[calls] retention` is `"0s"`, nothing is
  recorded, payloads included, and the gateway seals nothing (amended
  2026-12-22, wayfindr-pa79: it sealed a captured call's payloads anyway, for
  a row the call log dropped).
- **Eligibility: a resolved class.** Only a call whose catalog lookup
  succeeded has a class ([0014](./0014-call-log), amended 2026-12-19). The
  gateway settles whether a call is captured as soon as the lookup succeeds,
  before the class policy, the validation, and the approval gate can refuse
  it. So a call refused after that point keeps its arguments, a held approval
  included. A call refused before the lookup stays metadata-only too, whether
  for a missing or unqualified name, a connector the client token leaves out,
  or a tool hidden by name; so do a tool missing from the catalog and a
  lookup that fails. The checks before the lookup stay as they are, and
  nothing is looked up just for auditing: a hidden tool is never read for
  capture.
- **The row.** `calls` gains `args_sealed` and `result_sealed`, the sealed
  payloads; `args_cut` and `result_cut`; and `captured`, set when the row's
  payloads were sealed. `captured` outlives the blobs, so a row can say that
  it was captured and that its payloads are gone.
- **What is kept.** For a captured call, the arguments as sent: the raw
  bytes of the `arguments` the agent sent, not encoded again, with absent and
  `null` kept as an empty payload, as the call path reads them (corrected
  2026-12-22, wayfindr-zt9j). The result is the SDK's JSON encoding of a
  separate copy of the result as the agent got it, an `isError` result
  included. That is the encoding `result_bytes` measures a result by, not the
  bytes on the wire, which wrap it in the JSON-RPC envelope. Before the copy
  is encoded, each content block that is not text is replaced by a text block
  naming its type and its size in bytes, the length of the block's own JSON
  encoding, so its bytes are not copied into the store:
  `[image content block, 1398153 bytes]`. `result_bytes`, though, measures
  the result as it came back, before any block was replaced, so the two
  lengths differ whenever one was (corrected 2026-12-22, wayfindr-zt9j). The
  agent's response is never changed. A refusal and an `input_required` result
  have no upstream result to keep, so their rows keep only the arguments. A
  captured call that supplied no arguments is still told apart from one whose
  payloads have expired. Should the copy fail to encode, which is not
  expected, since the gateway has already encoded the result once, for
  `result_bytes`, the row is recorded without its result, in the shape a
  refusal's row has: arguments sealed, no sealed result, `captured` set, so
  it reads `on`. One warning names the Go type that failed and the call's id,
  never content (corrected 2026-12-22, wayfindr-zt9j).
- **Size.** Each payload is kept up to `capture_max_bytes`, which is `65536`
  (64 KiB) by default and must be from 1 KiB to 1 MiB; the config refuses
  any other value. Were the gateway handed a cap that is not positive, which
  no config can produce, it would fall back to the default: that fallback is
  a guard, not a setting (corrected 2026-12-22, wayfindr-zt9j). A larger
  payload is cut to the longest prefix that ends on a UTF-8 boundary within
  the limit, and the row's cut flag for its field is set. A prefix may be
  invalid JSON.
- **The error excerpt stays as it is.** A call that did not end `ok` keeps its
  error text, cleaned and cut to 500 bytes, exactly as
  [0014](./0014-call-log) amended on 2026-11-12, with capture on or off. It
  is the only explanation a `tool_error` row has: the row's Kind and Case are
  empty. An `isError` result is sealed with the rest of the result when
  capture covers the tool's class. Ending the excerpts was considered and
  declined by the maintainer on 2026-12-19, since it would be a breaking
  change to `wayfindr calls` and the console that the feedback didn't ask
  for.
- **Sealing.** Each payload is sealed with the master key, through
  `secrets.Sealer`, and bound to its row and to its field, so a blob copied
  into another row, or into the other field of its own row, fails to open.
  The gateway mints the row's id when the call ends, so that it can seal
  before queueing; the store keeps an id it is given and generates one only
  when there is none. If minting the id fails, which is the system's random
  source failing and is not expected, the call is recorded all the same:
  without an id, which the store then generates, and with nothing sealed and
  `captured` clear, so the row reads `off`. One warning is logged, naming the
  connector and the tool, and the call itself is not affected (corrected
  2026-12-22, wayfindr-zt9j). Only ciphertext is ever queued or stored.
  Plaintext exists only in the request's memory. Sealing runs on the request
  path, once the call ended and before the row is queued, and so does the
  encoding of the result's copy. For a captured call that costs tens of
  microseconds: about 40 µs to seal 64 KiB on one machine and 15 µs on an
  Apple M2 Max, with the encoding of the same order. A call that is not
  captured pays none of it (corrected 2026-12-22, wayfindr-zt9j).
- **Who opens a payload.** Only the admin API, through a function the daemon
  passes it, since `admin` must not import the sealing package.
  `GET /admin/calls/{id}` is the only route that carries a payload, and only
  the requested row's: the listing and the other rows of a chain stay
  metadata-only. Beside the call, it returns `capture` (`on`, `expired`, or
  `off`), `args_cut` and `result_cut`, each present only when true (corrected
  2026-12-22, wayfindr-zt9j), and, when there is one, a `payload` with
  `arguments` and `result` as JSON strings, each left out when absent. A blob
  that fails to open is a fixed 500 with no partial data. The daemon log gets
  the call's id and a reason from a closed set, `tampered` (it failed to
  authenticate: altered, truncated, or sealed under another master key),
  `unknown_format` (a version byte this build can't open), or `open_failed`
  (anything else), and never an error's text, which could quote what the
  agent sent (amended 2026-12-22, wayfindr-ycba and wayfindr-8h1g: the log
  got the id alone). The console and `wayfindr calls show` decode a complete
  payload to show it, the arguments through `redact.VisibleArguments` as a
  pending approval's are, and show a cut prefix as untrusted text, under a
  label that says it was cut: `Arguments (cut at the cap; the rest was not
  kept):` in `wayfindr calls show`, and `Cut at the capture limit. The rest
  was not kept.` on the console's page for the call (corrected 2026-12-22,
  wayfindr-zt9j). A prefix is never parsed and never embedded as raw JSON.
  `wayfindr calls show` prints the API's word as it is. The console's page
  says `kept` where the API and the CLI say `on`, `expired` as they do, and a
  dash for `off` (corrected 2026-12-22, wayfindr-zt9j).
- **Retention.** `[calls] capture_retention`, `"168h"` (7 days) by default, is
  how long a payload is kept. At startup and then every hour, the payloads of
  every row older than that, by `started_at`, are cleared. The row stays for
  `[calls] retention`, keeping `captured` and its cut flags, so it still says
  it was captured, and reads as `expired`. Deleting a row deletes its
  payloads. The setting must be positive even with capture off, because rows
  logged earlier may still hold payloads, and the prune runs whatever the
  settings are: with `capture` empty, and with `[calls] retention = "0s"`,
  which stops recording but not this. Turning capture off stops new captures
  and leaves the rest to age out.
- **A reload.** `capture` and `capture_max_bytes` apply from the next call,
  and `capture_retention` at the next prune. A call is captured by the
  settings in effect when it started.
- **Held calls.** With capture on for the tool's class, the arguments of a
  call the approval gate holds are kept sealed, like any other captured
  call's. The maintainer chose this on 2026-12-19. The queue itself is still
  never persisted: a restart still drops every entry and the agent's retry
  pends again, as [0024](./0024-approval-gates-on-remote-clients) says. The
  sealed arguments are a record of the call, not a way to resume it.
- **Stated cost: queue memory.** The call log's queue holds up to 256 calls,
  and with capture on each can carry two payloads of `capture_max_bytes` each.
  With the store slow, the queue can hold up to 32 MiB of ciphertext at the
  default cap and 512 MiB at the maximum, besides the seal's own overhead and
  the queue's. The rule of [0014](./0014-call-log) is unchanged: a full queue
  drops the call rather than slow it, and the daemon log says how many.
- **Nothing sealed reaches anything else.** The listing never reads the
  payload columns. The usage report gets a call's client and outcome only,
  and operator metrics get what they got before, never a whole row. Neither a
  payload nor a fingerprint reaches the daemon log, the operator metrics, or
  the usage report.

## Considered options

- **Plaintext payloads with redaction by field name.** Rejected. A rule list
  can't be made right for tools Wayfindr doesn't know (see Context): every
  list is a guess, and a miss leaves a secret in the store in clear, which is
  the copy of everything an agent touched that [0014](./0014-call-log) set
  out to avoid. Sealing keeps a payload without keeping it in clear, so
  nothing has to be guessed at.
- **Capture always on.** Rejected. Sealed or not, it would make every store
  hold what agents sent and got back, unasked. Like the usage report
  ([0020](./0020-opt-in-usage-telemetry)) and the operator metrics
  ([0025](./0025-operator-metrics-otel)), capture is the owner's choice, and
  off until the owner lists a class.
- **Persisting the approval queue.** Still rejected, as in
  [0024](./0024-approval-gates-on-remote-clients). With capture on for the
  class, the call log already keeps a held call's arguments, sealed, which is
  the record the owner lacked. The queue's entries, with their grants and
  denials, stay in memory, and a restart still costs the agent one retry.
- **Ending the plaintext error excerpt.** The excerpt is plaintext, and it
  can quote what the agent sent. With capture on, the sealed result of a
  `tool_error` call carries the same text. Ending the excerpt was proposed,
  and declined by the maintainer on 2026-12-19. It is the only explanation a
  `tool_error` row has, and removing it would be a breaking change to
  `wayfindr calls` and the console that the feedback didn't ask for. It stays
  exactly as it is, capture on or off.

## Consequences

- For each class the owner lists, the owner can read back what an agent sent
  and what came back, within the limits above: at most `capture_max_bytes` of
  each, text kept and other content named by type and size, and each kept for
  `capture_retention`. A call the approval gate held leaves sealed arguments
  even if it never ran, so the owner can see what a call that was denied, or
  that expired unanswered, asked for.
- A copy of the store shows what it shows today: names, sizes, whether calls
  matched, and the error excerpt of a call that did not end `ok`, which can
  quote what the agent sent. It shows no payload, and it can't confirm a guess
  at one.
- A payload holds what the agent sent and what the upstream returned, a
  secret included, sealed. Only the owner can open it, with the default client
  token or a console session.
- Capture doesn't protect against a local process running as the user: it can
  open any payload through the admin API, and it could call the same tool
  itself. A scoped client token is refused by the admin API, and a remote
  client can't reach it.
- Capture trusts annotations. A tool labelled read-only is not captured under
  `@write`, as it is not gated under `@write`, and a capture entry names a
  class only, never a tool.
- The queue's bound grows with capture: up to 32 MiB of ciphertext at the
  default cap and 512 MiB at the maximum, held while the store is slow. Under
  a burst the log may still miss calls, payload and row together, and the
  daemon log says when it did.
- The owner reads less than the agent got. A payload larger than
  `capture_max_bytes` is a prefix that may be invalid JSON, shown as
  untrusted text under a label that says it was cut, and a non-text content
  block is its type and size (corrected 2026-12-22, wayfindr-zt9j).
- A captured call pays for its capture on the request path: tens of
  microseconds of sealing and encoding after the upstream answered, against
  the milliseconds the call already took. A call that is not captured pays
  nothing (corrected 2026-12-22, wayfindr-zt9j).
- Nothing a client sees changes. The agent's response is the same with
  capture on or off, and nothing sealed reaches the daemon log, the operator
  metrics, or the usage report.
- A row logged before capture holds no payload.
- Follow-ups, not part of this record: per-connector capture rules, in the
  grammar of tools lists, and an export sink, so that the trail can leave the
  machine, which is where a hash chain over the rows would mean something.
