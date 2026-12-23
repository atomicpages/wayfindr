# §9 Security checklist

Part of the [Wayfindr technical design](../design.md). Go code cites this file
as "design §9".

- Credentials never cross the client boundary. Search results and errors carry
  definitions and links only.
- Constant-time comparison of the bearer token. Loopback-only bind, enforced at
  validation. Host and Origin guards as in [§7.7](7.7-httpd.md).
- The client token goes only to the daemon that holds this data directory's
  daemon lock with the configured `server.listen` (`daemonctl.Verify`,
  [§7.9](7.9-cli.md); wayfindr-zvjw). The shim and every admin command check it
  before every new connection (`Target.Transport`), not only before a session's
  first, since after a daemon restart a client simply dials again. So another
  local user who takes the port while the daemon is down gets neither the token
  nor a secret's value: the lock is in the user's 0700 data directory. A
  `/healthz` answer alone proves nothing. Residuals: the daemon exiting and the
  port being taken between a check and its dial (milliseconds); and a daemon
  that took the lock but then failed to bind a port someone else held, between
  its lock and its exit (milliseconds, but repeated each time a service manager
  restarts it; wayfindr-appz). A client set up for HTTP with the token in its
  environment trusts whatever answers; the public security guide says so.
- OAuth: `state` is single-use with a TTL. PKCE S256. Issuer checks (RFC 8414 /
  RFC 9207), opt-out only per connector and logged on every use. Resource
  indicators. No token is ever sent to a URL other than the `resource` it was
  bound to.
- Redirects: an upstream request is refused before dialing if its origin is not
  the connector's ([§7.2](7.2-upstream.md)), so no redirect or SSE `endpoint`
  event carries a connector's headers, token, or client certificate elsewhere.
  Token, device authorization, and registration requests follow no redirect at
  all: they carry secrets in the body.
- Sealed storage with row-bound AAD. Key-file fallback is mode 0600 and warned.
  The daemon refuses to generate a key over existing ciphertext.
- DPoP keys ([§7.3](7.3-auth.md), RFC 9449): an auth flow's private key is
  sealed inside its token blob (`dpop_key`), so it is replaced and deleted with
  the token and never stored on its own; an unattended grant's lives in memory
  only. Proofs carry only the public JWK. Keys and proofs are never logged, and
  the DPoP header is a header value like any other.
- Client authentication keys ([§7.3](7.3-auth.md)): a `signing_key.key` is a
  template, so `connector add`/`edit --signing-key` store it as a sealed secret
  and the config holds only its reference. It is resolved and parsed per use,
  never cached outside the Registration and never logged; a parse error never
  quotes the key. A client assertion lives 60s with a fresh `jti`.
  `client_secret_jwt` sends only an HS256 JWT, never the secret.
- Client certificates ([§4](4-configuration.md), `internal/httpclient`):
  `cert_file`/`key_file` are read from disk at each handshake after they change;
  the key file's mode is the user's to keep (the public docs say 0600; Wayfindr
  doesn't check it). A `tls.key` is a template, usually a sealed secret,
  resolved when the client is built. A certificate that fails to load is
  `tls_handshake`, a `ca_file` that fails is `tls_untrusted`; neither error
  quotes key material.
- Unattended grants: the token and its DPoP key live in `unattendedTokens`'
  memory only and are never stored, so no credentials row exists for such a
  connector (by construction: `unattendedTokens` never touches the credentials
  module). An assertion (file or value) is read per grant, never kept, and never
  quoted in an error.
- Device code: the verification URI (and the complete one) is shown or opened
  only if it is `https`, or `http` on a loopback host (`httpsOrLoopback`); any
  other fails the flow as `malformed_response`, so a hostile metadata document
  can't send the user to a phishing page for the user code.
- Upstream schemas cannot trigger fetches (no remote `$ref`).
- The web console ([§7.10](7.10-webui.md), ADR 0016): the bearer token never
  reaches the browser; a login code is single-use, lives 60s, and travels in the
  URL fragment only. The session cookie is `HttpOnly`, `SameSite=Strict`,
  `Path=/ui`, in memory. Every form carries the session's CSRF token, compared
  in constant time, on top of the same-origin `Origin` check. Pages are
  `html/template` (upstream text is escaped), sent with a CSP that allows no
  inline script or style and no framing, and `no-store`. The console only calls
  the admin API. It adds connectors (ADR 0017) and never edits or removes one. A
  sign-in redirect goes to an http(s) authorize URL only.
- Writing the config: the user, the CLI, and the daemon
  (`POST /admin/connectors`, `PUT /admin/server/public-url`, and
  `PUT /admin/server/oauth`, default token only) write `wayfindr.toml`, each
  with `newfile.Replace` against the bytes it read. A command connector runs a
  program, so the console never adds one from a single form post: it shows the
  exact argv and environment and waits for a confirm carrying a single-use,
  5-minute token bound to the session. The pending spec, secret values included,
  lives only in the daemon's memory and never reaches a page; a refused form is
  shown again without its secret values. Secret values in the add body are
  stored sealed and never written to the file or logged.
- Testing a cloud agent's path (`POST /admin/remote/test`, default token only,
  ADR 0021): the body holds a remote token's value, which `daemon`'s
  `remoteTester` sends as a bearer to `server.public_url`'s `/mcp` and nowhere
  else. It is never stored or logged, and neither are the URL's query, a
  redirect's `Location`, or any answer's body. The test follows no redirect,
  reads at most 1 MiB of an answer, and ends after 10 seconds. A second probe
  without a token detects a proxy that makes internet traffic look local
  (`proxy_treats_remote_as_local`). The OAuth form of the test (ChatGPT)
  sends no token at all: only the tokenless probe and two GETs of the
  metadata documents, under the same limits.
