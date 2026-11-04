# Search golden fixture

Used by `TestSearchGolden` (design §10, search quality).

- `tools/<connector>.json` holds an array of MCP tool definitions (`mcp.Tool`
  JSON); the file name is the connector name. There are 206 tools across 14
  connectors.
- `queries.json` lists queries by kind (`exact`, `partial`, `natural`, `typo`,
  `filtered`). `first`, when present, must be the top result; every name in
  `top5` must appear in the first page of five.

## Provenance

The definitions are hand-written to resemble the tool names, titles,
descriptions, and input schemas of well-known public MCP servers: GitHub
(github-mcp-server), Linear, Slack and filesystem/git/memory/time/fetch (the
modelcontextprotocol reference servers), Brave Search, Notion (hosted MCP),
Sentry, Postgres (reference server and Postgres MCP Pro), Playwright, and
Stripe. They are trimmed and are not verbatim copies of any server's current
tool list.

Expected results were written by hand from what a user would want for each
query, not by running the scorer. Expectations that the lexical algorithm
of design §7.5 cannot meet are left out rather than encoded as wrong answers:
it does no stemming, so a singular query (`invoice`, `subscription`, `commit`)
does not match a tool that only uses the plural (`list_invoices`).
