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
of design §7.5 cannot meet are left out rather than encoded as wrong answers.
Plural folding lets a singular query (`invoice`, `subscription`) match a tool
that only uses the plural (`list_invoices`), so those expectations are in.
Two natural-language queries still expect less than a user would want:

- `show the commit history` expects only `git.git_log`, not also
  `github.list_commits`. Folding makes `commit` match `list_commits`, but it
  also folds `Shows` to `show`, and `git_diff` and `git_diff_staged` have short
  descriptions ("Shows differences between branches or commits") that contain
  both words. Nothing lexical ties `history` to `log` or `list`, so
  `list_commits` ranks just outside the top five. Counting a plural query
  word once (design §7.5) does not change this: the query has no plurals, so
  the extra weight comes from the indexed side.
- `send a message to a slack channel` expects `slack.slack_post_message` in the
  top five, not first. No tool says `send`, so typo expansion maps it to
  `sent`, which only `slack_schedule_message` uses. Folding does not change
  that.
