# Harness compatibility

This page checks that real MCP clients ("harnesses") work with Wayfindr. It has
two parts:

- **Automated:** `make conformance` runs the MCP conformance suite against the
  daemon's `/mcp` at each client protocol version. Its results are at the end
  of this page.
- **Manual:** a checklist for Claude Code, Codex, and Cursor, each over HTTP and
  over the stdio shim. A person runs it and fills in the results table.

## Automated: `make conformance`

```bash
make conformance   # needs Go and Node.js (npx); not part of `make check`
```

The target builds `bin/wayfindr` and runs `scripts/conformance.sh`, which:

1. Builds `conformancekit` (`internal/testutil/cmd/conformancekit`), a test-only
   helper that never ships in the `wayfindr` binary.
2. Creates a temp dir and points `WAYFINDR_CONFIG`, `WAYFINDR_DATA_DIR`, and the
   `XDG_*` bases into it. It sets `WAYFINDR_SECRET_KEY` to a random key and
   `WAYFINDR_CLIENT_TOKEN` to a random token, so the real home, config, data,
   and OS keychain are never touched.
3. Writes a config with a free loopback port and one stdio connector,
   `fake`, which runs `conformancekit upstream` (a `fakeupstream` server with
   one `echo` tool). Then it runs `wayfindr init` and starts `wayfindr serve`.
4. Starts `conformancekit proxy` on a second port. The suite cannot send an
   `Authorization` header, so the proxy adds `Bearer $WAYFINDR_CLIENT_TOKEN`.
   It keeps the `Host` name and `Origin` the suite sent, so the daemon's
   DNS-rebinding guards are still tested.
5. Waits for `/healthz`, then runs
   `npx @modelcontextprotocol/conformance@0.2.0-alpha.12 server --suite all`
   once for each version: 2025-06-18, 2025-11-25, and 2026-07-28.
6. Stops the daemon and the proxy and removes the temp dir, however the run
   ends.

Each version has an expected-failures file,
`scripts/conformance-baseline/<version>.yml`. Every entry names one check,
`<scenario>:<check-id>`, never a whole scenario, so a scenario that fails by
design for one check still fails the run if another of its checks regresses
(for example the `tools/list` caching-hints check in `caching`, or
`wire-schema-valid` in any scenario). The run fails on any failing or warning
check that is not listed, and on a listed check that now passes. Results (one
`checks.json` per scenario; check IDs are its `id` fields) are written to
`bin/conformance/<version>/`.

Knobs: `CONFORMANCE_VERSIONS="2026-07-28"` runs one version, and
`CONFORMANCE_ARGS="--scenario tools-list"` runs one scenario.

## Manual checklist

### Setup (once)

1. Install `wayfindr` on `PATH` (`make build`, then copy `bin/wayfindr`).
2. Run `wayfindr init`. It prints the config snippet for each harness and
   transport. Keep that output open: the snippets below come from it.
3. Add two connectors to the config that `init` printed:

   ```toml
   # A working connector. `go build -o ~/bin/conformancekit ./internal/testutil/cmd/conformancekit`
   # gives a local fake with one tool, `echo`; any real stdio server works too.
   [connectors.fake]
   command = "~/bin/conformancekit"
   args    = ["upstream"]

   # An OAuth connector you have NOT authorized, so it stays in needs_auth.
   [connectors.linear]
   url = "https://mcp.linear.app/mcp"
   ```

4. For the HTTP rows, export the token in the shell that starts the harness, as
   `init` printed:
   `export WAYFINDR_CLIENT_TOKEN="$(cat <data dir>/client-token)"`.
5. Configure only one Wayfindr entry per harness at a time (HTTP or stdio), so
   you know which transport you are testing.

### Install snippets

These are the snippets `wayfindr init` prints, for the default listen address
`127.0.0.1:7777`. If they differ from what your `init` printed, use those and
note the difference here.

