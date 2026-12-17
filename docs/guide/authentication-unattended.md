# Let a service connector get its own tokens

<a id="unattended-grants"></a>

At the end, a connector that acts for a service, not for you, gets each token
itself: a reporting bot, a CI job, a gateway in a Kubernetes cluster. Nobody
signs in.

**Before you start:** [Kinds of auth](../learn/credentials#kinds-of-auth)
explains the credentials Wayfindr holds. For a connector you sign in to, see
[Sign in to a connector](./authentication).

An **unattended grant** has no user:

- Wayfindr gets a token whenever a call needs one.
- It holds the token in memory only. Nothing is stored, so the connector has no
  stored credential and is never `needs_auth`.
- It gets a new token when the old one is about to expire or the server rejects
  it. It ignores any refresh token.

| [`grant`](../reference/configuration#grants) | Wayfindr proves                                 | You configure                                                              |
| ---------------------- | ----------------------------------------------- | -------------------------------------------------------------------------- |
| `"client_credentials"` | that it is the OAuth client: its own access     | [`client_id`](../reference/configuration#common-keys), and [`client_secret`](../reference/configuration#common-keys), a [`signing_key`](../reference/configuration#connectors-name-auth-signing-key), or a client certificate |
| `"jwt_bearer"`         | an assertion (a JWT) that stands for a workload | [`client_id`](../reference/configuration#common-keys), and where the [assertion](../reference/configuration#connectors-name-auth-assertion) comes from |

Register the client with the provider first, and allow it the grant and the
scopes it needs. Both grants need a [`client_id`](../reference/configuration#common-keys) and an authorization
server you name, with [`authorization_server`](../reference/configuration#discovery-overrides) (its issuer) or
[`token_endpoint`](../reference/configuration#discovery-overrides). Wayfindr sends the client's secret or the assertion
with every grant, and nobody is there to see where it goes. So it goes only to
the server you name, never to one the MCP server's metadata points to. The
sign-in keys ([`redirect_uri`](../reference/configuration#common-keys),
[`pkce`](../reference/configuration#security-toggles),
[`authorize_params`](../reference/configuration#common-keys), and the endpoints of a browser or device sign-in) are
refused; the [configuration reference](../reference/configuration#grants) lists the rules.

## Client credentials

With a secret:

```sh
wayfindr connector add reports --url https://mcp.example.com/mcp \
  --client-id reports-bot --client-secret --grant client_credentials \
  --authorization-server https://auth.example.com
```

```toml
[connectors.reports]
url = "https://mcp.example.com/mcp"

[connectors.reports.auth]  # [!code focus]
type                 = "oauth"  # [!code focus]
grant                = "client_credentials"  # [!code focus]
authorization_server = "https://auth.example.com"  # [!code focus]
client_id            = "reports-bot"  # [!code focus]
client_secret        = "${secret:reports_client_secret}"  # [!code focus]
scopes               = ["reports:read"]  # [!code focus]
```

With a private key instead of a secret, as enterprise providers prefer, add
[`--token-auth-method private_key_jwt --signing-key < key.pem`](../reference/cli#wayfindr-connector-add); see
[Private key JWT](./authentication-enterprise#private-key-jwt). With a client
certificate, see
[The client certificate as the OAuth client's credential](./authentication-enterprise#the-client-certificate-as-the-oauth-client-s-credential).

## JWT bearer

The assertion comes from exactly one place, read again for every token, so a
workload token that rotates is always fresh:

- **A file**, such as a Kubernetes projected service account token:

  ```toml
  [connectors.cluster]
  url = "https://mcp.example.com/mcp"

  [connectors.cluster.auth]  # [!code focus]
  type                 = "oauth"  # [!code focus]
  grant                = "jwt_bearer"  # [!code focus]
  authorization_server = "https://auth.example.com"  # [!code focus]
  client_id            = "mcp-gateway"  # [!code focus]

  [connectors.cluster.auth.assertion]  # [!code focus]
  file = "/var/run/secrets/tokens/mcp"  # [!code focus]
  ```

  ```yaml
  # in the pod spec
  volumes:
    - name: mcp-token
      projected:
        sources:
          - serviceAccountToken:
              path: mcp
              audience: https://auth.example.com # the provider's issuer
              expirationSeconds: 3600
  ```

  Kubernetes replaces the file before the token expires; Wayfindr reads it for
  every grant.
  [`wayfindr connector add … --assertion-file <file>`](../reference/cli#wayfindr-connector-add) writes the table.

- **A value**, such as one from the daemon's environment: a GitHub Actions
  OIDC token fetched in an earlier step (the job needs
  `permissions: id-token: write`):

  ```sh
  export MCP_ID_TOKEN=$(curl -sSf -H "Authorization: bearer $ACTIONS_ID_TOKEN_REQUEST_TOKEN" \
    "$ACTIONS_ID_TOKEN_REQUEST_URL&audience=https://auth.example.com" | jq -r .value)
  wayfindr start
  ```

  ```toml
  [connectors.ci]
  url = "https://mcp.example.com/mcp"

  [connectors.ci.auth]
  type                 = "oauth"
  grant                = "jwt_bearer"
  authorization_server = "https://auth.example.com"
  client_id            = "mcp-gateway"

  [connectors.ci.auth.assertion]  # [!code focus]
  value = "${env:MCP_ID_TOKEN}"  # [!code focus]
  ```

  The daemon's environment is fixed while it runs, so this suits a short-lived
  daemon such as a CI job. For a token that rotates under a long-running daemon,
  use [`file`](../reference/configuration#connectors-name-auth-assertion), or a [`${secret:…}`](../reference/configuration#templates)
  you update with [`wayfindr secret set`](../reference/cli#wayfindr-secret-set).

- **A subject Wayfindr signs for itself** with the connector's signing key, for
  a provider that trusts your public key for that subject
  ([`--assertion-subject`](../reference/cli#wayfindr-connector-add) and [`--signing-key`](../reference/cli#wayfindr-connector-add) write it):

  ```toml
  [connectors.svc]
  url = "https://mcp.example.com/mcp"

  [connectors.svc.auth]
  type                 = "oauth"
  grant                = "jwt_bearer"
  authorization_server = "https://auth.example.com"
  client_id            = "mcp-gateway"

  [connectors.svc.auth.assertion]  # [!code focus]
  subject = "svc@example.com"  # [!code focus]

  [connectors.svc.auth.signing_key]  # [!code focus]
  key = "${secret:svc_signing_key}"  # [!code focus]
  ```

  The signing key belongs to the assertion here, not to the client: Wayfindr
  doesn't also authenticate the client with it unless you set
  [`token_endpoint_auth_method = "private_key_jwt"`](../reference/configuration#client-authentication).
  The assertion's claims and signing algorithm are in the
  [configuration reference](../reference/configuration#connectors-name-auth-assertion).

A refused assertion is final: Wayfindr doesn't retry the same one, and never
falls back to another grant.

## What you see

[`wayfindr status`](../reference/cli#wayfindr-status) shows the connector
[`ready`](../learn/connectors#connector-states) once a call has got a token. There is no token expiry or
sign-in to show: the token is never stored, and the console offers no Sign in or
Sign out. [`wayfindr auth login <connector>`](../reference/cli#wayfindr-auth-login)
says there is nothing to sign in to.

The grant asks for, in this order of preference:

1. the larger set a step-up named;
2. the scopes of the token Wayfindr holds, while the connector's auth config is
   unchanged, which keeps an earlier step-up's set;
3. the connector's [`scopes`](../reference/configuration#common-keys);
4. the scope the server's 401 challenge names;
5. none.

It never uses the protected resource metadata's `scopes_supported`, which lists
what the server knows, not what this client may have. (A browser sign-in does
use it; see [OAuth keys](./authentication#oauth-keys).) When a tool needs more
(`insufficient_scope`), Wayfindr runs the grant once more with the larger set
and retries the call once. If the server still refuses, the connector goes to
`auth_error` (`scope_denied`).

When the provider refuses, the connector goes to `auth_error`, never
`needs_auth`, since no sign-in can fix it:

```text
CONNECTOR  STATE       TOOLS  LAST SYNC  TOKEN EXPIRES
reports    auth_error  0      never      -

reports: The authorization server refused the connector's unattended grant (provider code invalid_scope).
  Fix the OAuth client's access or the assertion at the provider, or client_id, scopes, or [auth.assertion] in the connector's config. A config change retries at once; after a fix at the provider, run `wayfindr auth logout reports` to have Wayfindr run the grant again.
```

Fix it in the config, and the daemon reconnects the connector at once. Fix it at
the provider (allow the client the grant or the scopes), then run
[`wayfindr auth logout <connector>`](../reference/cli#wayfindr-auth-logout):
that forgets the in-memory token and runs
the grant again. A missing or empty assertion file is `unresolved_value`. See
[OAuth errors](./troubleshooting-oauth#oauth-errors).

## Switching a connector's grant

[`wayfindr connector edit <connector> --grant client_credentials`](../reference/cli#wayfindr-connector-edit)
(or `jwt_bearer`) deletes the connector's stored credential, since an
unattended grant never reads it. If you change [`grant`](../reference/configuration#grants) by hand instead,
the stored token is left unused;
[`wayfindr auth logout <connector>`](../reference/cli#wayfindr-auth-logout)
deletes it. Going back to an
auth flow, the connector is `needs_auth` until you sign in.
