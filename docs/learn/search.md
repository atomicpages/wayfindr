# Search and the Two Tools

Your agent never sees your upstreams' tools up front. It sees two tools, and it
searches for the one it needs.

## The two meta-tools

Connect ten MCP servers straight to a client and every one of their tool
definitions lands in the agent's context, on every turn. Hundreds of names,
descriptions, and input schemas crowd out your conversation before the agent
does any work. Most of them are never used.

Wayfindr shows a client exactly two tools, the **meta-tools**:
[`search_tools`](../reference/meta-tools#search-tools) finds upstream tools, and
[`call_tool`](../reference/meta-tools#call-tool) calls one. Every tool behind them
is named by its [qualified name](./connectors), such as
`linear.create_issue`.

The agent searches in plain words:

```json
{
  "name": "search_tools",
  "arguments": { "query": "create an issue", "size": 1 }
}
```

It gets back full definitions, ranked best first:

```json
{
  "tools": [
    {
      "name": "linear.create_issue",
      "description": "Create a new issue in a Linear team.",
      "inputSchema": {
        "type": "object",
        "properties": {
          "teamId": { "type": "string" },
          "title": { "type": "string" }
        },
        "required": ["teamId", "title"]
      }
    }
  ],
  "page": 1,
  "size": 1,
  "has_more": true,
  "unavailable": [],
  "warnings": []
}
```

It then runs the tool by that name:

```json
{
  "name": "call_tool",
  "arguments": {
    "name": "linear.create_issue",
    "arguments": { "teamId": "ENG", "title": "Fix the login page" }
  }
}
```

The context holds two small definitions, plus the few the agent asked for.
[`call_tool`](../reference/meta-tools#call-tool) returns the upstream's result
unchanged.

::: details Keeping a search small
A search can ask for brief entries (`"detail": "brief"`): a name, a one-line
summary, and the required arguments, without schemas. The agent then fetches
the full definitions of the tools it picked by `names`. See
[Brief entries](../reference/meta-tools#brief-entries) and
[Lookup by name](../reference/meta-tools#lookup-by-name).
:::

Every argument, limit, and result field is in the
[meta-tools reference](../reference/meta-tools). Because every call goes through
[`call_tool`](../reference/meta-tools#call-tool), limiting what an agent can call
is Wayfindr's job, not the client's; see
[Limiting what agents reach](./narrowing).

## The catalog

Asking every upstream on each search would be slow, and one upstream that is
down would stall the answer.

So [`search_tools`](../reference/meta-tools#search-tools) never asks the
upstreams. It reads the **catalog**: the daemon's stored copy of every
connector's tool definitions. The [daemon](./daemon) fills it by
**syncing** each connector: it fetches the connector's tool list and stores it.
A sync runs whenever a connector connects, when the upstream says its tools
changed, and on a regular poll of HTTP connectors. How often it polls is
[`refresh_interval`](../reference/configuration#refresh-interval).

The catalog lives in the [store](./observing), so it survives a restart.
You can run the same search an agent runs, against the same catalog:

```sh
wayfindr search create an issue
```

```text
Embeddings: off, lexical only

RANK  TOOL                 SUMMARY
1     linear.create_issue  Create a new issue in a Linear team.
2     github.create_issue  Open an issue in a GitHub repository.
```

[`wayfindr search`](../reference/cli#wayfindr-search) prints the page an agent
would get. [`wayfindr status`](../reference/cli#wayfindr-status) shows each
connector's tool count and its last sync.

## Lexical matching

An agent describes what it wants in its own words: "create an issue". The tool
is called `createIssue`, `create_issue`, or `create-issue`, and its description
may say "open a ticket".

Without an embedding provider, search is **lexical**. It matches the query's
words against each tool's qualified name, title, description, and parameters. A
match in the name counts most, and a rare word counts more than a common one.
It splits names into words, matches plurals, and forgives a typo:

```sh
wayfindr search creat isue
```

```text
Embeddings: off, lexical only

RANK  TOOL                 SUMMARY
1     linear.create_issue  Create a new issue in a Linear team.
2     github.create_issue  Open an issue in a GitHub repository.
```

A query that is a tool's name, in any of its spellings, puts that tool first.
The exact rules are in [Matching](../guide/search#matching).

Lexical search finds a tool only when the query shares its words. The next
section closes that gap.

## Hybrid search

"Send a message to the team" shares no word with `slack.chat_post_message`.
Lexical search can't find it.

An **embedding provider** turns each tool definition, and each query, into a
vector that places text by meaning. With one configured, every search is
**hybrid**: it runs the lexical ranking and a ranking by meaning, and fuses the
two into one list. A tool high in either list ranks high, and a tool in both
ranks higher.

Any OpenAI-compatible embeddings endpoint works, such as a local Ollama:

```toml
[embedding]                            # [!code focus]
base_url   = "http://localhost:11434/v1" # [!code focus]
model      = "qwen3-embedding:0.6b"    # [!code focus]
dimensions = 1024                      # [!code focus]

[connectors.slack]
url = "https://mcp.slack.com/mcp"
```

Embeddings only add results. If the provider is slow or down, the search runs
lexically and still answers. The keys are in
[`[embedding]`](../reference/configuration#embedding); setting one up is in
[Embeddings](../guide/embeddings).

::: details How the two rankings are fused
The lexical ranking scores each tool with BM25F, which weighs a match by the
field it is in and by how rare the word is. The ranking by meaning takes the
tools whose embeddings are nearest the query's. Reciprocal-rank fusion (RRF)
then adds, for each list a tool is in, a score that falls with its rank, so
the top places count most. [`wayfindr search`](../reference/cli#wayfindr-search)
with `--explain` prints each tool's ranks and scores; see
[Why a tool ranks where it does](../guide/search#why-a-tool-ranks-where-it-does).
:::

## Unavailable connectors

Your Linear connector needs you to sign in again. Without a word from
Wayfindr, the agent would find no Linear tools, and guess why.

Every [`search_tools`](../reference/meta-tools#search-tools) result carries an
**`unavailable`** list: each connector in reach that is not `ready`, with its
[connector state](./connectors) and what fixes it. It is the same advice
[`wayfindr status`](../reference/cli#wayfindr-status) prints:

```json
{
  "tools": [],
  "page": 1,
  "size": 5,
  "has_more": false,
  "unavailable": [
    {
      "connector": "linear",
      "status": "needs_auth",
      "summary": "The connector has not been authorized yet.",
      "action": "Open the link to authorize it.",
      "link": "http://127.0.0.1:7777/auth/linear"
    }
  ],
  "warnings": []
}
```

The agent can hand you the `action` and the `link` mid-task. A connector that
isn't `ready` may still have tools in the catalog from an earlier sync, so they
can show up in results; calling one returns the same advice as an error.
A `warnings` list does the same for a `ready` connector that is about to stop
working; see [Warnings](../reference/cli#warnings).

The link in that entry is the auth link, taught in
[Credentials](./credentials).