| Harness     | HTTP                                                                                                                                                                    | stdio shim                                                                         |
| ----------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------- |
| Claude Code | `.mcp.json`: `"wayfindr": {"type": "http", "url": "http://127.0.0.1:7777/mcp", "headers": {"Authorization": "Bearer ${WAYFINDR_CLIENT_TOKEN}"}}`                        | `claude mcp add --scope user --transport stdio wayfindr -- wayfindr stdio`         |
| Codex       | `~/.codex/config.toml`: `[mcp_servers.wayfindr]`, `url = "http://127.0.0.1:7777/mcp"`, `bearer_token_env_var = "WAYFINDR_CLIENT_TOKEN"`                                | `~/.codex/config.toml`: `[mcp_servers.wayfindr]`, `command = "wayfindr"`, `args = ["stdio"]` |
| Cursor      | `~/.cursor/mcp.json`: `"wayfindr": {"url": "http://127.0.0.1:7777/mcp", "headers": {"Authorization": "Bearer ${env:WAYFINDR_CLIENT_TOKEN}"}}`                           | `~/.cursor/mcp.json`: `"wayfindr": {"type": "stdio", "command": "wayfindr", "args": ["stdio"]}` |

### Checks

Run every check for each harness × transport pair. For HTTP, start the daemon
first with `wayfindr serve`. For stdio, make sure no daemon is running
(`wayfindr status` reports it is not reachable) before C1, so C7 is tested too.

