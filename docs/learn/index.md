# Why Wayfindr

Wayfindr is an MCP gateway. One daemon on your machine holds the credentials for
every MCP server you use, and gives your agents all of their tools through just
two.

## The problems

Connect a dozen MCP servers to Claude Code, Codex, or Cursor, and three things
go wrong.

**Context.** Every server lists its tools to the agent up front. A few servers
add up to hundreds of tool definitions, schemas included. Your agent carries
them in every request, before it has done anything:

```text
tools/list  linear.create_issue      linear.update_issue    linear.list_projects   …
            github.create_pull_request  github.search_code  github.get_file        …
            slack.post_message       slack.list_channels    slack.search           …
            … hundreds more, each with its full input schema
```

**Sign-in.** Each client runs its own sign-in for each server and keeps its own
tokens. A server that doesn't support Dynamic Client Registration often can't be
used at all, or needs a client-specific plugin. Switch clients, and you sign in
to everything again.

**Reconnecting.** Tokens expire. A client that can't refresh one stops you in
the middle of a task to sign in again, and nothing warned you it was coming.

## What Wayfindr is

You list your MCP servers once, as connectors. One daemon connects to each of
them, keeps a searchable catalog of their tools, and holds their credentials.
Your clients connect to the daemon, never to the servers:

```text
  Claude Code ─┐                       ┌─► linear   (sign-in, Streamable HTTP)
  Codex       ─┼─► Wayfindr daemon ────┼─► slack    (sign-in, your own app)
  Cursor      ─┘   127.0.0.1:7777      ├─► exa      (API key in a header)
                   two tools:          └─► fs       (stdio, a local process)
                   search_tools
                   call_tool
```

Each problem goes away in one place:

- **Context.** Your agent sees two tools,
  [`search_tools`](../reference/meta-tools#search-tools) and
  [`call_tool`](../reference/meta-tools#call-tool), instead of hundreds. It asks
  for the few it needs, when it needs them. See
  [Search and the two tools](./search).
- **Sign-in.** You sign in to each server once, in Wayfindr, and every client
  uses the result. Clients never see a credential. See
  [Credentials](./credentials).
- **Reconnecting.** The daemon refreshes a token when a call needs it, and
  [warns you](./connectors#warnings) ahead of the ones it can't refresh.
  When a server needs you, the agent gets a link that fixes it.

The same daemon decides what each agent may reach
([Limiting what agents reach](./narrowing)), lets an agent in a vendor's
cloud in through a tunnel you run ([Cloud agents](./cloud-agents)), and
records what was called and what changed around it
([Seeing what happens](./observing)), with what each call sent and got back
if you turn on [capture](./observing#the-call-log).

## What it is not

- **Not a proxy for everything in MCP.** Wayfindr passes on tools, and the
  questions a tool asks you during a call ([elicitation](./credentials)).
  Resources, prompts, sampling, and roots are not passed through.
- **Not a hosted or shared service.** The daemon runs on your machine, listens
  on loopback only, and serves one user. There is no team or multi-user mode. A
  cloud agent reaches it only through a tunnel you run, with access you grant.
- **Not a per-tool prompt in your client.** Your client sees only
  [`call_tool`](../reference/meta-tools#call-tool), so its "allow this tool"
  prompt covers every upstream tool at once. You choose which tools agents get
  in Wayfindr instead. See [Limiting what agents reach](./narrowing).
- **Not a tamper-evident audit trail.** The call log and the
  [event log](./observing#the-event-log) are records for you, on your
  machine. Each call log row says what its call resolved to and how it ended,
  and with [capture](./observing#the-call-log) on it also keeps the call's
  arguments and result, sealed with the master key. Each event says what
  changed around the calls. The logs hold what their retention and a bounded
  queue leave of them, and nothing in them shows whether a row was changed or
  removed by someone who can edit the store. A row shows that Wayfindr handed
  a call to the tool and what came back. Whether the tool did the same thing
  twice is the tool's to say. See [Seeing what happens](./observing).

## Reading path

Read these pages in order. Each one builds on the ones before it.

1. [The daemon and its clients](./daemon): the one process everything runs
   through, and how clients reach it.
2. [Connectors](./connectors): the servers you add, how they're reached,
   and the state each one is in.
3. [Search and the two tools](./search): how an agent finds and calls a
   tool among hundreds.
4. [Credentials](./credentials): API keys, sign-in, secrets, and token
   refresh.
5. [Limiting what agents reach](./narrowing): tools lists, project scopes,
   profiles, scoped client tokens, and approval gates.
6. [Cloud agents](./cloud-agents): agents that run in a vendor's cloud.
7. [Seeing what happens](./observing): the call log, the event log, the
   history of a tool's definition, then metrics and telemetry.

To get running first, [install Wayfindr](../guide/installation) and follow the
[quick start](../quick-start/local-agent).
