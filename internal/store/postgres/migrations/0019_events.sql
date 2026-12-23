-- The event log (ADR 0027, docs/internal/plans/audit-trail.md): the daemon's
-- record of what changed around the calls, one row per change, kept for
-- [events] retention and shown by `wayfindr events`. Additive only: a
-- rollback leaves the table unused.
--
-- id is a UUIDv7, minted by RecordEvents, so that it orders with at. at is
-- when the change happened, as the caller says, kept to the millisecond as
-- SQLite keeps it. kind is one of a closed set (store.EventKind), free text
-- and not a CHECK, as calls.result is: RecordEvents refuses any other, so a
-- new kind needs no migration. connector and subject name what changed: the
-- tool, the connector, the token or grant, the secret, or the approval id;
-- connector is '' for a change that is no connector's. definition_hash and
-- previous_definition_hash name the definitions a tool event is about, a
-- change's new and old, which with the connector find the versions they
-- describe. Both are checked for their length as SQLite checks them
-- (0015_events.sql), so a wrong-length one is refused by either driver;
-- octet_length() counts the bytes of a bytea, and NULL passes a CHECK.
-- detail is a JSON object of what the kind has to say beyond that, metadata
-- only: never a secret value, an argument, or a result (design §9). jsonb
-- keeps a detail in its own key order, which is why a reader compares the
-- decoded value. NULL for none.
--
-- events_user_at serves the newest-first listing and the retention prune.
-- The other three indexes serve PruneToolVersions, which keeps a retired
-- version while a retained call or event of the same user names its hash
-- on the same connector: by a call's definition_hash, or by an event's, as
-- the definition a change made or the one it replaced. No older index on
-- calls seeks by connector and hash, so calls gets one.

CREATE TABLE events (
  id                       uuid PRIMARY KEY,                -- UUIDv7
  user_id                  uuid NOT NULL,
  at                       timestamptz NOT NULL,            -- when the change happened
  kind                     text NOT NULL,                   -- an EventKind
  connector                text NOT NULL,                   -- the connector the change is about; '' when it is no connector's
  subject                  text NOT NULL,                   -- the tool, connector, token or grant, secret, or approval id
  definition_hash          bytea CHECK (octet_length(definition_hash) = 32),           -- 32 bytes: the definition a tool event is about; NULL when none
  previous_definition_hash bytea CHECK (octet_length(previous_definition_hash) = 32), -- 32 bytes: the definition a change replaced; NULL when none
  detail                   jsonb                             -- a JSON object of what the kind has to say; NULL for none
);

CREATE INDEX events_user_at ON events (user_id, at DESC, id DESC);
CREATE INDEX events_user_definition ON events (user_id, connector, definition_hash);
CREATE INDEX events_user_previous_definition ON events (user_id, connector, previous_definition_hash);

CREATE INDEX calls_user_definition ON calls (user_id, connector, definition_hash);
