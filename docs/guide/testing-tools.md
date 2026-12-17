# Test a tool before your agent uses it

<a id="testing-a-tool-before-your-agent-uses-it"></a>

At the end, you have run one of a connector's tools yourself and seen its
result, before an agent depends on it.

[`wayfindr status`](../reference/cli#wayfindr-status) says a connector is
[`ready`](../learn/connectors#connector-states), but a wrong API key header or
a half-working sign-in can still fail the first real call, deep inside an
agent's task. Run that call yourself first.
[`wayfindr call`](../reference/cli#wayfindr-call) goes through the same checks,
[narrowing](../learn/narrowing#narrowing), and
[call log](../learn/observing#the-call-log) as an agent's
[`call_tool`](../reference/meta-tools#call-tool).

```sh
wayfindr call linear.search_issues --args '{"query":"login bug"}'
```

```text
ok · 0.8s · 1 KiB
[{"id":"ENG-412","title":"Login fails on Safari"}, …]
```

You can also run it from the [web console](./console): open a connector, then
**Try it** beside a tool.

## Pick a tool

List what the connector offers with
[`wayfindr connector tools`](../reference/cli#wayfindr-connector-tools), with each tool's
[class](../learn/narrowing#tools-lists-and-tool-classes) and how many arguments
it requires:

```sh
wayfindr connector tools linear
```

```text
TOOL           CLASS  EXPOSED  REQUIRED ARGS
create_issue   write  yes      2
search_issues  read   yes      1

2 of 2 tools exposed.
```

Start with a `read` tool: it runs at once and changes nothing. You can only
call a tool the connector's [tools list](./access/tools-lists) exposes. Wayfindr
refuses a hidden one, as it does for an agent.

## Fill in the arguments

Read what the tool takes:

```sh
wayfindr connector tools linear create_issue
```

```text
linear.create_issue (write)

  NAME    TYPE      REQUIRED  DESCRIPTION
  team    string    required  The team's key.
  title   string    required
  labels  string[]            Label names.
```

Add [`--json`](../reference/cli#wayfindr-connector-tools) for the tool's `inputSchema`, the JSON Schema the table is read
from, when you want every detail.

Pass the arguments as a JSON object: inline, from a file, or piped in with
[`--args-file -`](../reference/cli#wayfindr-call):

```sh
wayfindr call linear.create_issue --args '{"team":"core","title":"Test"}'
wayfindr call linear.create_issue --args-file args.json
cat args.json | wayfindr call linear.create_issue --args-file - --yes
```

Piped arguments use up stdin, so the "Run it?" question can't be asked there:
add [`--yes`](../reference/cli#wayfindr-call) for a write tool.

```text
linear.create_issue is a write tool. Run it? [y/N] y
ok · 1.4s · 231 B
Issue ENG-481 created.
```

A `write` or `destructive` tool asks first. In a script, pass
[`--yes`](../reference/cli#wayfindr-call); without it, the command fails before it sends anything.

## Prove a sign-in works

Right after [`wayfindr auth login`](./authentication#authorizing-a-connector),
call a `read` tool. An `ok` result proves the stored credential works against
the real server. If the call fails, the error is the same one an agent would
get, with what to do about it, and the call is in
[`wayfindr calls`](../reference/cli#wayfindr-calls). That holds even when the
sign-in is so broken that Wayfindr can't list the connector's tools: the call
still goes out. Since the tool's class is then unknown,
[`wayfindr call`](../reference/cli#wayfindr-call) asks first, as for a destructive tool.

## See what a scoped token's agent sees

Run the call as a [scoped client token](./access/scoped-tokens) to check what
that token allows. Keep the token in a file, never on the command line, where
`ps` and your shell history would see it:

```sh
wayfindr call github.list_repos --token-file ./nightly.token
```

A connector the token leaves out is refused as if it weren't configured. The
call log names the token.

If the token is a remote client token made with
[`--approval`](../reference/cli#wayfindr-token-create) and the call needs your
[approval](./access/scoped-tokens#approval-gates), it is refused as an agent's
would be. The command prints
`To approve it: wayfindr approvals approve <id>`. Run that: it shows the call
and asks before it approves it. Then run the same call again, with the same
arguments: it runs and uses the approval up. Run without
[`--token-file`](../reference/cli#wayfindr-call), the call uses the default client token, which no gate
holds.

## When the server asks for more

Some tools ask for input mid-call
([elicitation](../learn/credentials#elicitation)). Wayfindr asks you on the
terminal: a form field by field, or a link to open, after which you press Enter.
With [`--json`](../reference/cli#wayfindr-call), the command prints the question and leaves it to you.

## Read the whole result

The output stops at 4 KiB of text. Images and other content show as one line,
such as `image, 48 KiB`. Write the whole result to a file with
[`--output result.json`](../reference/cli#wayfindr-call), or print the daemon's full response with
[`--json`](../reference/cli#wayfindr-call).

See [`wayfindr call`](../reference/cli#wayfindr-call) for every flag and message.
