# Credentials

Most upstreams want proof of who you are. Wayfindr holds that proof for every
connector, in one place, and your clients never see it.

## Kinds of auth

Without a gateway, each client keeps its own copy of every API key and signs in
to every OAuth server on its own. Five clients and ten servers make fifty
logins to keep alive, and fifty places a key can leak from.

A **credential** is what the [daemon](./daemon) presents to an upstream on
your behalf. A [connector](./connectors) reached by URL uses one of three
kinds of auth:

```toml
[connectors.deepwiki]                                 # none
url = "https://mcp.deepwiki.com/mcp"

[connectors.exa]                                      # an API key in a header
url     = "https://mcp.exa.ai/mcp"
headers = { "x-api-key" = "${secret:exa_api_key}" }

[connectors.linear]                                   # OAuth
url  = "https://mcp.linear.app/mcp"
auth = { type = "oauth" }
```

- **None.** Wayfindr sends nothing.
- **An API key.** Wayfindr sends it in
  [`headers`](../reference/configuration#headers-1), the way the server expects
  it.
- **OAuth.** You sign in once, and Wayfindr keeps the token. The
  [`[auth]`](../reference/configuration#connectors-name-auth) table says how.

A stdio server is a process the daemon starts, so it gets what it needs through
its [`args`](../reference/configuration#args) and
[`env`](../reference/configuration#env) instead.

A client presents only its [client token](./daemon) to Wayfindr. It never
holds an upstream's key or token. Which setup each server needs is in
[Authentication](../guide/authentication#which-setup-you-need).

## Secrets and references

An API key pasted into
[`wayfindr.toml`](../reference/paths-and-environment#config-file) sits in plain
text, in a file you may sync with your dotfiles.

A **secret** is a value Wayfindr stores encrypted. The config holds a
**reference** to it, never the value:
[`${secret:<name>}`](../reference/configuration#templates) reads a stored secret,
and [`${env:<NAME>}`](../reference/configuration#templates) reads a variable from
the daemon's environment.

```toml
[connectors.exa]
url     = "https://mcp.exa.ai/mcp"
headers = { "x-api-key" = "${secret:exa_api_key}" } # [!code focus]
```

```sh
wayfindr secret set exa_api_key
```

```text
Value for secret exa_api_key:
Secret exa_api_key set.
exa is ready.
```

[`wayfindr secret set`](../reference/cli#wayfindr-secret-set) prompts for the
value without echo. The daemon resolves a reference each time it connects to
the connector, so a new secret takes effect at once, with no restart. A
reference to a value that isn't there puts the connector in `auth_error`, and
[`wayfindr status`](../reference/cli#wayfindr-status) names the reference.

Which keys take references, and the grammar of each, is in
[Templates](../reference/configuration#templates). Storing, listing, and deleting
secrets is in [Secrets](../guide/secrets).

## The master key

Encrypted secrets and tokens are only as safe as the key that opens them. A key
stored next to the data protects nothing.

The **master key** is the one key that encrypts everything sensitive in the
store: secrets, OAuth tokens, and the OAuth clients Wayfindr registers.
[`wayfindr init`](../reference/cli#wayfindr-init) creates it in your OS keychain
when one is available, and in a key file in the
[data directory](./daemon) otherwise. Where the daemon looks for it, and
in what order, is in [Master key](../reference/paths-and-environment#master-key).

Lose the key, or change it, and the daemon can no longer read what it stored.
Every OAuth connector then reports:

```text
linear: The stored credential cannot be read, for example because the master key changed.
  Open the link to authorize the connector again.
  http://127.0.0.1:7777/auth/linear
```

::: warning
Back the master key up, and keep the backup apart from the database. Without
it, you set every secret and sign in to every OAuth connector again.
:::

## Sign-in and the auth link

An OAuth connector starts with no token. You find out mid-task, when your agent
reports that it can't reach Linear.

A **sign-in**, or auth flow, is how you give a connector its token: you
approve Wayfindr at the provider in a browser, and the daemon stores the token
as the connector's credential. It has two doors.
[`wayfindr auth login`](../reference/cli#wayfindr-auth-login) starts one from your
terminal:

```sh
wayfindr auth login linear
```

```text
Open this URL to authorize linear:
  https://mcp.linear.app/authorize?client_id=…
Waiting for the browser (until 2026-11-07T06:30:00Z). If the page shows an error, fix it and run `wayfindr auth login linear`; linear stays configured.
Authorized linear.
linear is ready (23 tools).
```

The **auth link** is the other door: a page on the daemon at
[`/auth/<connector>`](../reference/http#auth-connector), such as
`http://127.0.0.1:7777/auth/linear`. Its **Continue** button starts the same
sign-in; opening the link alone starts nothing. Every `needs_auth` connector
carries one, in
[`wayfindr status`](../reference/cli#wayfindr-status), in a
[`search_tools`](../reference/meta-tools#search-tools) result's
[`unavailable` list](./search#unavailable-connectors), and in a failed
[`call_tool`](../reference/meta-tools#call-tool). So your agent can hand it to
you, and you sign in without leaving the task.

Once the sign-in finishes, the daemon reconnects the connector and syncs its
tools.

::: details Signing in without a browser, and connectors with no user
A daemon on a server you reach over SSH can sign in with a device code: you
enter a short code at the provider's address on any device. A connector for a
bot or a CI job can use an unattended grant, where Wayfindr gets each token
itself and nobody signs in. See
[Signing in without a browser on this machine](../guide/authentication#signing-in-without-a-browser-on-this-machine-device-code)
and [Unattended grants](../guide/authentication-unattended).
:::

## Token refresh

An OAuth access token expires, often within the hour. A gateway that refreshes
every token on a timer spends refresh tokens on connectors nobody uses.

Wayfindr uses **lazy refresh**: it refreshes an access token only when a call
needs it, because the token is about to expire or the upstream answered 401.
Nothing refreshes in the background. An idle connector's token may expire, and
its next call refreshes it. The [daemon](./daemon) is the only process
that refreshes, so a rotating refresh token is never spent twice.

When a refresh fails, because you removed Wayfindr's access at the provider
or the refresh token expired, the connector goes to `needs_auth`, and the
call's error carries the auth link:

```text
The connector's token expired and cannot be refreshed.
To fix: Open the link to authorize the connector again.
Link: http://127.0.0.1:7777/auth/linear
```

Some ends are known in advance, such as a token with no refresh token. Wayfindr
reads those dates and warns you before they arrive; it never refreshes early or
signs in for you. See [Warnings](../reference/cli#warnings).

## Revoking a credential

You want Wayfindr to forget an account: you're handing over the machine, or you
signed in with the wrong one.

**Revoking** deletes a connector's stored credential: its token and the OAuth
client Wayfindr registered for it.
[`wayfindr auth logout`](../reference/cli#wayfindr-auth-logout) does it, and
cancels any sign-in in progress:

```sh
wayfindr auth logout linear
```

```text
Revoked the credential of linear.
linear: The connector has not been authorized yet.
  Open the link to authorize it.
  http://127.0.0.1:7777/auth/linear
```

The connector goes back to `needs_auth`. Nothing is sent to the provider, so
remove Wayfindr's access in the provider's settings too if you want it gone
there.

::: details Credentials of removed connectors
Removing a connector from the config by hand keeps its credential, so putting
it back needs no new sign-in. A credential whose connector is gone is an
orphaned credential. [`wayfindr status`](../reference/cli#wayfindr-status) lists
each one until [`wayfindr auth logout`](../reference/cli#wayfindr-auth-logout)
deletes it. See [Orphaned credentials](../guide/authentication#orphaned-credentials).
:::

## Elicitation

Some tools ask you something in the middle of a call: which team should own
this issue, or a link to open to connect an account. The agent can't answer for
you, and a gateway that drops the question fails the call.

**Elicitation** is an upstream asking the user a question during a tool call.
Wayfindr relays it to your client, which asks you, and sends your answer back.
A client at MCP 2026-07-28 that supports elicitation gets the question as an
`input_required` result of
[`call_tool`](../reference/meta-tools#call-tool), and answers by calling again:

```json
{
  "resultType": "input_required",
  "inputRequests": {
    "linear-team": {
      "method": "elicitation/create",
      "params": {
        "message": "linear asks: Which team should own this issue?",
        "requestedSchema": {
          "type": "object",
          "properties": {
            "team": { "type": "string", "enum": ["Core", "Web"] }
          }
        }
      }
    }
  },
  "requestState": "<opaque>"
}
```

Every question starts with the connector's name, so you know who is asking.
Through the shim, [`wayfindr stdio`](../reference/cli#wayfindr-stdio), clients of
older versions are asked too. A client that can't show the question gets an
error that says so. Which clients can be asked is in
[Questions from upstreams](../reference/compatibility#questions-from-upstreams-elicitation);
the exact round trip is in
[Questions from the upstream](../reference/meta-tools#questions-from-the-upstream).

::: details Sampling
An upstream can also ask the client's model to write something, which MCP calls
sampling. Wayfindr declines it, and the call fails with an error that says so.
:::

With credentials in one place, the next question is which of them each agent
may use: see [Limiting what agents reach](./narrowing).
