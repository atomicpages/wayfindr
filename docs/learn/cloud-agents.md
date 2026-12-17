# Cloud agents

Some agents run on their vendor's computers, not on yours. This page shows how
they reach your connectors through a tunnel you run, and what keeps that path
narrow.

## Agents in a vendor's cloud

You want Grok Bot to read your Linear issues while you sleep. Grok Bot runs on
xAI's servers. Wayfindr runs on your computer and answers only on its loopback
address ([The daemon and its clients](./daemon)). When Grok Bot asks for
`http://127.0.0.1:7777/mcp`, it asks its own machine, and nothing answers.

A **cloud agent** is an always-on agent that runs in a vendor's cloud: Grok Bot,
Muse (Meta), and ChatGPT. To Wayfindr it is one more client. It reaches the same
[`/mcp`](../reference/http#mcp) endpoint as a local client, and it calls the same
two tools, [`search_tools`](../reference/meta-tools#search-tools) and
[`call_tool`](../reference/meta-tools#call-tool). Wayfindr never calls it.

| Agent    | How it proves who it is            |
| -------- | ---------------------------------- |
| Grok Bot | A remote client token in a header  |
| Muse     | A remote client token in a header  |
| ChatGPT  | An OAuth grant, after it signs in  |

The rest of this page builds that path one piece at a time: an address the
agent can reach, a token it carries, and a sign-in for the agent that can't
carry one.

## Tunnels and the public URL

Wayfindr never listens on a public interface, and no setting makes it. A cloud
agent needs a public `https` address all the same.

A **tunnel** is a program you run, such as ngrok, Cloudflare Tunnel, or
Tailscale Funnel. It gives your computer a public `https` address and passes
what arrives there on to the daemon's loopback port. You choose it, start it,
and stop it. Wayfindr never starts, stops, or configures one.

The **public URL** is the address your tunnel serves. You save it as
[`server.public_url`](../reference/configuration#public-url), so the console can
write the agent's setup text and test the path:

```toml
[server]
public_url = "https://your-name.ngrok-free.dev"
```

The public URL lets nothing in. Wayfindr never compares a request against it.

What Wayfindr does check is where each request came from. A request that
arrives through a tunnel is a **remote request**: it carries a forwarding
header that the tunnel adds, or names a host that isn't the daemon's loopback
address. A remote request reaches almost nothing. The console, the admin API,
and auth links answer it with `404`, whatever token it carries.

::: details How Wayfindr tells a tunnel from your own computer
A tunnel adds a header such as `X-Forwarded-For` to each request it passes on.
ngrok, Cloudflare Tunnel, and Tailscale Funnel add one on their own. A proxy you
set up yourself may not. Without that header, a request from the internet looks
like one from your own computer, and the rules for your own computer apply to
it. The console's connection test catches this and says "Not safe". The full
rule, with every header Wayfindr reads, is in
[Host and Origin checks](../reference/http#host-and-origin-checks).
:::

A tunnel and a public URL give the agent an address. The next section gives it
something to carry.

## Remote client tokens

Your default client token reaches every connector and the admin API
([The daemon and its clients](./daemon)). Through a tunnel, anyone who
learns your address can try it. So a remote request to
[`/mcp`](../reference/http#mcp) with the default client token, or with any token
made for a local client, is refused.

A **remote client token** is a scoped client token
([Limiting what agents reach](./narrowing)) made for one cloud agent. It
is the only token that lets a remote request reach
[`/mcp`](../reference/http#mcp). You make it with `--remote` and name only the
connectors the agent needs:

```sh
wayfindr token create grok-bot --connector linear --remote
```

```text
Created remote client token grok-bot. It can use: linear.
wf_s_6kq1…
This is the only time it is shown; store it where the client can read it.
```

In every other way it is a scoped client token. It reaches only its connectors,
never the admin API. It works from your own computer too. Its connectors and
its remote setting are fixed when you create it.

Through a tunnel, the token is the only lock. Give it to one agent, keep it out
of chats, and cut the agent off when you stop using it:

- [`wayfindr token revoke`](../reference/cli#wayfindr-token-revoke) refuses its
  next request.
- Stopping the tunnel cuts off every cloud agent at once.

A remote client token can also hold some of the agent's calls until you approve
them, with an approval gate ([Limiting what agents reach](./narrowing)).
To connect Grok Bot or Muse step by step, follow
[Quick start: a cloud agent](../quick-start/cloud-agent).

## Agents that sign in with OAuth

ChatGPT's form for a custom MCP server has no field for a header. It can't
carry a remote client token. It signs in with OAuth instead, and it expects the
server to run that sign-in.

**Wayfindr's authorization server** is that sign-in, built into the daemon. It
is off until you turn it on with
[`[server.oauth]`](../reference/configuration#server-oauth). It then answers
ChatGPT's sign-in requests through your tunnel, with your public URL as its
issuer:

```toml
[server]
public_url = "https://your-name.ngrok-free.dev"

[server.oauth]   # [!code focus]
enabled = true   # [!code focus]
```

A sign-in ends in an **OAuth grant**: ChatGPT's access to Wayfindr, which you
approve on your own computer. You pick its connectors when you approve it, and
it can carry an approval gate, like a remote client token. To you it is one
more token:

- [`wayfindr token list`](../reference/cli#wayfindr-token-list) shows it with
  the kind `oauth` and ChatGPT's host.
- [`wayfindr token revoke`](../reference/cli#wayfindr-token-revoke) deletes it,
  and ChatGPT is refused from its next request.
- It is bound to your public URL. Turning sign-in off, changing
  [`server.public_url`](../reference/configuration#public-url), or removing
  ChatGPT from [`server.oauth.clients`](../reference/configuration#server-oauth)
  suspends it: its tokens are refused until you undo the change.

::: details Why the grant is bound to the public URL
The grant was approved for one address, `<public_url>/mcp`. When that address
changes, the grant no longer names where ChatGPT reaches you, so Wayfindr
refuses it rather than guess. Set the old address back, or connect ChatGPT
again under the new one. The routes the sign-in opens are listed in
[Sign-in for cloud agents](../reference/http#oauth).
:::

The sign-in opens a door that a token never does. The next section is what
keeps it narrow.

## How a sign-in stays safe

ChatGPT names itself by a public address. Anyone can start a sign-in to your
public URL from their own ChatGPT account and send you the link. If you approved
it, their account would get the connectors you tick.

Wayfindr's authorization server keeps that narrow with three guards:

- **You arm it.** Wayfindr keeps a sign-in request only for a few minutes after
  you select **Connect a client** on the console's Cloud agents page. Unarmed,
  it refuses every sign-in and fetches nothing. Opening the approve page for
  your own request uses the arm up and drops every other waiting request.
- **One request is expected.** Wayfindr counts the requests that arrive while
  it is armed. When more than one arrived, the approve page has no **Approve**
  button. A stranger's request costs you a retry, never a grant.
- **You approve on loopback only.** The approve page is part of the console,
  which answers only on your computer's loopback address and needs your console
  session. Nobody approves from another device, and a tunnel never reaches it.

When a second request arrived, the approve page says so and refuses:

```text
2 connection requests arrived after you selected Connect a client. Only one was
expected, so this can't be approved. Choose Deny, then select Connect a client
and try again in ChatGPT.
```

What the guards leave open: a stranger's request that is the only one to
arrive, which you approve despite the page. The page shows when the request
started and the address your tunnel reported, so approve only a sign-in you
started a minute ago.

::: details The full model
The whole path, from the sign-in information to the token endpoint, is in
[Cloud agents that sign in](../guide/security#cloud-agents-that-sign-in), and
the decision and its other options are in
[ADR 0022](../adr/0022-authorization-server-for-remote-clients).
:::

To connect ChatGPT, follow [ChatGPT](../guide/cloud-agents#chatgpt) in the Cloud
agents guide.
