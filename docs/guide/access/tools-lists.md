# Limit which tools agents can call

<a id="tools-lists"></a>

At the end, agents in every client find and call only the tools of a connector
that you allow, such as Gmail's reads and drafts but never `send_message`.

**Before you start:** [Tools lists and tool classes](../../learn/narrowing#tools-lists-and-tool-classes)
explains what a tools list is and where `@read` and `@write` come from.

## See a connector's tools first

To see what a connector offers before you write its list, ask the daemon:

```sh
wayfindr connector tools gmail
```

```text
TOOL           CLASS        EXPOSED  REQUIRED ARGS
create_draft   write        yes      2
delete_thread  destructive  no       1
get_thread     read         yes      1
send_message   write        no       3

2 of 4 tools exposed.
```

[`wayfindr status`](../../reference/cli#wayfindr-status) counts the hidden
tools in the TOOLS column, as in `38 (4 hidden)`. See
[`wayfindr connector tools`](../../reference/cli#wayfindr-connector-tools).

## Limit which tools agents can use

Add [`tools`](../../reference/configuration#tools) to the connector's table:

```toml
[connectors.gmail]
url   = "https://gmail.example.com/mcp"
tools = ["@read", "create_draft", "update_draft"]   # read, and draft, but never send

[connectors.github]
url   = "https://api.githubcopilot.com/mcp/"
tools = ["@write", "!merge_pull_request"]          # nothing destructive, and no merging

[connectors.linear]
url   = "https://mcp.linear.app/mcp"
tools = ["list_issues", "get_issue"]               # allow exactly these two

[connectors.notion]
url   = "https://mcp.notion.com/mcp"
tools = ["!delete_*"]                              # block deletes, allow the rest
```

Leave [`tools`](../../reference/configuration#tools) out to expose every tool.
The daemon applies a change as soon as you save the file.

`@read` picks read-only tools, `@write` adds the ones marked not destructive, a
name or glob picks those tools, and `!` blocks what it matches. A list of only
`!` entries allows everything else. Every rule is in
[`tools`](../../reference/configuration#tools).

[Approval gates](./scoped-tokens#approval-gates) read classes another way: there
`@write` holds neither `read` tools nor destructive ones. They hold a remote
client token's calls for your answer instead of hiding tools.

## Read-only is the upstream's word

Classes come from the upstream's annotations, which are hints, not guarantees.
Many servers send none, which makes every tool `destructive`. Some mark a tool
that sends mail or deletes data as read-only or not destructive.

For anything that matters:

- Prefer `@read` plus the writes you name over `@write`.
- Check the classes with
  [`wayfindr connector tools <name>`](../../reference/cli#wayfindr-connector-tools).
- Names match case-sensitively, so `!delete_*` doesn't block `Delete_Repo`.
- A tools list doesn't look at arguments: allowing `create_or_update_file`
  allows it on every path.

## What agents see

[`search_tools`](../../reference/meta-tools#search-tools) never returns a hidden
tool. [`call_tool`](../../reference/meta-tools#call-tool) refuses it, naming
`the tools list of [connectors.gmail]`, and
[`wayfindr calls`](../../reference/cli#wayfindr-calls) shows
`rejected: hidden_by_policy`. The exact text is in
[`call_tool` errors](../../reference/meta-tools#call-tool-errors-before-the-upstream-is-called).

The daemon enforces the list against the running config. That holds right after
you change the list, before the connector syncs again, and when an agent answers
a question the tool asked. An agent can't reach a hidden tool through Wayfindr.

## Your client's permission prompt

Your client asks before a tool runs, but it asks about
[`call_tool`](../../reference/meta-tools#call-tool), never the upstream tool
behind it. Most clients show the call's arguments in the prompt, and `name` is
the qualified tool name, such as `gmail.send_message`, so you still see which
tool you're approving.

Use the two together:

1. Block what the agent must never use with the tools list.
   [`search_tools`](../../reference/meta-tools#search-tools) doesn't offer a
   hidden tool, and [`call_tool`](../../reference/meta-tools#call-tool) refuses
   it even if you approve the call.
2. Then choose how your client treats
   [`call_tool`](../../reference/meta-tools#call-tool):
   - **Always allow it.** Nothing the list exposes prompts, reads or writes.
   - **Keep approving each call.** You see every call, reads too.

Wayfindr has no per-tool "ask first". You can't let reads run freely and still
be asked about the writes the list exposes: you choose fewer prompts or seeing
every call.

## Narrower in one place

A tools list applies to every client and every project. To give agents less in
one project, add a [project scope](./project-scopes) or a [profile](./profiles)
there. Each can only narrow the list further; see
[How they combine](../../learn/narrowing#how-they-combine).
