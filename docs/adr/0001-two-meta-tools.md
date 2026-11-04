# 0001 — Expose exactly two meta-tools: `search_tools` and `call_tool`

Status: Accepted (2026-11-03)

## Context

Exposing every upstream tool in `tools/list` floods the agent's context, which
is the problem Wayfindr exists to solve. MCP only lets a client call tools that
appear in `tools/list`. Adding search hits to `tools/list` and sending
`list_changed` is handled unevenly by harnesses, breaks prompt caching, and
under 2026-07-28 needs a held-open subscription stream.

## Decision

Wayfindr's `tools/list` contains exactly two tools:

- `search_tools(query, page?, size?, connectors?)` returns full catalog entries
  (`name`, `title`, `description`, `inputSchema`, `outputSchema`,
  `annotations`), ranked by hybrid search. `size` defaults to 5, maximum 10. The
  response also has `page`, `size`, `has_more`, and an `unavailable` list of
  connectors that are not `ready`.
- `call_tool(name, arguments)` is the primary way to invoke a tool. `name` is
  the qualified name. Arguments are validated against the cached `inputSchema`
  before being forwarded. The upstream `CallToolResult` is returned unchanged.
  Gateway-side failures (unknown tool, invalid arguments, `needs_auth`,
  unreachable, timeout) are returned as `isError: true` results, not as JSON-RPC
  errors, so the agent can read them and correct course.

Upstream `annotations` are passed through so that client permission prompts
(e.g. on `destructiveHint`) keep working.

## Consequences

- Context cost is bounded: at most 10 full definitions per search page.
- Client-side permission rules that match on tool names see `call_tool`, not
  `linear.create_issue`. Users who rely on per-tool allow/deny lists in their
  harness lose that granularity. A "pinned tools" list exposed directly is the
  escape hatch if this matters. It is deferred.
- Only tools are proxied. Resources, prompts, sampling, elicitation, and roots
  are out of scope for v1. See ADR 0003.