- Wayfindr's authorization server (ADR 0022, [§7.11](7.11-oauthserver.md)):
  off unless `[server.oauth] enabled`, and off its routes answer as before,
  byte for byte. On, its public routes and the `/mcp` challenge answer a
  remote request only through the tunnel (the issuer's `Host`, or a loopback
  `Host` with a forwarding header), so a DNS-rebinding page, with its own
  `Host` and no forwarding header, still gets the 404 and can't read
  `public_url`. Nothing reachable through the tunnel can grant access: the
  public `/oauth/authorize` only checks a request and keeps it pending, and
  only the console's approve page, on the loopback address, with a session,
  the same-origin `Origin`, and the CSRF token, makes a code. A `client_id`
  not in `clients` is refused before any fetch or pending entry. The
  authorization endpoint accepts a request only while the user has armed it
  from the console (Connect, 10 minutes), so a stranger can't queue a request
  at other times. Nor can a stranger keep the user's out: authorize never
  consumes the arm, so a stranger's valid requests (the client ID and
  `redirect_uri` are public) only sit beside the user's, at most 8, until the
  console claims one. The claim is the user's signed-in approve page, which
  only the user's own browser reaches with the id, by following the `302`; it
  ends the arm and drops every other pending authorization, so a stranger's
  request is never answered after it. The console cookie is `SameSite=Strict`
  and the approve page without a session claims nothing, so a site that opens
  the approve page with a stranger's id claims nothing by itself; only the
  user's click on the Continue page's Continue does, and that page says to
  continue only after selecting Connect in an app and to close a tab the user
  didn't open. Should the user continue anyway, the claim fails closed: the
  server counts the requests that became pending during the arm, and with more
  than one (the stranger's and the user's own) `Approve` refuses
  (`ErrContested`, a 409) and the page offers only Deny, so a stranger's
  request costs a retry, never a grant. A stranger who floods more than 8
  requests in the seconds before the user's claim can evict the user's, which
  likewise costs a retry. Turning OAuth off or on, changing `public_url`, or
  changing `clients` disarms the server (`Disarm`): the arm, the pending and
  claimed requests, and codes not yet exchanged go, so none survives a toggle. Only a top-level navigation passes authorize:
  with `Sec-Fetch-*` present it must be `navigate` to a `document`, and a
  prefetch or prerender is refused. Consent phishing, an attacker
  sending the user a request they started themselves, is narrowed to the
  minutes after the user's own Connect; the approve page shows when the
  request started, the IP the tunnel reported (the last `X-Forwarded-For`
  entry, the one the nearest proxy appended; no vendor header, which a browser
  could send itself; shown, never trusted), and a fixed warning to deny a link
  someone sent or a tab the user didn't open. Whether the client binds `state` to the user's own
  browser is the client's affair and isn't verified. CIMD
  documents are fetched through `httpclient.PublicOnly`, whose dialer refuses
  every address that is not public (the list is in
  [§7.11](7.11-oauthserver.md)) on the resolved address at connect time, with
  no redirect and a size and time limit, and cached. PKCE S256 is required,
  client authentication other than `none` is refused, `resource` and
  `redirect_uri` match exactly, and `iss` is on every authorization response.
  Codes and refresh tokens are spent by their first use, and one presented
  again after it was spent revokes its grant (a refresh token only after a
  30-second grace, for concurrent refreshes); access tokens expire (limits in
  [§7.11](7.11-oauthserver.md)). Tokens are stored as SHA-256 digests only. A
  grant is bound to `<public_url>/mcp` and to its client being allowed, so a
  changed public URL, or the client removed from `clients`, suspends it;
  reverting the change restores it. Codes, tokens, verifiers, challenges, and
  `state` are never logged; error pages and token errors echo no input.
