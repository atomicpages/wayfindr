# Store an API key as a secret

<a id="secrets"></a>

At the end, your config file holds a reference to each API key or client
secret, never the value, so you can commit it to your dotfiles.

**Before you start:**
[Secrets and references](../learn/credentials#secrets-and-references) explains
what a secret and a reference are.

Reference the value in [`wayfindr.toml`](../reference/paths-and-environment#config-file):

```toml
[connectors.exa]
url     = "https://mcp.exa.ai/mcp"
headers = { "x-api-key" = "${secret:exa_api_key}" }

[connectors.github]
url     = "https://api.githubcopilot.com/mcp/"
headers = { Authorization = "Bearer ${env:GITHUB_TOKEN}" }
```

Then store the secret:

```sh
wayfindr secret set exa_api_key
```

```text
Value for secret exa_api_key:
Secret exa_api_key set.
exa is ready.
```

[`wayfindr connector add`](../reference/cli#wayfindr-connector-add) does both
steps for you. [`--secret-header`](../reference/cli#wayfindr-connector-add)
(HTTP) and [`--secret-env`](../reference/cli#wayfindr-connector-add) (stdio)
prompt for the value, store it as the secret `<connector>_<key>`, and write the
reference:

```sh
wayfindr connector add exa --url https://mcp.exa.ai/mcp --secret-header x-api-key
```

```text
Value for header x-api-key:
Stored secret exa_x-api-key.
Added connector exa.
exa is ready (3 tools).
```

The name is lowercased, characters a secret name can't hold become `_`, and it
is cut to 63 characters.

Two connectors can make the same name: `google` with `DRIVE_TOKEN` and
`google_drive` with `TOKEN` both make `google_drive_token`. A name another
connector or [`[embedding]`](../reference/configuration#embedding) already uses
is refused before you are asked for the value, because storing it would change
what that one sends. Pick another connector name or key. See
[`wayfindr connector add`](../reference/cli#wayfindr-connector-add).

## Secret names

A new secret's name follows the
[connector-name rule](../reference/configuration#connector-names):
[`wayfindr secret set GitHub.Token`](../reference/cli#wayfindr-secret-set) is
refused with
`secret name "GitHub.Token" must match [a-z0-9][a-z0-9_-]{0,62}`. Names older
releases allowed, with capitals or dots, keep working;
[`wayfindr secret set`](../reference/cli#wayfindr-secret-set) has both rules.

## References

Pick the kind of reference first:

- **A stored secret**, [`${secret:name}`](../reference/configuration#templates), for anything the daemon must
  always find. It is encrypted in the store, and a new value takes effect
  without a restart.
- **An environment variable**, [`${env:NAME}`](../reference/configuration#templates), for a value the daemon's
  environment already sets, such as in a CI job. Changing it means restarting
  the daemon.

A reference can sit inside a longer value, and a value can hold more than one:
`"Bearer ${secret:token}"` and `"https://${env:HOST}/mcp"` both work. Which
keys take references, and the grammar of each name, are in
[Templates](../reference/configuration#templates). Anywhere else, `${…}` is plain text, and a shell-style
`${HOME}` in a key that takes references is a config error: write
`${env:HOME}`.

A secret can sit anywhere in a connector's [`url`](../reference/configuration#url),
its path included, as in a per-user URL such as
`https://mcp.example.com/s/${secret:mcp_key}/mcp`. Errors, logs, and
[`wayfindr status`](../reference/cli#wayfindr-status) show the reference, never
its value: `Post "https://mcp.example.com/s/${secret:mcp_key}/mcp": connection refused`.
The database doesn't hold it either: the URL a token is bound to is stored as a
SHA-256 digest, and Wayfindr doesn't cache OAuth metadata that names the URL.

### When references are resolved

The daemon resolves a reference each time it connects to the connector, so a
new secret needs no reload or restart.
[Templates](../reference/configuration#templates) has the exact rule, including when
[`[embedding] api_key`](../reference/configuration#embedding) is resolved (see
also [Embeddings](./embeddings#when-the-provider-is-down)).

A missing value puts the connector in
[`auth_error`](../learn/connectors#connector-states), and
[`wayfindr status`](../reference/cli#wayfindr-status) names the reference:

```text
exa: The connector's config refers to secret:exa_api_key, but no such secret is stored.
  Store the secret, or fix the reference in the connector's config.
```

```text
search: The connector's config refers to env:SEARCH_API_KEY, but the daemon's environment does not set it.
  Set the variable in the daemon's environment and restart it, or fix the reference.
```

::: warning
[`${env:…}`](../reference/configuration#templates) reads the environment of the daemon, not of your shell or
your client. A daemon started by the shim inherits the environment of the client
that started it. A daemon run as a service sees only what
[the login service sees](../reference/paths-and-environment#what-the-login-service-sees).
Changing a variable means restarting the daemon.
:::

### Imported values

[`wayfindr connector import`](../reference/cli#wayfindr-connector-import)
stores the credentials it reads from another client's config as secrets, and
turns a `${VAR}` your shell doesn't set into `${env:VAR}`, to which the warning
above applies. See
[Which values become secrets](./connectors#which-values-become-secrets).

## `wayfindr secret set`

```sh
wayfindr secret set <name>
```

[`wayfindr secret set`](../reference/cli#wayfindr-secret-set) reads the value
from stdin and sends it to the running daemon, which encrypts and stores it. Run it again to replace a value.

| stdin is       | Behavior                                                   |
| -------------- | ---------------------------------------------------------- |
| a terminal     | Prompts `Value for secret <name>:` and reads without echo. |
| a pipe or file | Reads all of it, then drops one trailing newline.          |

```sh
# From a password manager, without the value touching your shell history
op read "op://Private/Exa/api key" | wayfindr secret set exa_api_key
```

It refuses a name that breaks the [name rule](#secret-names), an empty value,
and a value over about 64 KiB. The daemon must be running; otherwise the command
fails with:

```text
Error: daemon is not running on 127.0.0.1:7777: start it with `wayfindr start`, or run it as a service with `wayfindr service install`
```

After storing the value, the daemon reconnects the connectors that were waiting
on it and the command reports each one:

```text
Secret exa_api_key set.
exa is ready.
```

If no connector was waiting on it:

```text
Secret exa_api_key set. Connectors that use it pick it up on their next connect.
```

## Listing secrets

```sh
wayfindr secret list
```

```text
NAME          USED BY
exa_api_key   connectors.exa
embed_key     embedding.api_key
old_token     -
```

Each stored secret's name, and what in the daemon's running config refers to
it: a connector (`connectors.<name>`) or
[`[embedding] api_key`](../reference/configuration#embedding)
(`embedding.api_key`). `-` means nothing does, so the secret is safe to delete.
Values are never shown.
[`--json`](../reference/cli#wayfindr-secret-list) prints the same as JSON. The
daemon must be running.

## Deleting a secret

```sh
wayfindr secret remove exa_api_key
```

```text
Deleted secret exa_api_key.
```

[`wayfindr secret remove`](../reference/cli#wayfindr-secret-remove) deletes
one secret. Delete only a secret nothing refers to: a connector that still
refers to it goes to `auth_error` the next time it needs the value. The daemon
must be running.

[`wayfindr connector remove`](../reference/cli#wayfindr-connector-remove)
already deletes the secrets the removed connector used that nothing else in the
config uses, and
[`wayfindr connector edit`](../reference/cli#wayfindr-connector-edit) deletes
the ones an edit leaves unused. Both say which
secrets they deleted. See
[Removing a connector](./connectors#removing-a-connector).

No command shows a stored secret's value.

## The master key

Secrets are encrypted under the
[master key](../learn/credentials#the-master-key).
[Master key](../reference/paths-and-environment#master-key) has where the daemon
looks for it, the mode `master.key` must have, and how to generate a key for
[`WAYFINDR_SECRET_KEY`](../reference/paths-and-environment#master-key).

::: warning
Back the master key up, but not together with the database. Without it, you set
every secret and authorize every OAuth connector again.
:::

A daemon run as a service never sees
[`WAYFINDR_SECRET_KEY`](../reference/paths-and-environment#what-the-login-service-sees),
so use the keychain or the key file there. See [Run the daemon](./running).
