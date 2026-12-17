# The daemon and its clients

Everything in Wayfindr runs through one long-running process, the daemon. This
page covers what it owns, where it keeps its files, and how your clients reach
it.

## The daemon

Say Claude Code, Codex, and Cursor each run their own gateway to the same MCP
server. Each holds a copy of the same OAuth token. Many providers rotate refresh
tokens: every refresh spends the old refresh token and issues a new one. Two
gateways refresh at the same moment. One wins. The other presents a refresh
token that is already spent, and the provider signs you out.

The **daemon** is the one process that prevents this. It owns every connection
to every MCP server, every credential, the [catalog](./search) of their tools, and
every token refresh. Clients connect to the daemon, never to the servers, so each
token is refreshed in one place.

```sh
wayfindr start
```

```text
Daemon running at http://127.0.0.1:7777 (pid 4242)
Log: /Users/you/.local/share/wayfindr/wayfindr.log
```

[`wayfindr start`](../reference/cli#wayfindr-start) runs the daemon in the
background, and [`wayfindr stop`](../reference/cli#wayfindr-stop) stops it. The
daemon reads its config from one file,
[`wayfindr.toml`](../reference/paths-and-environment#config-file), and watches it.
A save applies within a moment, with no restart, and connectors you didn't touch
keep their connections. [Reloading](../reference/configuration#reloading) lists
what each change does.

::: details One daemon also means one process per stdio server
A gateway per client would also start its own copy of every local MCP server.
Three clients and five stdio servers make fifteen processes. One daemon starts
each server once and shares it. See
[ADR 0003](../adr/0003-single-daemon) for the full decision.
:::

Because the daemon holds everything, every later concept builds on it:
[connectors](./connectors) are what it connects to, and
[credentials](./credentials) are what it presents. To run it at login or in
the foreground, see [Running the daemon](../guide/running).

## The data directory and the daemon lock

You start the daemon in a terminal. Later, your client starts one too. Two
daemons on the same files would race to refresh the same tokens, which is the
problem one daemon exists to prevent.

The **data directory** holds everything Wayfindr writes: the store (the catalog,
encrypted [secrets and credentials](./credentials), and the
[call log](./observing)), the default client token,
and the daemon log. Its location is in
[Data directory](../reference/paths-and-environment#data-directory). The config
file lives apart from it.

The **daemon lock** keeps it to one daemon per data directory. The running
daemon holds an OS file lock on `<data>/daemon.lock`. A second daemon on the
same data directory refuses to start:

```text
daemon already running at 127.0.0.1:7777 (pid 4242): it holds <data>/daemon.lock
```

The operating system drops the lock when the daemon exits, even after a crash,
so it is never stale. Don't delete the file. The lock's contents are in
[Daemon lock](../reference/paths-and-environment#daemon-lock).

To run a second, separate Wayfindr, give it its own config file and data
directory:

```sh
wayfindr --config ~/work/wayfindr.toml --data-dir ~/work/wayfindr-data start
```

The steps, including its own listen address, are in
[One daemon per data directory](../guide/running#one-daemon-per-data-directory).

## Clients and the shim

Most coding agents start an MCP server as a child process and talk to it over
stdin and stdout, one per session. The daemon is a long-running server. A
client can't start it once per session, and you don't want to remember to start
it first.

A **client** is anything that connects to Wayfindr over MCP: Claude Code, Codex,
Cursor, and others. The **shim** is how a stdio client gets to the daemon.
[`wayfindr stdio`](../reference/cli#wayfindr-stdio) forwards each request from
the client to the daemon and each answer back. It holds no state. When no
daemon is running, it starts one in the background. That daemon keeps running
after the client exits, and every other client shares it.

Your client runs the shim; you only add it once:

```sh
claude mcp add --scope user --transport stdio wayfindr -- wayfindr stdio
```

[`wayfindr init`](../reference/cli#wayfindr-init) prints the line for each client
it knows. A client that speaks Streamable HTTP can skip the shim and connect to
the daemon directly; [Loopback only](#loopback-only-and-the-mcp-endpoint) below
shows the address.

::: details Why use the shim when a client speaks HTTP
The shim reads the client token for you, so nothing secret has to be in the
client's environment. It starts the daemon when it isn't running. It also
passes on a question a tool asks you whatever MCP version the client speaks.
[Two ways to connect](../guide/clients#two-ways-to-connect) compares the two.
:::

Every client sees the same tools and the same connectors. You configure them
once, in Wayfindr. Each client's setup is in [Clients](../guide/clients).

## The client token

The daemon listens on a port on your machine, and it can call every tool you've
connected. Every program you run can open a connection to that port. Without a
check, any of them could post to Slack or file a Linear issue as you.

The **client token** is that check. Every client presents it as a bearer token
on every request. [`wayfindr init`](../reference/cli#wayfindr-init) writes the
**default client token**, `wf_…`, to `<data>/client-token`. It can use every
connector and the [admin API](../reference/http#admin) the CLI talks to.

The shim reads the token itself. A client that connects over HTTP sends it in
an `Authorization: Bearer` header, read from
[`WAYFINDR_CLIENT_TOKEN`](../reference/paths-and-environment#client-token):

```sh
export WAYFINDR_CLIENT_TOKEN="$(cat ~/.local/share/wayfindr/client-token)"
```

The client token is not a credential for any MCP server. It reaches your servers
only through the daemon, which presents their credentials itself. Anyone who
holds it can still call your tools through Wayfindr, so treat it like a
password.

A token can also be limited to some connectors: a scoped client token, covered
in [Limiting what agents reach](./narrowing). To replace the default one,
see [Rotating the client token](../guide/running#rotating-the-client-token).

## Loopback only and the MCP endpoint

A gateway that holds every credential you have is a target. On your network,
anyone on the same Wi-Fi could try it. A web page in your browser could try to
reach it too.

The daemon listens on a loopback address only, `127.0.0.1:7777` unless you set
[`server.listen`](../reference/configuration#listen). The config refuses any
address that isn't loopback. Clients reach MCP at one endpoint,
[`/mcp`](../reference/http#mcp), over Streamable HTTP. The shim uses it too.

A client that connects over HTTP names the endpoint and the token:

```json [Claude Code: .mcp.json]
{
  "mcpServers": {
    "wayfindr": {
      "type": "http",
      "url": "http://127.0.0.1:7777/mcp",
      "headers": {
        "Authorization": "Bearer ${WAYFINDR_CLIENT_TOKEN}"
      }
    }
  }
}
```

The daemon checks every request's `Host` and `Origin` headers, so a web page
can't reach it, even through DNS rebinding.
[Host and Origin checks](../reference/http#host-and-origin-checks) has the rules.
The same address also serves the auth link, the web console, and the admin API;
[HTTP endpoints](../reference/http) lists every route.

::: details The endpoint keeps no sessions
[`/mcp`](../reference/http#mcp) is stateless: the daemon never hands out a
session ID. A client keeps working across a daemon restart, and its next request
reaches the new daemon.
:::

An agent that runs in a vendor's cloud can't reach a loopback address. It gets
in through a tunnel you run, covered in [Cloud agents](./cloud-agents).
Next, [Connectors](./connectors) covers what the daemon connects to.