- Approval gates (ADR 0024, [§7.6](7.6-gateway.md)): a remote client token or an
  OAuth grant can hold some of its calls until the owner answers. *Protected:*
  an agent that reaches Wayfindr only through a remote token or grant, through
  the tunnel: it can't reach `/admin/` or `/ui/` (loopback only, §7.7), so it
  can't approve its own call, however it is prompted, and no client message,
  elicitation, or `input_required` answers one. The owner sees the arguments as
  the gateway holds them (`redact.Visible`), and an approval binds the client
  token instance (name and creation time, so a token created again under a
  revoked name inherits nothing), the tool, and a digest of the arguments; it is
  spent by the next matching call, even a failed one. A gated call whose
  arguments repeat a key (keys that look alike by case or Unicode form included) or aren't valid
  UTF-8 is refused, so the digest is of what the upstream reads, and so is one
  whose arguments are over 64 KiB or 32 levels deep, which bounds what the
  owner reads and the queue holds. A resumed `input_required` skips the gate,
  but its state is bound to the instance and taken once, and only by the
  process that sealed it (its boot id), so a restart, which forgets the spent
  states, can't replay it. Entries that no longer parse
  gate every call of the client (fail closed). At most 8 live entries per
  client, refusing the ninth rather than evicting; arguments live only in the
  in-memory queue, never stored or logged by the gate, and a restart drops
  it. (Amended by [0026](../../adr/0026-sealed-capture.md): with capture on
  for the tool's class, a held call's arguments are kept sealed in the call
  log, like any other captured call's, as a record of the call; the queue,
  its grants and denials, is still never stored.)
  *Not protected:* a local agent, which can approve its own calls with the
  default token the admin API accepts (so `--approval` is refused on a token
  that isn't remote, by the CLI and by the admin API); an upstream that labels a
  destructive tool read-only (class entries trust its annotations; name the
  tool); an owner who approves a bad call; what the upstream does with an
  approved call. The arguments are shown in full and unredacted (console, CLI,
  `GET /admin/approvals`; `redact.Visible` only escapes invisible characters
  and runs of spaces, and the console and CLI show them decoded, keys sorted),
  so a secret in one is shown and the listing is
  sensitive; only the owner reaches it (the default token, or a console
  session). *Not bound:* the entries are fixed at creation and
  never edited; expiry is checked on access, so `expired` is best effort.
- Log redaction: header values, tokens, codes, secret values, what an agent
  or an upstream sent, and URL query
  strings are never logged. The values of a connector's `${…}` references (url,
  headers, args, env) are masked as the reference wherever they sit, a url's
  path included: `redact.Values`, built by `config.Mask` where the templates are
  resolved, applied in upstream's and auth's error text and in discovery's logs.
  `credentials.resource` stores the url's SHA-256, and OAuth metadata naming
  such a value is not cached (wayfindr-wt2v).
- The call log keeps no arguments or results in the clear (ADR 0014,
  amended). A row holds
  the call's metadata and, beside it, three things: the error text of a call
  that did not end `ok` (one line, `redact.Printable` and `redact.URLQueries`,
  at most 500 bytes); the sizes of the arguments and of the result; and their
  fingerprints, each the first 16 bytes of an HMAC-SHA-256 under a key derived
  from the master key ([§7.1](7.1-secrets.md)), bound to the user, the
  connector, and the tool. A fingerprint matches only within that scope: it
  shows that the same call was made again and reveals nothing about the
  arguments or the result. It is keyed, not a plain hash, because a copy of
  the store is a lesser secret than the master key: someone holding the store
  alone must not be able to confirm a guess at an argument such as `{"id":
  123}` by hashing it. Another master key never reproduces a fingerprint. The
  count of matching requests is computed per listing ([§6](6-store.md)) and
  never stored, and neither the fingerprints nor the sizes leave the row for
  the usage report or the operator metrics ([§7.8](7.8-daemon.md) steps 11 and
  13). The other new columns are the server's reading of the call (the token
  instance and the door), the catalog's (the class and the definition hash),
  and ids (the chain and the approval); none holds anything a client sent
  beyond the names the older columns already did. Everything is deleted with
  its row. The console renders the error text escaped, like every upstream
  text.
