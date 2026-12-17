# Quick start: a local agent

By the end of this page, an agent on your computer, such as Claude Code, finds
and calls a Linear tool through Wayfindr. You need a terminal and an MCP client;
nothing else.

## 0. Install Wayfindr

On macOS or Linux:

```sh
curl -fsSL https://atomicpages.github.io/wayfindr/install.sh | sh
```

On Windows, in PowerShell:

```powershell
irm https://atomicpages.github.io/wayfindr/install.ps1 | iex
```

Then check that it is on your `PATH`:

```sh
wayfindr version
```

To install a specific version, or by hand, see [Installation](../guide/installation).

## 1. Set up

```sh
wayfindr init
```

```text
Wayfindr is set up.
…
```

[`wayfindr init`](../reference/cli#wayfindr-init) writes a default config, the
[master key](../learn/credentials) that encrypts your secrets, and the
[client token](../learn/daemon). It never overwrites anything. It also prints the
command that adds Wayfindr to each client; step 3 uses it.

On a terminal, [`wayfindr init`](../reference/cli#wayfindr-init) also asks whether
to send the maintainers a daily [usage report](../learn/observing). Press Enter to
decline.

You don't start the [daemon](../learn/daemon) yourself.
[`wayfindr connector add`](../reference/cli#wayfindr-connector-add) starts it in
the background when it isn't running. To run it at every login, see
[Running the daemon](../guide/running).

## 2. Add connectors

Add one [connector](../learn/connectors) per MCP server. Start with one that needs
no auth and one that signs in with OAuth:

```sh
wayfindr connector add deepwiki --url https://mcp.deepwiki.com/mcp
wayfindr connector add linear --url https://mcp.linear.app/mcp
```

```text
Checking https://mcp.deepwiki.com/mcp … it needs no auth.
Added connector deepwiki.
deepwiki is ready (3 tools).
Checking https://mcp.linear.app/mcp … it uses OAuth.
Added connector linear.
…
Authorize now? [Y/n] y
…
Authorized linear.
linear is ready (23 tools).
```

Your browser opens Linear's consent page. Approve it, and the command returns
once the token is stored ([sign-in](../learn/credentials)). The `Authorize now?`
question appears only in a terminal. In a script, or to sign in later, run
[`wayfindr auth login linear`](../reference/cli#wayfindr-auth-login).

Each tool gets a [qualified name](../learn/connectors), `<connector>.<tool>`, such
as `linear.create_issue`.

::: tip
Already using MCP servers? Import them from your client instead:
[`wayfindr connector import claude-code --dry-run`](../reference/cli#wayfindr-connector-import).
See [Importing from a client](../guide/connectors#importing-from-a-client).
:::

::: details The same connectors, written by hand
Open the file that
[`wayfindr config path`](../reference/cli#wayfindr-config-path) prints and add:

```toml
[connectors.deepwiki]               # no auth
url = "https://mcp.deepwiki.com/mcp"

[connectors.linear]                 # OAuth, with discovery and DCR
url  = "https://mcp.linear.app/mcp"
auth = { type = "oauth" }
```

The daemon picks up the change when you save. Then run
[`wayfindr auth login linear`](../reference/cli#wayfindr-auth-login).
:::

## 3. Connect your client

::: code-group

```sh [Claude Code]
claude mcp add --scope user --transport stdio wayfindr -- wayfindr stdio
```

```sh [Codex]
codex mcp add wayfindr -- wayfindr stdio
```

```sh [OpenCode]
opencode mcp add --global wayfindr -- wayfindr stdio
```

```sh [Gemini CLI]
gemini mcp add --scope user wayfindr wayfindr stdio
```

```sh [VS Code]
code --add-mcp '{"name":"wayfindr","type":"stdio","command":"wayfindr","args":["stdio"]}'
```

```json [Cursor: ~/.cursor/mcp.json]
{
  "mcpServers": {
    "wayfindr": {
      "type": "stdio",
      "command": "wayfindr",
      "args": ["stdio"]
    }
  }
}
```

:::

Each one registers the [shim](../learn/daemon),
[`wayfindr stdio`](../reference/cli#wayfindr-stdio). Zed and the other clients
are in [Clients](../guide/clients). Then restart your client's session, or start a
new one, so it loads the new server.

## 4. Check it

```sh
wayfindr status
wayfindr search linear issues --size 3
```

```text
CONNECTOR  STATE  TOOLS  LAST SYNC             TOKEN EXPIRES
deepwiki   ready  3      2026-11-07T06:20:17Z  -
linear     ready  23     2026-11-07T06:20:41Z  2026-11-14T06:20:41Z

Embeddings: off, lexical only

RANK  TOOL                 SUMMARY
1     linear.list_issues   List issues in the user's Linear workspace.
2     linear.create_issue  Create a new issue in a Linear team.
3     linear.get_issue     Retrieve an issue by its ID.
More results: run the same command with --page 2
```

Every connector should be `ready` ([connector states](../learn/connectors)). If
one isn't, [`wayfindr status`](../reference/cli#wayfindr-status) says what to do
under the table. [`wayfindr search`](../reference/cli#wayfindr-search) shows what
your agent's [search](../learn/search) would return, without an agent. If
something is wrong, see [Troubleshooting](../guide/troubleshooting).

## 5. Ask your agent

Ask for something a connector can do: "Find my open Linear issues." The agent
calls [`search_tools`](../reference/meta-tools#search-tools) with a query such as
"list linear issues", then runs the tool it picked with
[`call_tool`](../reference/meta-tools#call-tool). If it doesn't reach for them,
name them: "use wayfindr's search_tools".

## The result

- Wayfindr runs in the background on your computer and holds Linear's token.
- Your client reaches it through
  [`wayfindr stdio`](../reference/cli#wayfindr-stdio) and sees two tools, not 26.
- [`wayfindr status`](../reference/cli#wayfindr-status) shows both connectors
  `ready`, and your agent's first call to Linear succeeds.

## Next

- [Why Wayfindr](../learn/): the problems it solves, and the reading path through
  every concept on this page.
- [Connectors](../guide/connectors): stdio servers, API keys, and fixing a
  connector.
- [Control what agents can use](../guide/access/): tools lists, scopes, and
  tokens.
- [Quick start: a cloud agent](./cloud-agent): give Grok Bot or
  Muse the same connectors through a tunnel.
