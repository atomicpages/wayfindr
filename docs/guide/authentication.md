# Sign in to a connector

<a id="authentication"></a>

At the end, each connector that needs a credential has one: an API key stored as
a secret, or an OAuth token from one sign-in. Your agents never see it.

**Before you start:** [Kinds of auth](../learn/credentials#kinds-of-auth) and
[Sign-in and the auth link](../learn/credentials#sign-in-and-the-auth-link)
explain what Wayfindr holds for a connector and how you sign in. The tokens on
this page are the ones a connector presents to its upstream, not the
[client token](../learn/daemon#the-client-token) your agents present to
Wayfindr.

## Which setup you need

Most OAuth connectors need nothing beyond
[`auth = { type = "oauth" }`](../reference/configuration#connectors-name-auth) and one sign-in. Find your case:

| You're connecting                                                                               | What you set up                                                                                                             | See                                                                                                       |
| ----------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------- |
| Your own account on a SaaS server (Linear, Slack, Gmail, GitHub)                                | [`type = "oauth"`](../reference/configuration#common-keys), and a client ID if the provider has no DCR. Sign in once in a browser.                                    | [OAuth](#oauth), [Authorizing a connector](#authorizing-a-connector)                                      |
| A company server behind an enterprise identity provider (Okta, Entra ID, Keycloak, Ping, Auth0) | Your registered OAuth client, proved with a private key or a client certificate. Tokens bound with DPoP or the certificate. | [Connect a server behind Okta or Entra ID](./authentication-enterprise)                                   |
| A server on a private CA, or one that only takes a client certificate                           | A [`[tls]`](../reference/configuration#connectors-name-tls) table with the CA and, if needed, the certificate.                                                                | [Private CAs and client certificates](./connectors#private-cas-and-client-certificates)                   |
| A service with no user: a bot, a CI job, a workload in Kubernetes                               | An unattended grant: Wayfindr gets each token itself, and nobody signs in.                                                  | [Let a service connector get its own tokens](./authentication-unattended)                                |
| A daemon with no browser: a remote machine, a server you reach over SSH                         | A device code, or the browser sign-in through a forwarded port.                                                             | [Signing in without a browser on this machine](#signing-in-without-a-browser-on-this-machine-device-code) |

Behind these, an OAuth connector makes three choices, each with a default that
suits most servers, and any combination works:

- The **grant**: how the connector gets a token. An **auth flow** is a grant you
  take part in: the authorization code, where you sign in in a browser (the
  default), or the device code, where you enter a code on any device. An
  **unattended grant** has no user: client credentials or JWT bearer.
- **Client authentication**: how Wayfindr proves to the provider which OAuth
  client it is: no proof (a public client), a client secret, a private key JWT,
  or a client certificate.
- The **sender constraint**: what binds a token to Wayfindr so a stolen copy is
  useless: nothing (a bearer token, the default), a DPoP key, or a client
  certificate.

## No auth

Leave out [`headers`](../reference/configuration#headers-1) and
[`auth`](../reference/configuration#connectors-name-auth). Wayfindr sends nothing.

## API keys

Put the key in [`headers`](../reference/configuration#headers-1), the way the
server expects it:

```toml
[connectors.exa]
url     = "https://mcp.exa.ai/mcp"
headers = { "x-api-key" = "${secret:exa_api_key}" }

[connectors.internal]
url     = "https://mcp.internal.example.com/mcp"
headers = { Authorization = "Bearer ${env:INTERNAL_MCP_TOKEN}" }
```

Don't paste keys into the config. In one step,
[`connector add --secret-header`](../reference/cli#wayfindr-connector-add)
prompts for the value, stores it as a secret, and writes the reference:

```sh
wayfindr connector add exa --url https://mcp.exa.ai/mcp --secret-header x-api-key
```

Or store a secret yourself with
[`wayfindr secret set`](../reference/cli#wayfindr-secret-set) and reference it
as [`${secret:name}`](../reference/configuration#templates), or read it from the
environment with [`${env:NAME}`](../reference/configuration#templates). See
[Store an API key as a secret](./secrets).

## OAuth

Add an [`[auth]`](../reference/configuration#connectors-name-auth) table with [`type = "oauth"`](../reference/configuration#common-keys). What else goes in
it depends on how the server lets clients register.

| Server supports                     | You configure                                       |
| ----------------------------------- | --------------------------------------------------- |
| Dynamic Client Registration (DCR)   | nothing else: [`auth = { type = "oauth" }`](../reference/configuration#connectors-name-auth) |
| Only clients you register yourself  | [`client_id`](../reference/configuration#common-keys), and [`client_secret`](../reference/configuration#common-keys) if the app has one |
| Client ID Metadata Documents (CIMD) | [`client_metadata_url`](../reference/configuration#discovery-overrides) |

Then authorize it once:

```sh
wayfindr auth login linear
```

### Discovery and DCR

```toml
[connectors.linear]
url  = "https://mcp.linear.app/mcp"
auth = { type = "oauth" }
```

With no [`client_id`](../reference/configuration#common-keys), Wayfindr finds the server's OAuth endpoints by itself. It
reads the server's protected resource metadata, then its authorization server's
metadata, and falls back to the server's own origin for servers that publish
neither. It then registers itself as a client through DCR and keeps that
registration for later sign-ins. How the client is chosen, and what a DCR
registration asks for, are in the
[configuration reference](../reference/configuration#how-the-client-is-chosen);
[ADR 0007](../adr/0007-oauth-discovery-and-registration) lists every lookup in
order.

A discovered connector needs PKCE (a one-time proof that the app finishing the
sign-in is the one that started it). If the authorization server's metadata
doesn't list `S256` in `code_challenge_methods_supported`, the connector goes to
[`auth_error`](../learn/connectors#connector-states): register an app with the
provider and set [`client_id`](../reference/configuration#common-keys).

**Does the server offer DCR?** Run [`wayfindr auth login <name>`](../reference/cli#wayfindr-auth-login). If
there is no [`client_id`](../reference/configuration#common-keys) and the server offers neither DCR nor CIMD, the command stops before
it prints a URL, with:

```text
There is no OAuth client to authorize with: no client_id is configured, and the authorization server supports neither client ID metadata documents nor dynamic client registration.
```

Then register an app with the provider, as in the next section.

### A client you registered

Many providers, such as Slack, don't offer DCR. Register an OAuth app in the
provider's developer console with the redirect URI
`http://127.0.0.1:7777/oauth/callback` (or the URI of
[`server.redirect_uri`](../reference/configuration#redirect-uri) or the
connector's [`redirect_uri`](../reference/configuration#common-keys), if you set one), then give Wayfindr its client
ID:

```toml
[connectors.slack]
url = "https://mcp.slack.com/mcp"

[connectors.slack.auth]
type          = "oauth"
client_id     = "1234.5678"
client_secret = "${secret:slack_client_secret}"
scopes        = ["channels:read", "chat:write"]   # placeholders: the scopes your app and the server use
```

```sh
wayfindr secret set slack_client_secret
```

Or let [`connector add`](../reference/cli#wayfindr-connector-add) write the table and store the secret, which it prompts
for without echo:

```sh
wayfindr connector add slack --url https://mcp.slack.com/mcp \
  --client-id 1234.5678 --client-secret \
  --scope channels:read --scope chat:write
```

A connector with [`client_id`](../reference/configuration#common-keys) is a manual connector.
[`client_secret`](../reference/configuration#common-keys) is optional: leave it out for a public client. It
requires [`client_id`](../reference/configuration#common-keys). It is read from its reference each time it's
needed, never copied into the store. Wayfindr sends the
secret the way the provider's metadata says it accepts; to pick the way
yourself, see
[Client authentication](../reference/configuration#client-authentication).

[`scopes`](../reference/configuration#common-keys) applies only when the server names none (see [OAuth keys](#oauth-keys)).

### Google

Google's MCP servers, such as Gmail at `https://gmailmcp.googleapis.com/mcp/v1`,
don't offer DCR. In the Google Cloud console, enable the API for the Google
service you're connecting, set up the OAuth consent screen, and create an OAuth
client of type **Web application**. Register exactly
`http://127.0.0.1:7777/oauth/callback` as an authorized redirect URI, or the
[`server.redirect_uri`](../reference/configuration#redirect-uri) or connector
[`redirect_uri`](../reference/configuration#common-keys) you configured. Then:

```sh
wayfindr connector add gmail --url https://gmailmcp.googleapis.com/mcp/v1 \
  --client-id 123-abc.apps.googleusercontent.com --client-secret \
  --authorize-param access_type=offline --authorize-param prompt=consent
```

Google issues a refresh token only when the authorization request asks for
`access_type=offline`, and issues a new one on a later sign-in only with
`prompt=consent`. Without them, the connector needs signing in again each time
its access token expires, after about an hour. The flags write them to
[`authorize_params`](../reference/configuration#common-keys):

```toml
[connectors.gmail]
url = "https://gmail.example.com/mcp"

[connectors.gmail.auth]  # [!code focus]
type          = "oauth"  # [!code focus]
client_id     = "123-abc.apps.googleusercontent.com"  # [!code focus]
client_secret = "${secret:gmail_client_secret}"  # [!code focus]

[connectors.gmail.auth.authorize_params]  # [!code focus]
access_type = "offline"  # [!code focus]
prompt      = "consent"  # [!code focus]
```

If the consent screen's user type is **External** and its publishing status is
**Testing**, add your Google account as a test user, or Google refuses the
sign-in. Google also expires a Testing app's refresh tokens after 7 days, so the
connector needs signing in again every week. Publish the app to stop that, or
expect the weekly sign-in. An **Internal** app, on Google Workspace, has neither
limit.

Google can take from minutes to hours to apply a change to a client's redirect
URIs. A `redirect_uri_mismatch` right after you edited the client may clear on
its own: wait, then run [`wayfindr auth login gmail`](../reference/cli#wayfindr-auth-login) again. To fix a setting without
starting over, see [Fixing a connector](./connectors#fixing-a-connector).

### CIMD

Use CIMD when the authorization server supports it and offers no DCR, and you
would rather host one JSON document than register an app in the provider's
developer console. With Client ID Metadata Documents, the client ID is the URL
of a JSON client metadata document that you host. Wayfindr hosts none for you.

```toml
[connectors.example]
url = "https://mcp.example.com/mcp"

[connectors.example.auth]  # [!code focus]
type                = "oauth"  # [!code focus]
client_metadata_url = "https://you.example.org/wayfindr-client.json"  # [!code focus]
```

Wayfindr uses it only when the authorization server advertises
`client_id_metadata_document_supported` and no [`client_id`](../reference/configuration#common-keys) is set. Otherwise it
moves on to DCR. List Wayfindr's redirect URI in the document's `redirect_uris`.

### Endpoints from config

When discovery doesn't work for a server, name the endpoints yourself:

```toml
[connectors.example]
url = "https://mcp.example.com/mcp"

[connectors.example.auth]  # [!code focus]
type                   = "oauth"  # [!code focus]
client_id              = "wayfindr"  # [!code focus]
authorization_server   = "https://auth.example.com"          # skips the resource metadata # [!code focus]
# or, to skip discovery entirely: # [!code focus]
# authorization_endpoint = "https://auth.example.com/authorize" # [!code focus]
# token_endpoint         = "https://auth.example.com/token" # [!code focus]
```

For the browser sign-in, [`authorization_endpoint`](../reference/configuration#discovery-overrides) and
[`token_endpoint`](../reference/configuration#discovery-overrides) go together. A device code needs
[`token_endpoint`](../reference/configuration#discovery-overrides) with [`device_authorization_endpoint`](../reference/configuration#discovery-overrides); an
[unattended grant](./authentication-unattended) needs
[`token_endpoint`](../reference/configuration#discovery-overrides) alone. With endpoints from config and no metadata,
Wayfindr can't tell whether the server supports PKCE, so such a connector needs
a [`client_id`](../reference/configuration#common-keys).

### A redirect URI through a tunnel

The default redirect URI is `http://<listen>/oauth/callback`, which is
`http://127.0.0.1:7777/oauth/callback` unless you changed
[`server.listen`](../reference/configuration#listen).
Some providers refuse loopback or plain-`http` redirect URIs. Run an HTTPS
tunnel (Caddy, ngrok, Tailscale Funnel, Cloudflare Tunnel, or similar) to the
daemon and set
[`server.redirect_uri`](../reference/configuration#redirect-uri) once. Every
connector that signs in through a browser then uses it:

```toml
[server]
redirect_uri = "https://abc.ngrok.app/oauth/callback"
```

To use a different URI for a single connector, set [`redirect_uri`](../reference/configuration#common-keys) in its
[`auth`](../reference/configuration#connectors-name-auth) table. That value wins, and [`redirect_uri = ""`](../reference/configuration#common-keys) puts the connector back on the
loopback default:

```toml
[connectors.picky]
url = "https://picky.example.com/mcp"

[connectors.picky.auth]  # [!code focus]
type         = "oauth"  # [!code focus]
client_id    = "abc123"  # [!code focus]
redirect_uri = "https://picky.example.com/oauth/callback"  # [!code focus]
```

Keep the `/oauth/callback` path, and register the same URI with the provider.
The tunnel only needs to be up while you authorize. Through a tunnel the daemon
serves this callback, and [`/mcp`](../reference/http#mcp) only for a
[remote client token](./access/scoped-tokens#remote-tokens) made for a
[cloud agent](./cloud-agents); see
[Host and Origin checks](../reference/http#host-and-origin-checks). A callback
is accepted only for a sign-in this daemon started and is still waiting on. If
you change the redirect URI of a DCR connector, either key, Wayfindr registers a
new client for the new URI on the next sign-in.

### Changing a connector's OAuth client

A stored token is bound to the OAuth client that obtained it. After you change a
connector's [`client_id`](../reference/configuration#common-keys), with
[`wayfindr connector edit gmail --client-id …`](../reference/cli#wayfindr-connector-edit)
or by hand, the connector goes to `needs_auth` and the old token is never sent:

```text
gmail: The connector's client_id changed since it was authorized. Authorize it again.
  Open the link to authorize the connector again.
  http://127.0.0.1:7777/auth/gmail
```

Run [`wayfindr auth login gmail`](../reference/cli#wayfindr-auth-login). Changing only
[`client_secret`](../reference/configuration#common-keys) keeps the token. Tokens
stored before this check have no recorded client and stay valid until your next
sign-in.

The check covers a [`client_id`](../reference/configuration#common-keys) you set. Removing it with
[`wayfindr connector edit gmail --unset auth.client_id`](../reference/cli#wayfindr-connector-edit)
deletes the stored token, since the connector then registers its own client. A
client Wayfindr registered through DCR changes when it registers again, for
example after a new [`redirect_uri`](../reference/configuration#common-keys); the old token keeps working until it needs a refresh.

### OAuth keys

The keys you set most often, besides [`type = "oauth"`](../reference/configuration#common-keys):

| Key                                                  | Notes                                                                                                                                                                                                                            |
| ---------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| [`client_id`](../reference/configuration#common-keys)                                    | A client you registered. Makes this a manual connector.                                                                                                                                                                          |
| [`client_secret`](../reference/configuration#common-keys)                                | Requires [`client_id`](../reference/configuration#common-keys). Use a [`${secret:…}`](../reference/configuration#templates) reference.                                                                                                                                    |
| [`scopes`](../reference/configuration#common-keys)                                       | For a sign-in, used only when the server names none: its 401 challenge's `scope` wins, then its resource metadata's `scopes_supported`. An [unattended grant](./authentication-unattended#what-you-see) orders them differently. |
| [`grant`](../reference/configuration#grants)          | `"authorization_code"` (the default), `"device_code"`, `"client_credentials"`, or `"jwt_bearer"`.                                                                                                                                |

The rest, such as [`authorize_params`](../reference/configuration#common-keys), [`redirect_uri`](../reference/configuration#common-keys),
[`pkce`](../reference/configuration#security-toggles), [`validate_issuer`](../reference/configuration#security-toggles),
[`token_endpoint_auth_method`](../reference/configuration#client-authentication),
and [`dpop`](../reference/configuration#security-toggles), are in the [configuration reference](../reference/configuration#connectors-name-auth).
[`pkce = false`](../reference/configuration#security-toggles) needs a [`client_secret`](../reference/configuration#common-keys).
[`validate_issuer = false`](../reference/configuration#security-toggles) turns off the issuer checks: that the
authorization server's metadata names its own URL (its issuer), and the
callback's `iss`. Both weaken security. Use them only for a provider that needs
them, and only on that connector.

## Authorizing a connector

An OAuth connector with an auth flow starts in
[`needs_auth`](../learn/connectors#connector-states). Authorize it with the CLI:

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

The command prints the provider's consent URL, opens it in your browser, and
waits. After you approve, the browser comes back to the daemon, which stores the
token, reconnects the connector, and syncs its tools. If the browser doesn't
open, copy the URL yourself. A sign-in that isn't finished within 10 minutes
expires; run the command again. If you press Ctrl-C, or the sign-in fails, the
command prints
``linear was not authorized. Fix the cause, then run `wayfindr auth login linear`.``
The connector stays configured.

You can also select **Sign in** on the connector in the [web console](./console),
or open its [auth link](#the-auth-link).

To prove the sign-in works, call one of the connector's
[`read`](../learn/narrowing#tools-lists-and-tool-classes) tools right away, as
an agent would; see [Test a tool before your agent uses it](./testing-tools):

```sh
wayfindr call linear.search_issues --args '{"query":"login"}'
```

The daemon must be running. On a connector with no
[`[auth]`](../reference/configuration#connectors-name-auth) table of type `oauth`, the command refuses, with
`<name> does not use OAuth: it has no [auth] table of type "oauth".` Run
[`wayfindr connector edit <name> --oauth`](../reference/cli#wayfindr-connector-edit)
to add one, or put its API key in
[`headers`](../reference/configuration#headers-1).

### Signing in without a browser on this machine (device code)

When the daemon runs where no browser can reach its callback, such as on a
server you reach over SSH, you have two ways in.

**A device code** (RFC 8628), if the provider supports it. Nothing needs to
reach the daemon:

```sh
wayfindr auth login github --device
```

```text
Enter code WDJB-MJHT at https://github.com/login/device to authorize github.
Waiting for you to allow access (until 2026-11-07T06:30:00Z). If the page shows an error, fix it and run `wayfindr auth login github --device`; github stays configured.
Authorized github.
github is ready (41 tools).
```

Open the address on any device, your laptop or your phone, enter the code, and
allow access. The daemon asks the provider every few seconds until you do, then
stores the token and reconnects the connector as usual. Add
[`--no-open`](../reference/cli#wayfindr-auth-login) when the machine has no browser at all. To make the device
code the connector's way to sign in, so
[`wayfindr auth login`](../reference/cli#wayfindr-auth-login), the auth link, and the web console all use it,
set [`grant`](../reference/configuration#grants):

```toml
[connectors.github]
url = "https://github.example.com/mcp"

[connectors.github.auth]  # [!code focus]
type      = "oauth"  # [!code focus]
client_id = "Iv1.abc123"  # [!code focus]
grant     = "device_code"  # [!code focus]
```

Wayfindr uses the
[`device_authorization_endpoint`](../reference/configuration#discovery-overrides)
in the authorization server's metadata, or the one you set in the
[`[auth]`](../reference/configuration#connectors-name-auth) table. Without either, the start fails with
`The authorization server does not support signing in with a code on another device (device code).`
Providers that support it include GitHub (turn on **Enable Device Flow** in the
app's settings), Microsoft Entra ID, Okta, and Auth0. Google supports it only
for a client of type **TVs and Limited Input devices**, and only for a few
scopes. Wayfindr shows or opens only an `https` address, or `http` on a loopback
address such as `localhost`, so a hostile server can't send you to a phishing
page that asks for the code.

**The browser sign-in through a forwarded port**, for a provider without device
code support. Forward the daemon's port from your laptop, run
[`wayfindr auth login --no-open <connector>`](../reference/cli#wayfindr-auth-login) on the server, and open the
URL it prints on your laptop:

```sh
ssh -L 7777:127.0.0.1:7777 <host>   # on your laptop
wayfindr auth login --no-open linear      # then, in that SSH session
```

[`--no-open`](../reference/cli#wayfindr-auth-login) only prints the URL and still waits. The browser comes back
to `127.0.0.1:7777` on your laptop, which the tunnel carries to the daemon.

### The auth link

Every `needs_auth` connector has an
[auth link](../learn/credentials#sign-in-and-the-auth-link), such as
`http://127.0.0.1:7777/auth/linear`.
[`wayfindr status`](../reference/cli#wayfindr-status) prints it, and so do
[`search_tools`](../reference/meta-tools#search-tools) (in its
[`unavailable`](../learn/search#unavailable-connectors) and `warnings` lists)
and a failed [`call_tool`](../reference/meta-tools#call-tool). Open it in a
browser on the same machine as the daemon, and press **Continue**. For a
connector with [`grant = "device_code"`](../reference/configuration#grants), the
page then shows the code and a link to where you enter it, instead of sending
you to the provider. What the page does is in
[`/auth/<connector>`](../reference/http#auth-connector).

## Revoking a credential

[Revoking a credential](../learn/credentials#revoking-a-credential) explains
what revoking deletes.

```sh
wayfindr auth logout linear
```

[`wayfindr auth logout`](../reference/cli#wayfindr-auth-logout) cancels any
sign-in in progress, and the connector goes back to `needs_auth`. Nothing is
sent to the provider, so revoke the grant in the provider's settings too if you
want it gone there.

For a connector with an [unattended grant](./authentication-unattended), it
forgets the token Wayfindr holds in memory instead, and deletes any stored
credential a hand edit left behind; the grant runs again at once. If the
connector has no stored credential, there is nothing to do, and the command says
so and exits `0`: `linear has no stored credential; nothing to revoke.`

### Orphaned credentials

Removing a connector by hand, or commenting it out, keeps its credential, so
putting it back needs no new sign-in.
([`wayfindr connector remove`](../reference/cli#wayfindr-connector-remove)
deletes it.) A credential whose connector is gone is orphaned.
[`wayfindr status`](../reference/cli#wayfindr-status) lists orphans until
[`wayfindr auth logout <name>`](../reference/cli#wayfindr-auth-logout) deletes
them, which says
`Revoked the credential of old-linear, which is no longer configured.`

## Token refresh

[Token refresh](../learn/credentials#token-refresh) explains when Wayfindr
refreshes a token, and what happens when a refresh fails. The exact rules:

- A call refreshes the token when it expires within 60 seconds.
- A call that the upstream answers with 401 refreshes the token. After a 401
  refresh, Wayfindr retries the call once.
- An idle connector's token expires; its next call refreshes it.
- An [unattended grant](./authentication-unattended) has no refresh. Wayfindr
  runs the grant again instead.

Wayfindr warns before a token, a refresh token, a registered client, or a
client certificate runs out. [Warnings](../reference/cli#warnings) lists each
one, and [Troubleshooting](./troubleshooting#warnings) says what to do.

## A tool needs more scopes

Some servers ask for more scopes for some tools, which is called step-up. When
an upstream answers 403 with `insufficient_scope`, Wayfindr remembers the extra
scopes and moves the connector to `needs_auth`:

```text
linear: The upstream needs scopes the connector was not granted.
  Open the link to authorize the connector with the larger set of scopes.
  http://127.0.0.1:7777/auth/linear
```

Authorize again, and the new sign-in asks for the larger set. A connector with
an unattended grant needs no sign-in: Wayfindr runs the grant once more with the
larger set (see [Unattended grants](./authentication-unattended#what-you-see)).

## Problems

[`wayfindr status`](../reference/cli#wayfindr-status) explains an
`auth_error` and says what to change.
[OAuth errors](./troubleshooting-oauth#oauth-errors) lists each message, as both
[`wayfindr status`](../reference/cli#wayfindr-status) and
[`wayfindr auth login`](../reference/cli#wayfindr-auth-login) word it, with its
fix.
See [Security](./security) for how credentials and keys are stored.
