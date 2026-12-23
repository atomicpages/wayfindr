-- The definition identity of each catalog entry, and the history of what
-- each entry has been (ADR 0027, docs/internal/plans/audit-trail.md).
-- Timestamps are Unix milliseconds. Additive only: a rollback leaves both
-- unused.
--
-- tools.definition_hash is the SHA-256 of the entry's stored definition
-- (store.DefinitionHash), which is what a call log row records beside the
-- class, so that a row names the definition its call ran under. ApplySync
-- writes it with the definition, on every write. It is nullable for one
-- reason: a row from before this migration has none until SeedToolVersions
-- backfills it, which the daemon runs before it serves a call or starts a
-- sync. The length is checked as Postgres checks it
-- (0018_tool_definition_hash.sql), so a wrong-length one is refused by
-- either driver; length() counts the bytes of a BLOB, and NULL passes a
-- CHECK.
--
-- tool_versions keeps every definition a connector's tool has had, under
-- its user, connector and definition hash: the exact stored bytes, so that
-- a call or an event naming the hash is read against the definition that
-- was current then, not the catalog's now. name is the upstream tool name,
-- kept for display, since a hash says nothing a person can read; it is no
-- part of the key. class is config's verdict on the definition (GLOSSARY:
-- Tool class), stored as the caller gave it: the store never decides it,
-- and it is free text, not a CHECK, so a rule change needs no migration.
-- retired_at is NULL while the version is the catalog's current one.

ALTER TABLE tools ADD COLUMN definition_hash BLOB CHECK (length(definition_hash) = 32);  -- 32 bytes: SHA-256 of the definition; NULL only for a row from before this migration, until SeedToolVersions backfills it

CREATE TABLE tool_versions (
  user_id         TEXT NOT NULL REFERENCES users(id),
  connector       TEXT NOT NULL,
  name            TEXT NOT NULL,                                        -- the upstream tool name, kept for display
  definition_hash BLOB NOT NULL CHECK (length(definition_hash) = 32),  -- the key, with the user and the connector: SHA-256 of definition
  class           TEXT NOT NULL,                                        -- 'read' | 'write' | 'destructive': config's verdict when the version was stored
  definition      BLOB NOT NULL,                                        -- the definition's exact stored bytes
  first_seen      INTEGER NOT NULL,                                     -- when the version was first stored
  last_seen       INTEGER NOT NULL,                                     -- when it was last seen in the catalog
  retired_at      INTEGER,                                              -- when it stopped being the catalog's current definition; NULL while it is
  PRIMARY KEY (user_id, connector, definition_hash)
);
