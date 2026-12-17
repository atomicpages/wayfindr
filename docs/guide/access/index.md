# Choose how to limit what agents use

<a id="control-what-agents-can-use"></a>

Pick the setting that stops what you want stopped, then follow its page.

**Before you start:** [Narrowing](../../learn/narrowing#narrowing) explains why
your client's own per-tool rules stop working behind Wayfindr, and
[How they combine](../../learn/narrowing#how-they-combine) explains how the four
settings stack.

```toml
# ~/.config/wayfindr/wayfindr.toml
[connectors.gmail]
url   = "https://gmail.example.com/mcp"
tools = ["@read", "create_draft"]        # a tools list: read and draft, never send # [!code focus]

[connectors.github]
url = "https://github.example.com/mcp"

[connectors.linear]
url = "https://linear.example.com/mcp"

[profiles.acme]                          # a profile a client can pick by name # [!code focus]
connectors = ["github", "linear"]        # [!code focus]
```

```toml
# ~/src/acme-api/.wayfindr.toml          # a project scope
connectors = ["github", "linear"]
```

```sh
# a scoped client token for an unattended job
wayfindr token create nightly-triage --connector github --connector linear
```

## Which one do I use?

| You want to                                                            | Use                                                                                    |
| ---------------------------------------------------------------------- | -------------------------------------------------------------------------------------- |
| Block a tool everywhere, such as `send_message` or deletes             | A [tools list](./tools-lists)                                                          |
| Allow only read-only tools of a connector                              | A [tools list](./tools-lists) with `@read`                                             |
| Give agents in one repository fewer connectors or tools                | A [project scope](./project-scopes)                                                    |
| Do the same for a client that connects over HTTP                       | A [profile](./profiles)                                                                |
| Keep limits for a project out of its repository                        | A [profile](./profiles)                                                                |
| Hold an unattended agent to some connectors, whatever it is told       | A [scoped client token](./scoped-tokens)                                               |
| Keep an agent away from the admin API (secrets, credentials, call log) | A [scoped client token](./scoped-tokens)                                               |
| Hold a cloud agent's risky calls until you approve them                | [Approval entries](./scoped-tokens#approval-gates) on a remote client token or an OAuth grant |

## How they combine

A tool is in reach only when every setting allows it. Only a scoped client token
holds against a prompt injection: the client picks its profile and project
scope, and can leave them off. The table of layers, and the order Wayfindr
checks them in, is in
[How they combine](../../learn/narrowing#how-they-combine).

## What agents see

[`search_tools`](../../reference/meta-tools#search-tools) never returns a tool a
layer hides. [`call_tool`](../../reference/meta-tools#call-tool) refuses it and
names the layer, so you know where to change it. Each refusal's exact text is in
[`call_tool` errors](../../reference/meta-tools#call-tool-errors-before-the-upstream-is-called),
and its reason in [`wayfindr calls`](../../reference/cli#wayfindr-calls), such
as `rejected: hidden_by_policy`. A call held for your approval is in
[A call waits for your approval](../troubleshooting#a-call-waits-for-your-approval).

## Check what an agent gets

To see what an agent gets in a directory, with every layer applied:

```sh
cd ~/src/acme-api
wayfindr scope --profile acme
```

See [`wayfindr scope`](../../reference/cli#wayfindr-scope).