- The event log (ADR 0027, [§5](5-data-model.md), [§6](6-store.md),
  [§7.8](7.8-daemon.md) step 7) holds no secret value, no token value, no
  credential, and no argument. Each row is when, its kind, the connector, a
  subject (a tool, connector, token or grant, secret, or approval id), for
  a tool event the definition hash and for a change the previous one, and
  a detail the daemon builds from names, ids, hashes, classes, and short
  lists. `CheckEvents` is the store's whole rule for an event, run before
  the database on both drivers: the kind, a detail that is a JSON object
  with no `\u0000` escape, and hashes that are empty or 32 bytes. The
  daemon's writer runs the same rule before an event's queue, since a
  batch is stored whole or not at all, and drops a detail over 4 KiB the
  same way; each drop is counted, never logged with its content. The one
  digest is an approval event's argument fingerprint, keyed as a call
  row's is (above) and copied from the entry the way the call log row's
  was, so it joins the event to the calls its entry held by the approval
  id and creation instant and confirms no guess at the arguments. A token
  event carries a token's name, kind, connectors, and creation time,
  never its value or its digest; a secret event, its name; a credential
  event, the connector and the kind of grant. A tool version holds a
  definition, which is the upstream's published text (its `tools/list`,
  what `search_tools` returns), the class the upstream's annotations gave
  it, and times. Neither is sealed, and neither needs to be: by them a
  copy of the store confirms no guess at an argument. *Not protected
  against:* a local process running as the user, which holds the default
  client token and can edit the store, so it can edit or remove any event
  or version, with nothing to show it; and an upstream that relabels a
  tool, since a version's class and a tool event's come from its
  annotations. The log is not complete: a full queue (1024) drops an
  event rather than slow a sync, a detail over 4 KiB is dropped, and
  `[events] retention` removes the rest. The operator metrics and the
  usage report carry no event (steps 11 and 13).
- Capture (ADR 0026): with `[calls] capture` on for a tool's class, a call
  to a tool of that class keeps its arguments, as sent, and its result, as
  the agent got it (a result only for a row that ended `ok` or
  `tool_error`), each sealed with the master key through `secrets.Sealer`
  before the row is queued, so only ciphertext is ever queued or stored,
  and bound to its row and to its field by
  `secrets.AAD("calls", userID, id, "args")` and the same with `"result"`
  ([§7.6](7.6-gateway.md) Call recording): a blob copied into another row,
  under another user, or into the other field of its own row fails to open,
  with `secrets.ErrOpen`. Each payload is cut at `calls.capture_max_bytes`
  on a UTF-8 boundary, the row's cut flag set; a content block that is not
  text is replaced by its type and size before the copy is encoded, so no
  image or resource bytes are stored; and the agent's response is never
  changed. The store holds the blobs as opaque bytes and never opens them
  ([§5](5-data-model.md), [§6](6-store.md)): `ListCalls` never selects
  them, `GetCall` is the one read that returns them, and only
  `GET /admin/calls/{id}` carries one, for the requested row alone (the
  listing and the other rounds of a chain stay metadata-only), opened
  through `admin.Options.OpenPayloads`, a function the daemon passes from
  the gateway's `OpenPayload` since `admin` imports no sealing package; the
  AAD's layout is written in `gateway` and nowhere else. A blob that fails
  to open is a fixed 500 (`call payloads unavailable; see the daemon log`)
  with no partial data, and the daemon log gets the call's id and a reason
  from a closed set, `tampered` (it failed to authenticate: altered,
  truncated, or sealed under another master key), `unknown_format` (a
  version byte this build can't open), or `open_failed` (anything else), and
  never the error's text, which could quote what the agent sent.
  *Protected against:* someone who obtains a copy of the store without the
  master key, who reads none of it and confirms no guess at it (the
  fingerprints are keyed with a key derived from the master key,
  [§7.1](7.1-secrets.md)). *Not protected against:* a local process
  running as the user, which holds the default client token and so can
  open any payload through the admin API, as it can read a pending
  approval's arguments, and could call the same tool itself (a scoped
  client token is refused by the admin API, and a remote client can't
  reach it); and an upstream that labels a destructive tool read-only,
  since capture is by class and classes come from the upstream's
  annotations. The trail is still not tamper-evident: the owner controls
  the store and the key, and nothing shows that a row, its payloads, or
  its cut flags were changed or removed. Payloads are cleared after
  `calls.capture_retention`, before their rows, by a prune that runs
  whatever the settings are ([§7.8](7.8-daemon.md) step 7); the row keeps
  `captured` and reads `expired`. Neither a payload nor a fingerprint
  reaches the daemon log, the operator metrics, or the usage report: the
  metrics get a six-field view of the row (`callLabels`, step 13) and the
  report a call's client and outcome only (step 11), and the gateway's two
  capture warnings name a Go type, or the connector and the tool, never
  content. The error excerpt is unchanged: a call that did not end `ok`
  keeps it with capture on or off.
