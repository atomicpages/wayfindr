# Add, fix, and remove a connector

<a id="connectors"></a>

At the end, the MCP servers you use are connectors in Wayfindr: added, or
imported from a client you already use; fixed when a setting is wrong; removed
when you're done.

**Before you start:**
[Connectors and upstreams](../learn/connectors#connectors-and-upstreams),
[Transports](../learn/connectors#transports), and
[Connector states](../learn/connectors#connector-states) explain what a
connector is and the states it reports.

```sh
wayfindr connector add fs -- npx -y @modelcontextprotocol/server-filesystem ~/code
wayfindr connector add deepwiki --url https://mcp.deepwiki.com/mcp
wayfindr connector add exa --url https://mcp.exa.ai/mcp --secret-header x-api-key
wayfindr connector import claude-code
```

## Adding a connector

Each [`wayfindr connector add`](../reference/cli#wayfindr-connector-add) writes
a [`[connectors.<name>]`](../reference/configuration#connectors-name) table to
[`wayfindr.toml`](../reference/paths-and-environment#config-file), keeping your
comments and layout, then reports the connector once it connects. It asks an
HTTP server whether it uses OAuth. It stores
[`--secret-header`](../reference/cli#wayfindr-connector-add) values as
[secrets](./secrets). Every flag is in the
[CLI reference](../reference/cli#wayfindr-connector-add).

The tables are plain TOML, and you can write or edit them by hand. A connector
has exactly one of [`command`](../reference/configuration#command) (stdio) or
[`url`](../reference/configuration#url) (HTTP), and each transport accepts only
its own keys. This page covers the common cases; every key is in the
[configuration reference](../reference/configuration).

The daemon watches the config file and applies each save within a moment, so you
don't restart anything, whether a command or your editor changed it.
[Reloading](../reference/configuration#reloading) lists what each change does.

For an OAuth server, see [Sign in to a connector](./authentication). To limit
which of a connector's tools agents can use, see
[Tools lists](./access/tools-lists). For a server on a private CA or one that
takes a client certificate, see
[Private CAs and client certificates](#private-cas-and-client-certificates).

### Step by step

On a terminal, run
[`wayfindr connector add`](../reference/cli#wayfindr-connector-add) with no
flags and it asks instead: the name, the server's URL or the command that
starts it, how a URL connector signs in, and which of a command's environment
variables are secrets. It shows the command line that does the same, then adds
the connector when you say yes:

```text
Connector name: exa
Server URL, or the command that starts it: https://mcp.exa.ai/mcp
How does it sign in?
  1) find out from the server (default)
  2) OAuth
  3) an API key in a header
  4) no sign-in
Choose [1]: 3
Header name [Authorization]: x-api-key
You type its value after the review, without echo; for Authorization, the whole value, such as Bearer <key>.

This runs:
  wayfindr connector add exa --url https://mcp.exa.ai/mcp --secret-header x-api-key
Add it? [Y/n]
Value for header x-api-key:
```

A command is split on spaces, and no shell reads it, so for an argument with a
space, quotes, or `$VAR`, give the command after `--` instead. Other settings,
such as `--env`, `--header`, or `--timeout`, aren't asked here: give them as
flags, or add them afterwards with
[`wayfindr connector edit`](../reference/cli#wayfindr-connector-edit).

### Names and qualified tool names

A name must follow the rule in
[Connector names](../reference/configuration#connector-names). Clients address
every tool by its [qualified name](../learn/connectors#qualified-tool-names),
`<connector>.<tool>`, so pick short, stable names: they show up in every search
result and every call.

### stdio

```toml
[connectors.fs]
command = "npx"
args    = ["-y", "@modelcontextprotocol/server-filesystem", "~/code"]
env     = { LOG_LEVEL = "warn" }
```

| Key                                            | Meaning                                                     |
| ---------------------------------------------- | ----------------------------------------------------------- |
| [`command`](../reference/configuration#command) | The program to run. Looked up on the daemon's `PATH`.       |
| [`args`](../reference/configuration#args)       | Its arguments.                                              |
| [`env`](../reference/configuration#env)         | Extra environment variables for it, on top of the daemon's. |

Wayfindr starts the process to sync its tools when the daemon starts or the
connector is added. It talks MCP to the process over stdin and stdout, and logs
its stderr at debug level. A process left unused for 10 minutes is stopped and
started again by the next call. The connector stays
[`ready`](../learn/connectors#connector-states) in between, and each new process
re-syncs the tools.

The process inherits the daemon's environment, except Wayfindr's own
[`WAYFINDR_*`](../reference/paths-and-environment#environment-variables)
variables, with [`env`](../reference/configuration#env) on top. A daemon that
runs as a service or was started by the shim has the environment it started
with, not your shell's
([What stdio connectors see](../reference/paths-and-environment#what-stdio-connectors-see)).
If a command isn't found, use its absolute path.

A leading `~` in [`command`](../reference/configuration#command) and
[`args`](../reference/configuration#args) expands to your home directory (see
[Home directory](../reference/configuration#home-directory)). Values in
[`args`](../reference/configuration#args) and
[`env`](../reference/configuration#env) can hold
[`${env:NAME}` and `${secret:name}` references](../reference/configuration#templates).

### Streamable HTTP

```toml
[connectors.exa]
url     = "https://mcp.exa.ai/mcp"
headers = { "x-api-key" = "${secret:exa_api_key}" }
```

| Key                                               | Meaning                                                       |
| ------------------------------------------------- | ------------------------------------------------------------- |
| [`url`](../reference/configuration#url)            | The server's MCP endpoint. An absolute `http` or `https` URL. |
| [`headers`](../reference/configuration#headers-1)  | Headers sent with every request. This is where API keys go.   |
| [`auth`](../reference/configuration#connectors-name-auth) | An OAuth table. See [Sign in to a connector](./authentication). |

[`url`](../reference/configuration#url) and header values can hold
[`${env:…}` and `${secret:…}` references](../reference/configuration#templates).
HTTP connectors are re-synced every
[`refresh_interval`](../reference/configuration#refresh-interval), so new
upstream tools show up without a restart.

### Legacy HTTP+SSE

When a [`url`](../reference/configuration#url) connector's `initialize` request
is answered with a 4xx other than 401 or 403, Wayfindr retries with the older
HTTP+SSE transport. It keeps using SSE for that connector until its config
changes. You don't need to set anything for that.

To skip the attempt, force SSE:

```toml
[connectors.legacy]
url       = "https://example.com/sse"
transport = "sse"
```

[`transport`](../reference/configuration#transport) accepts only `"sse"`, and
only on [`url`](../reference/configuration#url) connectors.

### Timeouts

[`timeout`](../reference/configuration#timeout) bounds one
[`call_tool`](../reference/meta-tools#call-tool) on the connector. It is a Go
duration string and defaults to `"2m"`.

```toml
[connectors.slow-reports]
url     = "https://reports.example.com/mcp"
timeout = "10m"
```

A call that runs out of time comes back to the agent as an error result.

## Private CAs and client certificates

A [`[tls]`](../reference/configuration#connectors-name-tls) table gives an HTTP connector its TLS trust and its **client
certificate**. It applies to every connection the connector makes: to its MCP
server, and, for an OAuth connector, to its authorization server for discovery,
registration, sign-in, and refresh. See
[`[connectors.<name>.tls]`](../reference/configuration#connectors-name-tls) for every key.
[`connector add`](../reference/cli#wayfindr-connector-add) and
[`connector edit`](../reference/cli#wayfindr-connector-edit) write it with
`--ca-file`, `--cert-file`, and `--key-file`.

### A server on a private CA

A company server whose certificate comes from an internal CA fails with
`tls_untrusted` (or, for the MCP server itself, `unreachable`) until you trust
that CA. Point [`ca_file`](../reference/configuration#connectors-name-tls) at its PEM certificate; the system's CAs stay trusted
too:

```toml
[connectors.corp]
url  = "https://mcp.corp.example.com/mcp"
auth = { type = "oauth" }
tls  = { ca_file = "~/corp/ca.pem" }
```

[`wayfindr connector add corp --url … --ca-file ~/corp/ca.pem`](../reference/cli#wayfindr-connector-add)
writes the table,
and its check of whether the server uses OAuth trusts the CA too.

### A server that only takes mutual TLS

Some internal servers need no OAuth: they let in any client with a certificate
their CA issued. Give the connector its certificate and key, and no
[`[auth]`](../reference/configuration#connectors-name-auth) table:

```toml
[connectors.metrics]
url = "https://metrics-mcp.corp.example.com/mcp"

[connectors.metrics.tls]
cert_file = "~/corp/client.pem"
key_file  = "~/corp/client.key"
ca_file   = "~/corp/ca.pem"
```

To keep the key out of a file, store it as a secret
([`wayfindr secret set corp_tls_key < client.key`](../reference/cli#wayfindr-secret-set))
and set [`key = "${secret:corp_tls_key}"`](../reference/configuration#connectors-name-tls) instead of
[`key_file`](../reference/configuration#connectors-name-tls).

An OAuth provider can also take the certificate as the OAuth client's credential,
or issue tokens bound to it. Both are in
[Connect a server behind Okta or Entra ID](./authentication-enterprise#the-client-certificate-as-the-oauth-client-s-credential).

### Renewing a certificate

Replace [`cert_file`](../reference/configuration#connectors-name-tls) and its key on disk: Wayfindr presents the new pair
from the next connection, with no reload. It warns 7 days before the
certificate expires ([`certificate_expiring`](../reference/cli#warnings)), in
[`wayfindr status`](../reference/cli#wayfindr-status), the daemon log, and,
within a day, to your agent, whether the connector uses OAuth or not.

[`ca_file`](../reference/configuration#connectors-name-tls) is read when the connector's client is built, so after
replacing it in place, save the config file or restart the daemon. Editing the
[`[tls]`](../reference/configuration#connectors-name-tls) table reconnects the connector and cancels a sign-in in
progress, whose token would be bound to the old certificate.

## Importing from a client

If a client already runs MCP servers,
[`wayfindr connector import`](../reference/cli#wayfindr-connector-import) adds
them as connectors in one edit. It reads the client's files and never changes them. It
works with `claude-code`, `claude-desktop`, `cursor`, `codex`, and `vscode`.

Start with a dry run. It shows what would be added and changes nothing:

```sh
wayfindr connector import claude-code --dry-run
```

```text
Read ~/.claude.json.
Not read: ~/src/app/.mcp.json (in this project; pass --include-project to read it)

  github    https://api.githubcopilot.com/mcp/  (user, ~/.claude.json)
            header Authorization → secret github_authorization
            note: header Authorization stores the value of GITHUB_TOKEN from this shell
  linear    https://mcp.linear.app/mcp  (user, ~/.claude.json)
            OAuth: asked once you confirm

Skipped:
  notes     a connector called notes already exists
  wayfindr  this is Wayfindr itself

Run again without --dry-run to add 2 connectors.
```

A dry run asks no server anything. Then run it again without
[`--dry-run`](../reference/cli#wayfindr-connector-import). It asks you once to
confirm. Then it asks each HTTP server whether it uses OAuth, stores the
secrets, writes the connectors, and reports each one as
[`connector add`](../reference/cli#wayfindr-connector-add) does. Authorize the
OAuth ones with [`wayfindr auth login <name>`](../reference/cli#wayfindr-auth-login).

Project files, such as Claude Code's `.mcp.json`, Cursor's `.cursor/mcp.json`,
and VS Code's `.vscode/mcp.json`, come with the repository you're in, so
whoever wrote it chose their servers and the commands they run. Import reads
them only with
[`--include-project`](../reference/cli#wayfindr-connector-import), and only from the directory you run it in,
not its parents. Pass it only in a project you trust, and check the commands of
`project` entries before you confirm.

### Which values become secrets

Import never writes a credential from a client's config into
[`wayfindr.toml`](../reference/paths-and-environment#config-file):

| In the client's `env` or `headers`         | In the connector                                               |
| ------------------------------------------ | -------------------------------------------------------------- |
| A literal value                            | The secret `<connector>_<key>`, such as `github_authorization` |
| `${VAR}`, set in the shell you import from | Its value, stored as a secret the same way                     |
| `${VAR}`, not set in that shell            | `${env:VAR}`, which the daemon's environment must set          |
| A variable you name with [`--plain-env VAR`](../reference/cli#wayfindr-connector-import) | Plain text, for harmless values such as a log level            |

`${VAR}` in `args` or a `url` becomes `${env:VAR}`. Arguments and URLs are
otherwise copied as written, so if one holds a credential, move it to a
[secret](./secrets) yourself. The full mapping, the skipped entries, and the
files each client is read from are in the
[CLI reference](../reference/cli#wayfindr-connector-import).

### Remove the servers from the client

Once the servers run through Wayfindr, remove them from the client so they don't
also run there. The command prints how for each one:

| Client         | Remove an imported server                                                      |
| -------------- | ------------------------------------------------------------------------------ |
| Claude Code    | `claude mcp remove <name> -s user` (or `-s project`, `-s local`, as printed)   |
| Codex          | `codex mcp remove <name>`; for a project's `.codex/config.toml`, edit the file |
| Claude Desktop | Delete the entry from `claude_desktop_config.json`                             |
| Cursor         | Delete the entry from `~/.cursor/mcp.json` or `.cursor/mcp.json`               |
| VS Code        | Delete the entry from `mcp.json`                                               |

Then add Wayfindr itself to the client, as in
[Connect your agent to Wayfindr](./clients).

## Listing connectors

```sh
wayfindr connector list
```

```text
NAME      KIND   TARGET                                                          AUTH
deepwiki  http   https://mcp.deepwiki.com/mcp                                    -
exa       http   https://mcp.exa.ai/mcp                                          header (secret)
fs        stdio  npx -y @modelcontextprotocol/server-filesystem /Users/you/code  -
```

[`list`](../reference/cli#wayfindr-connector-list) (or `ls`) reads only the
config file, so it works with the daemon stopped.
[`wayfindr status`](../reference/cli#wayfindr-status) shows how each connector
is doing.

## Fixing a connector

You don't remove a connector to fix it. Run
[`wayfindr status`](../reference/cli#wayfindr-status) to see what's wrong;
[Connector states](./troubleshooting#connector-states) says what fixes each
state.

- **Sign-in failed.** Run
  [`wayfindr auth login <name>`](../reference/cli#wayfindr-auth-login) again. The connector stays
  configured, so there is nothing to remove first.
- **A wrong or missing setting.** Run
  [`wayfindr connector edit <name>`](../reference/cli#wayfindr-connector-edit)
  with the flag for that setting. Only that key changes; the other keys, the secrets, and
  the stored sign-in stay.

```sh
wayfindr connector edit gmail --authorize-param prompt=consent
wayfindr connector edit gmail --client-secret
wayfindr connector edit slow-reports --timeout 10m
wayfindr connector edit exa --unset headers.X-Team
wayfindr connector edit linear --url https://mcp.linear.app/mcp
wayfindr connector edit linear --unset auth
```

[`--client-secret`](../reference/cli#wayfindr-connector-edit), [`--secret-header`](../reference/cli#wayfindr-connector-edit), and
[`--secret-env`](../reference/cli#wayfindr-connector-edit) prompt for the new value and replace the stored secret,
which is the fix for a wrong client secret too. A changed [`scopes`](../reference/configuration#common-keys),
[`authorize_params`](../reference/configuration#common-keys), or [`redirect_uri`](../reference/configuration#common-keys) applies at the next
sign-in, and `edit` offers to authorize. A changed [`client_id`](../reference/configuration#common-keys) makes
the connector `needs_auth`, because the stored token belongs to the old client;
see
[Changing a connector's OAuth client](./authentication#changing-a-connector-s-oauth-client).
[`--unset auth`](../reference/cli#wayfindr-connector-edit) turns OAuth off: it removes the
[`auth`](../reference/configuration#connectors-name-auth) table and deletes the
stored sign-in.

A changed [`url`](../reference/configuration#url) makes an OAuth connector
`needs_auth` too, because its token is bound to the old URL; run
[`wayfindr auth login <name>`](../reference/cli#wayfindr-auth-login). Unlike
`add`, `edit` doesn't ask the server whether it uses OAuth. If `add` couldn't
reach the old URL and wrote no auth table, pass [`--oauth`](../reference/cli#wayfindr-connector-edit) with
[`--url`](../reference/cli#wayfindr-connector-edit). [`connector edit`](../reference/cli#wayfindr-connector-edit) lists every flag.

`edit` and the other `connector` commands change only that one table. They
refuse an edit that could change anything else, such as connectors written as an
inline `connectors = { … }` table, and leave the file alone. Edit the table by
hand in that case.

### A config with errors

An invalid save doesn't take the daemon down. It keeps running the last good
config, and [`wayfindr status`](../reference/cli#wayfindr-status) shows why the new one was rejected, with every
problem at once:

```text
Config error: the daemon keeps running its last good config.
  load config /Users/you/.config/wayfindr/wayfindr.toml: invalid config: connectors.My_Server: connector name must match [a-z0-9][a-z0-9_-]{0,62}; connectors.demo.args[1]: bad reference at offset 0: "${HOME}" is not ${env:NAME} or ${secret:name}
```

Unknown keys are errors too, so a typo in a key name is caught rather than
ignored. Fix the file and save; the next valid save clears the error.

## Removing a connector

```sh
wayfindr connector remove gmail
```

```text
Removing gmail will:
  remove [connectors.gmail] from ~/.config/wayfindr/wayfindr.toml
  delete its OAuth credential, if one is stored
  delete its secret gmail_client_secret, if it is stored
Remove gmail? [y/N] y
Removed gmail. Deleted its OAuth credential and its secret gmail_client_secret.
```

[`remove`](../reference/cli#wayfindr-connector-remove) says what it will do
and asks first; the answer defaults to no.
[`--dry-run`](../reference/cli#wayfindr-connector-remove) only says it, and
[`--yes`](../reference/cli#wayfindr-connector-remove) skips the question, which
a script needs because off a terminal there is no one to ask. `rm` is short for
`remove`.

`remove` deletes the table, its subtables, and the comment lines directly above
them, and nothing else in the file. Then it cleans up what the connector owned:

- its stored OAuth credential;
- each secret it referenced that nothing left in the config uses. A secret
  another connector or [`[embedding]`](../reference/configuration#embedding) still uses is kept, and the output says
  which one uses it.

Removing a table by hand, or commenting it out, is different: the daemon drops
the connector but keeps its credential, so putting it back needs no new sign-in.
See [Orphaned credentials](./authentication#orphaned-credentials) to clean those
up, and [Listing secrets](./secrets#listing-secrets) and
[Deleting a secret](./secrets#deleting-a-secret) for secrets you no longer use.

Renaming a connector is a remove plus an add: the new name needs its own
[`wayfindr auth login`](../reference/cli#wayfindr-auth-login).
