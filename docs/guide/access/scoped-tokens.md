# Limit what an unattended agent can reach

<a id="scoped-client-tokens"></a>

At the end, an agent that runs with no one watching holds a client token that
reaches only the connectors you name, and that it can't drop or swap for a
wider one:

```text
$ wayfindr token create nightly-triage --connector github --connector linear
Created client token nightly-triage. It can use: github, linear.
wf_s_6kq1…
This is the only time it is shown; store it where the client can read it.
```

<a id="why"></a>

**Before you start:** [Scoped client tokens](../../learn/narrowing#scoped-client-tokens)
explains why a tools list, profile, or project scope can't hold an agent that
follows a prompt injection, and a scoped token can.
[The client token](../../learn/daemon#the-client-token) covers the default
token it narrows.

## Create one

Run [`wayfindr token create`](../../reference/cli#wayfindr-token-create) while
the daemon runs. Name each connector the client needs with `--connector`; each
must be configured.

The token's name must match `[a-z0-9][a-z0-9_-]{0,62}`, the same rule as a
connector name, and `default` is reserved for the default client token. A name
that's taken is refused: revoke the token first.

The value is printed once, and Wayfindr can't show it again. Store it where the
client can read it, such as your scheduler's secret store. If you lose it,
revoke the token and create another.

## Give it to the client

A client presents a scoped token exactly as it does the default one. Set
[`WAYFINDR_CLIENT_TOKEN`](../../reference/paths-and-environment#client-token) to
its value in the environment the client runs in, and only there:

- **HTTP:** the client sends it as `Authorization: Bearer <token>`. Every HTTP
  example in [Connect your agent](../clients) reads
  [`WAYFINDR_CLIENT_TOKEN`](../../reference/paths-and-environment#client-token),
  so they work unchanged.
- **stdio:** [`wayfindr stdio`](../../reference/cli#wayfindr-stdio) reads
  [`WAYFINDR_CLIENT_TOKEN`](../../reference/paths-and-environment#client-token)
  before `<data>/client-token`, so the shim sends the scoped token instead of
  the default one.

For example, a Claude Code `.mcp.json` for the job, which takes the value from a
variable of your own so the file doesn't hold it:

```json
{
  "mcpServers": {
    "wayfindr": {
      "command": "wayfindr",
      "args": ["stdio"],
      "env": {
        "WAYFINDR_CLIENT_TOKEN": "${TRIAGE_WAYFINDR_TOKEN}"
      }
    }
  }
}
```

If the shim has to start the daemon, it leaves a scoped
[`WAYFINDR_CLIENT_TOKEN`](../../reference/paths-and-environment#client-token)
out of the daemon's environment, so the daemon reads its default token from
`<data>/client-token`.

## What the client gets

- **Only its connectors.** Every other connector is as if it weren't configured,
  and the agent never sees a "hidden by" message for one: the token is checked
  before the tools list, the profile, and the project scope.
  [`call_tool`](../../reference/meta-tools#call-tool) on one of its tools gets
  `no connector is called gmail`, and
  [`wayfindr calls`](../../reference/cli#wayfindr-calls) shows
  `rejected: no_connector`.
- **No admin API.** Every `/admin/…` request gets `403`
  `This client token cannot use the admin API.` So the agent can't set secrets,
  revoke credentials, read the call log, or make itself another token.
- **Its risky calls wait for you,** if it is a [remote token](#remote-tokens)
  made with approval entries. A call an entry matches is refused until you
  approve it. See [Approval gates](#approval-gates).

A scoped token decides which connectors a client may use, not what a connector's
credential can do. It doesn't narrow the OAuth scopes Wayfindr was granted.
Within its connectors, every tool the connector's [tools list](./tools-lists)
exposes is in reach, so pair the two for an agent that only needs to read. A
[profile](./profiles) or project scope narrows further within the token's
connectors.

## List and revoke tokens

[`wayfindr token list`](../../reference/cli#wayfindr-token-list) shows each
token's connectors, whether it is [remote](#remote-tokens), and when it was last
used; `--json` prints the daemon's response as JSON. Once some token has
[approval entries](#approval-gates), an **APPROVAL** column shows them (`-` for
a token with none).
[`wayfindr token revoke <name>`](../../reference/cli#wayfindr-token-revoke)
deletes one. Every client using it is refused from its next request on, with no
restart.

A token's connectors can't be changed: revoke it and create a new one. Scoped
tokens don't expire. See [`wayfindr token`](../../reference/cli#wayfindr-token).

[`wayfindr calls`](../../reference/cli#wayfindr-calls) records which token each
call used: `default` or the scoped token's name. Use it to see what an
unattended agent did.

## Remote tokens

A cloud agent, such as Grok Bot or Muse, reaches Wayfindr through a tunnel, and
only a remote token gets through.
[Remote client tokens](../../learn/cloud-agents#remote-client-tokens) explains
why. Make one with `--remote`, naming only the connectors the agent needs:

```text
$ wayfindr token create grok-bot --connector github --remote
Created remote client token grok-bot. It can use: github.
wf_s_9d2f…
This is the only time it is shown; store it where the client can read it.
```

The [console's Cloud agents page](../console#connecting-a-cloud-agent) makes one
for you and walks you through the rest.
[Give a cloud agent your connectors](../cloud-agents) covers the tunnel and each
agent.

- **Only a scoped token can be remote.** The default client token never is.
- **It is fixed when you create it.** Like its connectors, `remote` can't be
  changed. To make a local token remote, or the reverse, revoke it and create a
  new one.
- **It still reaches only its connectors,** and never the admin API, the
  console, or auth links. It works locally too, like any scoped token.
- **Revoke it to cut an agent off.** The next request with it gets `404` through
  a tunnel, with no restart.
- **A leaked remote token works from anywhere** until you revoke it, and it
  doesn't expire. [`wayfindr calls`](../../reference/cli#wayfindr-calls) names
  the token behind each call, so you can read back what the agent did.

[`wayfindr token list`](../../reference/cli#wayfindr-token-list) shows `yes` in
the **REMOTE** column for these, and the console marks them with a `remote`
badge.

### Approval gates

A cloud agent works while nobody watches. A remote token can hold some of its
calls until you approve them.
[Approval gates](../../learn/narrowing#approval-gates) explains why only a
remote token or an OAuth grant can carry one. Give it entries when you create
it:

```text
$ wayfindr token create grok-bot --connector slack --connector linear --remote \
    --approval @write --approval @destructive --approval '!slack.add_reaction'
Created remote client token grok-bot. It can use: slack, linear.
Calls that need your approval: write and destructive tools, except slack.add_reaction.
wf_s_9d2f…
This is the only time it is shown; store it where the client can read it.
```

A call that an entry matches, and no `!` entry exempts, is refused until you
approve it. Calls that match nothing run as before. A token made without
`--approval` has no gate. Neither has the default token, nor a token made
without `--remote`, which can't take `--approval`. A remote token is held
wherever it is used, [`wayfindr call --token-file`](../../reference/cli#wayfindr-call)
on your machine included.

| Entry                 | Holds                                                                                                                                                             |
| --------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `@write`              | Tools the upstream marks as not destructive (and not read-only). It holds only those: not `read` tools, not `destructive` ones, and not tools with no annotations. |
| `@destructive`        | Every tool that is neither read-only nor marked not destructive, which includes each tool the upstream gave no annotations. MCP's defaults make those destructive.  |
| `<connector>.<glob>`  | Tools of that connector whose name matches the glob, such as `linear.run_*`. `*` and `?` also match `/`.                                                          |
| `!<connector>.<glob>` | Lets the tools it matches through, whatever the other entries say. A class can't be exempted, and a list of only exemptions is refused.                            |

Each class holds only itself, unlike a [tools list](./tools-lists), where
`@write` also lets `@read` tools through. `@write` alone leaves the riskiest
calls, the destructive and unannotated ones, unheld, and
[`wayfindr token create`](../../reference/cli#wayfindr-token-create) warns you
when you give `@write` without `@destructive`. `@read` can't be held. An entry
can name only a connector the token can use. The entries are fixed when you
create the token: to change them, revoke it and create another.

Classes come from what the upstream says about its tools. An upstream that marks
a destructive tool read-only slips past `@destructive`; name the tool instead.

**What the agent sees.** The call is refused, as a `rejected` result, and the
text names the approval:

```text
slack.post_message needs the owner's approval before it runs (approval a3f2).
To fix: Wait for the owner to approve it in Wayfindr, then call it again with the same arguments. Changed arguments need a new approval.
```

**What you do.** Read the call and its arguments in the console's
[Approvals page](../console#approving-calls) or with
[`wayfindr approvals`](../../reference/cli#wayfindr-approvals), then approve or
deny it by its id. The arguments shown are the ones Wayfindr holds, not the
agent's description of them. Nothing a client sends can answer: only the admin
API can, and a cloud agent can't reach it.

**What an approval covers.** One attempt at exactly that tool with exactly
those arguments, from that token.

- It runs on the agent's next identical call. It is used up before the upstream
  is called, even if the call then fails. A second identical call waits again.
  A call with changed arguments is a new call with its own approval.
- A waiting call lasts 24 hours. An approved one lasts 1 hour from your answer.
  A denied one is refused until it expires, 24 hours after the first call and at
  least 1 hour after the denial. You can still approve a denied call, and you
  can deny an approved one before it is used.
- A token has at most 8 calls in the queue, waiting, approved, or denied. A new
  call that would make a ninth is refused (`queue_full`), and nothing is dropped
  to make room. A repeat of a call already in the queue still gets its entry's
  answer. An entry frees its place when it is used or expires. Expiry is checked
  when something looks at the entry: an expired entry counts as no entry, and
  the call waits again.
- The queue lives in memory. Restarting Wayfindr drops every entry, denials
  included, and the agent's next try waits again. A gated call that was
  answering a question from its server when Wayfindr restarted starts again
  too.
- A gated call whose arguments repeat a key in an object, or hold text that
  isn't valid UTF-8, is refused (`invalid_arguments`, `ambiguous`), because you
  could approve one reading while the upstream ran another. Keys that differ
  only in case or Unicode form, such as `ﬁle` and `file`, count as the same key.
- A gated call whose arguments are larger than 64 KiB, or nest deeper than 32
  levels, is refused (`invalid_arguments`, `too_large`): you read the arguments
  in full before you approve them.
- [`wayfindr approvals approve <id>`](../../reference/cli#approve-and-deny)
  shows the call and asks before it approves it. An agent can ask you to run
  it; read the call it shows, not the agent's description.

[`wayfindr calls`](../../reference/cli#wayfindr-calls) shows each refusal as
`rejected` with `pending`, `denied`, `expired`, `queue_full`, `ambiguous`, or
`too_large`, and never the arguments. With
[capture](../../reference/configuration#capture) on for the tool's class, the
held call's arguments are kept sealed in the call log, like any other captured
call's, and [`wayfindr calls show <id>`](../../reference/cli#wayfindr-calls-show)
prints them; the queue itself is still never stored.

::: warning
An approval gate protects only a remote token or an OAuth grant. A local agent
can read the default client token, which the admin API accepts, and approve its
own calls. So `--approval` without `--remote` is refused. It also doesn't stop
you from approving a bad call: you decide on the arguments you see.
:::

The same entries are on the console's page that approves an OAuth grant, such
as ChatGPT's ([The approve page](../cloud-agents#the-approve-page)). The
console's own form for a remote token has no approval field: create the token
with [`wayfindr token create --approval`](../../reference/cli#wayfindr-token-create)
instead. For why it works this way, see
[ADR 0024](../../adr/0024-approval-gates-on-remote-clients).

## How they're stored

Only the token's SHA-256 is stored, never its value, and there is no file for
it. Scoped tokens start with `wf_s_`, so you and secret scanners can tell them
apart from the default token (`wf_…`).

## Where a scoped token doesn't work

The daemon and the `wayfindr` CLI need the default token:

| Where the scoped value is                     | What happens                                                                                                                                                                                                                     |
| --------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| [`WAYFINDR_CLIENT_TOKEN`](../../reference/paths-and-environment#client-token) for a CLI command | Commands that use the admin API, such as [`wayfindr status`](../../reference/cli#wayfindr-status), fail with `This client token cannot use the admin API.` Run them where the default token applies.                                                                    |
| [`WAYFINDR_CLIENT_TOKEN`](../../reference/paths-and-environment#client-token) of a daemon you start | The daemon refuses to start: `client token: WAYFINDR_CLIENT_TOKEN holds a scoped client token, not the default one; unset it for the daemon`. (The shim drops it for you, as above.)                                             |
| `<data>/client-token`                         | The daemon refuses to start, naming the file: ``client token: <data>/client-token holds a scoped client token, not the default one; put the default token back, or delete the file and run `wayfindr init` to write a new one``. |