- Usage report (ADR 0020, [§7.8](7.8-daemon.md) item 11): the only outbound
  request that goes to neither an upstream, an authorization server, the
  embedding provider, nor an allowed client's metadata document (ADR 0022). Off
  unless `[telemetry] enabled`; `DO_NOT_TRACK` and non-release builds block it.
  It carries counts and allowlisted names only (`internal/telemetry`): never a
  connector, tool, profile, scope, or token name, a URL or host (an embedding
  host is `local`, a public provider's name, or `other`), arguments, results, or
  error text. The install ID is a random UUIDv4 in `<data>/telemetry-id`,
  written only once telemetry runs. The request carries no credential and no
  header beyond `Content-Type` and `User-Agent`, and ignores the response body.
- Operator metrics (ADR 0025, `internal/metrics`): a second opt-in outbound
  request, to the operator's own `[metrics] endpoint` and nowhere else. Off
  unless `[metrics] enabled`, and then only with an `endpoint`; nothing is
  recorded while off (a nil sink). `DO_NOT_TRACK` does not apply: it governs the
  usage report, and this destination is the operator's choice. Metadata only,
  at ADR 0014's bar: names, counts, and times, never arguments, results, error
  text, a token's value, or a client's asserted name. The labels are the
  connector, the client token's name, the result, an error Kind (closed set),
  and at `detail = "detailed"` the tool. A connector or tool name that
  matches nothing configured is recorded as `unknown`, so an agent can't mint
  series by guessing names. *Not protected:* the names themselves reach the
  endpoint's operator (a hosted backend sees connector, token, and tool names);
  `headers` are credentials sent to that endpoint, and a plain `http` endpoint
  off the machine sends them in clear. The export client follows no redirect (a
  redirect is a failed export), a failure is logged at warn and never retried
  before the next interval, and no export touches a call, search, or sync: the
  SDK aggregates in memory and the periodic reader sends off the request path.
  `headers` values resolve through `${secret:…}` and `${env:…}` like a
  connector's and are never logged: a failed export's error, which quotes up to
  4 KiB of the response body (a proxy may echo the request's headers in it), is
  masked with the resolved values (`Options.Redact`, `config.Mask`) before the
  warning. When metrics are turned off, or the endpoint or a header value
  changes (a secret set included), the old exporter is discarded without a
  final export, so nothing more reaches the old endpoint or the old
  credential's holder; only a change of `interval`, `timeout`, or `detail`
  flushes it, to the same endpoint. That flush runs in the background, and a
  later change that turns metrics off or moves the endpoint or a header value
  before it ends cancels it: no export starts under it, and one in flight is
  aborted (*not protected:* a request already fully sent may still be
  processed). Shutdown waits for such flushes only until its drain budget
  ends, then cancels them. The `OTEL_*` environment variables can't
  redirect, re-label, or reshape the export: the endpoint, headers,
  temporality, aggregation, compression, TLS config, resource, and exemplar
  filter are all set by `internal/metrics` over them ([§7.8](7.8-daemon.md)
  step 13), and the process environment is never modified. OTel's global
  logger and error handler are silenced (`internal/metrics`' `init`), because
  the exporter logs a malformed `OTEL_EXPORTER_OTLP_HEADERS` pair, its value
  included, raw to stderr, past the daemon's logger and its redaction; the
  daemon's own export warnings still go through its logger, masked.
  Cardinality is bounded by the config, plus
  one series per tool per connector at the detailed tier, with the SDK's
  per-instrument limit as the backstop.
- A failed sync's error is stored for `status` to display, so the catalog Syncer
  redacts its URL query strings (`internal/redact`) before `ApplySync` stores it
  ([§7.4](7.4-catalog.md)).
- Single writer: only the daemon writes the store, and the daemon lock keeps it
  to one daemon per data directory ([§7.8](7.8-daemon.md)). `init` runs before
  any daemon exists. `init` refuses to run while a daemon is listening.
