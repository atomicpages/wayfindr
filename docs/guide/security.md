# Review what Wayfindr protects

<a id="security"></a>

This page lists each threat to the credentials Wayfindr holds, the defense
against it, and where that defense stops. Use it to check a setup before you
trust it with your accounts.

**Before you start:** [Loopback only and the MCP endpoint](../learn/daemon#loopback-only-and-the-mcp-endpoint),
[The client token](../learn/daemon#the-client-token),
[The master key](../learn/credentials#the-master-key), and
[Cloud agents](../learn/cloud-agents) explain the pieces this page checks.

## What it defends against

| Threat                                                                 | Defense                                                                                                                                                                                                                                                                    |
| ---------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Another machine on your network calls the daemon                       | It binds to loopback only, and checks the address it actually bound.                                                                                                                                                                                                       |
| A web page in your browser calls `127.0.0.1:7777`                      | [Host and Origin checks](../reference/http#host-and-origin-checks), and the client token, which a page can't read.                                                                                                                                                         |
| Another user on the machine takes the port while the daemon is stopped | The CLI and the stdio shim send the client token only to a daemon that holds the lock in your data directory, which other users can't open. A client you set up over HTTP, with the token in its environment, does no such check: on a shared machine, use the stdio shim. |
| DNS rebinding                                                          | A request whose `Host` isn't a loopback name or IP on the daemon's port gets 404 on every path but the OAuth callback and, with a remote client token, `/mcp`. The sign-in paths answer only your public URL's `Host`, or a request a tunnel forwarded ([Loopback only](#loopback-only)), so a rebinding page can't learn your public URL. |
| A tunnel for the OAuth callback exposes the daemon                     | A tunnel reaches only the callback and, with a remote client token, `/mcp`. See [Loopback only](#loopback-only).                                                                                                                                                           |
| A cloud agent's remote client token leaks                              | It reaches only its connectors, never the admin API, the console, or auth links. Revoke it, and the next request with it gets `404`.                                                                                                                                       |
| Turning on ChatGPT's sign-in exposes more through the tunnel           | Only the sign-in information (public by design), `/oauth/authorize`, and `/oauth/token`, and only while [`server.oauth.enabled`](../reference/configuration#server-oauth) is true. None of them grants access by itself: see [Cloud agents that sign in](#cloud-agents-that-sign-in). Off, every answer is what it was before. |
| A stranger starts a sign-in to your public address and sends you the link | You must have selected **Connect a client** in the last 10 minutes, or the endpoint answers an error page and keeps nothing. When you open the approve page for your own request, every other waiting request is dropped. The page shows when the request started and the IP your tunnel saw, and tells you to deny a link someone sent you. This narrows the risk and does not rule it out: it still depends on you. |
| A web page you have open opens the approve page for a stranger's request while you connect | The page claims nothing until you select **Continue**, and says to continue only if you just selected Connect in an app. If you continue anyway, your own request arrives too: when more than one request arrived after you selected **Connect a client**, the approve page offers only Deny. You connect again, so it costs you a retry, never a grant. |
| A stranger makes Wayfindr fetch a web address or fill its queue        | Only the client IDs in [`server.oauth.clients`](../reference/configuration#server-oauth) are looked at (ChatGPT's, by default). Any other gets an error page before Wayfindr fetches or keeps anything. |
| An approval comes from somewhere other than your computer              | The approve page is part of the console, which answers only on your computer's loopback address, and needs a console session and its form token. No request through the tunnel reaches it. |
| An OAuth grant for a cloud agent leaks                                 | It reaches only the connectors you ticked, never the admin API or the console. [`wayfindr token revoke <name>`](../reference/cli#wayfindr-token-revoke) deletes the grant, and the next request with its token is refused. Its tokens are random values stored only as hashes. |
| Someone copies your database file                                      | Secrets, tokens, and captured payloads in it are encrypted, and the master key is never in the database. See [Encryption at rest](#encryption-at-rest).                                                                                                                    |
| A copied database shows what agents sent to tools                      | With [capture](#captured-payloads) off, the call log holds no arguments or results, only their sizes and keyed fingerprints, so a copy of the database alone can't confirm a guess at an argument by hashing it. With capture on, the copy holds sealed payloads, which don't open without the master key. See [The call log](#the-call-log). |
| A copied database shows what changed around the calls                  | Events and tool versions are not encrypted. They hold names, ids, hashes, classes, tool definitions, and times, and never a secret value, a token value, a credential, or an argument. An approval event carries only a keyed fingerprint of the arguments, which reveals nothing and confirms no guess. See [The event log](#the-event-log). |
| An agent or a prompt injection tries to read credentials               | No tool returns them. Agents only get tool definitions, results, and advice.                                                                                                                                                                                               |
| A prompt injection takes over an unattended agent                      | Give it a [scoped client token](./access/scoped-tokens): it reaches only its connectors, and no admin API.                                                                                                                                                                 |
| A cloud agent runs a risky call while nobody watches                   | Give its remote client token or OAuth grant [approval entries](./access/scoped-tokens#approval-gates). A matching call is refused until you approve it, with the arguments Wayfindr holds, in the console or with [`wayfindr approvals`](../reference/cli#wayfindr-approvals). A cloud agent can't reach either, so it can't answer for you. |
| A local agent approves its own gated call                              | Not defended: the default client token, which the admin API accepts, sits in a file your account can read. This is why `--approval` is refused on a token that isn't remote.                                                                                              |
| A token leaks to the wrong server                                      | Each OAuth token is bound to its connector's URL and only sent there.                                                                                                                                                                                                      |
| A stolen OAuth token is replayed elsewhere                             | With DPoP or a certificate-bound token, it is useless without Wayfindr's key or certificate.                                                                                                                                                                               |
| A hostile server shows you a phishing page for a device code           | Wayfindr shows or opens only an `https` address, or `http` on loopback.                                                                                                                                                                                                    |
| An upstream's tool schema makes Wayfindr fetch something               | Schemas are validated with remote and file `$ref` loading turned off.                                                                                                                                                                                                      |
| Secrets end up in logs or bug reports                                  | Wayfindr redacts header values, tokens, auth codes, secret values, what an agent or an upstream sent, and URL query strings and user info before it logs them. A captured payload that fails to open is logged by a reason from a fixed list, never by its text. A `${…}` in a connector's URL shows as the reference.                                                                                          |

What it does not defend against: other processes running as your user. Any
program that can read your home directory can read the default client token and
talk to the daemon, just as it could read your shell's API keys. That includes
approving any call an [approval gate](./access/scoped-tokens#approval-gates)
holds and opening any [captured payload](#captured-payloads). It can also
change the store, so it can edit or remove any event in the
[event log](#the-event-log), and nothing shows that. Run untrusted code under
another account or in a container.

## Loopback only

Anyone on your network, and any page in your browser, can try to reach a port on
your machine. The daemon answers only on loopback.
[`server.listen`](../reference/configuration#listen) must be a loopback address:
an IP in `127.0.0.0/8`, `::1`, or the name `localhost`. Anything else is a
config error:

```text
Error: load config /Users/you/.config/wayfindr/wayfindr.toml: invalid config: server.listen: host "0.0.0.0" must be a loopback address such as 127.0.0.1
```

Wayfindr never resolves names to check them. Because a hosts file can map
`localhost` anywhere, the daemon also checks the address it actually bound, and
refuses to serve with `listen address is not loopback` if it isn't.

There is no setting to listen on another interface. Wayfindr treats a request
as remote, coming through a tunnel or proxy, when its `Host` isn't a loopback
name with the daemon's port, or when it carries a forwarding header such as
`X-Forwarded-For`. A proxy that rewrites `Host` to `127.0.0.1` doesn't change
that. Every header it reads, and each route's rule, is in
[Host and Origin checks](../reference/http#host-and-origin-checks).

**What answers through a tunnel.**

- `/oauth/callback`, with no token, for a sign-in you started in the last 10
  minutes. See [The OAuth callback](#the-oauth-callback).
- `/mcp`, only with a [remote client token](./access/scoped-tokens#remote-tokens),
  for a [cloud agent](./cloud-agents), and then only that token's connectors.
  With ChatGPT's sign-in on, an OAuth grant you approved works here the same
  way.
- While [`server.oauth.enabled`](../reference/configuration#server-oauth) is
  true, the sign-in paths, with no token, and only for a request through your
  tunnel. See [Cloud agents that sign in](#cloud-agents-that-sign-in).

Everything else gets `404 page not found`, whatever token it carries: the admin
API, the console, auth links, and `/healthz`. So does `/mcp` with no token, a
wrong or revoked token, or any token that isn't remote, the default client token
included. With sign-in off it is never `401`, so a request from the internet
can't learn which tokens exist. With sign-in on, those requests to `/mcp`
through your tunnel get `401` with a challenge that names the sign-in
information, which ChatGPT needs. It is the same answer for every token, so it
still tells a stranger nothing about which tokens exist.

A tunnel must add a forwarding header, or its requests look local and the
default client token would work through it. ngrok, Cloudflare Tunnel, and
Tailscale Funnel add them. [Give a cloud agent your connectors](./cloud-agents)
sets up a tunnel and a remote client token step by step, and says which header
each proxy needs. Through a tunnel the token is the only defense, so give it
only the connectors its agent needs, keep it out of chats and logs, and revoke
it when you stop using the agent. See
[ADR 0021](../adr/0021-remote-client-tokens).

## Client tokens

Any program on your machine can open a connection to the daemon's port. The
client token is what stops it from calling your tools. Clients send it as a
bearer token:

```http
Authorization: Bearer wf_…
```

The **default client token**, which
[`wayfindr init`](../reference/cli#wayfindr-init) writes, is 32 random bytes. It
can use every connector and the admin API, which includes approving any call
that an [approval gate](./access/scoped-tokens#approval-gates) holds. The daemon
compares tokens in constant time. Where it lives and how to override it are in
[Client token](../reference/paths-and-environment#client-token). To replace it,
see [Rotating the client token](./running#rotating-the-client-token).

Every route also checks `Host` and `Origin`. A request with the wrong token gets
`401`. A scoped client token on `/admin/…` gets `403`. A request with a foreign
`Origin` gets `403`. A foreign `Host` gets `404`, except on the routes a tunnel
may reach, so a rebinding page can't even learn which paths exist, or your
public URL. Each route's rule is in
[Host and Origin checks](../reference/http#host-and-origin-checks).

The stdio shim reads the token itself, so clients that use
[`wayfindr stdio`](../reference/cli#wayfindr-stdio) never see it.

## Limiting what an agent can reach

Give every agent that runs unattended a
[scoped client token](./access/scoped-tokens): it holds the agent to the
connectors you name and keeps it off the admin API, so a prompt injection can't
reach your other connectors. A cloud agent gets a
[remote client token](./access/scoped-tokens#remote-tokens), which is a scoped
token that can also come in through a tunnel.

A remote client token or an OAuth grant can also hold some calls until you
approve them ([approval gates](./access/scoped-tokens#approval-gates)). You read
the real arguments, and an approval covers one call with exactly those. It
protects only remote client tokens and OAuth grants, because a local agent can
use the default token to approve its own calls. The gate shows you the call; you
decide whether it is safe.

A [tools list](./access/tools-lists) hides a connector's tools from every
client, but trusts the upstream's read-only and destructive hints, so name the
tools you allow for anything that matters. Profiles and project scopes are
chosen by the client, so they keep a cooperative agent focused and are no
defense. [How they combine](../learn/narrowing#how-they-combine) says which
layer holds against what.

## Cloud agents that sign in

ChatGPT can't send a token, so with
[`[server.oauth]`](../reference/configuration#server-oauth) on, Wayfindr is its
own authorization server (OAuth) for `/mcp`. It is off unless you turn it on, in
the console's Cloud agents page or with
[`server.oauth.enabled`](../reference/configuration#server-oauth). Off, every
answer is what it was before. The guards are explained in
[How a sign-in stays safe](../learn/cloud-agents#how-a-sign-in-stays-safe);
this section is the full path.

**What it opens through the tunnel.** The sign-in information (two documents that
name your public address and its sign-in and token addresses), `/oauth/authorize`,
and `/oauth/token`. The documents hold nothing secret. The other two start and
finish a sign-in, and neither can grant access alone. Each route is in
[Sign-in for cloud agents](../reference/http#oauth).

- **You arm it.** `/oauth/authorize` keeps a request only in the 10 minutes after
  you selected **Connect a client** in the console. With no arm it answers an
  error page and fetches nothing. There is one arm at a time, and it ends when
  you open the approve page for your own request. Turning sign-in off or on,
  changing [`public_url`](../reference/configuration#public-url), or changing
  [`server.oauth.clients`](../reference/configuration#server-oauth) ends it too,
  and drops every waiting request: select **Connect a client** again.
- **Only listed clients.** Only the client IDs in
  [`server.oauth.clients`](../reference/configuration#server-oauth), by default
  ChatGPT's, are looked at. Wayfindr fetches one client's document from its
  address and requires the redirect address to be in it.
- **You approve on your computer.** The authorize address doesn't approve
  anything. It sends your browser to the approve page in the console on the
  loopback address, which needs your console session and its form token, and
  where you pick the connectors. Only then does the browser go back to the
  client with a one-time code, valid for 60 seconds. Nobody approves from
  another device.
- **The token address wants that code.** A client trades it, with the secret it
  made before it started, for an access token (one hour) and a refresh token.
  They are random, stored only as hashes, and work only for the connectors you
  ticked and only for `<public_url>/mcp`.

**Consent phishing is narrowed, not ruled out.** Anyone can start a sign-in to
your public address from their own ChatGPT account and send you the link. The
arm, the drop of every other waiting request when you open your own, and the
count of requests that arrived keep a stranger's request from sitting in front
of yours. When more than one request arrived, the approve page shows no Approve
button. What is left is a stranger's request that is the only one to arrive,
which you approve despite the page. Also left: whether the client ties its
sign-in to your browser, which Wayfindr can't check.

**Cutting it off.**
[`wayfindr token revoke <name>`](../reference/cli#wayfindr-token-revoke) deletes
a grant and its tokens, and the next request is refused. Turning sign-in off,
changing [`public_url`](../reference/configuration#public-url), or removing the
client from [`server.oauth.clients`](../reference/configuration#server-oauth)
suspends every affected grant: none of its tokens work until you undo the
change. The call log names the grant behind each call. The decision and its
other options are in
[ADR 0022](../adr/0022-authorization-server-for-remote-clients).

## The OAuth callback

`/oauth/callback` is served for any `Host` without a token. That lets you route
an OAuth [`redirect_uri`](../reference/configuration#connectors-name-auth) or
[`server.redirect_uri`](../reference/configuration#redirect-uri) through a
tunnel when a provider won't redirect to `127.0.0.1`. The callback only
completes an auth flow you started in the last 10 minutes: it needs that flow's
`state`, and the issuer is checked (RFC 9207) before the code is exchanged. The
rest of a tunnel's reach is in [Loopback only](#loopback-only). See
[A redirect URI through a tunnel](./authentication#a-redirect-uri-through-a-tunnel)
and [`/oauth/callback`](../reference/http#oauth-callback).

## Encryption at rest

Someone who copies your database file gets nothing they can use without the
master key. Secrets you store with
[`wayfindr secret set`](../reference/cli#wayfindr-secret-set), OAuth tokens with
their DPoP keys, the clients Wayfindr registers with authorization servers,
and, when you turn on [capture](#captured-payloads), the arguments and results
it keeps of a call, are sealed with AES-256-GCM. Each value is bound to its
row, so a sealed value moved to another row fails to open. Tool definitions,
the catalog, sync records, tool versions, the event log, and a call log row's
metadata are not encrypted. They hold no credentials.

The master key is never in the database. It is in
[`WAYFINDR_SECRET_KEY`](../reference/paths-and-environment#master-key), the OS
keychain, or `master.key` beside the database. Where Wayfindr looks, and in what
order, is in [Master key](../reference/paths-and-environment#master-key).

When the key is in `master.key`, don't back up the data directory as one piece:
anyone with a backup of both `master.key` and the database can read your
secrets. A `master.key` that group or others can read is refused (`chmod 600`
it). The daemon logs a warning at every start that reads the key from the file;
prefer the keychain or
[`WAYFINDR_SECRET_KEY`](../reference/paths-and-environment#master-key). If the
key is lost, the stored secrets and tokens can't be read; see
[The master key](./secrets#the-master-key).

## Credentials stay in the daemon

The daemon adds credentials to upstream requests itself. Agents get tool
definitions, results, and advice. An error carries a summary, a fix, and, for
`needs_auth`, an auth link such as `http://127.0.0.1:7777/auth/linear`, which
starts a sign-in in your browser and carries no token.
[`${secret:…}` and `${env:…}`](../reference/configuration#templates) references
stay unresolved in the config, and
[`wayfindr status`](../reference/cli#wayfindr-status) names a missing
reference, never a value; see [References](./secrets#references).

An OAuth token is bound to the connector's
[`url`](../reference/configuration#url) (RFC 8707). If you change the
[`url`](../reference/configuration#url), the connector goes to `needs_auth` and
the old token is never sent to the new address.

## Keys and certificates

Connectors behind an enterprise identity provider hold more than a token. See
[Connect a server behind Okta or Entra ID](./authentication-enterprise) for how
to set each one up.

- **Signing keys.** `--signing-key` stores the private key as a secret, so it is
  sealed like any other, and the config holds only its `${secret:…}` reference
  ([`[connectors.<name>.auth.signing_key]`](../reference/configuration#connectors-name-auth-signing-key)).
  Only the JWTs it signs leave the daemon: each lives 60 seconds and is used
  once. Your provider gets only the public key. With
  [`client_secret_jwt`](../reference/configuration#client-authentication), the
  secret never leaves the daemon either; only a JWT signed with it does.
- **DPoP keys.** Where each is kept, and when it's replaced or deleted, is in
  [DPoP](./authentication-enterprise#dpop).
- **Client certificates.** The certificate itself is public. Its private key is
  read from `key_file` at each new connection, so keep that file mode 0600 in a
  directory only you can read; Wayfindr doesn't check its mode. Or store the key
  as a secret and set `key = "${secret:…}"` in
  [`[tls]`](../reference/configuration#connectors-name-tls), so it is sealed.
- **Unattended grants.** A
  [`client_credentials` or `jwt_bearer`](../reference/configuration#grants)
  token, and its DPoP key, are held in memory only and never stored, so a
  restart costs one token request. A workload token in
  [`[auth.assertion]`](../reference/configuration#connectors-name-auth-assertion)
  is read for each grant and never kept.

Wayfindr doesn't log these keys, tokens, or assertions, and doesn't put them in
the errors it builds. The device-code address rule is in
[Signing in without a browser](./authentication#signing-in-without-a-browser-on-this-machine-device-code).

## Logs

A log you share in a bug report can leak a credential. Before anything is
written, Wayfindr keeps out header values, access and refresh tokens,
authorization codes, secret values, and the query strings and user info of URLs.
An embedding provider's error body is scrubbed of the API key. Logs do name your
connectors, their URLs (without query strings), and the names of your secrets
and variables. Read a log before you share it.

Log files Wayfindr creates are mode 0600.

## The call log

The call log records every [`call_tool`](../reference/meta-tools#call-tool)
call, so it must not become a copy of what agents sent and read. By default it
isn't. Of a call's arguments and result it keeps only the sizes, and a
fingerprint of each: a keyed digest that shows two calls sent the same
arguments, or got back the same result, to the same tool with the same client
token, and nothing else. A fingerprint can't be read back into what it came
from, and it is keyed with a key derived from the
[master key](./secrets#the-master-key), which is never in the database, so
someone with a copy of the database alone can't confirm a guess at an argument
by hashing it. The rest of each row is metadata: who called and through which
entry, which tool and definition, how it ended, and which rounds and approval
it belongs to. The columns are in
[`wayfindr calls`](../reference/cli#wayfindr-calls). The one exception is a call
that didn't end `ok`: it keeps the error text the agent got back, on one line,
cut to 500 bytes, with URL query strings masked. An upstream's error can quote
what the agent sent, such as a search query, and it is deleted with its call
after the retention period. That excerpt is the same with capture on or off.
A name is cut to 256 bytes, and control and bidirectional characters in it are
replaced, so printing the log can't send escape sequences to your terminal or
reorder its text.

The client's name is whatever the client says it is. The token is what the
daemon checked: `default` or a scoped token's name, and, for a scoped token,
which one, since the row also records when it was created, so a token made
again under a revoked name isn't read as the old one. Use the token to see what
an unattended agent did; see [The call log](../learn/observing#the-call-log).

Rows are deleted after [`[calls] retention`](../reference/configuration#retention),
30 days by default. Set it to `"0s"` to record nothing.

### Captured payloads

To keep what a call sent and what came back, turn on
[`[calls] capture`](../reference/configuration#capture) for a tool class. From
then on a call to a tool of that class keeps its arguments as sent, and the
result as the agent got it. A content block that isn't text, such as an image,
is kept as its type and size. Each payload is sealed with the
[master key](./secrets#the-master-key), under AES-256-GCM as a secret is, and
bound to its own row and to its own field: one copied into another row, or
swapped for the other field of its row, fails to open. Each is kept up to
[`capture_max_bytes`](../reference/configuration#capture-max-bytes), 64 KiB by
default, so a larger one is cut and the rest is not kept. A payload never
outlives its row: it is deleted after
[`capture_retention`](../reference/configuration#capture-retention), 7 days by
default, and a row deleted by `retention` takes its payloads along. The row
stays after its payloads are gone and still says it was captured.

- **Who opens a payload.** Only the admin API, which answers on loopback only
  and takes the default client token or a console session. You open one with
  [`wayfindr calls show <id>`](../reference/cli#wayfindr-calls-show) or on the
  [call's page](./console#a-call-in-full). A scoped client token is refused
  there, and a cloud agent can't reach it.
- **Not defended: a local process running as you.** It can read the default
  client token, so it can open any captured payload, as it can read a pending
  approval's arguments, and it could call the same tool itself.
- **A copied database shows no payload.** With capture on, the copy holds the
  sealed payloads, which don't open without the master key, and it still can't
  confirm a guess at one. Everything else in it is what it was with capture
  off: names, sizes, whether calls matched, and the error excerpt of a call
  that didn't end `ok`.
- **Capture trusts annotations.** Capture is by class, and a class comes from
  the upstream's annotations. A tool an upstream labels read-only is not
  captured under `@write`, as it is not gated under `@write`.
- **Nothing sealed leaves the machine.** Neither a payload nor a fingerprint
  reaches the daemon log, the [operator metrics](#metrics-export), or the
  [usage report](../reference/telemetry).
- **The record is not tamper-evident.** You control the store and the key, and
  nothing in the call log shows that a row, its payloads, or its cut flags
  were changed or removed.

Turning capture off stops new captures and leaves the payloads already stored
to expire after `capture_retention`. That expiry goes on with capture off and
with the log off, so `retention = "0s"` doesn't keep them for good.

## The event log

The [event log](../learn/observing#the-event-log) records every change around
the calls, so you can read back who created a client token, when a tool's
definition changed, and which of your approvals let calls through. An event
holds names, ids, hashes, classes, and times, and nothing else: never a secret
value, a token value, a credential, or an argument. A `secret_set` names the
secret and not its value. A `token_created` names the client token and not
the token. An approval event carries the call's argument fingerprint, the same
keyed digest [the call log](#the-call-log) keeps. It is bound to the user, the
connector, and the tool, it shows when two calls sent the same arguments, and
it can't be read back into them. An event is not encrypted, because it holds
nothing to open, and it is deleted with its retention.

The [history of a tool's definition](../learn/observing#the-history-of-a-tool-s-definition)
holds each tool's definitions as the upstream published them for agents: the
text of its `tools/list` that [`search_tools`](../reference/meta-tools#search-tools)
returns, which is its name, title, description, input schema, output schema,
and annotations. It is not sealed either.

- **Local, and not tamper-evident.** The event log and the definition history
  are on this machine, for you. A process running as you can edit or remove
  an event or a version through the store, and nothing shows it. Nothing in
  them is exported: the [operator metrics](#metrics-export) and the
  [usage report](../reference/telemetry) carry no event.
- **Not a complete record.** A full queue drops an event rather than slow a
  sync, and the daemon log says how many. Retention removes the rest. With
  [`[events] retention`](../reference/configuration#events) set to `"0s"`,
  nothing is recorded at all.
- **Class is the upstream's word.** A version's class and a tool event's come
  from the upstream's annotations, so an upstream that relabels a destructive
  tool read-only changes the class in the history too, as it changes what
  capture and the approval gate cover.

## Metrics export

An export sends data off your machine, so it must carry nothing you didn't
choose to send. It is the second thing that can leave your machine of its own
accord, after the opt-in [usage report](../reference/telemetry), and it is
separate from it. Setting it up is in
[Export metrics](./monitoring#export-metrics), and every field it carries in
[What leaves your machine](../reference/metrics#what-leaves-your-machine).

- **Off by default.** Nothing is recorded or sent until
  [`[metrics] enabled`](../reference/configuration#metrics) is `true`.
- **Your endpoint only.** It goes to the
  [`endpoint`](../reference/configuration#endpoint) you set and nowhere else,
  never to the maintainers. It doesn't follow redirects, and `OTEL_*` variables
  can't redirect it.
- **Metadata only.** Names, counts, and times: never a tool's arguments or
  results, error text, a credential, or the name a client says it is. The names
  it does carry are ones you chose. A hosted backend sees them.
- **Header values are masked in logs.**
  [`headers`](../reference/configuration#headers) can hold credentials, such as
  an API key. Use `${secret:…}` references so the file doesn't.
- **Prefer `https://`.** The export honors `HTTP_PROXY` and `HTTPS_PROXY`, so
  with an `http://` endpoint a proxy on the way sees your headers in clear. Plain
  `http://` is fine only for a receiver on your own machine, which never uses a
  proxy.

What it doesn't protect: it can't hide a name from whoever runs the endpoint, and
a receiver that forwards metrics onward forwards the names with them.

## Service units

A service unit file is readable by other processes (launchd requires that), so
it must hold no secret.
[`wayfindr service install`](../reference/cli#wayfindr-service-install) never
writes [`WAYFINDR_SECRET_KEY`](../reference/paths-and-environment#master-key) or
[`WAYFINDR_CLIENT_TOKEN`](../reference/paths-and-environment#client-token) into
it, and warns if they are set. The service reads the master key from the
keychain or `master.key`, and the token from `client-token`. See
[The service's environment](./running#the-service-s-environment).

## Files

| File                            | Mode                                 |
| ------------------------------- | ------------------------------------ |
| Data directory                  | 0700                                 |
| `<data>/client-token`           | 0600                                 |
| `<data>/master.key`             | 0600                                 |
| `<data>/daemon.lock`            | 0600                                 |
| `<data>/wayfindr.log`           | 0600                                 |
| `wayfindr.toml`, made by `init` | 0600                                 |
| [`[tls]`](../reference/configuration#connectors-name-tls) `key_file` | Yours to set: keep it 0600 |
| `<data>/wayfindr.db`            | 0600, inside the 0700 data directory |
| Service unit file               | 0644                                 |

If you move the database with
[`storage.dsn`](../reference/configuration#dsn), put it in a directory only you
can read.
