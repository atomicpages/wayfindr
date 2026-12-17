# Quick start: a cloud agent

By the end of this page, Grok Bot or Muse reaches your connectors through a
tunnel, and the console's connection test says **The connection works**.

You need:

- Wayfindr installed, with at least one connector. Steps 0 to 2 of
  [Quick start: a local agent](./local-agent) do that.
- A Grok Bot or Muse account.
- A free ngrok account, from <https://dashboard.ngrok.com/signup>. For another
  tunnel, see [Set up a tunnel](../guide/cloud-agents#set-up-a-tunnel).

This page connects Grok Bot or Muse. For ChatGPT, which signs in with OAuth,
follow [ChatGPT](../guide/cloud-agents#chatgpt) instead.

## 1. Start the daemon

```sh
wayfindr start
```

[`wayfindr start`](../reference/cli#wayfindr-start) runs the
[daemon](../learn/daemon) in the background. It listens on `127.0.0.1:7777`
unless you changed [`server.listen`](../reference/configuration#listen).

## 2. Start a tunnel

A [cloud agent](../learn/cloud-agents) can't reach your computer's loopback
address. A [tunnel](../learn/cloud-agents) gives it a public `https` address.

Install ngrok: `brew install ngrok` on macOS, `winget install ngrok -s msstore`
on Windows, or `snap install ngrok` on Linux. Then add your authtoken, from
<https://dashboard.ngrok.com/get-started/your-authtoken>:

```sh
ngrok config add-authtoken <your-ngrok-authtoken>
```

Start the tunnel in a terminal window you leave open:

```sh
ngrok http 127.0.0.1:7777
```

ngrok prints a `Forwarding` line with your address, such as
`https://your-name.ngrok-free.dev`. It is your free domain, and it stays the
same when you restart ngrok. The tunnel works only while this command runs.

## 3. Open the Cloud agents page

```sh
wayfindr ui
```

[`wayfindr ui`](../reference/cli#wayfindr-ui) opens the web console in your
browser, already signed in. Select **Cloud agents** in the left menu. A progress
bar shows six steps.

## 4. Pick the agent and its connectors

1. **Step 1, Pick your agent.** Choose **Grok Bot** or **Muse**, then select
   **Next: connectors**.
2. **Step 2, Pick connectors.** Tick only the [connectors](../learn/connectors)
   this agent needs, then select **Next: public URL**. The agent reaches these
   and nothing else.

## 5. Save your public URL

**Step 3, Your public address.** Paste the `https` address from ngrok's
`Forwarding` line and select **Save and continue**. The console saves it as
your [public URL](../learn/cloud-agents),
[`server.public_url`](../reference/configuration#public-url).

## 6. Create the token

**Step 4, Create a token.** Keep the suggested name, such as `grok-bot`, and
select **Create token**. The console makes a
[remote client token](../learn/cloud-agents) that reaches only the connectors you
ticked.

The page shows the token once. **Keep the page open until the agent is set
up.** If you leave it, revoke the token in the **Your cloud agents** list and
make another.

::: warning
Treat the token like a password. Give it to one agent, and never paste it into
a chat.
:::

## 7. Test the connection

**Step 5, Test the connection.** Select **Test connection**. Wayfindr calls
your public URL the way the agent will. You want:

```text
The connection works
It works. A cloud agent with this token reaches Wayfindr at https://your-name.ngrok-free.dev/mcp and sees 2 connectors.
```

Any other result says what went wrong and what to do. Fix it and select **Test
again**. Each result is explained in
[What the test result means](../guide/cloud-agents#what-the-test-result-means).

::: danger
If the result is **Warning: your tunnel makes outside requests look local**,
stop. Don't give the agent this address. See
[The "Not safe" warning](../guide/cloud-agents#the-not-safe-warning).
:::

## 8. Set up the agent

**Step 6, Set up your agent.** The page shows each value to give the agent, with
a **Copy** button.

::: code-group

```text [Grok Bot]
In Grok Bot, open Connect apps, then Add a custom connector:

Name          Wayfindr
Type          Remote HTTPS
Server URL    https://your-name.ngrok-free.dev/mcp
HTTP headers  Authorization: Bearer wf_s_…
              ngrok-skip-browser-warning: 1

Leave Client ID empty, then choose Add plugin.
```

```text [Muse]
1. In the console, select Copy message.
2. Send the message to Muse in a chat. It holds no token.
3. When Muse shows its secure credential prompt, paste the token there.
```

:::

The `ngrok-skip-browser-warning` header keeps ngrok's free-plan warning page out
of the way ([why](../guide/cloud-agents#ngrok-s-browser-warning)). Muse has no
header field and doesn't need it.

::: warning
Use a personal Grok Bot, not a Team Bot: everyone on a team Bot uses your token.
Paste a token into Muse only in its secure credential prompt, never in the chat.
:::

## The result

- ngrok serves Wayfindr at your public URL, and the console's test says **The
  connection works**.
- The agent holds a remote client token that reaches only the connectors you
  ticked. It finds and calls their tools with
  [`search_tools`](../reference/meta-tools#search-tools) and
  [`call_tool`](../reference/meta-tools#call-tool).
- The **Your cloud agents** list on the Cloud agents page shows the token and
  when it was last used. Select **Revoke** there to cut the agent off, or stop
  ngrok to cut off every cloud agent at once.

## Next

- [Cloud agents](../learn/cloud-agents): what the tunnel, the token, and the
  sign-in for ChatGPT each do.
- [The Cloud agents guide](../guide/cloud-agents): Cloudflare Tunnel, Tailscale
  Funnel, ChatGPT, holding calls for your approval, and the same steps from the
  command line.
