# Give each project its own tools

<a id="profiles"></a>

At the end, each project's client picks a profile by name, and agents there see
only the connectors and tools that profile allows. It works for a client that
connects over HTTP, and the limits live in your config, not in the repository.

```toml
# ~/.config/wayfindr/wayfindr.toml
[connectors.github]
url = "https://github.example.com/mcp"

[connectors.linear]
url = "https://linear.example.com/mcp"

[profiles.acme]                   # [!code focus]
connectors = ["github", "linear"] # [!code focus]

[profiles.acme.tools]             # [!code focus]
github = ["@read"]                # ANDed with [connectors.github].tools # [!code focus]
```

**Before you start:** [Profiles](../../learn/narrowing#profiles) explains what a
profile is. [How they combine](../../learn/narrowing#how-they-combine) explains
why it only narrows, and why a client can leave it off.

## Define the profile

Add a [`[profiles.<name>]`](../../reference/configuration#profiles-name) table,
as above. Its keys are the same as in a `.wayfindr.toml`: `connectors` and one
[tools list](./tools-lists) per connector. Profile names follow the
[connector-name rule](../../reference/configuration#connector-names). Every rule
is in [`[profiles.<name>]`](../../reference/configuration#profiles-name).

## Pick a profile for a project

The project picks the profile by name, in the client's own per-project config. A
profile is only a name there: what it allows stays in your config.

::: code-group

```sh [Claude Code]
claude mcp add --scope local wayfindr -- wayfindr stdio --profile acme
```

```toml [Codex: .codex/config.toml]
[mcp_servers.wayfindr]
command = "wayfindr"
args = ["stdio", "--profile", "acme"]
```

```json [Cursor over HTTP: .cursor/mcp.json]
{
  "mcpServers": {
    "wayfindr": {
      "url": "http://127.0.0.1:7777/mcp?profile=acme",
      "headers": {
        "Authorization": "Bearer ${env:WAYFINDR_CLIENT_TOKEN}"
      }
    }
  }
}
```

:::

In Claude Code, `--scope local` applies to this project only; use
`--scope project` instead to write the project's `.mcp.json`, which you can
commit. Either entry takes precedence over a user-wide `wayfindr` entry of the
same name.

Any other client works the same way: add `--profile <name>` after
[`wayfindr stdio`](../../reference/cli#wayfindr-stdio), or `?profile=<name>` to
the HTTP URL ([`/mcp`](../../reference/http#mcp)). Name the profile once. A
client that sends it twice, such as `--profile` and `?profile=` together, is
refused.

## With a scope file

A profile and a `.wayfindr.toml` both apply when a client names a profile and
runs [`wayfindr stdio`](../../reference/cli#wayfindr-stdio) in a project with a
scope file. A tool must pass your config's tools list, the profile, and the
file.

Check what an agent gets:

```sh
cd ~/src/acme-api
wayfindr scope --profile acme
```

```text
Profile: acme
Project scope: /Users/you/src/acme-api/.wayfindr.toml

CONNECTOR  IN SCOPE  PROFILE TOOLS  SCOPE TOOLS
github     yes       @read          @read, create_pull_request
gmail      no        -              -
linear     yes       as configured  as configured
```

[`wayfindr scope --profile`](../../reference/cli#wayfindr-scope) reads the
profile from the running daemon. An unknown name is an error that lists the
profiles your config defines.

## When a profile applies

When does an edit take effect, and what happens when the profile is wrong?

- **On every request.** The daemon looks the name up in its running config each
  time. After you edit a profile, the daemon reloads the config and the next
  request uses it. No client has to reconnect.
- **Only with a valid config.** A profile that names a connector your config
  doesn't have is a config error, unlike in a scope file. The daemon keeps its
  last good config until you fix it, and
  [`wayfindr status`](../../reference/cli#wayfindr-status) shows the error.
- **Fails closed.** If the client names a profile your config doesn't define,
  Wayfindr refuses every request from it, rather than give it everything.
  [`wayfindr stdio --profile`](../../reference/cli#wayfindr-stdio) with a name
  that isn't valid doesn't start.

## What agents see

[`search_tools`](../../reference/meta-tools#search-tools) doesn't return what a
profile hides, and naming a connector outside it in `connectors` gets
`No connector is called …`. [`call_tool`](../../reference/meta-tools#call-tool)
refuses a hidden tool, naming `the Wayfindr profile acme`, and
[`wayfindr calls`](../../reference/cli#wayfindr-calls) shows
`rejected: hidden_by_profile`. The exact text is in
[`call_tool` errors](../../reference/meta-tools#call-tool-errors-before-the-upstream-is-called).
