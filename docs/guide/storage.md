# Choose SQLite or Postgres

<a id="storage"></a>

Wayfindr keeps its state in one store. Keep SQLite, the default, unless you want
the store on a database server you already run and back up; then use Postgres
with pgvector. Both keep the same data and search the same way.

```toml
# The default; you can leave the table out.
[storage]
driver = "sqlite"
# dsn defaults to wayfindr.db in the data directory.
```

```toml
# Postgres
[storage]
driver = "postgres"
dsn    = "postgres://wayfindr:password@localhost:5432/wayfindr"
```

Changing [`driver`](../reference/configuration#driver) or
[`dsn`](../reference/configuration#dsn) takes a restart. The daemon logs
`config change takes effect on restart` and keeps using the store it opened.

## What's in the store

Lose the store and you lose every sign-in, secret, and scoped client token, the
call log, the event log, and the history of tool definitions. Each OAuth
connector needs you to sign in again, and each secret needs setting again. The
catalog fills again on its own. The logs and the history start over: nothing
copies them back.

| Data                 | Stored as                                                                                                                                                                                                                                                 |
| -------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| The catalog          | Each tool's definition, a hash of its text, a hash of its definition, and its embedding if any.                                                                                                                                                           |
| Sync records         | Each connector's last sync time and error.                                                                                                                                                                                                                |
| OAuth credentials    | Tokens and any client Wayfindr registered. **Encrypted.**                                                                                                                                                                                                 |
| Secrets              | Values you set with [`wayfindr secret set`](../reference/cli#wayfindr-secret-set). **Encrypted.**                                                                                                                                                         |
| OAuth metadata       | Cached discovery documents from authorization servers.                                                                                                                                                                                                    |
| The call log         | One row per [`call_tool`](../reference/meta-tools#call-tool) call: what it resolved to, how it ended, and the sizes and fingerprints of its arguments and result. With [`[calls] capture`](../reference/configuration#capture) on for a tool's class, the row also holds the call's arguments and result, up to 64 KiB each, sealed with the master key. The rest of the row holds no credentials and is not encrypted. See [What did agents call?](./monitoring#what-did-agents-call). |
| Tool versions        | Every definition each tool has served, with its class and when Wayfindr first and last saw it. Not encrypted. See [The history of a tool's definition](../learn/observing#the-history-of-a-tool-s-definition).                                                                                                                                                                                                                                                                          |
| The event log        | One row per change around the calls: what changed, when, and a small detail. It holds no secret value, token value, or argument, and is not encrypted. See [What changed around the calls?](./monitoring#what-changed-around-the-calls).                                                                                                                                                                                                                                                |
| Scoped client tokens | Each token's name, connectors, and SHA-256 digest, never the token itself. See [Limit what an unattended agent can reach](./access/scoped-tokens).                                                                                                        |

Credentials, secrets, and captured payloads are encrypted under the master key,
which is never in the store. [Encryption at rest](./security#encryption-at-rest)
says how, and [Master key](../reference/paths-and-environment#master-key)
where the key lives. A captured payload is deleted after
[`[calls] capture_retention`](../reference/configuration#capture-retention),
7 days by default, before its row.

Rows leave on a schedule. The daemon prunes when it starts and every hour
after. It deletes calls older than [`[calls] retention`](../reference/configuration#retention),
30 days by default, and events older than
[`[events] retention`](../reference/configuration#events), 90 days by default.
A tool version that is still the catalog's never leaves. A retired one leaves
once it has been retired for
[`[events] retention`](../reference/configuration#events) and no call or event
still kept names it, so a call reads against the definition it ran under for
as long as both are kept. With
[`[events] retention`](../reference/configuration#events) set to `"0s"`,
neither events nor versions are pruned.

Not in the store: the config file, the default client token, and the master key.

Only the daemon writes the store, and only one daemon runs per data directory;
see [The data directory and the daemon lock](../learn/daemon#the-data-directory-and-the-daemon-lock).

## SQLite

SQLite is built into the binary; there is nothing to install. The database is
`wayfindr.db` in the data directory, `~/.local/share/wayfindr/` by default. Set
[`dsn`](../reference/configuration#dsn) to another path to move it. A leading
`~` expands to your home directory.

Search runs in memory. The daemon loads the catalog when it opens the store and
keeps the in-memory copy current on every write. A catalog of a few thousand
tools takes well under a millisecond to search.

[`wayfindr init`](../reference/cli#wayfindr-init) creates the database. The
daemon runs any migrations a new version needs when it starts.

## Postgres

The database needs:

- **pgvector.** Wayfindr creates the `vector` and `pg_trgm` extensions on its
  first start. Its role needs permission to create them, or you create them once
  as a superuser:

  ```sql
  CREATE EXTENSION IF NOT EXISTS vector;
  CREATE EXTENSION IF NOT EXISTS pg_trgm;
  ```

- **UTF8 encoding.** Create the database with
  `ENCODING 'UTF8' TEMPLATE template0` if your server's default isn't UTF8. Any
  locale works, `C` included.
- **ICU.** The server must be built with ICU support, as the official
  `pgvector/pgvector` images and most distributions are.
- **A role that can create tables** in the database. Wayfindr runs its
  migrations itself.

A setup that meets all of it:

```sql
CREATE ROLE wayfindr LOGIN PASSWORD 'change-me';
CREATE DATABASE wayfindr OWNER wayfindr ENCODING 'UTF8' TEMPLATE template0;
\c wayfindr
CREATE EXTENSION IF NOT EXISTS vector;
CREATE EXTENSION IF NOT EXISTS pg_trgm;
```

[`dsn`](../reference/configuration#dsn) is a `postgres://` URL or a
keyword/value string (`host=localhost dbname=wayfindr user=wayfindr`). Error
messages never include it, since it can hold a password. Keep the password out
of the file with the standard `PGPASSWORD` variable or a `~/.pgpass` file, which
the Postgres driver reads.

If the database is not usable, the daemon stops at startup and says why:

```text
Error: open store: open postgres store: unsupported postgres database: encoding is SQL_ASCII, want UTF8; create the database with ENCODING 'UTF8' TEMPLATE template0
```

Search runs in SQL, with the same ranking as SQLite. Embeddings are stored in
pgvector columns without a fixed dimension, so you can change the model without
a migration.

To start on Postgres, write [`[storage]`](../reference/configuration#storage)
in `~/.config/wayfindr/wayfindr.toml` (create the directory if it's missing)
before you run [`wayfindr init`](../reference/cli#wayfindr-init):

```toml
[storage]
driver = "postgres"
dsn    = "postgres://wayfindr:password@localhost:5432/wayfindr"
```

[`wayfindr init`](../reference/cli#wayfindr-init) keeps an existing config,
opens the store, and runs the migrations. If the config already exists, edit its
[`[storage]`](../reference/configuration#storage) table instead and restart the
daemon.

## Switching stores

There is no tool to copy data between SQLite and Postgres. When you switch
drivers and restart, the daemon opens an empty store:

- The catalog fills again on its own as each connector syncs.
- The event log and the tool versions start empty. Each synced tool's
  definition becomes its first version, so calls made from then on read
  against theirs.
- OAuth connectors go to `needs_auth`. Run
  [`wayfindr auth login <connector>`](../reference/cli#wayfindr-auth-login) for
  each.
- Secrets must be set again with
  [`wayfindr secret set <name>`](../reference/cli#wayfindr-secret-set). Until
  then, connectors that use them show `auth_error`.

The old store is left as it was, so you can switch back.

## Upgrades and downgrades

Migrations only go forward. A newer binary migrates the store when it starts. If
you then run an older binary against that store, it refuses to start rather than
misread it:

```text
Error: open store: open store /Users/you/.local/share/wayfindr/wayfindr.db: database schema version 4, binary supports up to 3: database schema is newer than this binary
```

Upgrade the binary again to fix it.

The migrations that first kept tool definitions and events are SQLite
`0014_tool_definition_hash.sql` and `0015_events.sql`, and Postgres
`0018_tool_definition_hash.sql` and `0019_events.sql`. After they run, and
before it serves a call or starts a sync, the daemon fills in each stored
tool's definition hash and takes its current definition as that tool's first
version, in one transaction. It records no event for that, and nothing
recovers a definition that was replaced before: a call that ran under one
says so. If that step fails, the daemon doesn't start.

See [`[storage]`](../reference/configuration#storage) for both keys.
