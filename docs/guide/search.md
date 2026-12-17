# Check what an agent's search returns

<a id="how-search-works"></a>

At the end, you see the exact page of tools an agent's search gets, why each
tool ranks where it does, and why a tool you expected isn't there.

<a id="qualified-names"></a>

<a id="hybrid-search"></a>

**Before you start:** [Search and the two tools](../learn/search) explains how
an agent finds and calls a tool: [the two meta-tools](../learn/search#the-two-meta-tools),
[qualified tool names](../learn/connectors#qualified-tool-names),
[the catalog](../learn/search#the-catalog) that search reads, and
[hybrid search](../learn/search#hybrid-search).

## Check what an agent sees

[`wayfindr search`](../reference/cli#wayfindr-search) runs the same search an
agent's [`search_tools`](../reference/meta-tools#search-tools) runs, against the
same catalog, and prints the page the agent would get:

```sh
wayfindr search open a ticket
```

```text
Embeddings: on (text-embedding-3-small)

RANK  TOOL                 SUMMARY
1     linear.create_issue  Create a new issue in a team.
2     github.create_issue  Create a new issue in a repository.
3     jira.create_ticket   Create a Jira ticket.

Unavailable: jira (needs_auth): The connector has not been authorized yet.
More results: run the same command with --page 2
```

The first line says whether this search used embeddings; every value is in
[`wayfindr search`](../reference/cli#wayfindr-search). `--connector`, `--size`,
and `--page` narrow the page the same way an agent's arguments do.

<a id="searching-briefly"></a>

An agent can also ask for brief entries (`"detail": "brief"`) or look tools up
by `names`. Both return the same tools in the same order as a full search. Every
argument is in [`search_tools`](../reference/meta-tools#search-tools).

## Why a tool ranks where it does

Add `--explain` to replace SUMMARY with each tool's ranks and scores:

```sh
wayfindr search open a ticket --explain
```

```text
Embeddings: on (text-embedding-3-small)

RANK  TOOL                 FUSED   LEXICAL   VECTOR
1     linear.create_issue  0.3095  #2  7.41  #1  0.712
2     github.create_issue  0.2917  #1  7.88  #3  0.655
3     jira.create_ticket   0.1429  -         #2  0.690
```

- **LEXICAL** is where the tool placed on word matching, and its score. `-`
  means none of your words matched it.
- **VECTOR** is where it placed on meaning, and its cosine similarity to the
  query (1 is identical). `-` means it was not among the 50 nearest, the search
  was lexical only, or the tool has no embedding from the current model yet, as
  just after you change [`embedding.model`](../reference/configuration#embedding).
- **FUSED** combines the two. A tool that places well in both beats one that
  places first in only one, but a first place counts for more than two places
  further down. A tool whose name is your query comes first whatever its FUSED
  score ([below](#matching)).

An agent's earlier search of the same words can differ: a provider can fail
once and recover. Ranks count over your whole catalog. With `--connector`, the
other connectors' tools are dropped after ranking, so the ranks shown can skip
numbers. The formula is in [`wayfindr search`](../reference/cli#wayfindr-search),
and why fusion works this way is in [Hybrid search](../learn/search#hybrid-search).

## Why a tool is missing

Work through [A tool is missing from search](./troubleshooting#a-tool-is-missing-from-search):
whether its connector is `ready`, whether a tools list, profile, or project
scope hides it, and when its connector last synced. Then check the two cases
below.

<a id="unavailable-connectors"></a>

### Its connector isn't ready

The page ends with `Unavailable:` for each connector that is not `ready`, with
its state and the fix, the same text
[`wayfindr status`](../reference/cli#wayfindr-status) prints. An agent gets the
same advice in the `unavailable` list of every
[`search_tools` result](../reference/meta-tools#result), and can pass its
`action` and `link` on to you. Such a connector can still have tools in the
catalog from an earlier sync, so they can show up in results. Calling one
returns the same advice as an error. What each state means is in
[Connector states](../learn/connectors#connector-states), and its fix in
[Troubleshooting](./troubleshooting#connector-states).

<a id="the-catalog"></a>

### The catalog is out of date

Wayfindr syncs a connector, fetching its tool list into the catalog:

- at startup, when each connector connects;
- on a config reload that adds or changes the connector;
- after you authorize it, or set a secret it was waiting on;
- when the upstream sends `notifications/tools/list_changed`;
- on a poll of each HTTP connector, every
  [`refresh_interval`](../reference/configuration#refresh-interval) (default
  `1h`);
- each time a stdio connector's process starts.

[`wayfindr status`](../reference/cli#wayfindr-status) shows each connector's
tool count and last sync. When you remove a connector from the config, its tools
leave the catalog at once.

<a id="matching"></a>

### The query doesn't share the tool's words

Without embeddings, search is lexical. It matches your words against each tool's
qualified name, title, description, parameter names, and parameter descriptions.
A match in the name counts most, and a match in a parameter description counts
least. Words that appear in many tools count less than rare ones.

It forgives the usual differences:

- **Word splitting.** `createIssue`, `create_issue`, and `create-issue` all read
  as `create issue`.
- **Plurals.** `invoice` finds `list_invoices`, and `queries` finds `query`.
- **Typos.** A word of four or more letters that matches nothing is compared
  with the words in your catalog by shared letter triples. `creat_isue` finds
  `create_issue`.

If your query is a tool's name, that tool comes first. `list issues`,
`list_issues`, and `listIssues` all put every `list_issues` tool at the top, and
`github.list_issues` puts GitHub's first. The words must be the name's words, in
the same order, with nothing added: `list issue` and `list the issues` are
ranked as usual. This holds with or without embeddings.

A query in other words than the tool's, such as `send a message to the team`
for `slack.chat_post_message`, needs embeddings. To turn them on, see
[Turn on semantic search](./embeddings).
