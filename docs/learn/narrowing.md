# Limiting What Agents Reach

Out of the box, an agent can find and call every tool of every connector. This
page teaches the settings that take some of that away, and how they stack.

## Narrowing

Your client asks before a tool runs, and you can tell it to always allow some
tools and never others. Behind Wayfindr, that rule no longer works: the client
sees one tool, [`call_tool`](../reference/meta-tools#call-tool), for every
upstream tool. Allowing it allows `gmail.get_thread` and
`github.delete_repository` alike.

So Wayfindr does the limiting itself. **Narrowing** is everything that limits
what one request can reach. It has four layers, each taught below: a
connector's tools list, a project scope, a profile, and the client token. Each
layer only takes away. None can give an agent more than the others allow.

A layer that hides a tool hides it from both
[meta-tools](./search#the-two-meta-tools).
[`search_tools`](../reference/meta-tools#search-tools) never returns it, and
[`call_tool`](../reference/meta-tools#call-tool) refuses it and names the layer,
so you know where to change it:

```text
gmail.send_message is hidden by the tools list of [connectors.gmail] in your Wayfindr config.
To fix: Don't use it. If the agent should, the user can add it to that tools list.
```

Every refusal, layer by layer, is in the
[`call_tool` errors](../reference/meta-tools#call-tool-errors-before-the-upstream-is-called).

## Tools lists and tool classes

You want agents to read and draft your mail, but never send it, whichever
client they run in.

A **tools list** is a connector's [`tools`](../reference/configuration#tools)
key: which of its tools agents can see and call, everywhere. Its entries name
tools, match them with globs, or pick a **tool class**: what the upstream's
annotations say a tool does. A tool is `read` (marked read-only), `write`
(marked not destructive), or `destructive` (everything else, including a tool
with no annotations).

```toml
[connectors.gmail]
url   = "https://gmail.example.com/mcp"
tools = ["@read", "create_draft"]        # [!code focus]

[connectors.github]
url   = "https://github.example.com/mcp"
tools = ["@write", "!merge_pull_request"] # [!code focus]
```

Gmail now exposes its read tools and `create_draft`. GitHub exposes everything
but its destructive tools, and never `merge_pull_request`. A connector without
[`tools`](../reference/configuration#tools) exposes every tool. The entry syntax
is in that entry, and
[`wayfindr connector tools`](../reference/cli#wayfindr-connector-tools) shows
each tool's class before you write the list.

::: details Classes are the upstream's word
Annotations are hints, not guarantees. Many servers send none, which makes
every tool `destructive`. Some mark a tool that sends mail as read-only. For
anything that matters, prefer `@read` plus the writes you name. See
[Read-only is the upstream's word](../guide/access/tools-lists#read-only-is-the-upstream-s-word).
:::

A tools list applies to every client and every project. The next two layers
narrow for one project.

## Project scopes

Agents working in one repository only need GitHub and Linear. Your config
serves every connector to every project.

A **project scope** is a `.wayfindr.toml` file in a project directory. It
narrows what the config exposes to agents working there: which connectors they
may use, and a tools list per connector, which a tool must pass along with the
config's.

```toml
# ~/src/acme-api/.wayfindr.toml
connectors = ["github", "linear"]

[tools]
github = ["@read", "create_pull_request"]
```

The [shim](./daemon) looks for the file in the directory your client
starts it in, then in each parent below your home directory. It sends the
nearest one with every request. So a scope applies only to clients that run
[`wayfindr stdio`](../reference/cli#wayfindr-stdio).
You can commit the file, and everyone on the team gets the same limits.
[`wayfindr scope`](../reference/cli#wayfindr-scope) shows what applies in a
directory. Writing one is in [Project scopes](../guide/access/project-scopes).

## Profiles

Your client connects over HTTP, without the shim, so it never reads a scope
file. Or you want limits for a project that its repository doesn't carry.

A **profile** is a named project scope kept in your config, in a
[`[profiles.<name>]`](../reference/configuration#profiles-name) table. A client
picks it by name, and the daemon looks the name up on every request.

```toml
[connectors.github]
url = "https://github.example.com/mcp"

[connectors.linear]
url = "https://linear.example.com/mcp"

[profiles.acme]                   # [!code focus]
connectors = ["github", "linear"] # [!code focus]

[profiles.acme.tools]             # [!code focus]
github = ["@read"]                # [!code focus]
```

```sh
wayfindr stdio --profile acme
```

A client over HTTP names it in the URL instead, as
[`/mcp?profile=acme`](../reference/http#mcp). A profile and a scope file can both
apply to one request. See [Profiles](../guide/access/profiles).

## Scoped client tokens

A nightly job triages GitHub issues with no one watching. A prompt injection in
an issue body tells it to read your mail. The client picks its own profile and
scope, so an agent that leaves them off gets everything its token allows.

A **scoped client token** limits a client to the connectors you name, and the
client can't drop it. It is a [client token](./daemon) like the default
one, made with
[`wayfindr token create`](../reference/cli#wayfindr-token-create):

```sh
wayfindr token create nightly-triage --connector github --connector linear
```

```text
Created client token nightly-triage. It can use: github, linear.
wf_s_6kq1…
This is the only time it is shown; store it where the client can read it.
```

A connector the token leaves out is as if it weren't configured: the agent
never learns it exists. A scoped token can't use the admin API either, so the
agent can't set secrets, revoke credentials, or make itself another token.
Giving one to a client is in
[Scoped client tokens](../guide/access/scoped-tokens).

## How they combine

A tool is in reach only when every layer allows it. A profile that names a
connector the token leaves out doesn't add it back, and a scope file can't show
a tool the tools list hides.

| Layer         | Who sets it                        | Narrows              | Can the client drop it? |
| ------------- | ---------------------------------- | -------------------- | ----------------------- |
| Client token  | You, when you create it            | Connectors           | No                      |
| Tools list    | You, in the config                 | Tools of a connector | No                      |
| Profile       | You define it; the client picks it | Connectors and tools | Yes                     |
| Project scope | The project's `.wayfindr.toml`     | Connectors and tools | Yes                     |

The client token is checked first, so a connector it leaves out is refused as
not configured, never as hidden. For a tool, the first layer that hides it
names itself in the refusal: the tools list, then the profile, then the
project scope.

Profiles and project scopes keep a cooperative agent focused. They are no
defense against an agent that follows a prompt injection; a scoped client
token is. To see what an agent gets in a directory, with every layer applied:

```sh
cd ~/src/acme-api
wayfindr scope --profile acme
```

Choosing a layer for a task is in
[Control what agents can use](../guide/access/#which-one-do-i-use).

## Approval gates

A [cloud agent](./cloud-agents) works while nobody watches. You want it to
post in Slack, but only after you read each message.

An **approval gate** holds the calls you name until you approve them. You give
a [remote client token](./cloud-agents) its entries when you create it:
tool classes, or a connector's tools by name. Each class holds only itself, so
`@write` doesn't cover destructive tools.

```sh
wayfindr token create grok-bot --connector slack --remote \
  --approval @write --approval @destructive
```

A held call is refused, and its text names the pending approval:

```text
slack.post_message needs the owner's approval before it runs (approval a3f2).
To fix: Wait for the owner to approve it in Wayfindr, then call it again with the same arguments. Changed arguments need a new approval.
```

You read the call and its arguments in the
[console](../guide/console#approving-calls) or with
[`wayfindr approvals`](../reference/cli#wayfindr-approvals), then approve or deny
it. One approval runs exactly that call, with exactly those arguments, once.

An approval gate is not a layer: it hides nothing, and acts after every layer
has allowed the tool. Only the admin API can answer it, never the client. That
is why only a remote client token or an [OAuth grant](./cloud-agents) can
carry one: a local agent can read the default client token and approve its own
calls. Every rule is in [Approval gates](../guide/access/scoped-tokens#approval-gates).
