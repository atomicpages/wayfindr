# Use the web console

<a id="web-console"></a>

At the end, your browser shows the running daemon: every connector at once,
what agents called, what changed around the calls, what search returns, your
client tokens, and the calls that wait for your approval. The console runs
inside the daemon, on the same loopback address, and needs nothing else
installed.

**Before you start:** the daemon must be running; see [Run the daemon](./running).
[Loopback only and the MCP endpoint](../learn/daemon#loopback-only-and-the-mcp-endpoint)
explains why the console answers only on your computer.

```sh
wayfindr ui
```

```text
Opened the console at http://127.0.0.1:7777/ui/.
```

[`wayfindr ui`](../reference/cli#wayfindr-ui) signs your browser in with a
one-time link. To open the console somewhere else, such as another browser,
print the link instead:

```sh
wayfindr ui --no-open
```

The link works once, for one minute. After that the browser stays signed in
until it is idle for 12 hours or the daemon stops. Run
[`wayfindr ui`](../reference/cli#wayfindr-ui) again to sign in again.

### On a remote host

For a daemon on a server you reach over SSH, forward its port from your laptop,
print the link on the server, and open it on your laptop:

```sh
ssh -L 7777:127.0.0.1:7777 <host>   # on your laptop
wayfindr ui --no-open               # then, in that SSH session
```

Forward to the same port on your laptop as the daemon's
[`listen`](../reference/configuration#listen) port. The console answers only a
loopback address with the daemon's own port, so a link opened on another port
gets `404 page not found`. That port must be free on your laptop: if Wayfindr
runs there too, run [`wayfindr stop`](../reference/cli#wayfindr-stop) first, or
`ssh` only warns that it can't forward, and the link opens your laptop's own
daemon, which refuses the code.

## What it shows

| Page          | What you see                                                                                                                                          | What you can do                                                                                                                                                                              |
| ------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Connectors    | Each connector's state, its advice when it needs you, tools in search, last sync, and token expiry.                                                   | Add a connector, sign one in.                                                                                                                                                                |
| A connector   | Every tool its upstream serves now, its class, and whether its tools list exposes it.                                                                 | Open a tool to read its definition as the upstream sends it. **Try it** on an exposed tool runs one real call from a form ([Test a tool](./testing-tools)). Sign in again, or sign out. |
| Calls         | The call log, newest first: each tool's class, `×N` on a repeated call, each result's size. Filtered by connector or by calls that did not end OK.    | Open a call that failed to read its error. Open any call to read everything recorded of it, the other rounds of its chain, and what [capture](#a-call-in-full) kept of it.                   |
| Events        | The event log, newest first: each change around the calls with its detail, and a notice when the log is off.                                          | Filter by connector or by kind.                                                                                                                                                              |
| Search        | What [`search_tools`](../reference/meta-tools#search-tools) returns to a client for a query, with each tool's word and meaning ranks.                |                                                                                                                                                                                              |
| Client tokens | Your scoped client tokens and OAuth grants (marked `oauth` with the client's host), their connectors, which are remote, and when each was last used. | Create a token (shown once), revoke a token or a grant.                                                                                                                                      |
| Approvals     | The calls of cloud agents that wait for you: client, tool, class, state, age, and every argument.                                                     | Approve or deny a call, revoke an approval ([Approving calls](#approving-calls)).                                                                                                            |
| Cloud agents  | The remote client tokens and OAuth grants you made for cloud agents, their connectors, and when each was last used.                                  | Connect Grok Bot, Muse, or ChatGPT step by step, test the connection, revoke a token or grant.                                                                                               |

A connector whose name matches a brand (`gmail`, `github-work`) shows that
brand's logo, which your browser loads from [theSVG](https://thesvg.org) on
`cdn.jsdelivr.net`. Other connectors, and every connector while you are
offline, show their first letter. See
[ADR 0019](../adr/0019-connector-logos-from-thesvg) for why.

The connectors page refreshes every 10 seconds. After you select **Sign in**,
finish the sign-in in the tab that opens; the connector's row turns `Ready` on
the next refresh. For a connector with
[`grant = "device_code"`](../reference/configuration#grants), the tab shows a
code and a link to the provider's page, where you enter it; see
[Signing in without a browser on this machine](./authentication#signing-in-without-a-browser-on-this-machine-device-code).

The console shows what the CLI shows: it reads the same answers from the daemon
as [`wayfindr status`](../reference/cli#wayfindr-status),
[`wayfindr calls`](../reference/cli#wayfindr-calls),
[`wayfindr calls show`](../reference/cli#wayfindr-calls-show),
[`wayfindr events`](../reference/cli#wayfindr-events),
[`wayfindr search --explain`](../reference/cli#wayfindr-search),
[`wayfindr connector tools`](../reference/cli#wayfindr-connector-tools), and
[`wayfindr token list`](../reference/cli#wayfindr-token-list).

### A call in full

Select any call on the **Calls** page to open its own page, `/ui/calls/<id>`.
It shows one call with everything recorded of it: when it arrived; the
client, the client token, and which instance of the token; whether it came in
through `/mcp` or through the admin API, as a call from
[`wayfindr call`](../reference/cli#wayfindr-call) or the console's **Try it**
does; the tool, its class, and a hash of its definition as it was when the
call arrived; the profile; how it ended and how long it took; the sizes and
fingerprints of the arguments and of the result, where `0 B` means the call
sent no arguments; the chain the call belongs to and its round in it; the
approval it waited for or spent, if any; and a **Captured payloads** row.
**Rounds** lists every round of the same call that is still in the log, oldest
first, and each links to its own page. On the **Calls** page, a later round of
one call is marked `round N`.

**Captured payloads** says what became of the call's arguments and result.
They are kept only when [`[calls] capture`](../reference/configuration#capture)
is on for the tool's class, and sealed with the master key until the page
opens them.

| Captured payloads | What the page shows                                                                                                                                                             |
| ----------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `—`               | The call was never captured: capture isn't on for its tool's class, the call resolved no tool, or the daemon couldn't give the row its id, which means the system's random source failed and shouldn't happen. The page shows nothing more. |
| `kept`            | The call was captured, and a **Captured payloads** card shows **Arguments** and **Result**: what the agent sent and what came back, as capture kept them.                       |
| `expired`         | The call was captured, and its payloads were deleted after [`[calls] capture_retention`](../reference/configuration#capture-retention). A note says so where the card would be. |

In the card, a whole payload is shown as it decodes, with a character you
could not see written as an escape, like an approval's arguments, and a
content block that isn't text is named by its type and size. A payload cut at
[`[calls] capture_max_bytes`](../reference/configuration#capture-max-bytes) is
shown as the text that was kept, never parsed, under the line `Cut at the
capture limit. The rest was not kept.` A call that sent no arguments shows
`— No arguments were sent.`, and one that no result came back to shows
`— No result came back.`

Only the admin API opens a payload, and the console reaches it on this
computer. A process running as you can reach it too; see
[Captured payloads](./security#captured-payloads). A fingerprint shows only
that two calls sent the same arguments, or got back the same result; it can't
be read back into them. The count of matching requests is on the **Calls**
page, which makes it; the call's own page has none.
[`wayfindr calls show <id>`](../reference/cli#wayfindr-calls-show) prints the
same in a terminal and, after the hash, the
[definition it names](../learn/observing#the-history-of-a-tool-s-definition),
which this page doesn't show.

### The Events page

**Events**, beside **Calls** in the sidebar, lists the
[event log](../learn/observing#the-event-log): every change the daemon
recorded around the calls, newest first, up to 100 of them. The page says
how long events are kept, and that it is not a complete record.

Each row gives the time, the change in words (`tool changed`,
`approval granted`), its scope (the connector it concerns and what changed
in it), and its detail: a tool's class and, for a change, the class before
and the fields that differed, with the definition hashes; or, for an
approval, the tool, the client token, and a fingerprint of the arguments,
which reveals nothing of them.

Filter by **connector** or by **kind** at the top of the list. The list
changes as soon as you pick one.

When [`[events] retention`](../reference/configuration#events) is `"0s"`, the
event log is off: a notice says so and how to turn it on, and the events
recorded before stay listed.

## Adding a connector

Select **Add connector** on the connectors page. Pick the kind, give it a name,
and fill in how to reach it:

| Kind          | You enter                                                                                           |
| ------------- | --------------------------------------------------------------------------------------------------- |
| Remote URL    | The server's URL and how it signs in: detect automatically, OAuth, an API key in a header, or none. |
| Local command | The command, its arguments (one per line), plain environment variables, and secret variables.       |

The daemon adds the connector's table to the end of your config file, the way
[`wayfindr connector add`](../reference/cli#wayfindr-connector-add) does, and
leaves the rest of the file as it was. Header and variable values you mark as
secret are stored encrypted, and the file gets a
[`${secret:…}`](../reference/configuration#templates) reference instead. The
connector then connects, and its page opens. When it uses OAuth, select
**Sign in** there to finish.

**Local commands are reviewed first.** A command connector runs a program on
your computer, as you, each time Wayfindr connects. So the console doesn't add
one straight from the form: it shows the exact command, each argument, and the
environment (secret values masked) and waits for you to select **Add and run**.
The review lasts 5 minutes. **Back** returns to the form.

If the file changed while the connector was being added, for example because you
saved it in an editor, nothing is written and the form says so. Add the
connector again.

## Connecting a cloud agent

The **Cloud agents** page walks you through connecting an agent that runs in the
cloud, such as Grok Bot, Muse, or ChatGPT. For Grok Bot and Muse, you pick the
agent and the connectors it may use, save the public `https` address your tunnel
(ngrok, Cloudflare Tunnel, or Tailscale Funnel) gives you, and create a remote
client token, which is shown once. **Test connection** then checks the whole
path from the internet to the daemon, and the page ends with text to copy into
the agent. Keep the page open until the agent is set up: Wayfindr keeps only a
hash of the token, so leaving the page loses it. Revoke a token from the same
page's list. [Give a cloud agent your connectors](./cloud-agents) covers the
tunnel and each agent in full.

**ChatGPT** has no token. Its path asks for the public address, then turns on
sign-in (OAuth) with one button, which saves
[`server.oauth.enabled`](../reference/configuration#server-oauth) in your config
file and arms a connection. The last step shows what to enter in ChatGPT, a
**Connect a client** button, and, once armed, "Ready for ChatGPT until" a time 10
minutes ahead. The arm is what lets a sign-in through. You can **Test the
connection** and turn sign-in off from the same step. While sign-in is on, the
first step shows **Connect a client** on the ChatGPT row too, so you can connect
again without going through the steps.

When ChatGPT sends your browser to Wayfindr, it lands on the console's **approve
page**, on this computer:

1. A plain page with a **Continue** button always comes first, because your
   browser arrives from another site and the console doesn't know you yet.
   Select **Continue**. If it comes back, you aren't signed in: run
   [`wayfindr ui`](../reference/cli#wayfindr-ui), then select **Continue**
   again.
2. The approve page shows the client and its host, the host your browser
   returns to, when the request started, and the IP address your tunnel
   reported, labelled "reported by your tunnel". Approve only if you clicked
   Connect in the client a few minutes ago. Choose **Deny** if someone sent you
   the link.
3. Keep or change the name, and tick the connectors.
4. Optionally, list the calls that need your approval, one entry per line,
   [as for a token](./access/scoped-tokens#approval-gates).
5. Select **Approve** or **Deny**. Your browser then goes back to the client.

See [The approve page](./cloud-agents#the-approve-page) for the steps in
ChatGPT, and [How a sign-in stays safe](../learn/cloud-agents#how-a-sign-in-stays-safe)
for what the sign-in opens.

For Grok Bot, use a personal Bot, not a Team Bot: everyone on a team uses a Team
Bot's token. For Muse, paste the token only into Muse's secure credential
prompt, never into the chat. See
[Remote tokens](./access/scoped-tokens#remote-tokens) for what one can do, and
[ADR 0021](../adr/0021-remote-client-tokens) for why remote tokens exist.

## Approving calls

A cloud agent can have some of its calls held until you approve them.
[Approval gates](../learn/narrowing#approval-gates) explains why. You name
those calls with approval entries when you create its remote client token or
approve its OAuth grant, such as `@destructive` for every destructive tool
([the entries](./access/scoped-tokens#approval-gates)). The console takes them
in one place only: the approve page for an OAuth grant, such as ChatGPT's. Its
form for a remote client token has no approval field. Create that token with
[`wayfindr token create --remote --approval <entry>`](../reference/cli#wayfindr-token-create)
instead. Entries are fixed at creation.

When such a client makes a gated call, Wayfindr refuses it and the call waits on
the **Approvals** page. The sidebar shows how many wait, and hides the count
when none do.

Each row shows the client, the tool and its class, the size of the arguments,
and the arguments. The arguments are always shown in full, never cut and never
in a scroll box, and unredacted: a secret an agent puts in one is shown to you.
They are shown as they decode, which is how the approval reads them: an escape
such as `\u0072` shows as the `r` it stands for, numbers stay as sent, and keys
are shown in sorted order (the order doesn't change the call). Arguments nested
very deeply, or that would take far more room laid out than as sent, are shown
on one line.

Characters you can't see or that a terminal would obey, such as escape
sequences, zero-width and other blank characters, and spaces other than the
plain one, are shown as `\uXXXX` escapes, or `\U000XXXXX` above U+FFFF. Bytes
that aren't valid UTF-8 are shown as `\xXX`. So is each plain space after the
second in a row, and each combining mark after the second on one character, so
nothing can push text out of view. The client and tool names, the class, and
the id get the same escapes. A size far larger than the arguments you can see
means something is hiding; read them again before you approve.

| State    | Buttons       | What it means                                                         |
| -------- | ------------- | --------------------------------------------------------------------- |
| Waiting  | Approve, Deny | The client's call was refused and waits for you.                      |
| Approved | Revoke        | The client's next identical call runs once.                           |
| Denied   | Approve       | Matching calls are refused until the entry expires. You can still approve it. |

How long each state lasts, and what one approval covers, is in
[What an approval covers](./access/scoped-tokens#approval-gates). After you
approve, the agent has to make the same call again, and that call runs and uses
the approval up. A call with any other argument is a new entry. **Revoke** is a
deny: it withdraws an approval before the agent uses it.

The page refreshes every 10 seconds, except while your pointer or focus is on
the list and for 5 seconds after you tap, click, scroll, or type. An entry
leaves the list when it expires or when the agent uses its approval up. If you
answer an entry that is already gone, or whose id now names another call
because Wayfindr restarted, nothing changes and the console shows the daemon's
message. Reload the page and read the call again.

Only you can answer: the console answers on this computer's loopback address,
which a cloud agent cannot reach.
[`wayfindr approvals`](../reference/cli#wayfindr-approvals) lists and answers
the same entries in a terminal.

## What it doesn't do

The console never edits or removes a connector, and doesn't import connectors
from other clients. Use
[`wayfindr connector edit`](../reference/cli#wayfindr-connector-edit),
[`wayfindr connector remove`](../reference/cli#wayfindr-connector-remove), and
[`wayfindr connector import`](../reference/cli#wayfindr-connector-import) for
those, and the CLI for tools lists, profiles, and secrets. When a connector
needs a secret, its row shows the daemon's advice, such as the
[`wayfindr secret set`](../reference/cli#wayfindr-secret-set) command to run.

## Security

The console is served only on the daemon's loopback address, behind the same
[Host and Origin checks](../reference/http#host-and-origin-checks) as every
other route. A request through a tunnel never reaches it, whatever token it
carries (see [Loopback only](./security#loopback-only)). Your client token never
reaches the browser: [`wayfindr ui`](../reference/cli#wayfindr-ui) trades it for
a one-time code, and the browser trades the code for a session cookie that only
the console's pages can use. Every form also carries a token tied to your
session. See [`/ui/`](../reference/http#ui) for the details.