| ID  | Check                    | Steps                                                                                                                                                         | Pass when                                                                                                                                                                                                                      |
| --- | ------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| C1  | Install                  | Add the snippet, then start or reload the harness.                                                                                                            | The harness shows `wayfindr` as connected, with no auth or protocol error. Write down the protocol version it negotiated if the harness shows it (or see the daemon's debug log, `--log-level debug`).                         |
| C2  | Exactly two tools        | Open the harness's tool list for `wayfindr`.                                                                                                                 | It lists exactly `search_tools` and `call_tool`, with their descriptions.                                                                                                                                                      |
| C3  | `search_tools` results   | Ask the agent: "Use wayfindr's search_tools to find a tool that echoes text."                                                                                | The result includes `fake.echo` with its schema, and an `unavailable` entry for `linear` with state `needs_auth`.                                                                                                              |
| C4  | `call_tool` calls a tool | Ask: "Call fake.echo with text hello through call_tool."                                                                                                     | The result is `{"text":"hello"}`. If the harness asks for permission, note that it sees only `call_tool` (PRD known risk).                                                                                                    |
| C5  | `needs_auth` link        | Ask: "Call any linear tool through call_tool", or look at C3's `unavailable` entry.                                                                          | The agent shows a readable message (summary and action) and the link `http://127.0.0.1:7777/auth/linear`, and the link opens the "Continue" page in a browser. Note whether the harness renders it as a clickable link. |
| C6  | Daemon restart mid-session | With the harness session open, stop the daemon (Ctrl-C on `wayfindr serve`, or `pkill -f 'wayfindr serve'` for stdio) and start it again (`wayfindr serve`; for stdio, let the shim restart it or start it by hand). Repeat C4 in the same session. | C4 succeeds without restarting the harness or re-adding the server. Note any error the harness shows during the gap and whether it reconnects by itself.                                                                     |
| C7  | Shim starts the daemon   | stdio rows only: with no daemon running, start the harness (C1).                                                                                             | The harness connects; `wayfindr status` now reports a running daemon; `<data dir>/wayfindr.log` holds the daemon's log. HTTP rows: write "n/a".                                                                              |

Also record, for each pair: the harness version, the OS, and anything the
harness logged about `Mcp-Session-Id` (see R1 below).

### Things to watch

- **`prompts/*`, `resources/*`, `completion/*` answer -32601.** The gateway
  declares only `tools`, and since wayfindr-so9.13 it answers every request
  of the prompts, resources, and completions capabilities with -32601
  "method not found" (HTTP 404 at 2026-07-28) instead of the SDK's empty
  lists. Since wayfindr-so9.18 the stdio shim answers them the same way.
  A harness that calls `prompts/list` or `resources/list` without
  checking the server's capabilities now gets an error. During C1 and C2,
  note whether the harness shows or logs such an error, or marks `wayfindr`
  as failed or degraded; if it does, record the harness, version, and
  message in Notes.
- **`logging/setLevel` is accepted but `logging` is not declared.** Before
  2026-07-28 the SDK answers it with `{}` and the gateway sends no log
  messages (a stateless handler cannot). From 2026-07-28 it is a removed
  method and answers -32601.

### Results

Fill in `pass`, `fail` (with a note), or `n/a`. Add the harness version in
the first column.

| Harness (version) | Transport | C1 install | C2 two tools | C3 search | C4 call | C5 needs_auth link | C6 restart | C7 shim auto-start | Notes |
| ----------------- | --------- | ---------- | ------------ | --------- | ------- | ------------------ | ---------- | ------------------ | ----- |
| Claude Code ()    | HTTP      |            |              |           |         |                    |            | n/a                |       |
| Claude Code ()    | stdio     |            |              |           |         |                    |            |                    |       |
| Codex ()          | HTTP      |            |              |           |         |                    |            | n/a                |       |
| Codex ()          | stdio     |            |              |           |         |                    |            |                    |       |
| Cursor ()         | HTTP      |            |              |           |         |                    |            | n/a                |       |
| Cursor ()         | stdio     |            |              |           |         |                    |            |                    |       |

## R1: stateful sessions

The gateway serves `/mcp` with one **stateless** Streamable HTTP handler
(design §7.6, ADR 0003): it never sends `Mcp-Session-Id`, and it accepts every
request without one. That one handler serves 2025-06-18, 2025-11-25, and
2026-07-28 clients. The conformance suite agrees for the protocol checks; at
2025-11-25 it warns only that it gets no session ID (see below).

Risk R1 is that a harness needs a session anyway: for example, it refuses a
server that sends no `Mcp-Session-Id`, it requires the GET stream to belong to a
session, or it re-initializes after every request. **If any row above shows
this, record it here**: harness, version, transport, the exact error, and the
negotiated protocol version.

| Harness (version) | Transport | Protocol version | Symptom |
| ----------------- | --------- | ---------------- | ------- |
|                   |           |                  |         |

Proposed fallback if R1 occurs: a **dual handler**. The gateway keeps one
`mcp.Server` and builds two handlers on it, a stateless one and a stateful one
(`StreamableHTTPOptions{Stateless: false}`), and `/mcp` dispatches between
them per request:

- A request that carries `Mcp-Session-Id` goes to the stateful handler.
- An `initialize` POST from a pre-2026-07-28 client goes to the stateful
  handler, which assigns a session. The dispatch can be limited to the harnesses
  that need it, matched on `clientInfo.name`, or turned on by a config switch.
- Everything else, including all 2026-07-28 traffic, stays stateless.

Sessions live only in the daemon's memory. After a daemon restart the stateful
handler answers an unknown session ID with 404, and the spec requires the
client to initialize again, so C6 must be checked again for that harness. The
gateway would still declare `tools` without `listChanged` and no `logging`,
because only some sessions could deliver them.

## Conformance results

`make conformance` with `@modelcontextprotocol/conformance@0.2.0-alpha.12`,
`--suite all`, run on 2026-11-04 against commit `3d14693` plus wayfindr-so9.13.
Every version matches its baseline, and the target exits 0.

Cells are checks passed / failed / warned. **fixture** means the scenario
calls something that only the suite's reference server defines: a tool named
`test_*`, a prompt, a resource, `completion/complete`, or
`resources/subscribe`. Wayfindr exposes only `search_tools` and `call_tool`
and no prompts or resources (ADR 0001), so these fail by design ("unknown
tool", or -32601 for prompts, resources, and completions) and say nothing
about protocol conformance. In each of them the one passing check is
`wire-schema-valid`: every message Wayfindr sent was valid for the negotiated
version. A dash means the suite does not run the scenario at that version.

| Scenario                                      | 2025-06-18     | 2025-11-25          | 2026-07-28            |
| --------------------------------------------- | -------------- | ------------------- | --------------------- |
| server-initialize                             | 2/0/0 pass     | 2/0/0 pass          | -                     |
| server-session-lifecycle                      | 0/0/0 pass (1) | 0/0/0 pass (1)      | -                     |
| logging-set-level                             | 2/0/0 pass     | 2/0/0 pass          | -                     |
| ping                                          | 2/0/0 pass     | 2/0/0 pass          | -                     |
| tools-list                                    | 2/0/0 pass     | 3/0/0 pass          | 4/0/0 pass            |
| resources-list                                | 1/1/0 baselined (5) | 1/1/0 baselined (5) | 1/1/0 baselined (5) |
| prompts-list                                  | 1/1/0 baselined (5) | 1/1/0 baselined (5) | 1/1/0 baselined (5) |
| dns-rebinding-protection                      | -              | 2/0/0 pass          | 2/0/0 pass            |
| server-sse-multiple-streams                   | -              | 0/0/1 baselined (2) | 2/0/0 pass            |
| server-sse-polling                            | -              | 0/0/3 baselined (2) | -                     |
| server-stateless                              | -              | -                   | 24/4/0 baselined (3)  |
| sep-2164-resource-not-found                   | -              | -                   | 2/0/2 baselined (5)  |
| caching                                       | -              | -                   | 4/3/0 baselined (5)  |
| http-header-validation                        | -              | -                   | 14/0/0 pass           |
| http-custom-header-server-validation          | -              | -                   | 1/5/0 fixture (4)     |
| input-required-result-unsupported-methods     | -              | -                   | 2/0/0 pass            |
| input-required-result-validate-input          | -              | -                   | 3/0/0 pass            |
| input-required-result-missing-input-response  | -              | -                   | 1/0/1 fixture         |
| input-required-result-ignore-extra-params     | -              | -                   | 1/0/1 fixture         |
| completion-complete                           | 1/1/0 fixture  | 1/1/0 fixture       | 1/1/0 fixture         |
| tools-call-simple-text, -image, -audio, -embedded-resource, -mixed-content, -error, -with-progress | 1/1/0 fixture each | 1/1/0 fixture each | 1/1/0 fixture each |
| tools-call-with-logging, -sampling, -elicitation | 1/1/0 fixture each | 1/1/0 fixture each | -                 |
| json-schema-2020-12                           | -              | 1/1/0 fixture       | 1/1/0 fixture         |
| elicitation-sep1034-defaults, elicitation-sep1330-enums | -    | 1/1/0 fixture each  | -                     |
| resources-read-text, -read-binary, -templates-read | 1/1/0 fixture each | 1/1/0 fixture each | 1/1/0 fixture each |
| resources-subscribe, resources-unsubscribe    | 1/1/0 fixture each | 1/1/0 fixture each | -                 |
| prompts-get-simple, -with-args, -embedded-resource, -with-image | 1/1/0 fixture each | 1/1/0 fixture each | 1/1/0 fixture each |
| input-required-result-basic-elicitation, -basic-sampling, -basic-list-roots, -request-state, -multiple-input-requests, -multi-round, -non-tool-request, -result-type, -tampered-state, -capability-check | - | - | 1/1/0 fixture each |
| **Total**                                     | 30/22/0        | 36/25/4             | 88/40/4               |

Notes:

1. The suite reports "Server is stateless (no MCP-Session-Id): lifecycle
   checks not applicable", as an INFO. This is the design (R1).
2. Warnings only, all from the stateless design: no `Mcp-Session-Id`, and on
   the POST SSE stream no priming event and no `retry` field (resumability is
   a SHOULD). `server-sse-polling` also calls the `test_reconnection`
   fixture. Both pass at 2026-07-28, which has no sessions.
3. The four failures are fixtures (`test_missing_capability`,
   `test_streaming_elicitation`, `test_logging_tool`), reported as "not
   testable". `sep-2575-server-declares-prompts-in-discover` ("Servers that
   support prompts MUST declare the prompts capability in their
   DiscoverResult") passes since wayfindr-so9.13: the gateway declares only
   `tools` and answers `prompts/list` with -32601. Before, the Go SDK
   answered it with an empty list, so the suite concluded that Wayfindr
   handles prompts.
4. The suite marks all five custom-header checks "not testable": no tool
   carries `x-mcp-header` annotations.
5. The gateway answers every `prompts/*`, `resources/*`, and `completion/*`
   request with -32601 "method not found" (HTTP 404 at 2026-07-28), matching
   the capabilities it declares (design §7.6). These scenarios assume a
   server with prompts and resources, so they now fail by design.
   `prompts-list` and `resources-list` want a list (they passed with the
   SDK's empty lists before wayfindr-so9.13). `caching` wants caching hints
   on `prompts/list`, `resources/list`, and `resources/templates/list`; its
   `tools/list` check passes and, like every check not listed in the baseline,
   must keep passing. `sep-2164-resource-not-found` wants -32602 with
   the URI in `data` from `resources/read` and warns on -32601.
   `logging-set-level` still passes: before 2026-07-28 the SDK accepts
   `logging/setLevel` as a no-op although `logging` is not declared (see the
   checklist's "Things to watch").
